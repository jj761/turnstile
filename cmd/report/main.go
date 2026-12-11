package main

import (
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
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q (expected run, version)\n", os.Args[1])
		os.Exit(2)
	}
}
