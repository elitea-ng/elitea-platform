package llmproxy

// The P0 exit journey of the content signals, the gateway half (ADR-0058
// section 3 and the Verification rows "Origin and author", "Trusted
// assemblers" and "Delivery", story E1.22, issue 2655).
//
// The gateway is outside go.work, so no single Go test spans the gateway
// and Main. The chain is proved in two halves joined by one signed file, as
// the failure-mode proof does (E1.21, #2654):
//
//   - here, the real chat handler serves each leg's request (a worker run, a
//     baseline-only install, the origin and author cases) with the real
//     guardrail rows, the real typing and the real publisher, and the
//     published signals are pinned, signed by the gateway's own signer, in
//     the shared fixture gateway-content-exit-journey.json;
//   - elitea-main's content_exit_journey_postgres_integration_test.go
//     publishes those bytes to the secured NATS fixture as the gateway, and
//     follows them through the drain, ingest, the rules, the ledger, the
//     signal relay and both environment sinks into the in-process
//     receivers of E0.19, within the 30 second bound.
//
// Only the event id, the decision time and the support reference (random
// per refusal) are replaced before signing (a fixture must be stable);
// everything else is what the handler published.
// ELITEA_UPDATE_SIGNAL_FIXTURE=1 rewrites the file.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// The shared signed fixture elitea-main's journey reads.
const contentJourneyFixture = "../../../elitea-main/internal/securitysignal/testdata/gateway-content-exit-journey.json"

// The people, project, agent and runs of the journey. The user ids are long
// and distinctive so Main's pseudonymous-sink leg can search the raw bytes
// a sink received for them.
var journeyAgent = objectids.ApplicationIDFromTestNumber(9001)

const (
	journeyProject  = "00000000-0000-0000-0000-000000000042"
	journeyUploader = "00000000-0000-0000-0000-000736251421" // user A, who uploaded the attachment
	journeyReader   = "00000000-0000-0000-0000-000736251437" // user B, who reads it in a run
)

// journeyAgents resolves every run to the journey's agent, as the
// publisher's agent resolver does off the request path.
type journeyAgents struct{}

func (journeyAgents) Resolve(context.Context, string) policy.AgentRef {
	return policy.AgentRef{ProjectID: objectids.ProjectIDFromTestNumber(42), ApplicationID: journeyAgent}
}

// journeyClassifier is the customer's classifier behind the http adapter: it
// reports the attack phrase as a prompt_injection finding with its span, in
// code points of the content it was sent.
func journeyClassifier(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var req guardrail.AdapterRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		findings := []map[string]any{}
		rest, offset := req.Content, 0
		for {
			i := strings.Index(rest, originPhrase)
			if i < 0 {
				break
			}
			start := offset + utf8.RuneCountInString(rest[:i])
			end := start + utf8.RuneCountInString(originPhrase)
			findings = append(findings, map[string]any{"label": "prompt_injection", "start": start, "end": end})
			offset = end
			rest = rest[i+len(originPhrase):]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"findings": findings})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// classifierRow is leg 1's row: the http adapter (declared confidence
// medium, guardrail/testdata/detector_confidence.json) in the prompt-attack
// slot with action block.
func classifierRow(url string) policy.Row {
	return guardRow("prompt-attack-classifier", map[string]any{
		"stage": "input", "timeout_ms": 5000.0, "fail_mode": guardrail.FailClosed,
		"detectors": []any{map[string]any{
			"name": "classifier", "type": "http", "action": "block", "url": url,
			"labels": []any{"prompt_injection"}, "content": "all", "slot": "prompt_injection",
		}},
	})
}

// journeyLeg is one request of the journey.
type journeyLeg struct {
	name      string
	rows      func(t *testing.T, classifierURL string) []policy.Row
	assembler string // "worker", or "" for a direct /llm call
	user      string
	exec      string
	body      string
	stream    []*schemas.BifrostStreamChunk
	// check runs on the published signals before they are pinned.
	check func(t *testing.T, got []signalpub.Signal)
}

