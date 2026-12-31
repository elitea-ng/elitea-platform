package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
)

// referenceJSONKind is validJSONKind as it was before it stopped decoding:
// the reference the new check must agree with on every input.
func referenceJSONKind(value []byte, prefix byte) bool {
	if len(value) == 0 || !json.Valid(value) {
		return false
	}
	var decoded any
	if json.Unmarshal(value, &decoded) != nil {
		return false
	}
	switch prefix {
	case '{':
		_, ok := decoded.(map[string]any)
		return ok
	case '[':
		_, ok := decoded.([]any)
		return ok
	default:
		return false
	}
}

func TestValidJSONKindAgreesWithTheDecodingCheck(t *testing.T) {
	fixed := []string{
		``, ` `, `{}`, `[]`, ` {}`, "\n\t\r [1]", `{"a":1}`, `[{"a":1},2]`, `null`, `"x"`, `1`, `true`,
		`{`, `[`, `{"a"`, `{"a":}`, `[1,]`, `{} {}`, `{}x`, `[]]`, "\x00{}", "\u00a0{}", "\ufeff{}",
		`{"a":"\u0000"}`, `{"a":[1,2,{"b":null}]}`, ` [ ] `, "{}\n", `-1`, `[`, `}{`, `{"a":1}}`,
	}
	random := rand.New(rand.NewSource(7))
	alphabet := []byte(" \t\r\n{}[]\":,0123456789abnultrfes\\-.eE+")
	cases := append([]string(nil), fixed...)
	for len(cases) < 1000 {
		length := random.Intn(14)
		buffer := make([]byte, length)
		for i := range buffer {
			buffer[i] = alphabet[random.Intn(len(alphabet))]
		}
		cases = append(cases, string(buffer))
	}
	// Valid documents of both kinds, with and without surrounding whitespace,
	// nested a few levels: the accepting side of the check.
	for i := 0; i < 150; i++ {
		var document string
		switch i % 3 {
		case 0:
			document = fmt.Sprintf(`{"a":%d,"b":[1,{"c":"x%d"}],"d":null}`, i, i)
		case 1:
			document = fmt.Sprintf(`[%d,"s",{"k":[%d]},[],{}]`, i, i)
		default:
			document = fmt.Sprintf(`{"n":{"m":{"o":[%d,%d]}}}`, i, i+1)
		}
		pad := strings.Repeat(" ", random.Intn(3)) + strings.Repeat("\n", random.Intn(2))
		cases = append(cases, pad+document, document+pad, pad+document+pad)
	}
	valid := 0
	for _, value := range cases {
		for _, prefix := range []byte{'{', '['} {
			want := referenceJSONKind([]byte(value), prefix)
			if got := validJSONKind([]byte(value), prefix); got != want {
				t.Errorf("validJSONKind(%q, %q) = %v, the decoding check says %v", value, prefix, got, want)
			}
			if want {
				valid++
			}
		}
	}
	if valid < 40 {
		t.Fatalf("the corpus holds only %d accepted cases; it does not exercise the accepting side", valid)
	}
	if validJSONKind([]byte(`{}`), 'x') {
		t.Fatal("an unknown kind was accepted")
	}
}

// BenchmarkAdmissionSubmit is the real path of one start through
// AdmissionService.Submit: validation of the client's input, its digest, the
// stamps, the bundle build with its own validation and marshalling, and the
// store call (a recording stub). The figures to read are allocs/op and ns/op.
func BenchmarkAdmissionSubmit(b *testing.B) {
	next := 0
	ids := func() (string, error) { next++; return fmt.Sprintf("id-%d", next), nil }
	factory, err := NewInputBundleFactory(InputProfile{
		Classification:        "tenant-confidential",
		RequiredGrantAudience: "elitea.runtime.input.read.v1",
	}, ids)
	if err != nil {
		b.Fatal(err)
	}
	store := successfulRecordingStore()
	service, err := NewAdmissionService(store, factory, func() time.Time { return time.Date(2026, 8, 2, 11, 0, 0, 0, time.UTC) }, ids)
	if err != nil {
		b.Fatal(err)
	}
	request := validSubmitRequest()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := service.Submit(context.Background(), request); err != nil {
			b.Fatal(err)
		}
	}
}

type capacityGateStub struct {
	err   error
	calls int
	key   string
	scope string
}

func (g *capacityGateStub) CheckAdmissionCapacity(_ context.Context, _, scope, key string) error {
	g.calls++
	g.scope, g.key = scope, key
	return g.err
}

