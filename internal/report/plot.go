package report

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
)

var (
	colorBaseline = color.RGBA{R: 107, G: 114, B: 128, A: 255} // grey
	colorBlue     = color.RGBA{R: 37, G: 99, B: 235, A: 255}   // turnstile blue
	colorOrange   = color.RGBA{R: 234, G: 88, B: 12, A: 255}   // limiter / errors orange
	colorGreen    = color.RGBA{R: 22, G: 163, B: 74, A: 255}
	colorRed      = color.RGBA{R: 220, G: 38, B: 38, A: 255}
)

// GenerateRunReport writes summary.json, report.md, and PNG charts inside runDir.
func GenerateRunReport(runDir string) (Summary, error) {
	lr, err := LoadRun(runDir)
	if err != nil {
		return Summary{}, err
	}

	rawSum, err := json.MarshalIndent(lr.Summary, "", "  ")
	if err != nil {
		return Summary{}, err
	}
	if err := os.WriteFile(filepath.Join(runDir, "summary.json"), rawSum, 0o600); err != nil {
		return Summary{}, err
	}

	if len(lr.Timeseries) > 0 {
		if err := plotUsers(lr, filepath.Join(runDir, "users.png")); err != nil {
			return Summary{}, err
		}
		if err := plotLatency(lr, filepath.Join(runDir, "latency.png")); err != nil {
			return Summary{}, err
		}
		if err := plotThroughput(lr, filepath.Join(runDir, "throughput.png")); err != nil {
			return Summary{}, err
		}
		if err := plotServedCDF(lr, filepath.Join(runDir, "served_cdf.png")); err != nil {
			return Summary{}, err
		}
	}
	if err := plotTTRCDF(lr, filepath.Join(runDir, "ttr_cdf.png")); err != nil {
		return Summary{}, err
	}
	if lr.Abuse != nil && len(lr.Abuse.PoWCost) > 0 {
		if err := plotPoWCost(lr, filepath.Join(runDir, "pow_cost.png")); err != nil {
			return Summary{}, err
		}
	}

	if err := writeReportMD(lr, filepath.Join(runDir, "report.md")); err != nil {
		return Summary{}, err
	}
	return lr.Summary, nil
}

func primaryColor(exp string) color.Color {
	switch {
	case strings.HasPrefix(exp, "E1"):
		return colorBaseline
	case strings.HasPrefix(exp, "E2b") || strings.Contains(exp, "fixed"):
		return colorOrange
	default:
		return colorBlue
	}
}

func newStyledPlot(title, xLabel, yLabel string) *plot.Plot {
	p := plot.New()
	p.Title.Text = title
	p.X.Label.Text = xLabel
	p.Y.Label.Text = yLabel
	p.Add(plotter.NewGrid())
	return p
}

func savePlot1600x900(p *plot.Plot, path string) error {
	return p.Save(16*vg.Inch, 9*vg.Inch, path)
}

func plotUsers(lr *LoadedRun, path string) error {
	p := newStyledPlot("Users Over Time", "Time (s)", "Users")
	inSys := make(plotter.XYs, len(lr.Timeseries))
	waiting := make(plotter.XYs, len(lr.Timeseries))
	inside := make(plotter.XYs, len(lr.Timeseries))
	for i, row := range lr.Timeseries {
		x := float64(row.Sec)
		inSys[i] = plotter.XY{X: x, Y: float64(row.UsersInSystem)}
		waiting[i] = plotter.XY{X: x, Y: float64(row.UsersWaiting)}
		inside[i] = plotter.XY{X: x, Y: float64(row.UsersInside)}
	}
	l1, err := plotter.NewLine(inSys)
	if err != nil {
		return err
	}
	l1.Color = primaryColor(lr.Meta.Experiment)
	l1.Width = vg.Points(2)

	l2, err := plotter.NewLine(waiting)
	if err != nil {
		return err
	}
	l2.Color = colorOrange
	l2.Width = vg.Points(1.5)

	l3, err := plotter.NewLine(inside)
	if err != nil {
		return err
	}
	l3.Color = colorGreen
	l3.Width = vg.Points(1.5)

	p.Add(l1, l2, l3)
	p.Legend.Add("In system", l1)
	p.Legend.Add("Waiting", l2)
	p.Legend.Add("Inside", l3)
	return savePlot1600x900(p, path)
}

func plotLatency(lr *LoadedRun, path string) error {
	p := newStyledPlot("App Request Latency Over Time (log scale)", "Time (s)", "Latency (ms)")
	p.Y.Scale = plot.LogScale{}
	p.Y.Tick.Marker = plot.LogTicks{}

	var p50, p99 plotter.XYs
	for _, row := range lr.Timeseries {
		x := float64(row.Sec)
		if row.AppP50Ms > 0 {
			p50 = append(p50, plotter.XY{X: x, Y: row.AppP50Ms})
		}
		if row.AppP99Ms > 0 {
			p99 = append(p99, plotter.XY{X: x, Y: row.AppP99Ms})
		}
	}
	if len(p50) > 0 {
		l1, err := plotter.NewLine(p50)
		if err != nil {
			return err
		}
		l1.Color = colorGreen
		l1.Width = vg.Points(1.5)
		p.Add(l1)
		p.Legend.Add("p50", l1)
	}
	if len(p99) > 0 {
		l2, err := plotter.NewLine(p99)
		if err != nil {
			return err
		}
		l2.Color = primaryColor(lr.Meta.Experiment)
		l2.Width = vg.Points(2)
		p.Add(l2)
		p.Legend.Add("p99", l2)
	}
	return savePlot1600x900(p, path)
}

