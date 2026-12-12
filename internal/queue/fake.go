package queue

import (
	"context"
	"math"
	"sync"
	"time"
	"turnstile/internal/clock"
)

// FakeStore is an in-memory reference Store implementation for deterministic unit and simulation tests.
type FakeStore struct {
	mu          sync.Mutex
	clk         clock.Clock
	opensAt     time.Time
	leaseTTL    time.Duration
	defaultMode string
	down        bool

	state        State
	leader       Lease
	leaderExp    time.Time
	epochCounter int64

	didSeq      map[string]int64
	redeemed    map[int64]string
	prequeue    map[string]struct{}
	nodeStats   map[string]NodeStats
	checkpoints []Checkpoint
	active      map[int64]map[string]struct{}
	usedNonces  map[string]time.Time
	gcraTAT     map[string]int64
}

// NewFakeStore creates an in-memory FakeStore using clk.
func NewFakeStore(clk clock.Clock, defaultMode string, opensAt time.Time) *FakeStore {
	if clk == nil {
		clk = clock.Real()
	}
	if defaultMode == "" {
		defaultMode = "auto"
	}
	return &FakeStore{
		clk:         clk,
		opensAt:     opensAt,
		leaseTTL:    3 * time.Second,
		defaultMode: defaultMode,
		state: State{
			Mode:          defaultMode,
			RedeemRatio:   1.0,
			PrequeuePhase: initialPrequeuePhase(opensAt, clk.Now()),
		},
		didSeq:     make(map[string]int64),
		redeemed:   make(map[int64]string),
		prequeue:   make(map[string]struct{}),
		nodeStats:  make(map[string]NodeStats),
		active:     make(map[int64]map[string]struct{}),
		usedNonces: make(map[string]time.Time),
		gcraTAT:    make(map[string]int64),
	}
}

func initialPrequeuePhase(opensAt, now time.Time) string {
	if !opensAt.IsZero() && now.Before(opensAt) {
		return "open"
	}
	return "none"
}

// SetDown simulates Redis unavailability.
func (f *FakeStore) SetDown(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

// Join assigns a global sequence number or places the device in the pre-queue if before opensAt.
func (f *FakeStore) Join(_ context.Context, didHash string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return 0, ErrUnavailable
	}
	now := f.clk.Now()
	phase := f.effectivePrequeuePhaseLocked(now)
	if phase == "open" {
		f.prequeue[didHash] = struct{}{}
		return 0, nil
	}
	if phase == "assigning" {
		return 0, ErrAssigning
	}
	if seq, ok := f.didSeq[didHash]; ok {
		return seq, nil
	}
	f.state.Seq++
	f.didSeq[didHash] = f.state.Seq
	return f.state.Seq, nil
}

func (f *FakeStore) effectivePrequeuePhaseLocked(now time.Time) string {
	if f.state.PrequeuePhase == "assigning" || f.state.PrequeuePhase == "done" {
		return f.state.PrequeuePhase
	}
	if !f.opensAt.IsZero() && now.Before(f.opensAt) {
		return "open"
	}
	if !f.opensAt.IsZero() && !now.Before(f.opensAt) {
		return "open"
	}
	return "none"
}

// Redeem atomically claims ticket seq for sid, succeeding idempotently if sid matches.
func (f *FakeStore) Redeem(_ context.Context, seq int64, sid string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrUnavailable
	}
	if existing, ok := f.redeemed[seq]; ok {
		return existing == sid, nil
	}
	f.redeemed[seq] = sid
	f.state.Redeems++
	return true, nil
}

// LookupDevice returns the assigned sequence number for didHash if present.
func (f *FakeStore) LookupDevice(_ context.Context, didHash string) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return 0, false, ErrUnavailable
	}
	seq, ok := f.didSeq[didHash]
	return seq, ok, nil
}

// ReadState returns a snapshot of the shared room state.
func (f *FakeStore) ReadState(_ context.Context) (State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return State{}, ErrUnavailable
	}
	st := f.state
	st.PrequeuePhase = f.effectivePrequeuePhaseLocked(f.clk.Now())
	return st, nil
}

// SetMode updates the cluster-wide operating mode.
func (f *FakeStore) SetMode(_ context.Context, mode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	f.state.Mode = mode
	return nil
}

