// Command loadgen holds the building blocks of the load test of the execution
// plane (ADR-0074). `loadgen seed` fills a DISPOSABLE test installation with
// users, projects, agents and conversations through the public routes.
//
// It is test tooling: it is not built into any image, and it refuses an
// installation that is not clearly a disposable test one (internal/seed/guard.go).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/elitea-ng/elitea-platform/tools/loadgen/internal/seed"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: loadgen <command> [flags]

commands:
  seed   fill a disposable test installation with the load test data

Run "loadgen seed -h" for the flags. See apps/elitea-docs/src/content/docs/development/load-test.mdx.
`

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "seed":
		cfg, err := seed.ParseFlags(args[1:], stderr)
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "loadgen seed: %v\n", err)
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := seed.Run(ctx, cfg, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "loadgen seed: %v\n", err)
			return 1
		}
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "loadgen: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
