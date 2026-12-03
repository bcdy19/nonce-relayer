// Command scenario breaks the local Anvil chain in specific ways while the relayer works, then checks
// that every nonce was still used exactly once. Each run writes a report to docs/scenarios.
//
//	make scenarios              # all of them
//	make scenario-fee-spike     # one
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/bcdy19/nonce-relayer/internal/scenario"
)

func main() {
	var opts scenario.Options
	flag.StringVar(&opts.DatabaseURL, "db", envOr("DATABASE_URL", "postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable"), "Postgres URL; each scenario creates its own database on this server")
	flag.StringVar(&opts.RPCURL, "rpc", envOr("RPC_URL", "http://127.0.0.1:8546"), "Anvil RPC URL")
	out := flag.String("out", "docs/scenarios", "directory for the reports (empty: none)")
	flag.BoolVar(&opts.Verbose, "v", false, "show the relayer's info logs")
	flag.Parse()

	names := flag.Args()
	if len(names) == 0 {
		fmt.Println("usage: scenario [flags] all | <name>...")
		for _, sc := range scenario.All {
			fmt.Printf("  %-11s %s\n", sc.Name, sc.Title)
		}
		os.Exit(2)
	}
	var run []scenario.Scenario
	for _, name := range names {
		found := false
		for _, sc := range scenario.All {
			if name == "all" || name == sc.Name {
				run, found = append(run, sc), true
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "unknown scenario %q\n", name)
			os.Exit(2)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := 0
	for _, sc := range run {
		fmt.Printf("\n== %s\n", sc.Title)
		rep, err := scenario.Run(ctx, sc, opts, *out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "   could not run: %v\n", err)
			failed++
			continue
		}
		for _, e := range rep.Expect {
			mark := "ok  "
			if !e.OK {
				mark = "FAIL"
			}
			fmt.Printf("   %s %s\n", mark, e.Text)
		}
		for _, p := range rep.Problems {
			fmt.Printf("   FAIL %s\n", p)
		}
		if !rep.Passed() {
			failed++
		}
	}
	if failed > 0 {
		fmt.Printf("\n%d of %d scenarios failed\n", failed, len(run))
		os.Exit(1)
	}
	fmt.Printf("\nall %d scenarios passed\n", len(run))
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
