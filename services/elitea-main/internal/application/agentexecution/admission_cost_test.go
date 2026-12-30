package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"google.golang.org/protobuf/proto"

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

// BuildFromContent over the bytes admission already marshalled is Build.
func TestBuildFromContentIsBuild(t *testing.T) {
	input := validAgentInput()
	content, err := proto.MarshalOptions{Deterministic: true}.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	built, bindingA, err := inputBundleFactoryWithIDs(t, "bundle-1", "content-1").Build(context.Background(), input, "stream-1", "message-1", "chat_predict")
	if err != nil {
		t.Fatal(err)
	}
	reused, bindingB, err := inputBundleFactoryWithIDs(t, "bundle-1", "content-1").BuildFromContent(context.Background(), input, content, "stream-1", "message-1", "chat_predict")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(built, reused) || !reflect.DeepEqual(bindingA, bindingB) {
		t.Fatal("BuildFromContent produced another bundle than Build")
	}
	if _, _, err := inputBundleFactoryWithIDs(t, "b", "c").BuildFromContent(context.Background(), input, nil, "s", "m", "e"); !errors.Is(err, ErrInvalidAuthoritativeAgentInput) {
		t.Fatalf("empty content: %v", err)
	}
}

// BenchmarkAdmissionInputWork is the validation and marshalling one admission
// does on the request, before and after it reuses the first pass.
func BenchmarkAdmissionInputWork(b *testing.B) {
	input := validAgentInput()
	b.Run("validate and marshal three times", func(b *testing.B) {
		b.ReportAllocs()
		factory := benchFactory(b)
		for range b.N {
			_ = validateAuthoritativeInput(input)
			_, _ = proto.MarshalOptions{Deterministic: true}.Marshal(input)
			_, _, _ = factory.Build(context.Background(), input, "s", "m", "e")
		}
	})
	b.Run("validate and marshal once", func(b *testing.B) {
		b.ReportAllocs()
		factory := benchFactory(b)
		for range b.N {
			_ = validateAuthoritativeInput(input)
			content, _ := proto.MarshalOptions{Deterministic: true}.Marshal(input)
			_, _, _ = factory.BuildFromContent(context.Background(), input, content, "s", "m", "e")
		}
	})
}

func benchFactory(b *testing.B) *InputBundleFactory {
	b.Helper()
	count := 0
	factory, err := NewInputBundleFactory(InputProfile{
		Classification:        "tenant-confidential",
		RequiredGrantAudience: "elitea.runtime.input.read.v1",
	}, func() (string, error) { count++; return fmt.Sprintf("id-%d", count), nil })
	if err != nil {
		b.Fatal(err)
	}
	return factory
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

// A full capability answers before the resolver, the freezer or the admission
// run; a gate that says nothing, or fails, lets the start through to the
// reservation.
func TestStartAnswersAFullCapabilityBeforeLoadingState(t *testing.T) {
	for _, tc := range []struct {
		name      string
		gateErr   error
		refused   bool
		wantLoads int
	}{
		{"full", &executionapp.AdmissionCapacityError{CapabilityID: "agent.execute.application.v1", MaxOutstanding: 10}, true, 0},
		{"room", nil, false, 1},
		{"read failed", errors.New("database down"), false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
				ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
				Variables:      json.RawMessage(`[]`),
				VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"x","llm_settings":{"model_name":"test"},"meta":{},"tools":[]}`),
				ChatHistory:    json.RawMessage(`[]`),
			}}
			admittedAt := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
			admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
				ExecutionID: "execution-1", CommandID: "command-1", Created: true,
				AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
			}}
			service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{}, admissions)
			if err != nil {
				t.Fatal(err)
			}
			gate := &capacityGateStub{err: tc.gateErr}
			service.WithCapacityGate(gate)
			request := validCurrentApplicationStartRequest()
			_, err = service.StartCurrentApplication(context.Background(), request)
			if tc.refused != errors.Is(err, executionapp.ErrAdmissionCapacityExhausted) {
				t.Fatalf("error = %v, refused want %v", err, tc.refused)
			}
			if resolver.calls != tc.wantLoads {
				t.Fatalf("the resolver loaded %d times, want %d", resolver.calls, tc.wantLoads)
			}
			if tc.refused && len(admissions.requests) != 0 {
				t.Fatal("a refused start reached admission")
			}
			wantScope := request.ProjectID.String() + "/" + request.ProjectID.String() + "/" + request.ActorUserID.String()
			if gate.calls != 1 || gate.key != request.QuestionID || gate.scope != wantScope {
				t.Fatalf("gate asked %d times with scope %q key %q", gate.calls, gate.scope, gate.key)
			}
		})
	}
}
