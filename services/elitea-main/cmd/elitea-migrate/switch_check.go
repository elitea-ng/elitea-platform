package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

// switchSteps are the steps of a confirmed run, in the lists the engine takes.
// The check builds the same lists, so that it asks the same question as the run:
// which columns does a step convert.
func switchSteps(runtime guidswitch.RuntimeOptions, readers guidswitch.DigestReaders, secrets guidswitch.SecretsStep,
	counters guidswitch.BudgetCounters, tolerance int64) (before, after, last []guidswitch.Step) {
	digestBefore, digestAfter := guidswitch.DigestSteps(readers)
	before = append(guidswitch.RuntimeSteps(runtime), digestBefore)
	after = append(guidswitch.RuntimeAfterSteps(), secrets, digestAfter, guidswitch.ServiceAccountsStep{}, guidswitch.ProjectTitlesStep{},
		guidswitch.CountersStep{Counters: counters, Tolerance: tolerance})
	after = append(after, guidswitch.AuditEvidenceSteps()...)
	return before, after, guidswitch.AuditClosingSteps()
}

type checkOptions struct {
	NoStreams, NoCounters, AllowLeft bool
	Tolerance                        int64
	PublicProject                    int64
}

// checkResult is the JSON that "-check" prints. Ready is true when the
// confirmed run can start: what is left to do is only what the run does itself.
type checkResult struct {
	Ready   bool              `json:"ready"`
	Started bool              `json:"started"`
	Check   guidswitch.Report `json:"check"`
	Guids   *guids.Report     `json:"guids,omitempty"`
	Sealing []string          `json:"sealing,omitempty"`
	// Counters says what keeps the budget counters from being copied.
	Counters []string `json:"counters,omitempty"`
	// Streams says which commands wait in the outbox or the streams, or why they
	// could not be read.
	Streams []string `json:"streams,omitempty"`
	// Left lists the columns that the core does not convert and that no step of the
	// run converts. They stop the run.
	Left          []guidswitch.Finding         `json:"left,omitempty"`
	PublicProject *guidswitch.PublicProjectFit `json:"public_project,omitempty"`
	// Notes are facts that do not stop the run.
	Notes []string `json:"notes,omitempty"`
	// Blocking is the one list of everything that stops the run, for a person.
	Blocking []string `json:"blocking,omitempty"`
}

// startedBlocking is the line for a database where the run has already begun.
// Exit 0 of the check means "the run can start", which is not true for a database
// that is half converted: that one is resumed with -confirm-switch or restored.
func startedBlocking(finished bool) string {
	if finished {
		return ""
	}
	return "the switch has already started and is not finished: resume it with -confirm-switch, or restore the snapshot"
}

// agentStateHint points at the usual cause of columns that no step converts: the
// run converts the agent-state columns only when it has the agent-state database.
func agentStateHint(columnsLeft, haveAgentState bool) string {
	if !columnsLeft || haveAgentState {
		return ""
	}
	return "AGENTSTATE_DATABASE_URL is not set: the run converts the agent-state columns with that database, set it for the check as for the run"
}

