package queue

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"turnstile/internal/config"
	"turnstile/internal/metrics"

	"github.com/redis/go-redis/v9"
)

//go:embed lua/*.lua
var luaFS embed.FS

func mustLoadScript(name string) *redis.Script {
	raw, err := luaFS.ReadFile("lua/" + name)
	if err != nil {
		panic(err)
	}
	return redis.NewScript(string(raw))
}

var (
	scriptJoin         = mustLoadScript("join.lua")
	scriptRedeem       = mustLoadScript("redeem.lua")
	scriptAcquire      = mustLoadScript("acquire_leader.lua")
	scriptRenew        = mustLoadScript("renew_leader.lua")
	scriptAdvance      = mustLoadScript("advance.lua")
	scriptGCRA         = mustLoadScript("gcra.lua")
	scriptWriteControl = mustLoadScript("write_control.lua")
	scriptSetPhase     = mustLoadScript("set_phase.lua")
)

const leaderLeaseTTL = 3 * time.Second

// RedisStore implements Store backed by Redis and embedded Lua scripts.
type RedisStore struct {
	rdb         *redis.Client
	prefix      string
	ticketTTL   time.Duration
	opensAtMs   int64
	defaultMode string
	metrics     *metrics.Metrics
}

// NewRedisStore constructs a RedisStore using an existing go-redis client and config.
func NewRedisStore(rdb *redis.Client, cfg config.Config, m *metrics.Metrics) *RedisStore {
	var opensAtMs int64
	if !cfg.OpensAtTime.IsZero() {
		opensAtMs = cfg.OpensAtTime.UnixMilli()
	}
	pref := cfg.Redis.KeyPrefix
	if pref == "" {
		pref = "ts"
	}
	return &RedisStore{
		rdb:         rdb,
		prefix:      fmt.Sprintf("%s:{%s}:", pref, cfg.Room.EventID),
		ticketTTL:   cfg.Room.TicketTTL,
		opensAtMs:   opensAtMs,
		defaultMode: cfg.Mode,
		metrics:     m,
	}
}

func (s *RedisStore) k(suffix string) string {
	return s.prefix + suffix
}

func (s *RedisStore) recordErr(op string, err error) error {
	if err == nil {
		return nil
	}
	if s.metrics != nil {
		s.metrics.StoreErrorsTotal.WithLabelValues(op).Inc()
	}
	return err
}

// Join assigns or returns a device's queue sequence via join.lua.
func (s *RedisStore) Join(ctx context.Context, didHash string) (int64, error) {
	ttlSec := max(1, int64(s.ticketTTL.Seconds()))
	res, err := scriptJoin.Run(
		ctx, s.rdb,
		[]string{s.k("seq"), s.k("did:" + didHash), s.k("prequeue"), s.k("state")},
		didHash, ttlSec, s.opensAtMs,
	).Int64()
	if err != nil {
		return 0, s.recordErr("join", err)
	}
	if res == -2 {
		return 0, ErrAssigning
	}
	return res, nil
}

// Redeem atomically claims ticket seq for sid via redeem.lua.
func (s *RedisStore) Redeem(ctx context.Context, seq int64, sid string) (bool, error) {
	ttlSec := max(1, int64(s.ticketTTL.Seconds()))
	res, err := scriptRedeem.Run(
		ctx, s.rdb,
		[]string{s.k(fmt.Sprintf("redeemed:%d", seq)), s.k("redeems")},
		sid, ttlSec,
	).Int64()
	if err != nil {
		return false, s.recordErr("redeem", err)
	}
	return res == 1, nil
}

// LookupDevice returns the assigned sequence for didHash if present.
func (s *RedisStore) LookupDevice(ctx context.Context, didHash string) (int64, bool, error) {
	val, err := s.rdb.Get(ctx, s.k("did:"+didHash)).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, s.recordErr("lookup_device", err)
	}
	seq, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return 0, false, err
	}
	return seq, true, nil
}

