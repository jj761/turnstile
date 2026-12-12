package report

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"turnstile/internal/crowd"
)

// RunMeta records metadata written by bench into run.json.
type RunMeta struct {
	Experiment  string         `json:"experiment"`
	Title       string         `json:"title"`
	Scaled      bool           `json:"scaled"`
	ScaleUsers  float64        `json:"scale_users"`
	GitCommit   string         `json:"git_commit"`
	Timestamp   string         `json:"timestamp"`
	Profile     string         `json:"profile"`
	BeforeUsers int            `json:"before_users,omitempty"`
	Host        map[string]any `json:"host,omitempty"`
}

// DockerStatRow captures one sampled CPU/memory row from docker_stats.csv.
type DockerStatRow struct {
	Sec       int
	Service   string
	Container string
	CPUPct    float64
	CPULimit  float64
	MemMB     float64
}

// Summary extends crowd.Summary with report-level fields (knee, CPU flags, metadata).
type Summary struct {
	crowd.Summary
	Experiment          string   `json:"experiment,omitempty"`
	Title               string   `json:"title,omitempty"`
	Scaled              bool     `json:"scaled"`
	KneeSec             *int     `json:"knee_sec,omitempty"`
	KneeUsers           *int64   `json:"knee_users,omitempty"`
	MaxTurnCPU          float64  `json:"max_turnstile_cpu_pct,omitempty"`
	MaxHAProxyCPU       float64  `json:"max_haproxy_cpu_pct,omitempty"`
	PrequeueSpearmanRho *float64 `json:"prequeue_spearman_rho,omitempty"`
	PrequeueOrdered     *bool    `json:"prequeue_ordered,omitempty"`
}

// LoadedRun holds all parsed data from a benchmark run directory.
type LoadedRun struct {
	Dir        string
	Meta       RunMeta
	Users      []crowd.UserRecord
	Timeseries []crowd.TimeSeriesRow
	Docker     []DockerStatRow
	Abuse      *crowd.AbuseReport
	BaseSum    crowd.Summary
	Summary    Summary
}

// LoadRun reads users.csv, timeseries.csv, summary.json, run.json, and docker_stats.csv from dir.
func LoadRun(dir string) (*LoadedRun, error) {
	lr := &LoadedRun{Dir: dir}

	if raw, err := os.ReadFile(filepath.Join(dir, "run.json")); err == nil { //nolint:gosec // user-specified run dir
		_ = json.Unmarshal(raw, &lr.Meta)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "summary.json")); err == nil { //nolint:gosec // user-specified run dir
		_ = json.Unmarshal(raw, &lr.BaseSum)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "abuse_report.json")); err == nil { //nolint:gosec // user-specified run dir
		var ar crowd.AbuseReport
		if json.Unmarshal(raw, &ar) == nil {
			lr.Abuse = &ar
		}
	}

	users, err := readUsersCSV(filepath.Join(dir, "users.csv"))
	if err != nil {
		return nil, err
	}
	lr.Users = users

	ts, err := readTimeseriesCSV(filepath.Join(dir, "timeseries.csv"))
	if err != nil {
		return nil, err
	}
	lr.Timeseries = ts

	if ds, err := readDockerStatsCSV(filepath.Join(dir, "docker_stats.csv")); err == nil {
		lr.Docker = ds
	}

	lr.Summary = computeSummary(lr)
	return lr, nil
}