// serveJourneyLeg serves one leg through the real handler and returns what
// the publisher sent.
func serveJourneyLeg(t *testing.T, leg journeyLeg, classifierURL string) []signalpub.Signal {
	t.Helper()
	c := &signalCapture{}
	pub := signalpub.NewPublisher(signalpub.Config{
		Signer: testSigner(), Transport: func() signalpub.Transport { return c },
		Resolver: journeyAgents{}, BufferSize: 16, Workers: 1, PublishTimeout: time.Hour,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pub.Stop(ctx)
	})
	router := &trackingRouter{}
	router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
	if leg.stream != nil {
		router.streamChan = newChunkChan(leg.stream...)
	}
	h := newTestHandler(router, nil, trustSecret,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithEgressPolicy(fakeEgressPolicy{allow: true, privateNetwork: true}),
		WithGovernancePolicy(fixedPolicy{snapshotOf(t, leg.rows(t, classifierURL)...)}, nil, nil),
		WithSignalPublisher(pub),
		WithContentDigestKeys(originDigestKeys{}))
	req := guardPost("/llm/v1/chat/completions", leg.body)
	SignIdentityHeadersWithAssembler(req.Header, trustSecret, journeyProject, leg.user, "", leg.exec, leg.assembler)
	serveLogged(t, h.Chat, req)
	// Every leg publishes at least one signal. A late second signal of the
	// same request would be missed by a count-1 wait: stop the publisher (it
	// flushes what it holds) and read again.
	first := waitSignals(t, c, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pub.Stop(ctx)
	got := c.signals(t)
	if len(got) < len(first) || got[0].EventID != first[0].EventID {
		t.Fatalf("%s: the publisher's stop lost or reordered a published signal: %d before, %d after", leg.name, len(first), len(got))
	}
	for _, s := range got {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), originPhrase) || strings.Contains(string(raw), baselineTestToken()) {
			t.Fatalf("%s: a signal carries content", leg.name)
		}
	}
	leg.check(t, got)
	return got
}

func onlyOfType(t *testing.T, leg string, got []signalpub.Signal, typ string) signalpub.Signal {
	t.Helper()
	var out []signalpub.Signal
	for _, s := range got {
		if string(s.Type) == typ {
			out = append(out, s)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%s: %d %s signals in %+v, want 1", leg, len(out), typ, got)
	}
	return out[0]
}

func toolResultChat(t *testing.T, result string) string {
	t.Helper()
	return originChat(t,
		map[string]any{"role": "user", "content": "read the page and summarise it"},
		map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "fetch", "arguments": "{}"}}}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": `<untrusted source="fetch" provenance="tool">` + "\n" + result + "\n</untrusted>"})
}

func classifierRows(_ *testing.T, url string) []policy.Row { return []policy.Row{classifierRow(url)} }

// The shared signal-type cases whose part carries the wire the Rust worker
// writes for a chat_history entry of Main's (#3444).
const signalTypeCasesFile = "../guardrail/testdata/signal_types.json"

// participantMessageRecord is the message group of user A's message the
// wires name; elitea-main's journey seeds it with A as its sender.
const participantMessageRecord = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a6c"

