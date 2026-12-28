package repos

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type steeringProjectDispatchStore struct {
	byProject map[objectids.ProjectID]*scriptedExecutor
}

func (s *steeringProjectDispatchStore) WithinProjectTx(_ context.Context, projectID objectids.ProjectID, _ pgx.TxOptions, fn func(sqlExecutor) error) error {
	exec, ok := s.byProject[projectID]
	if !ok {
		return errors.New("unexpected project tx")
	}
	return fn(exec)
}

func TestSteeringQueueRejectsCrossProjectCataloguePipeline(t *testing.T) {
	callerProjectID := objectids.ProjectIDFromTestNumber(1)
	catalogueProjectID := objectids.ProjectIDFromTestNumber(99)
	catalogueVersionID := objectids.ApplicationVersionIDFromTestNumber(404)

	callerExec := &scriptedExecutor{
		rowResults: []scriptedRow{
			{err: pgx.ErrNoRows}, // idempotency replay lookup
			{values: []any{objectids.MessageIDFromTestNumber(77), "exec-cat-pipe", int64(1), true, "application", catalogueProjectID, catalogueVersionID, ""}},
		},
	}
	catalogueExec := &scriptedExecutor{
		rowResults: []scriptedRow{
			{values: []any{"pipeline"}},
		},
	}
	store := &steeringProjectDispatchStore{
		byProject: map[objectids.ProjectID]*scriptedExecutor{
			callerProjectID:    callerExec,
			catalogueProjectID: catalogueExec,
		},
	}
	repo, err := newSteeringRepository(store, callerExec, catalogueProjectID)
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = repo.QueueSteering(t.Context(), agentexecutionapp.SteeringQueueRequest{
		SteeringTarget: agentexecutionapp.SteeringTarget{
			ProjectID:         callerProjectID,
			ActorUserID:       objectids.UserIDFromTestNumber(11),
			ResponseMessageID: "40000000-0000-4000-8000-000000000901",
		},
		IdempotencyKey: "cat-pipe-key",
		Content:        "override pipeline",
	})
	if !errors.Is(err, agentexecutionapp.ErrSteeringNotSupported) {
		t.Fatalf("catalogue pipeline err = %v, want ErrSteeringNotSupported", err)
	}
	if len(catalogueExec.rowCalls) != 1 {
		t.Fatalf("catalogue lookup calls = %d, want 1", len(catalogueExec.rowCalls))
	}
}

func TestSteeringQueueRejectsForeignNonCatalogueProjectTarget(t *testing.T) {
	callerExec := &scriptedExecutor{
		rowResults: []scriptedRow{
			{err: pgx.ErrNoRows}, // idempotency replay lookup
			{values: []any{objectids.MessageIDFromTestNumber(78), "exec-foreign", int64(1), true, "application", objectids.ProjectIDFromTestNumber(555), objectids.ApplicationVersionIDFromTestNumber(12), ""}},
		},
	}
	store := &steeringProjectDispatchStore{
		byProject: map[objectids.ProjectID]*scriptedExecutor{
			objectids.ProjectIDFromTestNumber(1): callerExec,
		},
	}
	repo, err := newSteeringRepository(store, callerExec, objectids.ProjectIDFromTestNumber(99))
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = repo.QueueSteering(t.Context(), agentexecutionapp.SteeringQueueRequest{
		SteeringTarget: agentexecutionapp.SteeringTarget{
			ProjectID:         objectids.ProjectIDFromTestNumber(1),
			ActorUserID:       objectids.UserIDFromTestNumber(11),
			ResponseMessageID: "40000000-0000-4000-8000-000000000902",
		},
		IdempotencyKey: "foreign-proj-key",
		Content:        "steer",
	})
	if !errors.Is(err, agentexecutionapp.ErrSteeringNotSupported) {
		t.Fatalf("foreign non-catalogue target err = %v, want ErrSteeringNotSupported", err)
	}
}

