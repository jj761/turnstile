package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"turnstile/internal/bench"
	"turnstile/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println(version.String("bench"))
		return
	}
	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println(version.String("bench"))
	case "run":
		if err := runCmd(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "bench run: %v\n", err)
			os.Exit(1)
		}
	default:
		// Support `bench E1` or `bench experiments/E1.yaml` shorthand via Taskfile.
		if err := runCmd(os.Args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "bench: %v\n", err)
			os.Exit(1)
		}
	}
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	scaleUsers := fs.Float64("scale-users", 1.0, "Scale crowd users/rates for fast dev iteration")
	down := fs.Bool("down", false, "Tear down compose stack after run")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: bench run [--scale-users 0.2] [--down] <experiment.yaml|NAME>")
	}
	specArg := fs.Arg(0)
	if !strings.HasSuffix(specArg, ".yaml") && !strings.HasSuffix(specArg, ".yml") {
		specArg = filepath.Join("experiments", specArg+".yaml")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	r := bench.NewRunner(".")
	outDir, err := r.Run(ctx, specArg, bench.Options{
		ScaleUsers: *scaleUsers,
		Down:       *down,
		RepoRoot:   ".",
	})
	if err != nil {
		return err
	}
	fmt.Printf("results written to %s\n", outDir)
	return nil
}
