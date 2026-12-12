package report

import (
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
	"gonum.org/v1/plot/vg/draw"
	"gonum.org/v1/plot/vg/vgimg"
)

// CanonicalExperimentOrder lists experiments in documentation order.
var CanonicalExperimentOrder = []string{
	"E0-direct",
	"E0-off",
	"E0-auto",
	"E1-ramp",
	"E1",
	"E2b",
	"E2",
	"E3-fixed",
	"E3-aimd",
	"E3-gradient2",
	"E4",
	"E4-prequeue",
	"E5",
	"E6",
}

// PromoteFinal selects the latest valid unscaled run per experiment under runsDir,
// copies summary/report/PNGs into outDir/<exp>/, writes outDir/headline.png, and builds outDir/README.md.
func PromoteFinal(runsDir, outDir string) ([]Summary, error) {
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, fmt.Errorf("read runs dir %s: %w", runsDir, err)
	}

	latestValid := make(map[string]*LoadedRun)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	// Timestamped names YYYYMMDDTHHMMSSZ-<exp>; ascending sort means later iterations overwrite earlier valid ones.
	sort.Strings(names)

	for _, name := range names {
		dir := filepath.Join(runsDir, name)
		lr, err := LoadRun(dir)
		if err != nil {
			continue
		}
		exp := lr.Meta.Experiment
		if exp == "" || exp == "smoke" {
			continue
		}
		if lr.Summary.Scaled || !lr.Summary.Valid {
			continue
		}
		latestValid[exp] = lr
	}

	var promoted []Summary
	promotedRuns := make(map[string]*LoadedRun)
	for _, exp := range CanonicalExperimentOrder {
		lr, ok := latestValid[exp]
		if !ok {
			continue
		}
		destDir := filepath.Join(outDir, exp)
		if err := os.MkdirAll(destDir, 0o755); err != nil { //nolint:gosec // controlled results path
			return nil, err
		}
		if err := promoteRunArtifacts(lr.Dir, destDir); err != nil {
			return nil, err
		}
		promoted = append(promoted, lr.Summary)
		promotedRuns[exp] = lr
	}

	if err := generateHeadlineChart(promotedRuns, filepath.Join(outDir, "headline.png")); err != nil {
		return nil, fmt.Errorf("headline chart: %w", err)
	}
	if err := writeResultsReadme(promoted, filepath.Join(outDir, "README.md")); err != nil {
		return nil, fmt.Errorf("results README: %w", err)
	}
	return promoted, nil
}