func TestSteeringEditAndRemoveAttachChildHierarchyOnEvents(t *testing.T) {
	now := time.Now().UTC()
	var emptyInjected *time.Time

	editExec := &scriptedExecutor{
		rowResults: []scriptedRow{
			// lockOwnSteering
			{values: []any{"exec-child-edit", int64(1), objectids.MessageIDFromTestNumber(701), "pending", "steer-1", "40000000-0000-4000-8000-000000000903", objectids.UserIDFromTestNumber(11), "a_11223344", "old", "pending", 1, int64(1), now, now, emptyInjected, ""}},
			// UPDATE returning edited
			{values: []any{"steer-1", "40000000-0000-4000-8000-000000000903", objectids.UserIDFromTestNumber(11), "a_11223344", "updated", "pending", 2, int64(1), now, now, emptyInjected, ""}},
			// attachSteeringChildHierarchy lane lookup
			{values: []any{"LaneWorker"}},
			// appendSteeringEvent cursor
			{values: []any{int64(42)}},
		},
	}
	repo, err := newSteeringRepository(&steeringProjectDispatchStore{byProject: map[objectids.ProjectID]*scriptedExecutor{objectids.ProjectIDFromTestNumber(1): editExec}}, editExec, objectids.ProjectIDFromTestNumber(99))
	if err != nil {
		t.Fatal(err)
	}

	edited, effects, err := repo.EditSteering(t.Context(), agentexecutionapp.SteeringEditRequest{
		SteeringTarget: agentexecutionapp.SteeringTarget{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(11), ResponseMessageID: "40000000-0000-4000-8000-000000000903"},
		SteeringID:     "steer-1",
		Content:        "updated",
	})
	if err != nil || len(effects) != 1 {
		t.Fatalf("EditSteering err=%v effects=%+v", err, effects)
	}
	if edited.ParentAgentName != "LaneWorker" || edited.ParentAgentCallID != "a_11223344" || len(edited.ParentAgentPath) != 1 {
		t.Fatalf("EditSteering hierarchy=%+v", edited)
	}
	eventJSON := editExec.rowCalls[3].args[5].([]byte)
	var payload map[string]any
	if err := json.Unmarshal(eventJSON, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["target_call_id"] != "a_11223344" || payload["parent_agent_name"] != "LaneWorker" {
		t.Fatalf("edit event payload=%+v", payload)
	}

	removeExec := &scriptedExecutor{
		rowResults: []scriptedRow{
			// lockOwnSteering
			{values: []any{"exec-child-rem", int64(1), objectids.MessageIDFromTestNumber(702), "pending", "steer-2", "40000000-0000-4000-8000-000000000904", objectids.UserIDFromTestNumber(11), "a_22334455", "bye", "pending", 1, int64(1), now, now, emptyInjected, ""}},
			// attachSteeringChildHierarchy lane lookup
			{values: []any{"SiblingWorker"}},
			// appendSteeringEvent cursor
			{values: []any{int64(43)}},
		},
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 1")},
	}
	removeRepo, err := newSteeringRepository(&steeringProjectDispatchStore{byProject: map[objectids.ProjectID]*scriptedExecutor{objectids.ProjectIDFromTestNumber(1): removeExec}}, removeExec, objectids.ProjectIDFromTestNumber(99))
	if err != nil {
		t.Fatal(err)
	}
	remEffects, err := removeRepo.RemoveSteering(t.Context(), agentexecutionapp.SteeringRemoveRequest{
		SteeringTarget: agentexecutionapp.SteeringTarget{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(11), ResponseMessageID: "40000000-0000-4000-8000-000000000904"},
		SteeringID:     "steer-2",
	})
	if err != nil || len(remEffects) != 1 {
		t.Fatalf("RemoveSteering err=%v effects=%+v", err, remEffects)
	}
	remPayloadJSON := removeExec.rowCalls[2].args[5].([]byte)
	var remPayload map[string]any
	if err := json.Unmarshal(remPayloadJSON, &remPayload); err != nil {
		t.Fatal(err)
	}
	if remPayload["target_call_id"] != "a_22334455" || remPayload["parent_agent_name"] != "SiblingWorker" || remPayload["reason"] != "removed" {
		t.Fatalf("remove event payload=%+v", remPayload)
	}
}
