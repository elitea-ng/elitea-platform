package repos

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// The command outbox carries the trace context of the request that admitted
// the command (ADR-0058 section 11, E8.2): every INSERT writes the W3C
// traceparent of the admitting span, and the dispatcher copies the stored
// value into the command the worker continues.

const admittingTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"

// admittingRequest is the context an admission runs in: the request span of
// a signed-in caller who sent a sampled traceparent (OtelMiddleware puts it
// there).
func admittingRequest(t *testing.T, spanHex string) (context.Context, string) {
	t.Helper()
	traceID, err := trace.TraceIDFromHex(admittingTraceHex)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex(spanHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))
	return ctx, "00-" + admittingTraceHex + "-" + spanHex + "-01"
}

func TestPostgresOutboxCarriesTheAdmittingTraceForEveryInsert(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	row := func(ctx context.Context, outboxID string) (string, string) {
		t.Helper()
		var traceparent, tracestate string
		if err := pool.QueryRow(ctx, `
SELECT traceparent, tracestate FROM elitea_runtime.command_outbox WHERE outbox_id = $1`, outboxID).Scan(&traceparent, &tracestate); err != nil {
			t.Fatalf("read outbox %s: %v", outboxID, err)
		}
		return traceparent, tracestate
	}

	t.Run("agent execution (InsertRuntimeCommandOutbox), dispatched to the worker unchanged", func(t *testing.T) {
		ctx, want := admittingRequest(t, "00f067aa0ba90201")
		admitted := admitPostgresAgentExecutionIn(ctx, t, pool,
			"10000000-0000-4000-8000-000000000301",
			"20000000-0000-4000-8000-000000000301",
			"30000000-0000-4000-8000-000000000301",
		)
		traceparent, tracestate := row(ctx, "outbox-agent")
		if traceparent != want || tracestate != "" {
			t.Fatalf("agent outbox trace = (%q, %q), want (%q, empty)", traceparent, tracestate, want)
		}

		policy := AgentExecutionDispatchPolicy{
			CredentialProfile: profile.LegacyAdmission(false),
			StreamName:        "elitea:runtime:agent:commands",
			CapabilityVersion: "1",
			ResourceClass:     "agent",
			IsolationClass:    "project",
			Priority:          1,
			DeadlineTTL:       time.Hour,
			LimitsRevision:    "agent-limits-v1",
			MaxOutstanding:    2,
		}
		repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatal(err)
		}
		appender := &postgresIndexDispatchAppender{}
		dispatcher, err := agentexecutionapp.NewDispatcher(repository,
			newPostgresAgentProducer(t, policy, &postgresIndexDispatchSigner{keyID: "agent-key"}, appender))
		if err != nil {
			t.Fatal(err)
		}
		// The dispatcher runs later under a span of its own; the command
		// carries the stored value, not that span.
		dispatchCtx, _ := admittingRequest(t, "00f067aa0ba902ff")
		if err := dispatcher.Dispatch(dispatchCtx, "outbox-agent"); err != nil {
			t.Fatal(err)
		}
		if appender.callCount() != 1 {
			t.Fatalf("appends = %d, want 1 for %s", appender.callCount(), admitted.ExecutionID)
		}
		var envelope runtimev1.SignedWorkerCommandEnvelopeV1
		if err := proto.Unmarshal(appender.callBytes(0), &envelope); err != nil {
			t.Fatal(err)
		}
		var command runtimev1.WorkerCommandV1
		if err := proto.Unmarshal(envelope.GetWorkerCommandBytes(), &command); err != nil {
			t.Fatal(err)
		}
		if command.GetTraceparent() != traceparent || command.GetTracestate() != tracestate {
			t.Fatalf("worker command trace = (%q, %q), want the row's (%q, %q)",
				command.GetTraceparent(), command.GetTracestate(), traceparent, tracestate)
		}
	})

	t.Run("toolkit read (insertCommandOutbox)", func(t *testing.T) {
		ctx, want := admittingRequest(t, "00f067aa0ba90202")
		outcome := admitPostgresToolkitReadIn(ctx, t, pool, "trace")
		traceparent, _ := row(ctx, "outbox-toolkit-read-trace")
		if traceparent != want || !outcome.Created {
			t.Fatalf("toolkit read outbox traceparent = %q, want %q", traceparent, want)
		}
	})

	t.Run("index ingest (InsertRuntimeCommandOutbox)", func(t *testing.T) {
		policy := IndexIngestDispatchPolicy{
			CredentialProfile: profile.LegacyAdmission(false),
			StreamName:        "elitea:runtime:index:commands",
			CapabilityVersion: "1",
			ResourceClass:     "indexing",
			IsolationClass:    "project",
			Priority:          1,
			DeadlineTTL:       time.Hour,
			LimitsRevision:    "index-limits-v1",
			MaxOutstanding:    16,
		}
		jobs, err := NewIndexIngestJobsRepository(pool, policy)
		if err != nil {
			t.Fatal(err)
		}
		ctx, want := admittingRequest(t, "00f067aa0ba90203")
		admitPostgresIndexDispatch(t, ctx, jobs, "trace")
		if traceparent, _ := row(ctx, "trace-outbox"); traceparent != want {
			t.Fatalf("index outbox traceparent = %q, want %q", traceparent, want)
		}
	})

	t.Run("configuration validation (insertCommandOutbox)", func(t *testing.T) {
		repository, err := NewExecutionJobsRepository(pool, testDispatchPolicy())
		if err != nil {
			t.Fatal(err)
		}
		ctx, want := admittingRequest(t, "00f067aa0ba90204")
		admission := postgresCapacityAdmission(901)
		if _, err := repository.AdmitValidation(ctx, admission); err != nil {
			t.Fatal(err)
		}
		if traceparent, _ := row(ctx, admission.Record.Outbox.ID); traceparent != want {
			t.Fatalf("validation outbox traceparent = %q, want %q", traceparent, want)
		}
	})

	t.Run("an admission with no span context writes nothing and succeeds", func(t *testing.T) {
		outcome := admitPostgresToolkitReadIn(context.Background(), t, pool, "untraced")
		traceparent, tracestate := row(t.Context(), "outbox-toolkit-read-untraced")
		if !outcome.Created || traceparent != "" || tracestate != "" {
			t.Fatalf("untraced admission = %+v, outbox trace (%q, %q), want created with no trace", outcome, traceparent, tracestate)
		}
	})
}