func promoteRunArtifacts(srcDir, dstDir string) error {
	for _, name := range []string{"summary.json", "report.md", "abuse_report.json", "pow_cost.csv"} {
		src := filepath.Join(srcDir, name)
		if _, err := os.Stat(src); err == nil {
			if err := copyFile(src, filepath.Join(dstDir, name)); err != nil {
				return err
			}
		}
	}
	matches, err := filepath.Glob(filepath.Join(srcDir, "*.png"))
	if err == nil {
		for _, m := range matches {
			if err := copyFile(m, filepath.Join(dstDir, filepath.Base(m))); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // controlled results path
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst) //nolint:gosec // controlled results path
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func generateHeadlineChart(runs map[string]*LoadedRun, outPath string) error {
	var cmp []string
	var exps []*LoadedRun
	for _, k := range []string{"E1", "E2b", "E2"} {
		if lr, ok := runs[k]; ok {
			cmp = append(cmp, k)
			exps = append(exps, lr)
		}
	}
	if len(exps) == 0 {
		return nil
	}

	// Panel 1: Served %
	p1 := newStyledPlot("Students Served (%)", "", "Served %")
	vals1 := make(plotter.Values, len(exps))
	for i, lr := range exps {
		vals1[i] = lr.Summary.ServedPct
	}
	b1, err := plotter.NewBarChart(vals1, vg.Points(36))
	if err != nil {
		return err
	}
	b1.Color = colorBlue
	p1.Add(b1)
	p1.NominalX(cmp...)
	p1.Y.Min = 0
	p1.Y.Max = 105

	// Panel 2: App p99 Latency (ms)
	p2 := newStyledPlot("Application Latency p99 (ms)", "", "p99 (ms)")
	vals2 := make(plotter.Values, len(exps))
	for i, lr := range exps {
		vals2[i] = lr.Summary.AppLatencyP99Ms
	}
	b2, err := plotter.NewBarChart(vals2, vg.Points(36))
	if err != nil {
		return err
	}
	b2.Color = colorOrange
	p2.Add(b2)
	p2.NominalX(cmp...)

	// Panel 3 & 4: Time-series comparison E1 vs E2
	p3 := newStyledPlot("App Latency p99 Over Time (E1 vs E2)", "Time (s)", "p99 (ms)")
	p4 := newStyledPlot("Goodput Over Time (E1 vs E2)", "Time (s)", "req/s")
	for _, spec := range []struct {
		key   string
		label string
		col   int
	}{
		{"E1", "E1 (no Turnstile)", 0},
		{"E2", "E2 (Turnstile auto)", 1},
	} {
		lr, ok := runs[spec.key]
		if !ok || len(lr.Timeseries) == 0 {
			continue
		}
		latPts := make(plotter.XYs, len(lr.Timeseries))
		okPts := make(plotter.XYs, len(lr.Timeseries))
		for i, row := range lr.Timeseries {
			latPts[i] = plotter.XY{X: float64(row.Sec), Y: row.AppP99Ms}
			okPts[i] = plotter.XY{X: float64(row.Sec), Y: float64(row.AppOK)}
		}
		lLat, err := plotter.NewLine(latPts)
		if err != nil {
			return err
		}
		lOK, err := plotter.NewLine(okPts)
		if err != nil {
			return err
		}
		if spec.col == 0 {
			lLat.Color = colorBaseline
			lOK.Color = colorBaseline
		} else {
			lLat.Color = colorBlue
			lOK.Color = colorBlue
		}
		lLat.Width = vg.Points(1.8)
		lOK.Width = vg.Points(1.8)
		p3.Add(lLat)
		p3.Legend.Add(spec.label, lLat)
		p4.Add(lOK)
		p4.Legend.Add(spec.label, lOK)
	}

	c := vgimg.New(16*vg.Inch, 9*vg.Inch)
	dc := draw.New(c)
	plots := [2][2]*plot.Plot{{p1, p2}, {p3, p4}}
	rows, cols := 2, 2
	for r := range rows {
		for col := range cols {
			if plots[r][col] == nil {
				continue
			}
			// Bottom row is r=1 -> Y min=0, top row r=0 -> Y min=0.5.
			xMin := float64(col) / float64(cols)
			xMax := float64(col+1) / float64(cols)
			yMin := float64(rows-1-r) / float64(rows)
			yMax := float64(rows-r) / float64(rows)
			tile := draw.Crop(dc,
				vg.Length(xMin)*dc.Size().X, vg.Length(xMax-1)*dc.Size().X,
				vg.Length(yMin)*dc.Size().Y, vg.Length(yMax-1)*dc.Size().Y,
			)
			plots[r][col].Draw(tile)
		}
	}

	f, err := os.Create(outPath) //nolint:gosec // controlled output path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := png.Encode(f, c.Image()); err != nil {
		return err
	}
	return f.Close()
}

// RenderMarkdownTable formats promoted summary records into a Markdown table suitable for README.md.
func RenderMarkdownTable(summaries []Summary) string {
	var b strings.Builder
	b.WriteString("| Experiment | Description | Users | Served | App p50 / p99 (ms) | Timeouts | Order Inversions | Report |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
	for _, s := range summaries {
		fmt.Fprintf(&b, "| **%s** | %s | %d | %d (%.2f%%) | %.2f / %.2f | %d | %d | [%s](results/%s/report.md) |\n",
			s.Experiment, s.Title, s.Users, s.Served, s.ServedPct, s.AppLatencyP50Ms, s.AppLatencyP99Ms, s.ClientTimeouts, s.OrderInversions, s.Experiment, s.Experiment)
	}
	return b.String()
}

func writeResultsReadme(summaries []Summary, outPath string) error {
	var b strings.Builder
	b.WriteString("# Turnstile Benchmark Results\n\n")
	b.WriteString("Promoted from the latest valid, unscaled runs (`scale_users = 1.0`, `sched_lag_p99 <= 100ms`, zero sustained CPU bottlenecks).\n\n")
	b.WriteString("![Headline Comparison](headline.png)\n\n")
	b.WriteString("## Summary Table\n\n")
	b.WriteString("| Experiment | Description | Users | Served | App p50 / p99 (ms) | Timeouts | Order Inversions | Report |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
	for _, s := range summaries {
		fmt.Fprintf(&b, "| **%s** | %s | %d | %d (%.2f%%) | %.2f / %.2f | %d | %d | [report](%s/report.md) |\n",
			s.Experiment, s.Title, s.Users, s.Served, s.ServedPct, s.AppLatencyP50Ms, s.AppLatencyP99Ms, s.ClientTimeouts, s.OrderInversions, s.Experiment)
	}
	return os.WriteFile(outPath, []byte(b.String()), 0o600)
}
