package repos

import (
	"context"
	"crypto/sha256"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	"google.golang.org/protobuf/proto"
)

func TestPostgresToolkitResultOwnership(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, err := NewToolkitCallToolJobsRepository(pool, toolRunDispatchPolicy())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	input := toolRunSubmitRequest("result-ownership", `{}`)
	input.Identity.TenantID = objectids.ProjectIDFromTestNumber(1).String()
	admitted, err := newToolRunAdmissionService(t, repo, "result-owner").Submit(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	scope := func(tenant, project uint64, actor uint64) string {
		return objectids.ProjectIDFromTestNumber(tenant).String() + "/" + objectids.ProjectIDFromTestNumber(project).String() + "/" + objectids.UserIDFromTestNumber(actor).String()
	}
	request := toolkitcalltoolapp.ResultRequest{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(19), ExecutionID: admitted.Outcome.ExecutionID}
	recovered, err := repo.FindToolkitCallToolExecution(ctx, scope(1, 1, 7), input.IdempotencyKey)
	if err != nil || recovered != request.ExecutionID {
		t.Fatalf("request lookup: execution=%s err=%v", recovered, err)
	}
	for _, pair := range [][2]string{{scope(2, 2, 7), input.IdempotencyKey}, {scope(1, 1, 8), input.IdempotencyKey}, {scope(1, 1, 7), "missing-request"}} {
		if _, err := repo.FindToolkitCallToolExecution(ctx, pair[0], pair[1]); !errors.Is(err, toolkitcalltoolapp.ErrToolRunNotFound) {
			t.Fatalf("foreign or absent request lookup: %v", err)
		}
	}
	binding, state, err := repo.ReadToolkitCallToolResultBinding(ctx, request)
	if err != nil || binding.ToolkitID != g7Toolkit(19) || binding.ToolkitType != "github" || state != "PENDING" {
		t.Fatalf("binding=%+v state=%s err=%v", binding, state, err)
	}
	command, err := proto.Marshal(&runtimev1.WorkerCommandV1{ExecutionId: request.ExecutionID, Generation: 1, CapabilityCommand: &runtimev1.WorkerCommandV1_ToolkitCallTool{ToolkitCallTool: &runtimev1.ToolkitCallToolCommandV1{ToolkitId: objectids.ToolkitIDFromTestNumber(19).String(), ToolName: "list_issues"}}})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := proto.Marshal(&runtimev1.SignedWorkerCommandEnvelopeV1{WorkerCommandBytes: command})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(envelope)
	_, err = pool.Exec(ctx, `UPDATE elitea_runtime.command_outbox SET prepared_signed_envelope_bytes=$1,prepared_signed_envelope_digest=$2,prepared_signature_profile=1,prepared_key_id='fixture',prepared_at=clock_timestamp() WHERE execution_id=$3`, envelope, digest[:], request.ExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := repo.ReadToolkitCallToolAuthorizationRequest(ctx, request)
	if err != nil || retry.ToolName != "list_issues" || string(retry.ToolParams) != `{}` {
		t.Fatalf("original arguments recovery: %v", err)
	}
	for _, field := range []string{"project", "actor", "toolkit", "execution"} {
		t.Run(field, func(t *testing.T) {
			changed := request
			switch field {
			case "project":
				changed.ProjectID = objectids.ProjectIDFromTestNumber(2)
			case "actor":
				changed.ActorUserID = objectids.UserIDFromTestNumber(8)
			case "toolkit":
				changed.ToolkitID = objectids.ToolkitIDFromTestNumber(20)
			case "execution":
				changed.ExecutionID = "missing"
			}
			if _, err := repo.ReadToolkitCallToolAuthorizationRequest(ctx, changed); !errors.Is(err, toolkitcalltoolapp.ErrToolRunNotFound) {
				t.Fatalf("foreign arguments: %v", err)
			}
			if _, _, err := repo.ReadToolkitCallToolResultBinding(ctx, changed); !errors.Is(err, toolkitcalltoolapp.ErrToolRunNotFound) {
				t.Fatalf("expected not found, got %v", err)
			}
		})
	}
	assertPostgresCount(t, ctx, pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs`)
}