// SetPaused pins or unpins admission rate.
func (f *FakeStore) SetPaused(_ context.Context, paused bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	f.state.Paused = paused
	return nil
}

// SetRateBounds updates admission rate bounds in shared state.
func (f *FakeStore) SetRateBounds(_ context.Context, minRate, maxRate float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	f.state.RateMin = minRate
	f.state.RateMax = maxRate
	return nil
}

func (f *FakeStore) isLeaderLocked(lease Lease) bool {
	return lease.Node != "" &&
		f.leader.Node == lease.Node &&
		f.leader.Epoch == lease.Epoch &&
		f.clk.Now().Before(f.leaderExp)
}

// WriteControl writes controller state fields if lease is still valid.
func (f *FakeStore) WriteControl(_ context.Context, lease Lease, fields ControlFields) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	if !f.isLeaderLocked(lease) {
		return ErrNotLeader
	}
	f.state.RoomActive = fields.RoomActive
	f.state.AdmitRate = fields.AdmitRate
	f.state.TicketsPerSec = fields.TicketsPerSec
	f.state.RedeemRatio = fields.RedeemRatio
	f.state.JoinRate = fields.JoinRate
	f.state.UpdatedMs = f.clk.Now().UnixMilli()
	return nil
}

// Advance increments served_upto up to seq and appends a checkpoint if lease is still valid.
func (f *FakeStore) Advance(_ context.Context, lease Lease, n int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return 0, ErrUnavailable
	}
	if !f.isLeaderLocked(lease) {
		return 0, ErrNotLeader
	}
	if n > 0 {
		next := f.state.ServedUpto + n
		if next > f.state.Seq {
			next = f.state.Seq
		}
		f.state.ServedUpto = next
	}
	nowMs := f.clk.Now().UnixMilli()
	f.state.UpdatedMs = nowMs
	f.checkpoints = append([]Checkpoint{{TimeMs: nowMs, ServedUpto: f.state.ServedUpto}}, f.checkpoints...)
	if len(f.checkpoints) > 600 {
		f.checkpoints = f.checkpoints[:600]
	}
	return f.state.ServedUpto, nil
}

// AcquireLeader attempts to acquire the leader lease for node.
func (f *FakeStore) AcquireLeader(_ context.Context, node string) (Lease, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return Lease{}, false, ErrUnavailable
	}
	now := f.clk.Now()
	if f.leader.Node != "" && now.Before(f.leaderExp) {
		return f.leader, f.leader.Node == node, nil
	}
	f.epochCounter++
	f.leader = Lease{Node: node, Epoch: f.epochCounter}
	f.leaderExp = now.Add(f.leaseTTL)
	f.state.Epoch = f.epochCounter
	return f.leader, true, nil
}

// RenewLeader extends the leader lease if held by lease.
func (f *FakeStore) RenewLeader(_ context.Context, lease Lease) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrUnavailable
	}
	if !f.isLeaderLocked(lease) {
		return false, nil
	}
	f.leaderExp = f.clk.Now().Add(f.leaseTTL)
	return true, nil
}

// ReleaseLeader relinquishes the leader lease if held by lease.
func (f *FakeStore) ReleaseLeader(_ context.Context, lease Lease) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	if f.isLeaderLocked(lease) {
		f.leader = Lease{}
		f.leaderExp = time.Time{}
	}
	return nil
}

// PublishNodeStats records per-node statistics for the last second.
func (f *FakeStore) PublishNodeStats(_ context.Context, node string, s NodeStats) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	s.NodeID = node
	s.UpdatedMs = f.clk.Now().UnixMilli()
	f.nodeStats[node] = s
	return nil
}

// ReadNodeStats returns node statistics updated within maxAge.
func (f *FakeStore) ReadNodeStats(_ context.Context, maxAge time.Duration) ([]NodeStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, ErrUnavailable
	}
	cutoff := f.clk.Now().Add(-maxAge).UnixMilli()
	out := make([]NodeStats, 0, len(f.nodeStats))
	for _, st := range f.nodeStats {
		if st.UpdatedMs >= cutoff {
			out = append(out, st)
		}
	}
	return out, nil
}

