package repos

// The step records across the switch to GUIDs (ADR-0068, shared 0433): the
// steps of a run written before it hold the numbers they were hashed over, those
// written after it hold the GUIDs, and one table, one reader and one verifier
// serve both. The old rows are never rewritten; a changed id of either form is
// found at its step. It SKIPS without ELITEA_TEST_DATABASE_URL.

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/jackc/pgx/v5/pgxpool"
)

// guidStep is a step with no content, as a run reports it.
func guidStep(id string, offset time.Duration) runevidence.Record {
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC).Add(offset)
	app := objectids.ApplicationIDFromTestNumber(31)
	return runevidence.Record{
		ApplicationID: &app,
		StepID:        id, Generation: 1, Kind: runevidence.KindToolCall, Actor: "user:actor-1", Name: "search",
		StartedAt: at, EndedAt: at.Add(time.Second), Summary: []byte(`{}`), CitedStepIDs: []string{}, CitedDocumentIDs: []string{},
	}
}

// writeLegacyRun stores a run as the code before the switch stored it: the head
// as the switch converted it (the GUIDs), the steps with the numbers in
// project_id and application_id, hashed over those numbers.
func writeLegacyRun(t *testing.T, pool *pgxpool.Pool, runID string, project objectids.ProjectID, app objectids.ApplicationID, projectNumber, appNumber int64, steps int) {
	t.Helper()
	ctx := context.Background()
	prev := runevidence.ZeroHash
	legacyInsert := strings.Replace(insertStepSQL, "project_guid, application_guid", "project_id, application_id", 1)
	var last []byte
	for i := 1; i <= steps; i++ {
		r := guidStep("0192f0c1-7b6e-7c3a-8f00-00000000b00"+string(rune('0'+i)), time.Duration(i)*time.Second)
		number := appNumber
		r.RunID, r.Seq, r.PrevHash = runID, int64(i), prev
		r.Legacy = &runevidence.LegacyIDs{ProjectID: projectNumber, ApplicationID: &number}
		hash, err := runevidence.ChainHash(prev, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Hash = hash
		args := recordArgs(r)
		args[4], args[5] = projectNumber, &number
		if _, err := pool.Exec(ctx, legacyInsert, args...); err != nil {
			t.Fatalf("old step %d: %v", i, err)
		}
		prev, last = hash, hash
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, application_id, last_seq, last_hash)
VALUES ($1, $2, $3, $4, $5)`, runID, project, app, steps, last); err != nil {
		t.Fatalf("old head: %v", err)
	}
}

func verifyRunOf(t *testing.T, store *RunSteps, project objectids.ProjectID, runID string) *runevidence.Break {
	t.Helper()
	ctx := context.Background()
	head, err := store.Head(ctx, project, runID)
	if err != nil {
		t.Fatalf("head of %s: %v", runID, err)
	}
	records, err := store.Steps(ctx, project, runID)
	if err != nil {
		t.Fatalf("steps of %s: %v", runID, err)
	}
	return runevidence.VerifyChain(records, head.LastSeq, head.LastHash)
}

func TestRunStepsOfBothFormsVerifyInOneTable(t *testing.T) {
	pool, store, _, _ := setUpRunSteps(t)
	ctx := context.Background()
	project, app := objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31)
	writeLegacyRun(t, pool, "exec-old-1", project, app, 3, 31, 3)
	run := runevidence.RunContext{RunID: "exec-new-1", Generation: 1, ProjectID: project, ApplicationID: &app, Actor: "user:actor-1"}
	if n, err := store.Append(ctx, run, []runevidence.Record{
		guidStep("0192f0c1-7b6e-7c3a-8f00-00000000c001", time.Second), guidStep("0192f0c1-7b6e-7c3a-8f00-00000000c002", 2*time.Second)}); err != nil || n != 2 {
		t.Fatalf("append: %d %v", n, err)
	}

	old, err := store.Steps(ctx, project, "exec-old-1")
	if err != nil || len(old) != 3 {
		t.Fatalf("old steps: %d %v", len(old), err)
	}
	for _, r := range old {
		if r.Legacy == nil || r.Legacy.ProjectID != 3 || r.ProjectID != project || r.ApplicationID == nil || *r.ApplicationID != app {
			t.Fatalf("an old step reads as %+v", r)
		}
	}
	fresh, err := store.Steps(ctx, project, "exec-new-1")
	if err != nil || len(fresh) != 2 || fresh[0].Legacy != nil || fresh[0].ProjectID != project || *fresh[0].ApplicationID != app {
		t.Fatalf("new steps: %+v %v", fresh, err)
	}
	if !bytes.Equal(fresh[0].PrevHash, runevidence.ZeroHash) {
		t.Fatal("a new run does not start at the zero hash")
	}
	for _, run := range []string{"exec-old-1", "exec-new-1"} {
		if b := verifyRunOf(t, store, project, run); b != nil {
			t.Fatalf("%s does not verify: %+v", run, b)
		}
	}
	var oldWithGUID, newWithNumber int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE run_id = 'exec-old-1' AND project_guid IS NOT NULL),
       count(*) FILTER (WHERE run_id = 'exec-new-1' AND (project_id IS NOT NULL OR application_id IS NOT NULL))
  FROM elitea_runtime.run_steps`).Scan(&oldWithGUID, &newWithNumber); err != nil || oldWithGUID != 0 || newWithNumber != 0 {
		t.Fatalf("the forms are mixed in a row: old with a guid %d, new with a number %d (%v)", oldWithGUID, newWithNumber, err)
	}
	// The project scopes both: another project reads neither run.
	other := objectids.ProjectIDFromTestNumber(4)
	for _, run := range []string{"exec-old-1", "exec-new-1"} {
		if steps, err := store.Steps(ctx, other, run); err != nil || len(steps) != 0 {
			t.Fatalf("another project reads %s: %d %v", run, len(steps), err)
		}
	}
}