func plotThroughput(lr *LoadedRun, path string) error {
	p := newStyledPlot("Goodput and Errors Over Time", "Time (s)", "Requests / s")
	okPts := make(plotter.XYs, len(lr.Timeseries))
	errPts := make(plotter.XYs, len(lr.Timeseries))
	for i, row := range lr.Timeseries {
		x := float64(row.Sec)
		errs := row.ErrTimeout + row.ErrConn + row.Err5xx + row.ErrBusy + row.ErrOther
		okPts[i] = plotter.XY{X: x, Y: float64(row.AppOK)}
		errPts[i] = plotter.XY{X: x, Y: float64(errs)}
	}
	l1, err := plotter.NewLine(okPts)
	if err != nil {
		return err
	}
	l1.Color = colorBlue
	l1.Width = vg.Points(2)

	l2, err := plotter.NewLine(errPts)
	if err != nil {
		return err
	}
	l2.Color = colorRed
	l2.Width = vg.Points(1.5)

	p.Add(l1, l2)
	p.Legend.Add("Successful app req/s", l1)
	p.Legend.Add("Errors/s", l2)
	return savePlot1600x900(p, path)
}

func plotServedCDF(lr *LoadedRun, path string) error {
	p := newStyledPlot("Cumulative % of Eligible Users Served", "Time (s)", "Served (%)")
	p.Y.Min = 0
	p.Y.Max = 100

	var minArrival int64
	var doneTimes []int64
	var leftCount int
	for _, u := range lr.Users {
		if u.ArrivalMs > 0 && (minArrival == 0 || u.ArrivalMs < minArrival) {
			minArrival = u.ArrivalMs
		}
		if u.Outcome == "left_queue" {
			leftCount++
			continue
		}
		if u.Outcome == "served" && u.ResultMs > 0 {
			doneTimes = append(doneTimes, u.ResultMs)
		}
	}
	eligible := len(lr.Users) - leftCount
	if eligible <= 0 || len(doneTimes) == 0 {
		return savePlot1600x900(p, path)
	}
	sort.Slice(doneTimes, func(i, j int) bool { return doneTimes[i] < doneTimes[j] })
	pts := make(plotter.XYs, 0, len(doneTimes))
	step := max(1, len(doneTimes)/500)
	for i := 0; i < len(doneTimes); i += step {
		t := float64(doneTimes[i]-minArrival) / 1000.0
		pct := 100.0 * float64(i+1) / float64(eligible)
		pts = append(pts, plotter.XY{X: t, Y: pct})
	}
	last := doneTimes[len(doneTimes)-1]
	pts = append(pts, plotter.XY{
		X: float64(last-minArrival) / 1000.0,
		Y: 100.0 * float64(len(doneTimes)) / float64(eligible),
	})
	l, err := plotter.NewLine(pts)
	if err != nil {
		return err
	}
	l.Color = primaryColor(lr.Meta.Experiment)
	l.Width = vg.Points(2)
	p.Add(l)
	return savePlot1600x900(p, path)
}

func plotTTRCDF(lr *LoadedRun, path string) error {
	p := newStyledPlot("CDF of Time to Result", "Time to Result (s)", "Cumulative Fraction")
	p.Y.Min = 0
	p.Y.Max = 1
	var ttrs []float64
	for _, u := range lr.Users {
		if u.Outcome == "served" && u.ResultMs > 0 && u.ArrivalMs > 0 {
			ttrs = append(ttrs, float64(u.ResultMs-u.ArrivalMs)/1000.0)
		}
	}
	if len(ttrs) > 0 {
		sort.Float64s(ttrs)
		pts := make(plotter.XYs, 0, 500)
		step := max(1, len(ttrs)/500)
		for i := 0; i < len(ttrs); i += step {
			pts = append(pts, plotter.XY{X: ttrs[i], Y: float64(i+1) / float64(len(ttrs))})
		}
		pts = append(pts, plotter.XY{X: ttrs[len(ttrs)-1], Y: 1.0})
		l, err := plotter.NewLine(pts)
		if err != nil {
			return err
		}
		l.Color = primaryColor(lr.Meta.Experiment)
		l.Width = vg.Points(2)
		p.Add(l)
	}
	return savePlot1600x900(p, path)
}