// ReadCheckpoints returns recent (unix_ms, served_upto) checkpoints newest-first.
func (f *FakeStore) ReadCheckpoints(_ context.Context) ([]Checkpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, ErrUnavailable
	}
	out := append([]Checkpoint(nil), f.checkpoints...)
	return out, nil
}

// AddActive records active pass sids into the current minute bucket.
func (f *FakeStore) AddActive(_ context.Context, sids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	minKey := f.clk.Now().Unix() / 60
	m := f.active[minKey]
	if m == nil {
		m = make(map[string]struct{})
		f.active[minKey] = m
	}
	for _, sid := range sids {
		m[sid] = struct{}{}
	}
	return nil
}

// ActiveCount returns the distinct active pass sids across current and previous minute buckets.
func (f *FakeStore) ActiveCount(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return 0, ErrUnavailable
	}
	cur := f.clk.Now().Unix() / 60
	merged := make(map[string]struct{})
	for _, k := range []int64{cur, cur - 1} {
		for sid := range f.active[k] {
			merged[sid] = struct{}{}
		}
	}
	return int64(len(merged)), nil
}

// UsePoWNonce marks nonce r as used and returns true only on first use.
func (f *FakeStore) UsePoWNonce(_ context.Context, r string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrUnavailable
	}
	now := f.clk.Now()
	if exp, ok := f.usedNonces[r]; ok && now.Before(exp) {
		return false, nil
	}
	f.usedNonces[r] = now.Add(5 * time.Minute)
	return true, nil
}

// AllowJoin enforces a GCRA rate limit keyed by ipKey.
func (f *FakeStore) AllowJoin(_ context.Context, ipKey string, perMin, burst int) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, 0, ErrUnavailable
	}
	if perMin <= 0 {
		perMin = 60
	}
	if burst <= 0 {
		burst = 20
	}
	nowMs := f.clk.Now().UnixMilli()
	intervalMs := int64(math.Round(60000.0 / float64(perMin)))
	tat := f.gcraTAT[ipKey]
	if tat < nowMs {
		tat = nowMs
	}
	nextTAT := tat + intervalMs
	limitOffset := int64(burst) * intervalMs
	if nextTAT-limitOffset > nowMs {
		retryMs := (nextTAT - limitOffset) - nowMs
		return false, time.Duration(retryMs) * time.Millisecond, nil
	}
	f.gcraTAT[ipKey] = nextTAT
	return true, 0, nil
}

// PrequeuePhase returns the current pre-queue phase.
func (f *FakeStore) PrequeuePhase(_ context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return "", ErrUnavailable
	}
	return f.effectivePrequeuePhaseLocked(f.clk.Now()), nil
}

// SetPrequeuePhase sets prequeue_phase under a leader lease.
func (f *FakeStore) SetPrequeuePhase(_ context.Context, lease Lease, phase string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	if !f.isLeaderLocked(lease) {
		return ErrNotLeader
	}
	f.state.PrequeuePhase = phase
	return nil
}

// PrequeueMembers returns all device hashes waiting in the pre-queue set.
func (f *FakeStore) PrequeueMembers(_ context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, ErrUnavailable
	}
	out := make([]string, 0, len(f.prequeue))
	for d := range f.prequeue {
		out = append(out, d)
	}
	return out, nil
}

// AssignPrequeue assigns sequences 1..N to ordered prequeue members under a leader lease.
func (f *FakeStore) AssignPrequeue(_ context.Context, lease Lease, ordered []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	if !f.isLeaderLocked(lease) {
		return ErrNotLeader
	}
	for i, d := range ordered {
		f.didSeq[d] = int64(i + 1)
	}
	f.state.Seq = int64(len(ordered))
	return nil
}

// Reset clears all queue and state data.
func (f *FakeStore) Reset(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrUnavailable
	}
	f.state = State{
		Mode:          f.defaultMode,
		RedeemRatio:   1.0,
		PrequeuePhase: initialPrequeuePhase(f.opensAt, f.clk.Now()),
	}
	f.leader = Lease{}
	f.leaderExp = time.Time{}
	clear(f.didSeq)
	clear(f.redeemed)
	clear(f.prequeue)
	clear(f.nodeStats)
	f.checkpoints = nil
	clear(f.active)
	clear(f.usedNonces)
	clear(f.gcraTAT)
	return nil
}