// runSwitchCheck is "elitea-migrate switch -check". It exits 0 when only work
// that the confirmed run does is left, and 3 with the list of what an operator
// must do first.
func runSwitchCheck(ctx context.Context, pool *pgxpool.Pool, list []byte, rules guidswitch.Rules, o checkOptions, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return switchExitFailed
	}
	report, err := guidswitch.Check(ctx, pool, list, rules)
	if err != nil {
		return fail(err)
	}
	// After the first unit of a run the columns are converted, so the GUID check
	// would call a half-converted database not ready. It is asked only before the
	// run starts.
	started, err := guidswitch.Started(ctx, pool)
	if err != nil {
		return fail(err)
	}
	result := checkResult{Started: started, Check: report}
	if started {
		finished, err := guidswitch.Finished(ctx, pool)
		if err != nil {
			return fail(err)
		}
		if line := startedBlocking(finished); line != "" {
			result.Blocking = append(result.Blocking, line)
		}
	}
	if off, err := guidswitch.ReleaseGuardOff(ctx, pool); err != nil {
		return fail(err)
	} else if off {
		result.Notes = append(result.Notes, "the guard trigger of the releases is off (a run lifts it and puts it back as its last digest unit); the run puts it back")
	}
	if !started {
		checked, err := guids.Check(ctx, pool)
		if err != nil {
			return fail(err)
		}
		result.Guids = &checked
		fit, err := guidswitch.CheckPublicProject(ctx, pool, o.PublicProject)
		if err != nil {
			result.Sealing = append(result.Sealing, err.Error())
		}
		result.PublicProject = &fit

		_, awaiting, err := sealingPlan(list)
		if err != nil {
			return fail(err)
		}
		readers, err := digestReaders(pool)
		if err != nil {
			return fail(err)
		}
		secrets, release, err := secretsStep(ctx, list, os.LookupEnv)
		if err != nil {
			return fail(err)
		}
		defer release()
		// A store of sealed secrets that has no form after the switch, a digest
		// that cannot be computed again, and a secret that does not open would stop
		// the run. They are named here, before any change.
		if err := errors.Join(guidswitch.CheckAwaiting(ctx, pool, awaiting), guidswitch.CheckDigests(ctx, pool, readers), secrets.CheckOpen(ctx, pool)); err != nil {
			result.Sealing = append(result.Sealing, strings.Split(err.Error(), "\n")...)
		}

		streams, closeStreams, err := switchStreams(o.NoStreams)
		defer closeStreams()
		if err != nil {
			result.Streams = append(result.Streams, err.Error())
		} else if err := errors.Join(guidswitch.QueuesDrained(ctx, pool, streams), guidswitch.CheckAuditOutbox(ctx, pool)); err != nil {
			result.Streams = strings.Split(err.Error(), "\n")
		}

		counters, closeCounters, err := switchBudgetCounters(o.NoCounters)
		defer closeCounters()
		if err != nil {
			result.Counters = append(result.Counters, err.Error())
		} else if err := guidswitch.CheckCounters(ctx, pool, counters, o.Tolerance); err != nil {
			result.Counters = strings.Split(err.Error(), "\n")
		}

		runtime := guidswitch.RuntimeOptions{}
		if agentURL := os.Getenv("AGENTSTATE_DATABASE_URL"); agentURL != "" {
			// The pool connects when it is used; the check only needs to know that the
			// step that converts the agent-state columns is part of the run.
			agentPool, err := pgxpool.New(ctx, agentURL)
			if err != nil {
				return fail(errors.New("AGENTSTATE_DATABASE_URL is not valid"))
			}
			defer agentPool.Close()
			runtime.AgentState = agentPool
		}
		before, after, _ := switchSteps(runtime, readers, secrets, counters, o.Tolerance)
		if !o.AllowLeft {
			result.Left = guidswitch.Uncovered(report.Deferred, before, after)
		}
	}
	if !report.OK() {
		for _, p := range report.Problems {
			result.Blocking = append(result.Blocking, "problem: "+p.Column+": "+p.Problem)
		}
	}
	for _, f := range result.Left {
		result.Blocking = append(result.Blocking, "no step converts "+f.Column+": "+f.Problem)
	}
	if hint := agentStateHint(len(result.Left) > 0, os.Getenv("AGENTSTATE_DATABASE_URL") != ""); hint != "" {
		result.Blocking = append(result.Blocking, hint)
	}
	if result.Guids != nil && !result.Guids.Complete() {
		result.Blocking = append(result.Blocking, "the GUIDs of the objects are not complete: run elitea-migrate -guid-status")
	}
	for _, group := range []struct {
		name  string
		lines []string
	}{{"secrets", result.Sealing}, {"counters", result.Counters}, {"streams", result.Streams}} {
		for _, line := range group.lines {
			result.Blocking = append(result.Blocking, group.name+": "+line)
		}
	}
	result.Ready = len(result.Blocking) == 0
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		return switchExitFailed
	}
	if !result.Ready {
		_, _ = fmt.Fprintf(stderr, "the switch cannot start: %d things need an operator first, see \"blocking\" in the output\n", len(result.Blocking))
		return switchExitBlocked
	}
	return 0
}