// ReadState reads the cluster state hash, seq, and redeems via one pipeline.
func (s *RedisStore) ReadState(ctx context.Context) (State, error) {
	pipe := s.rdb.Pipeline()
	hCmd := pipe.HGetAll(ctx, s.k("state"))
	seqCmd := pipe.Get(ctx, s.k("seq"))
	redeemsCmd := pipe.Get(ctx, s.k("redeems"))
	epochCmd := pipe.Get(ctx, s.k("epoch"))
	timeCmd := pipe.Time(ctx)

	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return State{}, s.recordErr("read_state", err)
	}

	m := hCmd.Val()
	st := State{
		Mode:          s.defaultMode,
		RedeemRatio:   1.0,
		PrequeuePhase: "none",
	}
	if v := m["mode"]; v != "" {
		st.Mode = v
	}
	st.RoomActive = m["room_active"] == "1"
	st.ServedUpto, _ = strconv.ParseInt(m["served_upto"], 10, 64)
	st.AdmitRate, _ = strconv.ParseFloat(m["admit_rate"], 64)
	st.TicketsPerSec, _ = strconv.ParseFloat(m["tickets_per_sec"], 64)
	if m["redeem_ratio"] != "" {
		if r, err := strconv.ParseFloat(m["redeem_ratio"], 64); err == nil {
			st.RedeemRatio = r
		}
	}
	st.JoinRate, _ = strconv.ParseFloat(m["join_rate"], 64)
	if m["prequeue_phase"] != "" {
		st.PrequeuePhase = m["prequeue_phase"]
	} else if s.opensAtMs > 0 {
		nowMs := timeCmd.Val().UnixMilli()
		if nowMs < s.opensAtMs || st.PrequeuePhase == "none" {
			st.PrequeuePhase = "open"
		}
	}
	st.UpdatedMs, _ = strconv.ParseInt(m["updated_ms"], 10, 64)
	st.Paused = m["paused"] == "1"
	st.RateMin, _ = strconv.ParseFloat(m["rate_min"], 64)
	st.RateMax, _ = strconv.ParseFloat(m["rate_max"], 64)

	if seqVal, err := seqCmd.Int64(); err == nil {
		st.Seq = seqVal
	}
	if redVal, err := redeemsCmd.Int64(); err == nil {
		st.Redeems = redVal
	}
	if epVal, err := epochCmd.Int64(); err == nil {
		st.Epoch = epVal
	}
	return st, nil
}

// SetMode updates the cluster-wide mode in Redis state hash.
func (s *RedisStore) SetMode(ctx context.Context, mode string) error {
	if err := s.rdb.HSet(ctx, s.k("state"), "mode", mode).Err(); err != nil {
		return s.recordErr("set_mode", err)
	}
	return nil
}

// SetPaused pins or unpins queue admission in Redis state hash.
func (s *RedisStore) SetPaused(ctx context.Context, paused bool) error {
	v := "0"
	if paused {
		v = "1"
	}
	if err := s.rdb.HSet(ctx, s.k("state"), "paused", v).Err(); err != nil {
		return s.recordErr("set_paused", err)
	}
	return nil
}

// SetRateBounds stores custom admission rate bounds in Redis state hash.
func (s *RedisStore) SetRateBounds(ctx context.Context, minRate, maxRate float64) error {
	if err := s.rdb.HSet(ctx, s.k("state"),
		"rate_min", strconv.FormatFloat(minRate, 'f', -1, 64),
		"rate_max", strconv.FormatFloat(maxRate, 'f', -1, 64),
	).Err(); err != nil {
		return s.recordErr("set_rate", err)
	}
	return nil
}

// WriteControl atomically writes controller estimates under leader fencing.
func (s *RedisStore) WriteControl(ctx context.Context, lease Lease, fields ControlFields) error {
	active := "0"
	if fields.RoomActive {
		active = "1"
	}
	ok, err := scriptWriteControl.Run(
		ctx, s.rdb,
		[]string{s.k("leader"), s.k("state")},
		lease.String(),
		active,
		strconv.FormatFloat(fields.AdmitRate, 'f', 4, 64),
		strconv.FormatFloat(fields.TicketsPerSec, 'f', 4, 64),
		strconv.FormatFloat(fields.RedeemRatio, 'f', 4, 64),
		strconv.FormatFloat(fields.JoinRate, 'f', 4, 64),
	).Int64()
	if err != nil {
		return s.recordErr("write_control", err)
	}
	if ok == 0 {
		return ErrNotLeader
	}
	return nil
}