// At a full limit the start is answered after the application is resolved and
// its target checked, so a missing, forbidden or invalid application keeps its
// own answer, and before the freeze (the heavy loads) run. A gate that says
// room, or fails, lets the start through to the reservation.
func TestStartAtAFullCapabilityAnswersAfterResolutionAndBeforeHeavyState(t *testing.T) {
	full := &executionapp.AdmissionCapacityError{CapabilityID: "agent.execute.application.v1", MaxOutstanding: 10}
	target := func() CurrentApplicationTarget {
		return CurrentApplicationTarget{
			ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			Variables:      json.RawMessage(`[]`),
			VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"x","llm_settings":{"model_name":"test"},"meta":{},"tools":[]}`),
			ChatHistory:    json.RawMessage(`[]`),
		}
	}
	notFound := errors.New("application not found")
	invalid := target()
	invalid.Variables = json.RawMessage(`{"not":"an array"}`)
	for _, tc := range []struct {
		name         string
		gateErr      error
		resolveErr   error
		target       CurrentApplicationTarget
		wantCapacity bool
		wantErr      error
		wantFreezes  int
	}{
		{name: "full, application found", gateErr: full, target: target(), wantCapacity: true, wantFreezes: 0},
		{name: "full, application not found", gateErr: full, resolveErr: notFound, wantErr: notFound},
		{name: "full, target invalid", gateErr: full, target: invalid},
		{name: "room", target: target(), wantFreezes: 1},
		{name: "read failed", gateErr: errors.New("database down"), target: target(), wantFreezes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := &currentApplicationResolverStub{target: tc.target, err: tc.resolveErr}
			admittedAt := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
			admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
				ExecutionID: "execution-1", CommandID: "command-1", Created: true,
				AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
			}}
			freezer := &currentApplicationVersionFreezerStub{}
			service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, freezer, admissions)
			if err != nil {
				t.Fatal(err)
			}
			gate := &capacityGateStub{err: tc.gateErr}
			service.WithCapacityGate(gate)
			request := validCurrentApplicationStartRequest()
			_, err = service.StartCurrentApplication(context.Background(), request)
			if got := errors.Is(err, executionapp.ErrAdmissionCapacityExhausted); got != tc.wantCapacity {
				t.Fatalf("error = %v, capacity refusal want %v", err, tc.wantCapacity)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if tc.name == "full, target invalid" && (err == nil || errors.Is(err, executionapp.ErrAdmissionCapacityExhausted)) {
				t.Fatalf("an invalid target got %v", err)
			}
			if len(freezer.calls) != tc.wantFreezes {
				t.Fatalf("the version was frozen %d times, want %d: heavy state loaded at a full limit", len(freezer.calls), tc.wantFreezes)
			}
			if tc.wantCapacity && len(admissions.requests) != 0 {
				t.Fatal("a refused start reached admission")
			}
			if tc.resolveErr == nil && tc.name != "full, target invalid" {
				wantScope := request.ProjectID.String() + "/" + request.ProjectID.String() + "/" + request.ActorUserID.String()
				if gate.calls != 1 || gate.key != request.QuestionID || gate.scope != wantScope {
					t.Fatalf("gate asked %d times with scope %q key %q", gate.calls, gate.scope, gate.key)
				}
			} else if gate.calls != 0 {
				t.Fatalf("the gate was asked %d times before the application resolved to a valid target", gate.calls)
			}
		})
	}
}

// BenchmarkStartAtAFullLimit is a start the capability has no room for, from
// the resolver to the answer, with stubs for every store: with no gate the
// start goes on to the reservation, which refuses it (the stub says so); with
// the gate it is refused as soon as the application has resolved. The heavy
// loads of the real service (version freeze, attachments, memory, skills,
// context) are the part the gate skips; the stubs make them cheap, so the real
// saving is larger than the figure.
func BenchmarkStartAtAFullLimit(b *testing.B) {
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(previous) })
	full := &executionapp.AdmissionCapacityError{CapabilityID: "agent.execute.application.v1", MaxOutstanding: 10}
	for _, mode := range []struct {
		name string
		gate bool
	}{{"the reservation decides", false}, {"the early check decides", true}} {
		b.Run(mode.name, func(b *testing.B) {
			resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
				ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
				Variables:      json.RawMessage(`[]`),
				VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"x","llm_settings":{"model_name":"test"},"meta":{},"tools":[]}`),
				ChatHistory:    json.RawMessage(`[]`),
			}}
			admissions := &currentApplicationAdmissionStub{err: full}
			service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{}, admissions)
			if err != nil {
				b.Fatal(err)
			}
			if mode.gate {
				service.WithCapacityGate(&capacityGateStub{err: full})
			}
			request := validCurrentApplicationStartRequest()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := service.StartCurrentApplication(context.Background(), request); !errors.Is(err, executionapp.ErrAdmissionCapacityExhausted) {
					b.Fatalf("error = %v", err)
				}
			}
		})
	}
}