func writeReportMD(lr *LoadedRun, path string) error {
	s := lr.Summary
	var b strings.Builder
	title := s.Experiment
	if title == "" {
		title = "Run Report"
	}
	fmt.Fprintf(&b, "# %s", title)
	if s.Title != "" {
		fmt.Fprintf(&b, " — %s", s.Title)
	}
	b.WriteString("\n\n")
	if s.Scaled {
		b.WriteString("> **Note:** Scaled development run (`scale_users < 1.0`). Do not cite for final benchmarks.\n\n")
	}
	if !s.Valid {
		fmt.Fprintf(&b, "> **INVALID RUN:** %s\n\n", strings.Join(s.InvalidReasons, "; "))
	}

	b.WriteString("## Summary Metrics\n\n")
	b.WriteString("| Metric | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| Users | %d |\n", s.Users)
	fmt.Fprintf(&b, "| Served | %d (%.2f%% of non-leavers) |\n", s.Served, s.ServedPct)
	fmt.Fprintf(&b, "| Gave up | %d |\n", s.GaveUp)
	fmt.Fprintf(&b, "| Left queue | %d |\n", s.LeftQueue)
	fmt.Fprintf(&b, "| Incomplete | %d |\n", s.Incomplete)
	fmt.Fprintf(&b, "| App latency p50 / p95 / p99 | %.2f ms / %.2f ms / %.2f ms |\n", s.AppLatencyP50Ms, s.AppLatencyP95Ms, s.AppLatencyP99Ms)
	fmt.Fprintf(&b, "| Time-to-result p50 / p90 / p99 | %.2f ms / %.2f ms / %.2f ms |\n", s.TimeToResultP50Ms, s.TimeToResultP90Ms, s.TimeToResultP99Ms)
	fmt.Fprintf(&b, "| Wait in room p50 / p90 / p99 | %.2f ms / %.2f ms / %.2f ms |\n", s.WaitInRoomP50Ms, s.WaitInRoomP90Ms, s.WaitInRoomP99Ms)
	fmt.Fprintf(&b, "| Client timeouts | %d |\n", s.ClientTimeouts)
	fmt.Fprintf(&b, "| Peak users in system / waiting | %d / %d |\n", s.PeakUsersInSystem, s.PeakUsersWaiting)
	fmt.Fprintf(&b, "| Max goodput | %.1f req/s |\n", s.MaxGoodputRPS)
	fmt.Fprintf(&b, "| Sheds (429/503) | %d |\n", s.Sheds)
	fmt.Fprintf(&b, "| Order inversions | %d |\n", s.OrderInversions)
	fmt.Fprintf(&b, "| Scheduling lag p99 | %.2f ms |\n", s.SchedLagP99Ms)
	if s.EtaAccuracyPct != nil {
		fmt.Fprintf(&b, "| ETA median absolute error | %.2f%% |\n", *s.EtaAccuracyPct)
	}
	if s.KneeSec != nil && s.KneeUsers != nil {
		fmt.Fprintf(&b, "| Measured knee (app p99 > 2s) | t=%ds (%d concurrent users) |\n", *s.KneeSec, *s.KneeUsers)
	}
	b.WriteString("\n## Charts\n\n")
	b.WriteString("![Users](users.png)\n\n")
	b.WriteString("![Latency](latency.png)\n\n")
	b.WriteString("![Throughput](throughput.png)\n\n")
	b.WriteString("![Served CDF](served_cdf.png)\n\n")
	b.WriteString("![Time to Result CDF](ttr_cdf.png)\n")

	if lr.Abuse != nil {
		b.WriteString("\n## Adversarial Security Checks\n\n")
		b.WriteString("| Check | Status | Detail |\n|---|---|---|\n")
		for _, c := range lr.Abuse.Checks {
			st := "PASS"
			if !c.Passed {
				st = "FAIL"
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", c.Name, st, c.Detail)
		}
		if len(lr.Abuse.PoWCost) > 0 {
			b.WriteString("\n## Proof-of-Work Cost Curve\n\n")
			b.WriteString("| Bits | Samples | Mean Solve (ms) | Hashes/s | Joins/s (1 core) |\n|---|---|---|---|---|\n")
			for _, row := range lr.Abuse.PoWCost {
				fmt.Fprintf(&b, "| %d | %d | %.2f | %.0f | %.2f |\n",
					row.Bits, row.Samples, row.MeanMs, row.HashesPerSec, row.BotJoinsPerSec1C)
			}
			b.WriteString("\n![PoW Solve Cost](pow_cost.png)\n")
		}
	}

	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func plotPoWCost(lr *LoadedRun, path string) error {
	p := newStyledPlot("PoW Solve Time by Difficulty", "Challenge Difficulty (bits)", "Mean Solve Time (ms)")
	vals := make(plotter.Values, len(lr.Abuse.PoWCost))
	labels := make([]string, len(lr.Abuse.PoWCost))
	for i, row := range lr.Abuse.PoWCost {
		vals[i] = row.MeanMs
		labels[i] = fmt.Sprintf("%d bits", row.Bits)
	}
	bars, err := plotter.NewBarChart(vals, vg.Points(48))
	if err != nil {
		return err
	}
	bars.Color = colorBlue
	p.Add(bars)
	p.NominalX(labels...)
	return savePlot1600x900(p, path)
}