// Advance increments served_upto up to seq and logs a checkpoint under leader fencing.
func (s *RedisStore) Advance(ctx context.Context, lease Lease, n int64) (int64, error) {
	served, err := scriptAdvance.Run(
		ctx, s.rdb,
		[]string{s.k("leader"), s.k("state"), s.k("seq"), s.k("checkpoints")},
		lease.String(), n,
	).Int64()
	if err != nil {
		return 0, s.recordErr("advance", err)
	}
	if served < 0 {
		return 0, ErrNotLeader
	}
	return served, nil
}

// AcquireLeader attempts to acquire the leader lease via acquire_leader.lua.
func (s *RedisStore) AcquireLeader(ctx context.Context, node string) (Lease, bool, error) {
	val, err := scriptAcquire.Run(
		ctx, s.rdb,
		[]string{s.k("leader"), s.k("epoch")},
		node, leaderLeaseTTL.Milliseconds(),
	).Text()
	if err != nil {
		return Lease{}, false, s.recordErr("acquire_leader", err)
	}
	lNode, epStr, ok := strings.Cut(val, "|")
	if !ok {
		return Lease{}, false, fmt.Errorf("malformed leader value %q", val)
	}
	ep, err := strconv.ParseInt(epStr, 10, 64)
	if err != nil {
		return Lease{}, false, err
	}
	lease := Lease{Node: lNode, Epoch: ep}
	return lease, lNode == node, nil
}

// RenewLeader refreshes the leader lease TTL if still held by lease.
func (s *RedisStore) RenewLeader(ctx context.Context, lease Lease) (bool, error) {
	res, err := scriptRenew.Run(
		ctx, s.rdb,
		[]string{s.k("leader")},
		lease.String(), leaderLeaseTTL.Milliseconds(),
	).Int64()
	if err != nil {
		return false, s.recordErr("renew_leader", err)
	}
	return res == 1, nil
}

// ReleaseLeader deletes the leader key only if it still holds lease.
func (s *RedisStore) ReleaseLeader(ctx context.Context, lease Lease) error {
	rel := redis.NewScript(`if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) else return 0 end`)
	if err := rel.Run(ctx, s.rdb, []string{s.k("leader")}, lease.String()).Err(); err != nil && !errors.Is(err, redis.Nil) {
		return s.recordErr("release_leader", err)
	}
	return nil
}

// PublishNodeStats writes this node's stats hash (PX 5000) and updates the live nodes zset.
func (s *RedisStore) PublishNodeStats(ctx context.Context, node string, st NodeStats) error {
	t, err := s.rdb.Time(ctx).Result()
	if err != nil {
		return s.recordErr("time", err)
	}
	nowMs := t.UnixMilli()
	nodeKey := s.k("node:" + node)

	pipe := s.rdb.Pipeline()
	pipe.HSet(ctx, nodeKey,
		"node_id", node,
		"requests", st.Requests,
		"sheds", st.Sheds,
		"drops", st.Drops,
		"inflight_avg", strconv.FormatFloat(st.InflightAvg, 'f', 4, 64),
		"limit", st.Limit,
		"p95_ms", strconv.FormatFloat(st.P95Ms, 'f', 3, 64),
		"new_passes", st.NewPasses,
		"joins", st.Joins,
		"updated_ms", nowMs,
	)
	pipe.PExpire(ctx, nodeKey, 5*time.Second)
	pipe.ZAdd(ctx, s.k("nodes"), redis.Z{Score: float64(nowMs), Member: node})
	if _, err := pipe.Exec(ctx); err != nil {
		return s.recordErr("publish_node_stats", err)
	}
	return nil
}