func computeSummary(lr *LoadedRun) Summary {
	if lr.Abuse != nil {
		sum := lr.BaseSum
		sum.Users = lr.Abuse.Passed + lr.Abuse.Failed
		sum.Served = lr.Abuse.Passed
		sum.GaveUp = lr.Abuse.Failed
		if sum.Users > 0 {
			sum.ServedPct = round2(100.0 * float64(sum.Served) / float64(sum.Users))
		}
		sum.Valid = lr.Abuse.AllPassed
		if !lr.Abuse.AllPassed {
			sum.InvalidReasons = append(sum.InvalidReasons, fmt.Sprintf("%d abuse checks failed", lr.Abuse.Failed))
		}
		return Summary{
			Summary:    sum,
			Experiment: lr.Meta.Experiment,
			Title:      lr.Meta.Title,
			Scaled:     lr.Meta.Scaled,
		}
	}

	sum := lr.BaseSum
	sum.Users = len(lr.Users)
	sum.Served = 0
	sum.GaveUp = 0
	sum.LeftQueue = 0
	sum.Incomplete = 0

	lags := make([]float64, 0, len(lr.Users))
	ttrs := make([]float64, 0, len(lr.Users))
	waits := make([]float64, 0, len(lr.Users))
	etaErrors := make([]float64, 0)
	invSamples := make([]InversionSample, 0, len(lr.Users))

	for _, u := range lr.Users {
		lags = append(lags, u.SchedLagMs)
		invSamples = append(invSamples, InversionSample{
			JoinSentMs: u.JoinSentMs,
			JoinedMs:   u.JoinedMs,
			Seq:        u.Seq,
		})
		switch u.Outcome {
		case "served":
			sum.Served++
			if u.ResultMs > 0 && u.ArrivalMs > 0 {
				ttrs = append(ttrs, float64(u.ResultMs-u.ArrivalMs))
			}
			if u.AdmittedMs > 0 && u.JoinSentMs > 0 {
				waitMs := float64(u.AdmittedMs - u.JoinSentMs)
				waits = append(waits, waitMs)
				waitSec := waitMs / 1000.0
				if waitSec >= 60.0 && u.FirstEtaS > 0 {
					ape := math.Abs(float64(u.FirstEtaS)-waitSec) / waitSec * 100.0
					etaErrors = append(etaErrors, ape)
				}
			}
		case "gave_up":
			sum.GaveUp++
		case "left_queue":
			sum.LeftQueue++
		default:
			sum.Incomplete++
		}
	}

	eligible := sum.Users - sum.LeftQueue
	if eligible > 0 {
		sum.ServedPct = round2(100.0 * float64(sum.Served) / float64(eligible))
	}
	sum.SchedLagP99Ms = round2(quantile(lags, 0.99))
	sum.TimeToResultP50Ms = round2(quantile(ttrs, 0.50))
	sum.TimeToResultP90Ms = round2(quantile(ttrs, 0.90))
	sum.TimeToResultP99Ms = round2(quantile(ttrs, 0.99))
	sum.WaitInRoomP50Ms = round2(quantile(waits, 0.50))
	sum.WaitInRoomP90Ms = round2(quantile(waits, 0.90))
	sum.WaitInRoomP99Ms = round2(quantile(waits, 0.99))
	sum.OrderInversions = CountOrderInversions(invSamples)

	if len(etaErrors) > 0 {
		v := round2(quantile(etaErrors, 0.50))
		sum.EtaAccuracyPct = &v
	}

	sum.PeakUsersInSystem = 0
	sum.PeakUsersWaiting = 0
	sum.MaxGoodputRPS = 0
	sum.Sheds = 0
	var kneeSec *int
	var kneeUsers *int64
	for _, row := range lr.Timeseries {
		if row.UsersInSystem > sum.PeakUsersInSystem {
			sum.PeakUsersInSystem = row.UsersInSystem
		}
		if row.UsersWaiting > sum.PeakUsersWaiting {
			sum.PeakUsersWaiting = row.UsersWaiting
		}
		if float64(row.AppOK) > sum.MaxGoodputRPS {
			sum.MaxGoodputRPS = float64(row.AppOK)
		}
		sum.Sheds += row.ErrBusy
		if kneeSec == nil && row.AppP99Ms > 2000.0 {
			s := row.Sec
			u := row.UsersInSystem
			kneeSec = &s
			kneeUsers = &u
		}
	}

	sum.Valid = true
	sum.InvalidReasons = nil
	if sum.SchedLagP99Ms > 100.0 {
		sum.Valid = false
		sum.InvalidReasons = append(sum.InvalidReasons, fmt.Sprintf("sched_lag_p99_ms=%.2f > 100", sum.SchedLagP99Ms))
	}

	var maxTurnCPU, maxHACPU float64
	var turnHighTicks, haHighTicks int
	for _, d := range lr.Docker {
		if d.CPULimit <= 0 {
			continue
		}
		pctOfLimit := d.CPUPct / d.CPULimit // e.g. 85% of 0.75 CPU -> CPUPct=63.75, CPULimit=75
		switch d.Service {
		case "turnstile":
			if pctOfLimit > maxTurnCPU {
				maxTurnCPU = pctOfLimit
			}
			if pctOfLimit > 0.85 {
				turnHighTicks++
			}
		case "haproxy":
			if pctOfLimit > maxHACPU {
				maxHACPU = pctOfLimit
			}
			if pctOfLimit > 0.85 {
				haHighTicks++
			}
		}
	}
	if turnHighTicks >= 3 {
		sum.Valid = false
		sum.InvalidReasons = append(sum.InvalidReasons, fmt.Sprintf("turnstile sustained >85%% CPU limit (%d samples)", turnHighTicks))
	}
	if haHighTicks >= 3 {
		sum.Valid = false
		sum.InvalidReasons = append(sum.InvalidReasons, fmt.Sprintf("haproxy sustained >85%% CPU limit (%d samples)", haHighTicks))
	}

	if lr.Meta.Profile == "prequeue" && lr.Meta.BeforeUsers > 0 {
		rho, ordered, ok := computePrequeueStats(lr.Users, lr.Meta.BeforeUsers)
		if ok {
			v := math.Round(rho*10000) / 10000
			return Summary{
				Summary:             sum,
				Experiment:          lr.Meta.Experiment,
				Title:               lr.Meta.Title,
				Scaled:              lr.Meta.Scaled,
				KneeSec:             kneeSec,
				KneeUsers:           kneeUsers,
				MaxTurnCPU:          round2(maxTurnCPU * 100),
				MaxHAProxyCPU:       round2(maxHACPU * 100),
				PrequeueSpearmanRho: &v,
				PrequeueOrdered:     &ordered,
			}
		}
	}

	return Summary{
		Summary:       sum,
		Experiment:    lr.Meta.Experiment,
		Title:         lr.Meta.Title,
		Scaled:        lr.Meta.Scaled,
		KneeSec:       kneeSec,
		KneeUsers:     kneeUsers,
		MaxTurnCPU:    round2(maxTurnCPU * 100),
		MaxHAProxyCPU: round2(maxHACPU * 100),
	}
}