func TestChangingAnIdOfAStepIsFoundInEitherForm(t *testing.T) {
	other := objectids.ApplicationIDFromTestNumber(32).String()
	for name, c := range map[string]struct{ run, statement string }{
		"the application guid of a new step":    {"exec-new-1", `UPDATE elitea_runtime.run_steps SET application_guid = '` + other + `' WHERE run_id = 'exec-new-1' AND seq = 2`},
		"the application number of an old step": {"exec-old-1", `UPDATE elitea_runtime.run_steps SET application_id = 32 WHERE run_id = 'exec-old-1' AND seq = 2`},
		"the project number of an old step":     {"exec-old-1", `UPDATE elitea_runtime.run_steps SET project_id = 4 WHERE run_id = 'exec-old-1' AND seq = 2`},
	} {
		t.Run(name, func(t *testing.T) {
			pool, store, _, _ := setUpRunSteps(t)
			ctx := context.Background()
			project, app := objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31)
			writeLegacyRun(t, pool, "exec-old-1", project, app, 3, 31, 3)
			run := runevidence.RunContext{RunID: "exec-new-1", Generation: 1, ProjectID: project, ApplicationID: &app, Actor: "user:actor-1"}
			if _, err := store.Append(ctx, run, []runevidence.Record{
				guidStep("0192f0c1-7b6e-7c3a-8f00-00000000c001", time.Second), guidStep("0192f0c1-7b6e-7c3a-8f00-00000000c002", 2*time.Second)}); err != nil {
				t.Fatal(err)
			}
			// The append-only trigger refuses the change; a tamperer with table
			// access turns it off, and the chain finds the step.
			if _, err := pool.Exec(ctx, c.statement); err == nil {
				t.Fatal("the update of an id was accepted")
			}
			asReplica(t, pool, c.statement)
			b := verifyRunOf(t, store, project, c.run)
			if b == nil || b.Seq != 2 {
				t.Fatalf("not found at step 2: %+v", b)
			}
		})
	}
}