// admitPostgresToolkitReadIn admits one direct toolkit read in ctx; every id
// ends in suffix.
func admitPostgresToolkitReadIn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, suffix string) executionapp.AdmissionOutcome {
	t.Helper()
	repository, err := NewToolkitExecuteReadJobsRepository(pool, ToolkitExecuteReadDispatchPolicy{
		CredentialProfile: profile.LegacyAdmission(false),
		StreamName:        "elitea:runtime:agent:commands",
		CapabilityVersion: "1",
		ResourceClass:     "agent",
		IsolationClass:    "project",
		Priority:          1,
		DeadlineTTL:       time.Minute,
		LimitsRevision:    "agent-limits-v1",
		MaxOutstanding:    8,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"bundle-", "content-", "execution-", "command-", "outbox-"}
	nextID := func() (string, error) {
		value := ids[0] + "toolkit-read-" + suffix
		ids = ids[1:]
		return value, nil
	}
	factory, err := toolkitexecutionapp.NewInputBundleFactory(
		toolkitexecutionapp.InputProfile{Classification: "confidential", RequiredGrantAudience: "runtime-worker"},
		nextID,
	)
	if err != nil {
		t.Fatal(err)
	}
	service, err := toolkitexecutionapp.NewAdmissionService(repository, factory, nil, nextID)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := service.Submit(ctx, toolkitexecutionapp.SubmitRequest{
		Identity: executionapp.AdmissionIdentity{
			TenantID: "1", ResourceProjectID: "00000000-0000-0000-0000-000000000001", ProjectionProjectID: "00000000-0000-0000-0000-000000000001", ActorID: "00000000-0000-0000-0000-000000000007",
		},
		IdempotencyKey: "toolkit-read-" + suffix,
		Frozen: toolkitexecutionapp.FrozenCurrentReadTool{
			ToolkitType: "openapi", ToolkitName: "echo", ToolName: "echo_marker",
			ToolkitJSON:    []byte(`{"id":"00000000-0000-0000-0000-000000000020","type":"openapi","toolkit_name":"echo","settings":{"selected_tools":["echo_marker"]}}`),
			ArgumentsJSON:  []byte(`{"marker":"trace"}`),
			GuardrailsJSON: []byte(`{"blocked_toolkits":[],"blocked_tools":{},"sensitive_tools":{},"sensitive_action_company_name":"","sensitive_action_message_template":""}`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}