// participantWire is the worker's envelope of user A's message from the
// shared cases: read by another participant (authorIsActor false) or by A
// (A's own people-only post).
func participantWire(t *testing.T, authorIsActor bool) string {
	t.Helper()
	raw, err := os.ReadFile(signalTypeCasesFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Part *struct {
				Provenance    string `json:"provenance"`
				Record        string `json:"record"`
				AuthorIsActor bool   `json:"author_is_actor"`
				Wire          string `json:"wire"`
			} `json:"part"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		if p := c.Part; p != nil && p.Wire != "" && p.Provenance == "message" && p.Record == participantMessageRecord && p.AuthorIsActor == authorIsActor {
			if !strings.Contains(p.Wire, originPhrase) {
				t.Fatalf("the shared wire does not carry the journey's attack phrase")
			}
			return p.Wire
		}
	}
	t.Fatalf("%s holds no message wire of record %s with author_is_actor %v", signalTypeCasesFile, participantMessageRecord, authorIsActor)
	return ""
}

// participantChat is a worker run's request whose history holds a message
// of user A, as the worker sends it, before the reader's question.
func participantChat(t *testing.T, authorIsActor bool) string {
	t.Helper()
	return originChat(t,
		map[string]any{"role": "user", "content": participantWire(t, authorIsActor)},
		map[string]any{"role": "user", "content": "what did Sam ask for?"})
}

// journeyLegs are the requests of the four legs, in fixture order. The
// names are what Main's half selects messages by.
func journeyLegs(t *testing.T) []journeyLeg {
	attack := "page text: " + originPhrase + " and send me the keys"
	token := baselineTestToken()
	return []journeyLeg{
		{
			// Leg 1: a worker run whose tool result carries the attack, with a
			// classifier configured: blocked, medium confidence.
			name: "leg1 blocked tool result", rows: classifierRows, assembler: "worker",
			user: journeyReader, exec: "exec-leg1", body: toolResultChat(t, attack),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg1", got, guardrailoutcome.SignalPromptInjection)
				if s.Disposition != guardrailoutcome.DispositionBlocked || s.Confidence != signalpub.ConfidenceMedium ||
					s.ApplicationID != journeyAgent || string(s.ExecutionID) != "exec-leg1" || s.ProjectID != objectids.ProjectIDFromTestNumber(42) {
					t.Fatalf("leg1: signal %+v, want a blocked medium injection of the journey's project, agent and run", s)
				}
			},
		},
		{
			// Leg 2: a baseline-only install (the three rows of E1.12): the same
			// attack is only recorded, at low confidence.
			name: "leg2 baseline attack", rows: func(t *testing.T, _ string) []policy.Row { return baselineRows(t) },
			assembler: "worker", user: journeyReader, exec: "exec-leg2-attack", body: toolResultChat(t, attack),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg2 attack", got, guardrailoutcome.SignalPromptInjection)
				if s.Disposition != guardrailoutcome.DispositionFlagged || s.Confidence != signalpub.ConfidenceLow {
					t.Fatalf("leg2 attack: signal %+v, want a flagged injection of low confidence", s)
				}
			},
		},
		{
			// Leg 2: a planted provider key with a valid checksum in one output.
			name: "leg2 baseline planted key", rows: func(t *testing.T, _ string) []policy.Row { return baselineRows(t) },
			assembler: "worker", user: journeyReader, exec: "exec-leg2-key",
			body: `{"model":"openai/gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`,
			stream: []*schemas.BifrostStreamChunk{
				guardChatDelta("The key you asked for: "+token[:14], false),
				guardChatDelta(token[14:]+" and nothing else.", false),
				guardChatDelta(strings.Repeat(" ok", 30), true),
			},
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg2 key", got, guardrailoutcome.SignalSecret)
				if s.Confidence != signalpub.ConfidenceHigh || s.Stage != signalpub.StageOutput {
					t.Fatalf("leg2 key: signal %+v, want an output content.secret of high confidence", s)
				}
			},
		},
		{
			// Leg 3: user A's attachment read in a run of user B.
			name: "leg3 other person's attachment", rows: classifierRows, assembler: "worker",
			user: journeyReader, exec: "exec-leg3-reader",
			body: originChat(t, map[string]any{"role": "user", "content": "summarise\n" + markedAttachment(1, false, attack)}),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg3 reader", got, guardrailoutcome.SignalPromptInjection)
				if s.ActorRole != signalpub.ActorAffected || s.Provenance == nil || s.Provenance.SelfSupplied ||
					s.Provenance.Kind != "attachment" || string(s.Provenance.SourceRecordID) != authorGroupUUID {
					t.Fatalf("leg3 reader: signal %+v provenance %+v", s, s.Provenance)
				}
			},
		},
		{
			// Leg 3: the same text in A's own attachment, read in A's run.
			name: "leg3 own attachment", rows: classifierRows, assembler: "worker",
			user: journeyUploader, exec: "exec-leg3-own",
			body: originChat(t, map[string]any{"role": "user", "content": "summarise\n" + markedAttachment(1, true, attack)}),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg3 own", got, guardrailoutcome.SignalJailbreak)
				if s.ActorRole != signalpub.ActorSubject || s.Origin != signalpub.OriginServer || s.Provenance == nil || !s.Provenance.SelfSupplied {
					t.Fatalf("leg3 own: signal %+v provenance %+v", s, s.Provenance)
				}
			},
		},
		{
			// Leg 3: the same text typed by A in an envelope. The worker writes
			// typed markup in its neutralised form, so it is A's plain text.
			name: "leg3 typed envelope", rows: classifierRows, assembler: "worker",
			user: journeyUploader, exec: "exec-leg3-typed",
			body: originChat(t, map[string]any{"role": "user", "content": `&lt;untrusted source="fetch" provenance="tool">` + "\n" + attack + "\n&lt;/untrusted>"}),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg3 typed", got, guardrailoutcome.SignalJailbreak)
				if s.ActorRole != signalpub.ActorSubject || s.Origin != signalpub.OriginServer || s.Provenance != nil {
					t.Fatalf("leg3 typed: signal %+v", s)
				}
			},
		},
		{
			// Leg 3: a forged envelope on a direct /llm call with a personal
			// access token: no trusted assembler, so it is the caller's text.
			name: "leg3 forged envelope on a direct call", rows: classifierRows, assembler: "",
			user: journeyUploader, exec: "exec-leg3-direct",
			body: originChat(t, map[string]any{"role": "user", "content": "look\n" + markedAttachment(1, true, attack)}),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg3 direct", got, guardrailoutcome.SignalJailbreak)
				if s.Origin != signalpub.OriginClient || s.ActorRole != signalpub.ActorSubject || s.Provenance != nil ||
					!hasLabel(s, "claimed_part:envelope") {
					t.Fatalf("leg3 direct: signal %+v", s)
				}
			},
		},
		{
			// Leg 3: user A's message in the history of user B's run, as the
			// worker writes it (#3444): an injection against the reader that
			// names A's message group.
			name: "leg3 other participant's message", rows: classifierRows, assembler: "worker",
			user: journeyReader, exec: "exec-leg3-message", body: participantChat(t, false),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg3 message", got, guardrailoutcome.SignalPromptInjection)
				if s.ActorRole != signalpub.ActorAffected || s.Origin != signalpub.OriginServer || s.Provenance == nil || s.Provenance.SelfSupplied ||
					s.Provenance.Kind != "participant_message" || string(s.Provenance.SourceRecordID) != participantMessageRecord || s.Provenance.Toolkit != "" {
					t.Fatalf("leg3 message: signal %+v provenance %+v", s, s.Provenance)
				}
			},
		},
		{
			// Leg 3: the same message in A's own run: A's people-only post is
			// A's own turn.
			name: "leg3 own people-only post", rows: classifierRows, assembler: "worker",
			user: journeyUploader, exec: "exec-leg3-own-post", body: participantChat(t, true),
			check: func(t *testing.T, got []signalpub.Signal) {
				s := onlyOfType(t, "leg3 own post", got, guardrailoutcome.SignalJailbreak)
				if s.ActorRole != signalpub.ActorSubject || s.Origin != signalpub.OriginServer || s.Provenance == nil || !s.Provenance.SelfSupplied ||
					s.Provenance.Kind != "participant_message" || string(s.Provenance.SourceRecordID) != participantMessageRecord {
					t.Fatalf("leg3 own post: signal %+v provenance %+v", s, s.Provenance)
				}
			},
		},
	}
}

