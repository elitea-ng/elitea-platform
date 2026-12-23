package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// Exit codes of "elitea-migrate switch".
const (
	switchExitFailed     = 1
	switchExitUsage      = 2
	switchExitBlocked    = 3 // the check found something that stops the switch
	switchExitDifferent  = 4 // the converted database differs from a fresh install
	switchExitUnfinished = 5 // the run ended and kept the helper tables, because columns are still numbers
)

// runSwitch is "elitea-migrate switch". Without -confirm-switch it changes
// nothing: -check reads and reports, -compare-url compares two catalogs.
func runSwitch(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("switch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var (
		check      = flags.Bool("check", false, "read the database and print what would stop the switch; change nothing")
		confirm    = flags.Bool("confirm-switch", false, "convert the database: every id of projects, chats, agents, toolkits and skills becomes a GUID. Take a snapshot and stop all servers first")
		parallel   = flags.Int("parallel", 8, "units that run at once")
		compareURL = flags.String("compare-url", "", "URL of a database freshly migrated by this release; the converted database is compared with it")
		rulesFile  = flags.String("rules", "", `JSON file {"kind": {"<list key>": "<SQL>"}, "scope": {"<list key>": "<SQL>"}}: the object kind and the project of a row, for the columns that the list leaves open (the check names them). A key here replaces the built-in rule for the same column`)
		allowLeft  = flags.Bool("allow-deferred", false, "go on although the check lists columns that other steps convert (rehearsal of the core only; the numbers in those columns stay)")
		mapping    = flags.String("mapping-file", "", "the file for the old numbers and the GUIDs of all objects (CSV, with a .sha256 file beside it). It is written before the helper tables go; the numbers exist nowhere else after the switch. Give it a path outside the database server")
		replaceIn  = flags.String("replacements", "", `JSON file {"<kind>:<table>:<name>": "<SQL>"}: the definition of a constraint, index, trigger or view that cannot come back as it was because it computes with digits ({schema} stands for the schema of the table). The run says which; the built-in ones are already known`)
		noMapping  = flags.Bool("no-mapping-file", false, "finish without the file of old numbers (rehearsal only)")
		noStreams  = flags.Bool("streams-empty", false, "say that no command stream is in use, so the streams are not read. Without it the command reads them through "+switchNATSURLEnv+" and refuses to start while a command waits there")
		publicFlag = flags.Int64("public-project", 0, "number of the public project, which holds the catalogue twins of the Marketplace listings. Default: the variable the servers read (ELITEA_AI_PROJECT_ID or its older names), else the project that the data points to; the run stops if two fit equally well")
		lockWait   = flags.Duration("lock-wait", 15*time.Second, "how long to wait while another switch command runs")
		noCounters = flags.Bool("no-budget-counters", false, "say that the gateway keeps no budget counters, so they are not read. Without it the command reads them through "+switchGatewayNATSURLEnv+" with the gateway's NATS client files, copies them to the names with the GUIDs, and refuses to start while a counter is above its ledger row")
		tolerance  = flags.Float64("budget-tolerance-usd", float64(guidswitch.DefaultBudgetTolerance)/1e9, "the difference between a budget counter and its ledger row that the comparison accepts, in USD (the ledger rounds each delta to 8 decimals)")
	)
	if err := flags.Parse(args); err != nil {
		return switchExitUsage
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is required")
		return switchExitUsage
	}
	if *check && *compareURL != "" {
		_, _ = fmt.Fprintln(stderr, "-check and -compare-url cannot be used together: run the comparison after the switch")
		return switchExitUsage
	}
	if !*check && !*confirm && *compareURL == "" {
		_, _ = fmt.Fprintln(stderr, guidswitch.ErrNotConfirmed)
		return switchExitUsage
	}
	if *confirm && *mapping == "" && !*noMapping {
		_, _ = fmt.Fprintln(stderr, guidswitch.ErrNoMappingFile)
		return switchExitUsage
	}
	publicProject, err := publicProjectFor(*publicFlag, lookupEnv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return switchExitUsage
	}
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(stderr, nil), nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is not valid")
		return switchExitUsage
	}
	defer pool.Close()
	list := platformmigrations.IDColumns
	rules := guidswitch.DefaultRules()
	if *rulesFile != "" {
		raw, err := os.ReadFile(*rulesFile)
		if err == nil {
			var file struct {
				Kind  map[string]string `json:"kind"`
				Scope map[string]string `json:"scope"`
			}
			if err = json.Unmarshal(raw, &file); err == nil {
				rules = rules.Merge(guidswitch.Rules{Kind: file.Kind, Scope: file.Scope})
			}
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "-rules:", err)
			return switchExitUsage
		}
	}

	replacements := guidswitch.DefaultReplacements()
	if *replaceIn != "" {
		raw, err := os.ReadFile(*replaceIn)
		var extra map[string]string
		if err == nil {
			err = json.Unmarshal(raw, &extra)
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "-replacements:", err)
			return switchExitUsage
		}
		for key, ddl := range extra {
			replacements[key] = ddl
		}
	}

	switch {
	case *check:
		report, err := guidswitch.Check(ctx, pool, list, rules)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitFailed
		}
		// After the first unit of a run the columns are converted, so the GUID
		// check would call a half-converted database not ready. It is asked only
		// before the run starts.
		started, err := guidswitch.Started(ctx, pool)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitFailed
		}
		var objects *guids.Report
		if !started {
			checked, err := guids.Check(ctx, pool)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return switchExitFailed
			}
			objects = &checked
		}
		// A store of sealed secrets that has no form after the switch and holds a
		// live secret would stop the run after the columns were converted. It is
		// named here, before any change.
		var sealing []string
		var marketplace *guidswitch.PublicProjectFit
		if !started {
			fit, err := guidswitch.CheckPublicProject(ctx, pool, publicProject)
			if err != nil {
				sealing = append(sealing, err.Error())
			}
			marketplace = &fit
		}
		if !started {
			_, awaiting, err := sealingPlan(list)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return switchExitFailed
			}
			readers, err := digestReaders(pool)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return switchExitFailed
			}
			if err := errors.Join(guidswitch.CheckAwaiting(ctx, pool, awaiting), guidswitch.CheckDigests(ctx, pool, readers)); err != nil {
				sealing = append(sealing, strings.Split(err.Error(), "\n")...)
			}
		}
		// The counters are read when the gateway's NATS settings are there; without
		// them (and without the flag) the check says that they are not checked.
		var counterProblems []string
		if !started {
			counters, closeCounters, err := switchBudgetCounters(*noCounters)
			defer closeCounters()
			if err != nil {
				counterProblems = append(counterProblems, err.Error())
			} else if err := guidswitch.CheckCounters(ctx, pool, counters, int64(*tolerance*1e9)); err != nil {
				counterProblems = strings.Split(err.Error(), "\n")
			}
		}
		ready := report.OK() && len(report.Deferred) == 0 && (objects == nil || objects.Complete()) && len(sealing) == 0 && len(counterProblems) == 0
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(struct {
			Ready   bool              `json:"ready"`
			Started bool              `json:"started"`
			Check   guidswitch.Report `json:"check"`
			Guids   *guids.Report     `json:"guids,omitempty"`
			Sealing []string          `json:"sealing,omitempty"`
			// Counters says what keeps the budget counters from being copied.
			Counters []string `json:"counters,omitempty"`

			PublicProject *guidswitch.PublicProjectFit `json:"public_project,omitempty"`
		}{ready, started, report, objects, sealing, counterProblems, marketplace}); err != nil {
			return switchExitFailed
		}
		if !ready {
			return switchExitBlocked
		}
		return 0
	case *confirm:
		streams, closeStreams, err := switchStreams(*noStreams)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitBlocked
		}
		defer closeStreams()
		counters, closeCounters, err := switchBudgetCounters(*noCounters)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitBlocked
		}
		defer closeCounters()
		budgetTolerance := int64(*tolerance * 1e9)
		runtime := guidswitch.RuntimeOptions{CancelReason: repos.UpgradeCancelReason}
		if agentURL := os.Getenv("AGENTSTATE_DATABASE_URL"); agentURL != "" {
			agentPool, err := pgxpool.New(ctx, agentURL)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, "AGENTSTATE_DATABASE_URL is not valid")
				return switchExitUsage
			}
			defer agentPool.Close()
			runtime.AgentState = agentPool
		} else if needed, err := guidswitch.NeedsAgentState(list); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitFailed
		} else if needed && !*allowLeft {
			_, _ = fmt.Fprintln(stderr, "AGENTSTATE_DATABASE_URL is required: the sessions of the agent worker hold project numbers and are deleted in that database")
			return switchExitBlocked
		} else {
			logger.WarnContext(ctx, "AGENTSTATE_DATABASE_URL is not set: the sessions of the agent worker are not deleted (rehearsal)")
		}
		readers, err := digestReaders(pool)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitFailed
		}
		secrets, release, err := secretsStep(ctx, list, os.LookupEnv)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return switchExitFailed
		}
		defer release()
		options := guidswitch.Options{
			Confirm:       true,
			Parallel:      *parallel,
			LockWait:      *lockWait,
			Log:           logger,
			Rules:         rules,
			Replacements:  replacements,
			PublicProject: publicProject,
			AllowDeferred: *allowLeft,
			MappingFile:   *mapping,
			NoMappingFile: *noMapping,
			Preflight: func(ctx context.Context, pool *pgxpool.Pool) error {
				if err := guidswitch.QueuesDrained(ctx, pool, streams); err != nil {
					return err
				}
				if err := guidswitch.CheckCounters(ctx, pool, counters, budgetTolerance); err != nil {
					return err
				}
				if err := guidswitch.CheckAuditOutbox(ctx, pool); err != nil {
					return err
				}
				report, err := guids.Check(ctx, pool)
				if err != nil {
					return err
				}
				if !report.Complete() {
					return errors.New("the GUIDs of the objects are not complete: run elitea-migrate -guid-status")
				}
				// Refuse now, while the database is still all numbers, a store of
				// sealed secrets that the switch could not seal again.
				_, awaiting, err := sealingPlan(list)
				if err != nil {
					return err
				}
				_, fitErr := guidswitch.CheckPublicProject(ctx, pool, publicProject)
				return errors.Join(
					guidswitch.CheckAwaiting(ctx, pool, awaiting),
					guidswitch.CheckDigests(ctx, pool, readers),
					fitErr,
					// Every live secret opens with the form it has now, or nothing
					// is changed.
					secrets.CheckOpen(ctx, pool),
				)
			},
		}
		digestBefore, digestAfter := guidswitch.DigestSteps(readers)
		options.Before = append(guidswitch.RuntimeSteps(runtime), digestBefore)
		options.After = append(options.After, secrets, digestAfter, guidswitch.ServiceAccountsStep{},
			guidswitch.CountersStep{Counters: counters, Tolerance: budgetTolerance})
		if *noMapping {
			logger.WarnContext(ctx, "no file of old numbers: the copies of numbers inside old audit evidence cannot be joined to the GUIDs afterwards, and the closing events say mapping_sha256:none")
		}
		options.After = append(options.After, guidswitch.AuditEvidenceSteps()...)
		options.Last = guidswitch.AuditClosingSteps()
		summary, err := guidswitch.RunWithSummary(ctx, pool, list, options)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			if errors.Is(err, guidswitch.ErrBlocked) {
				return switchExitBlocked
			}
			return switchExitFailed
		}
		printSummary(stdout, summary)
		if summary.HelpersKept {
			return switchExitUnfinished
		}
	}
	if *compareURL == "" {
		return 0
	}
	fresh, err := pgxpool.New(ctx, *compareURL)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "-compare-url is not valid")
		return switchExitUsage
	}
	defer fresh.Close()
	have, err := guidswitch.ReadSignature(ctx, pool)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return switchExitFailed
	}
	want, err := guidswitch.ReadSignature(ctx, fresh)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return switchExitFailed
	}
	diffs, err := guidswitch.Compare(have, want, list)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return switchExitFailed
	}
	for _, line := range diffs {
		_, _ = fmt.Fprintln(stdout, line)
	}
	if len(diffs) > 0 {
		return switchExitDifferent
	}
	return 0
}