func computePrequeueStats(users []crowd.UserRecord, beforeUsers int) (rho float64, ordered bool, ok bool) {
	valid := make([]crowd.UserRecord, 0, len(users))
	for _, u := range users {
		if u.JoinSentMs > 0 && u.Seq > 0 {
			valid = append(valid, u)
		}
	}
	if len(valid) <= beforeUsers || beforeUsers < 20 {
		return 0, false, false
	}
	sort.Slice(valid, func(i, j int) bool { return valid[i].JoinSentMs < valid[j].JoinSentMs })
	// Trim a small 5% boundary band around opens_at to absorb container-launch clock offset (±1s).
	margin := max(1, beforeUsers/20)
	pre := valid[:beforeUsers-margin]
	post := valid[min(len(valid)-1, beforeUsers+margin):]

	var maxPre int64
	for _, u := range pre {
		if u.Seq > maxPre {
			maxPre = u.Seq
		}
	}
	minPost := post[0].Seq
	for _, u := range post {
		if u.Seq < minPost {
			minPost = u.Seq
		}
	}
	ordered = maxPre < minPost

	// Spearman rank correlation between JoinSentMs rank (0..n-1) and Seq rank within prequeue cohort.
	n := len(pre)
	idxBySeq := make([]int, n)
	for i := range n {
		idxBySeq[i] = i
	}
	sort.Slice(idxBySeq, func(i, j int) bool { return pre[idxBySeq[i]].Seq < pre[idxBySeq[j]].Seq })
	var sumD2 float64
	for seqRank, origIdx := range idxBySeq {
		d := float64(origIdx - seqRank)
		sumD2 += d * d
	}
	nf := float64(n)
	rho = 1.0 - (6.0*sumD2)/(nf*(nf*nf-1.0))
	return rho, ordered, true
}