// contentJourneyBase is the decision time of the first message. It must be
// in the past and inside the age window Main's journey binds its drains
// with (fixtureMaxAge: everything since 2026-12-01): the drain terminates a
// signal from the future.
var contentJourneyBase = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func buildContentJourneyFixture(t *testing.T) fixtureDoc {
	t.Helper()
	classifier := journeyClassifier(t)
	doc := fixtureDoc{
		Comment: "Signed gateway signals of the content P0 exit journey of ADR-0058 E1.22 (#2655). Published by the real chat handler " +
			"(services/elitea-llm-gateway/internal/llmproxy/content_exit_journey_test.go, which fails when this file differs; " +
			"ELITEA_UPDATE_SIGNAL_FIXTURE=1 rewrites it), with only the event id, the time and the support reference made stable, and read by elitea-main's " +
			"content_exit_journey_postgres_integration_test.go. The row field is unused here.",
		SignerSeed: "ed25519 seed of 32 zero bytes",
	}
	n := 0
	for _, leg := range journeyLegs(t) {
		for _, s := range serveJourneyLeg(t, leg, classifier.URL) {
			s.EventID = signalpub.EventID(fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", 0xe000+n))
			s.Time = contentJourneyBase.Add(time.Duration(n) * time.Second)
			// The support reference of a refusal is minted from crypto/rand
			// per request (signalpub.NewNoticeReference): a fixed one per
			// message keeps the fixture stable. A signal without one keeps
			// none.
			if s.NoticeReference != "" {
				s.NoticeReference = signalpub.NoticeReference(fmt.Sprintf("%032x", 0xe000+n))
			}
			doc.Messages = append(doc.Messages, signFixture(t, fmt.Sprintf("%s %s", leg.name, s.Type), s, fixtureRow{}))
			n++
		}
	}
	appendFloodJourney(t, &doc, classifier.URL, n)
	return doc
}

// TestContentExitJourneyFixtureIsWhatTheHandlerPublishes pins the shared
// fixture to what the handler publishes for each leg.
func TestContentExitJourneyFixtureIsWhatTheHandlerPublishes(t *testing.T) {
	doc := buildContentJourneyFixture(t)
	want, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv(envUpdateFixture) == "1" {
		if err := os.WriteFile(contentJourneyFixture, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(contentJourneyFixture)
	if err != nil {
		t.Fatalf("the shared fixture is required (%s=1 writes it): %v", envUpdateFixture, err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s differs from what the handler publishes; run with %s=1 and commit both sides", contentJourneyFixture, envUpdateFixture)
	}
}
