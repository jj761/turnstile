package main

import (
	"flag"
	"fmt"
	"os"
	"turnstile/internal/report"
	"turnstile/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println(version.String("report"))
		return
	}
	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println(version.String("report"))
	case "run":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: report run <dir>")
			os.Exit(2)
		}
		sum, err := report.GenerateRunReport(os.Args[2])
		if err != nil {
			fmt.Fprintf(os.Stderr, "report run: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("report generated for %s: served=%.2f%% p99=%.2fms valid=%v\n",
			os.Args[2], sum.ServedPct, sum.AppLatencyP99Ms, sum.Valid)
	case "final":
		fs := flag.NewFlagSet("final", flag.ContinueOnError)
		runsDir := fs.String("runs", "results/runs", "Runs directory")
		outDir := fs.String("out", "results", "Promoted output directory")
		if err := fs.Parse(os.Args[2:]); err != nil {
			os.Exit(2)
		}
		promoted, err := report.PromoteFinal(*runsDir, *outDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report final: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("promoted %d valid unscaled experiments into %s\n", len(promoted), *outDir)
		fmt.Print(report.RenderMarkdownTable(promoted))
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q (expected run, final, version)\n", os.Args[1])
		os.Exit(2)
	}
}