// ReadNodeStats reads stats for all nodes seen within maxAge.
func (s *RedisStore) ReadNodeStats(ctx context.Context, maxAge time.Duration) ([]NodeStats, error) {
	t, err := s.rdb.Time(ctx).Result()
	if err != nil {
		return nil, s.recordErr("time", err)
	}
	minScore := strconv.FormatInt(t.Add(-maxAge).UnixMilli(), 10)
	nodes, err := s.rdb.ZRangeArgs(ctx, redis.ZRangeArgs{
		Key:     s.k("nodes"),
		Start:   minScore,
		Stop:    "+inf",
		ByScore: true,
	}).Result()
	if err != nil {
		return nil, s.recordErr("read_nodes", err)
	}
	if len(nodes) == 0 {
		return nil, nil
	}

	pipe := s.rdb.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(nodes))
	for i, n := range nodes {
		cmds[i] = pipe.HGetAll(ctx, s.k("node:"+n))
	}
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return nil, s.recordErr("read_node_stats", err)
	}

	out := make([]NodeStats, 0, len(nodes))
	for i, cmd := range cmds {
		m := cmd.Val()
		if len(m) == 0 {
			continue
		}
		var ns NodeStats
		ns.NodeID = nodes[i]
		ns.Requests, _ = strconv.ParseInt(m["requests"], 10, 64)
		ns.Sheds, _ = strconv.ParseInt(m["sheds"], 10, 64)
		ns.Drops, _ = strconv.ParseInt(m["drops"], 10, 64)
		ns.InflightAvg, _ = strconv.ParseFloat(m["inflight_avg"], 64)
		ns.Limit, _ = strconv.Atoi(m["limit"])
		ns.P95Ms, _ = strconv.ParseFloat(m["p95_ms"], 64)
		ns.NewPasses, _ = strconv.ParseInt(m["new_passes"], 10, 64)
		ns.Joins, _ = strconv.ParseInt(m["joins"], 10, 64)
		ns.UpdatedMs, _ = strconv.ParseInt(m["updated_ms"], 10, 64)
		out = append(out, ns)
	}
	return out, nil
}

// ReadCheckpoints returns recent (unix_ms, served_upto) entries newest-first.
func (s *RedisStore) ReadCheckpoints(ctx context.Context) ([]Checkpoint, error) {
	vals, err := s.rdb.LRange(ctx, s.k("checkpoints"), 0, 599).Result()
	if err != nil {
		return nil, s.recordErr("read_checkpoints", err)
	}
	out := make([]Checkpoint, 0, len(vals))
	for _, v := range vals {
		tsStr, suStr, ok := strings.Cut(v, ":")
		if !ok {
			continue
		}
		ts, err1 := strconv.ParseInt(tsStr, 10, 64)
		su, err2 := strconv.ParseInt(suStr, 10, 64)
		if err1 == nil && err2 == nil {
			out = append(out, Checkpoint{TimeMs: ts, ServedUpto: su})
		}
	}
	return out, nil
}

// AddActive records pass sids in the current minute HyperLogLog.
func (s *RedisStore) AddActive(ctx context.Context, sids []string) error {
	if len(sids) == 0 {
		return nil
	}
	t, err := s.rdb.Time(ctx).Result()
	if err != nil {
		return s.recordErr("time", err)
	}
	key := s.k(fmt.Sprintf("active:%d", t.Unix()/60))
	args := make([]any, len(sids))
	for i, id := range sids {
		args[i] = id
	}
	pipe := s.rdb.Pipeline()
	pipe.PFAdd(ctx, key, args...)
	pipe.Expire(ctx, key, 180*time.Second)
	if _, err := pipe.Exec(ctx); err != nil {
		return s.recordErr("add_active", err)
	}
	return nil
}

// ActiveCount estimates distinct pass holders across the current and previous minute HLL keys.
func (s *RedisStore) ActiveCount(ctx context.Context) (int64, error) {
	t, err := s.rdb.Time(ctx).Result()
	if err != nil {
		return 0, s.recordErr("time", err)
	}
	curMin := t.Unix() / 60
	cnt, err := s.rdb.PFCount(ctx,
		s.k(fmt.Sprintf("active:%d", curMin)),
		s.k(fmt.Sprintf("active:%d", curMin-1)),
	).Result()
	if err != nil {
		return 0, s.recordErr("active_count", err)
	}
	return cnt, nil
}