func readUsersCSV(path string) ([]crowd.UserRecord, error) {
	f, err := os.Open(path) //nolint:gosec // controlled path
	if err != nil {
		return nil, fmt.Errorf("open users.csv: %w", err)
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	hdr, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("read users.csv header: %w", err)
	}
	_ = hdr

	var out []crowd.UserRecord
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read users.csv row: %w", err)
		}
		if len(rec) < 13 {
			continue
		}
		out = append(out, crowd.UserRecord{
			ID:         atoi(rec[0]),
			ArrivalMs:  atoi64(rec[1]),
			SchedLagMs: atof(rec[2]),
			JoinSentMs: atoi64(rec[3]),
			JoinedMs:   atoi64(rec[4]),
			AdmittedMs: atoi64(rec[5]),
			ResultMs:   atoi64(rec[6]),
			DoneMs:     atoi64(rec[7]),
			Outcome:    rec[8],
			Attempts:   atoi(rec[9]),
			Seq:        atoi64(rec[10]),
			FirstAhead: atoi64(rec[11]),
			FirstEtaS:  atoi64(rec[12]),
		})
	}
	return out, nil
}

func readTimeseriesCSV(path string) ([]crowd.TimeSeriesRow, error) {
	f, err := os.Open(path) //nolint:gosec // controlled path
	if err != nil {
		return nil, fmt.Errorf("open timeseries.csv: %w", err)
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, fmt.Errorf("read timeseries.csv header: %w", err)
	}

	var out []crowd.TimeSeriesRow
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read timeseries.csv row: %w", err)
		}
		if len(rec) < 19 {
			continue
		}
		out = append(out, crowd.TimeSeriesRow{
			Sec:           atoi(rec[0]),
			Arrivals:      atoi64(rec[1]),
			UsersInSystem: atoi64(rec[2]),
			UsersWaiting:  atoi64(rec[3]),
			UsersInside:   atoi64(rec[4]),
			ReqRoom:       atoi64(rec[5]),
			ReqStatus:     atoi64(rec[6]),
			ReqJoin:       atoi64(rec[7]),
			ReqApp:        atoi64(rec[8]),
			AppOK:         atoi64(rec[9]),
			ErrTimeout:    atoi64(rec[10]),
			ErrConn:       atoi64(rec[11]),
			Err5xx:        atoi64(rec[12]),
			ErrBusy:       atoi64(rec[13]),
			ErrOther:      atoi64(rec[14]),
			AppP50Ms:      atof(rec[15]),
			AppP90Ms:      atof(rec[16]),
			AppP99Ms:      atof(rec[17]),
			AppMaxMs:      atof(rec[18]),
		})
	}
	return out, nil
}

func readDockerStatsCSV(path string) ([]DockerStatRow, error) {
	f, err := os.Open(path) //nolint:gosec // controlled path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, err
	}
	var out []DockerStatRow
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(rec) < 6 {
			continue
		}
		out = append(out, DockerStatRow{
			Sec:       atoi(rec[0]),
			Service:   rec[1],
			Container: rec[2],
			CPUPct:    atof(strings.TrimSuffix(rec[3], "%")),
			CPULimit:  atof(rec[4]),
			MemMB:     atof(rec[5]),
		})
	}
	return out, nil
}

func atoi(s string) int {
	v, _ := strconv.Atoi(s)
	return v
}

func atoi64(s string) int64 {
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

func atof(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

func quantile(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	pos := q * float64(len(cp)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return cp[lo]
	}
	frac := pos - float64(lo)
	return cp[lo]*(1-frac) + cp[hi]*frac
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