// UsePoWNonce enforces single-use nonces via SET NX EX 300.
func (s *RedisStore) UsePoWNonce(ctx context.Context, r string) (bool, error) {
	ok, err := s.rdb.SetNX(ctx, s.k("pow:"+r), "1", 300*time.Second).Result()
	if err != nil {
		return false, s.recordErr("use_pow_nonce", err)
	}
	return ok, nil
}

// AllowJoin enforces per-IP GCRA rate limiting using gcra.lua and Redis TIME.
func (s *RedisStore) AllowJoin(ctx context.Context, ipKey string, perMin, burst int) (bool, time.Duration, error) {
	if perMin <= 0 {
		perMin = 60
	}
	if burst <= 0 {
		burst = 20
	}
	intervalMs := int64(math.Round(60000.0 / float64(perMin)))
	burstOffsetMs := int64(burst) * intervalMs

	res, err := scriptGCRA.Run(
		ctx, s.rdb,
		[]string{s.k("rl:" + ipKey)},
		intervalMs, burstOffsetMs,
	).Int64Slice()
	if err != nil {
		return false, 0, s.recordErr("allow_join", err)
	}
	if len(res) < 2 {
		return false, 0, fmt.Errorf("unexpected gcra result %v", res)
	}
	if res[0] == 1 {
		return true, 0, nil
	}
	return false, time.Duration(res[1]) * time.Millisecond, nil
}

// PrequeuePhase returns the effective pre-queue phase.
func (s *RedisStore) PrequeuePhase(ctx context.Context) (string, error) {
	st, err := s.ReadState(ctx)
	if err != nil {
		return "", err
	}
	return st.PrequeuePhase, nil
}

// SetPrequeuePhase writes prequeue_phase under leader fencing.
func (s *RedisStore) SetPrequeuePhase(ctx context.Context, lease Lease, phase string) error {
	ok, err := scriptSetPhase.Run(ctx, s.rdb, []string{s.k("leader"), s.k("state")}, lease.String(), phase).Int64()
	if err != nil {
		return s.recordErr("set_prequeue_phase", err)
	}
	if ok == 0 {
		return ErrNotLeader
	}
	return nil
}

// PrequeueMembers returns all device hashes in the prequeue set.
func (s *RedisStore) PrequeueMembers(ctx context.Context) ([]string, error) {
	vals, err := s.rdb.SMembers(ctx, s.k("prequeue")).Result()
	if err != nil {
		return nil, s.recordErr("prequeue_members", err)
	}
	return vals, nil
}

// AssignPrequeue assigns seqs 1..N in pipelined batches of 1,000 and sets seq = N under leader fencing.
func (s *RedisStore) AssignPrequeue(ctx context.Context, lease Lease, ordered []string) error {
	cur, err := s.rdb.Get(ctx, s.k("leader")).Result()
	if errors.Is(err, redis.Nil) || cur != lease.String() {
		return ErrNotLeader
	}
	if err != nil {
		return s.recordErr("assign_prequeue", err)
	}

	const batchSize = 1000
	for start := 0; start < len(ordered); start += batchSize {
		end := min(start+batchSize, len(ordered))
		pipe := s.rdb.Pipeline()
		for i := start; i < end; i++ {
			pipe.Set(ctx, s.k("did:"+ordered[i]), i+1, s.ticketTTL)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return s.recordErr("assign_prequeue", err)
		}
	}

	// Final fenced update of seq = N.
	setSeq := redis.NewScript(`if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end; redis.call('SET', KEYS[2], ARGV[2]); return 1`)
	ok, err := setSeq.Run(ctx, s.rdb, []string{s.k("leader"), s.k("seq")}, lease.String(), len(ordered)).Int64()
	if err != nil {
		return s.recordErr("assign_prequeue", err)
	}
	if ok == 0 {
		return ErrNotLeader
	}
	return nil
}

// Reset deletes every key under this event's prefix.
func (s *RedisStore) Reset(ctx context.Context) error {
	var cursor uint64
	for {
		keys, next, err := s.rdb.Scan(ctx, cursor, s.prefix+"*", 500).Result()
		if err != nil {
			return s.recordErr("reset", err)
		}
		if len(keys) > 0 {
			if err := s.rdb.Del(ctx, keys...).Err(); err != nil {
				return s.recordErr("reset", err)
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return nil
}
