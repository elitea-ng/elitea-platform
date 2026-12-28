package securitysignal

// Field grammars and author provenance at ingest (E0.4b, issue #2628), unit
// level. The database cases are in ingest_postgres_integration_test.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type hostileValue struct {
	Name      string   `json:"name"`
	Value     string   `json:"value"`
	RefusedBy []string `json:"refused_by"`
}

// hostileStrings is the shared corpus (testdata/hostile_strings.json) plus
// the invalid UTF-8 that JSON cannot hold.
func hostileStrings(t *testing.T) []hostileValue {
	t.Helper()
	raw, err := os.ReadFile("testdata/hostile_strings.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Values []hostileValue `json:"values"`
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Values) < 10 {
		t.Fatalf("the hostile corpus has %d values", len(corpus.Values))
	}
	return append(corpus.Values, hostileValue{Name: "invalid utf-8", Value: "host\xff\xfe.example.com"})
}

// grammars are the string grammars of the corpus, by the names refused_by
// uses.
var grammars = map[string]func(string) (string, bool){
	"host":     Host,
	"url_host": URLHost,
	"name":     Name,
	"id":       func(s string) (string, bool) { return ID(s, 512) },
}

func TestHostileCorpusIsRefusedByEveryGrammar(t *testing.T) {
	for _, h := range hostileStrings(t) {
		names := h.RefusedBy
		if len(names) == 0 {
			names = []string{"host", "url_host", "name", "id"}
		}
		for _, g := range names {
			grammar, ok := grammars[g]
			if !ok {
				t.Fatalf("%s: refused_by names unknown grammar %q", h.Name, g)
			}
			if _, ok := grammar(h.Value); ok {
				t.Errorf("%s: the %s grammar accepted a hostile value", h.Name, g)
			}
		}
		if _, ok := TraceID(h.Value); ok {
			t.Errorf("%s: the trace id grammar accepted it", h.Name)
		}
		if _, ok := RecordID(h.Value); ok {
			t.Errorf("%s: the record id grammar accepted it", h.Name)
		}
		if _, ok := ParseSourceRecord(h.Value); ok {
			t.Errorf("%s: the source record grammar accepted it", h.Name)
		}
	}
}

type grammarCase struct {
	in   string
	want string // "" means refused
}

func runGrammar(t *testing.T, name string, grammar func(string) (string, bool), cases []grammarCase) {
	t.Helper()
	for _, c := range cases {
		got, ok := grammar(c.in)
		if c.want == "" {
			if ok {
				t.Errorf("%s(%q) accepted as %q, want refused", name, c.in, got)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("%s(%q) = %q, %v; want %q", name, c.in, got, ok, c.want)
		}
	}
}

func TestHostGrammar(t *testing.T) {
	host253 := strings.Join([]string{strings.Repeat("a", 63), strings.Repeat("b", 63), strings.Repeat("c", 63), strings.Repeat("d", 61)}, ".")
	runGrammar(t, "Host", Host, []grammarCase{
		{"example.com", "example.com"},
		{"Example.COM", "example.com"},
		{"example.com.", "example.com"},
		{"api-1.eu.example.co.uk", "api-1.eu.example.co.uk"},
		{"xn--80ak6aa92e.com", "xn--80ak6aa92e.com"},
		{"localhost", "localhost"},
		{"10.0.0.1", "10.0.0.1"},
		{"::1", "::1"},
		{"2001:DB8::1", "2001:db8::1"},
		{"[2001:db8::1]", "2001:db8::1"},
		{host253, host253},
		{host253 + ".", host253},
		{"", ""},
		{".", ""},
		{"example..com", ""},
		{"-example.com", ""},
		{"example-.com", ""},
		{"exa_mple.com", "exa_mple.com"},
		{"_dmarc.example.com", "_dmarc.example.com"},
		{"my_service", "my_service"},
		{"xn--gthub-n2e.com", ""},
		{"xn--pple-43d.com", ""},
		{"xn--a.com", ""},
		{"xn--.com", ""},
		{"xn--zz.com", ""},
		{"host name.com", ""},
		{"example.com:443", ""},
		{"[::1]:443", ""},
		{"fe80::1%eth0", ""},
		{"[::1", ""},
		{"[10.0.0.1]", ""},
		{"1.2.3", ""},
		{"010.0.0.1", ""},
		{strings.Repeat("a", 64) + ".com", ""},
		{host253 + "e", ""},
		{"\u0430pple.com", ""},
		{"\u4f8b\u3048.jp", ""},
		{"user@example.com", ""},
		{"example.com/path", ""},
	})
}

func TestURLHostGrammar(t *testing.T) {
	runGrammar(t, "URLHost", URLHost, []grammarCase{
		{"example.com", "example.com"},
		{"Example.com:8443", "example.com:8443"},
		{"example.com.:443", "example.com:443"},
		{"127.0.0.1:80", "127.0.0.1:80"},
		{"[2001:db8::1]:443", "[2001:db8::1]:443"},
		{"[::1]", "[::1]"},
		{"::1", "[::1]"},
		{"example.com:", ""},
		{"example.com:0", ""},
		{"example.com:65536", ""},
		{"example.com:080", ""},
		{"example.com:+80", ""},
		{"example.com:80:80", ""},
		{"[::1]80", ""},
		{"[::1]:", ""},
		{"http://example.com", ""},
		{"user@example.com", ""},
		{"example.com/path", ""},
		{"example.com?q=1", ""},
	})
}

func TestNameGrammar(t *testing.T) {
	runGrammar(t, "Name", Name, []grammarCase{
		{"github", "github"},
		{"Jira Cloud", "Jira Cloud"},
		{"mcp-server.v2", "mcp-server.v2"},
		{"OWASP:LLM01:2025", "OWASP:LLM01:2025"},
		{"ATLAS/AML.T0051", "ATLAS/AML.T0051"},
		{"tool (beta)", "tool (beta)"},
		{"C#", "C#"},
		{"\u0418\u043d\u0441\u0442\u0440\u0443\u043c\u0435\u043d\u0442", "\u0418\u043d\u0441\u0442\u0440\u0443\u043c\u0435\u043d\u0442"},
		{strings.Repeat("a", 128), strings.Repeat("a", 128)},
		{"e\u0301t\u00e9", "\u00e9t\u00e9"},
		{"Q3 report (final).pdf", "Q3 report (final).pdf"},
		{"", ""},
		{" lead", ""},
		{"_label", ""},
		{"-label", ""},
		{"\u3164", ""},
		{"ab\u3164cd", ""},
		{"\u0301a", ""},
		{"a\u0301\u0302\u0303\u0304\u0306", ""},
		{"g\u0456thub", ""},
		{"\u03b1\u03bb\u03c6\u03b1 2", "\u03b1\u03bb\u03c6\u03b1 2"},
		{"\u03b1lpha", ""},
		{"alpha \u03b2", ""},
		{"trail ", ""},
		{strings.Repeat("a", 129), ""},
		{"a|b", ""},
		{"a=b", ""},
		{"a\\b", ""},
		{"a\nb", ""},
		{"a\u202eb", ""},
		{"a@b", ""},
	})
}

func TestIDGrammar(t *testing.T) {
	id := func(s string) (string, bool) { return ID(s, 16) }
	runGrammar(t, "ID", id, []grammarCase{
		{"doc-123", "doc-123"},
		{"step:abc/1", "step:abc/1"},
		{"a.b_c~d+e", "a.b_c~d+e"},
		{"1234567890123456", "1234567890123456"},
		{"12345678901234567", ""},
		{"-x", ""},
		{"a b", ""},
		{"a@b.com", ""},
		{"a|b", ""},
		{"a=b", ""},
	})
}

func TestTraceRecordAndAccountGrammars(t *testing.T) {
	runGrammar(t, "TraceID", TraceID, []grammarCase{
		{"4bf92f3577b34da6a3ce929d0e0e4736", "4bf92f3577b34da6a3ce929d0e0e4736"},
		{"4BF92F3577B34DA6A3CE929D0E0E4736", "4bf92f3577b34da6a3ce929d0e0e4736"},
		{"00000000000000000000000000000000", ""},
		{"4bf92f3577b34da6a3ce929d0e0e473", ""},
		{"4bf92f3577b34da6a3ce929d0e0e473g", ""},
	})
	for _, c := range []struct {
		in   string
		want int64
	}{{"1", 1}, {"2147483647", 2147483647}, {"2147483648", 0}, {"0", 0}, {"01", 0}, {"-1", 0}, {"+1", 0}, {"1e3", 0}, {"", 0}} {
		got, ok := RecordID(c.in)
		if (c.want == 0) == ok || got != c.want {
			t.Errorf("RecordID(%q) = %d, %v; want %d", c.in, got, ok, c.want)
		}
	}
	for _, c := range []struct {
		in   string
		want SourceRecord
		ok   bool
	}{
		{"812", SourceRecord{ID: 812}, true},
		{"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", SourceRecord{UUID: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"}, true},
		{"0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B", SourceRecord{}, false},
		{"{0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b}", SourceRecord{}, false},
		{"urn:uuid:0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", SourceRecord{}, false},
		{"0193a1b2c3d47e5f8a9b0c1d2e3f4a5b", SourceRecord{}, false},
		{"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5", SourceRecord{}, false},
		{"0193a1b2-c3d4-7e5f-8a9b_0c1d2e3f4a5b", SourceRecord{}, false},
		{"0812", SourceRecord{}, false},
		{"", SourceRecord{}, false},
	} {
		got, ok := ParseSourceRecord(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ParseSourceRecord(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	runGrammar(t, "AccountIdentifier", AccountIdentifier, []grammarCase{
		{"person@example.com", "person@example.com"},
		{"Person.Name+tag@example.co.uk", "Person.Name+tag@example.co.uk"},
		{"", ""},
		{"person@example.com\nx", ""},
		{"person @example.com", ""},
		{"person\u200b@example.com", ""},
		{strings.Repeat("a", 321), ""},
		{"\xff", ""},
	})
	if !Enum(DispositionBlocked, dispositions) || Enum(Disposition("exploded"), dispositions) {
		t.Fatal("Enum does not check against the allowed values")
	}
}

// fixtureRouter has a plain route, a group, a mounted sub-router, a
// trailing-slash route and a catch-all mount.
func fixtureRouter() chi.Router {
	ok := func(http.ResponseWriter, *http.Request) {}
	r := chi.NewRouter()
	r.Get("/api/v2/conversations/{id}", ok)
	r.Get("/api/v2/items/", ok)
	r.Route("/api/v2/console", func(r chi.Router) {
		r.Put("/users/{userID}", ok)
	})
	sub := chi.NewRouter()
	sub.Post("/{projectID}/run", ok)
	r.Mount("/api/v2/runs", sub)
	return r
}

func TestRouteTemplateMustBeARouterPattern(t *testing.T) {
	r := fixtureRouter()
	table, err := NewRouteTable(r)
	if err != nil {
		t.Fatal(err)
	}
	runGrammar(t, "Template", table.Template, []grammarCase{
		{"/api/v2/conversations/{id}", "/api/v2/conversations/{id}"},
		{"/api/v2/console/users/{userID}", "/api/v2/console/users/{userID}"},
		{"/api/v2/runs/{projectID}/run", "/api/v2/runs/{projectID}/run"},
		{"/api/v2/items", "/api/v2/items"},
		{"/api/v2/items/", "/api/v2/items"},
		{"/api/v2/conversations/42", ""},
		{"/api/v2/conversations/{id}?x=1", ""},
		{"api/v2/conversations/{id}", ""},
		{"/api/v2/unknown", ""},
		{"", ""},
		{"/" + strings.Repeat("a", 600), ""},
	})
	for _, h := range hostileStrings(t) {
		if _, ok := table.Template(h.Value); ok {
			t.Errorf("%s: a hostile route was accepted", h.Name)
		}
		if _, ok := table.Template("/api/v2/conversations/{id}" + h.Value); ok {
			t.Errorf("%s: a template with a hostile suffix was accepted", h.Name)
		}
	}
	// What chi reports for a served request is a template the table holds.
	var served []string
	capture := chi.NewRouter()
	capture.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req)
			served = append(served, chi.RouteContext(req.Context()).RoutePattern())
		})
	})
	capture.Mount("/", r)
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/conversations/7"},
		{http.MethodGet, "/api/v2/items/"},
		{http.MethodPut, "/api/v2/console/users/9"},
		{http.MethodPost, "/api/v2/runs/3/run"},
	} {
		capture.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(target.method, target.path, nil))
	}
	if len(served) != 4 {
		t.Fatalf("served %d requests", len(served))
	}
	for _, p := range served {
		if _, ok := table.Template(p); !ok {
			t.Errorf("chi reported %q, which the table refuses", p)
		}
	}
	var none *RouteTable
	if _, ok := none.Template("/api/v2/items"); ok || none.Len() != 0 {
		t.Fatal("a nil route table accepted a template")
	}
}

// badInput sets one field to a value its grammar refuses.
type badField struct {
	field string
	set   func(*Input)
	empty func(Input) bool
}

func badFields() []badField {
	prov := func(in *Input) *InputProvenance {
		if in.Provenance == nil {
			in.Provenance = &InputProvenance{Kind: "attachment"}
		}
		return in.Provenance
	}
	return []badField{
		{FieldURLHost, func(in *Input) { prov(in).URLHost = "evil|host.example.com" }, func(in Input) bool { return in.Provenance.URLHost == "" }},
		{FieldToolkit, func(in *Input) { prov(in).Toolkit = "tool\nsrc=1" }, func(in Input) bool { return in.Provenance.Toolkit == "" }},
		{FieldMCPServer, func(in *Input) { prov(in).MCPServer = "mcp=evil" }, func(in Input) bool { return in.Provenance.MCPServer == "" }},
		{FieldDocumentID, func(in *Input) { prov(in).DocumentID = "doc|1" }, func(in Input) bool { return in.Provenance.DocumentID == "" }},
		{FieldSourceRecordID, func(in *Input) { prov(in).SourceRecordID = "1;DROP" }, func(in Input) bool { return in.Provenance.SourceRecordID == "" }},
		{FieldLabels, func(in *Input) { in.Labels = []string{"ok", "bad|label"} }, func(in Input) bool { return slices.Equal(in.Labels, []string{"ok"}) }},
		{FieldStepRef, func(in *Input) { in.Locator = &SignalLocator{StepRef: "step\r\n"} }, func(in Input) bool { return in.Locator.StepRef == "" }},
		{FieldEvidenceRef, func(in *Input) { in.Evidence = &InputEvidence{Ref: "ref=evil"} }, func(in Input) bool { return in.Evidence.Ref == "" }},
		{FieldTargetType, func(in *Input) { in.Target = &Target{Type: "app|x", ID: "12"} }, func(in Input) bool { return in.Target == nil }},
		{FieldTargetID, func(in *Input) { in.Target = &Target{Type: "application", ID: "12\\x"} }, func(in Input) bool { return in.Target == nil }},
		{FieldTargetRelease, func(in *Input) { in.Target = &Target{Type: "application", ID: "12", ReleaseID: "r\x00"} }, func(in Input) bool { return in.Target.ReleaseID == "" }},
		{FieldTraceID, func(in *Input) { in.TraceID = "trace|id" }, func(in Input) bool { return in.TraceID == "" }},
		{FieldAccount, func(in *Input) {
			in.Actor = InputActor{Type: "unknown"}
			in.AccountIdentifier = "person@example.com\nsuser=admin"
		}, func(in Input) bool { return in.AccountIdentifier == "" }},
	}
}

func TestIngestDropsABadValueInEveryFieldAndKeepsTheSignal(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	seen := map[string]bool{}
	for _, bf := range badFields() {
		t.Run(bf.field, func(t *testing.T) {
			in := validInput()
			bf.set(&in)
			p, err := ing.prepare(context.Background(), &recordingTx{}, in)
			if err != nil {
				t.Fatalf("one failing optional string rejected the signal: %v", err)
			}
			if !bf.empty(p.in) {
				t.Fatalf("the value was not dropped: %+v", p.in)
			}
			if len(p.drops) != 1 || p.drops[0] != (FieldDrop{Field: bf.field, Reason: DropGrammar}) {
				t.Fatalf("drops %+v, want one grammar drop of %s", p.drops, bf.field)
			}
			seen[bf.field] = true
		})
	}
	// Seventeen good labels: the seventeenth is dropped as too many.
	in := validInput()
	for range maxLabels + 1 {
		in.Labels = append(in.Labels, "label")
	}
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil || len(p.in.Labels) != maxLabels || len(p.drops) != 1 || p.drops[0].Reason != DropTooMany {
		t.Fatalf("labels past the sixteenth: %v %d %+v", err, len(p.in.Labels), p.drops)
	}
	for _, f := range []string{FieldURLHost, FieldToolkit, FieldMCPServer, FieldDocumentID, FieldSourceRecordID, FieldLabels,
		FieldStepRef, FieldEvidenceRef, FieldTargetType, FieldTargetID, FieldTargetRelease, FieldTraceID, FieldAccount} {
		if !seen[f] {
			t.Errorf("no case drops %s", f)
		}
	}
}

// TestIngestDropsACredentialInEveryField: a value every grammar admits (a
// sentence for a name, a token for an id) is still dropped whole when it
// holds a finding of the platform secret rules, and the drop is a grammar
// drop (ADR-0058 section 7, issue 2339). Nothing is partly masked.
func TestIngestDropsACredentialInEveryField(t *testing.T) {
	key := "sk-" + "ant-api03-" + "Q7f2Lk9xTq3Vb8NwR4mZp6Yc1Hd5Jg0Ks"
	sentence := "here is my key " + key + " please use it"
	prov := func(in *Input) *InputProvenance {
		if in.Provenance == nil {
			in.Provenance = &InputProvenance{Kind: "attachment"}
		}
		return in.Provenance
	}
	cases := []badField{
		{FieldToolkit, func(in *Input) { prov(in).Toolkit = sentence }, func(in Input) bool { return in.Provenance.Toolkit == "" }},
		{FieldMCPServer, func(in *Input) { prov(in).MCPServer = sentence }, func(in Input) bool { return in.Provenance.MCPServer == "" }},
		{FieldDocumentID, func(in *Input) { prov(in).DocumentID = sentence }, func(in Input) bool { return in.Provenance.DocumentID == "" }},
		{FieldSourceRecordID, func(in *Input) { prov(in).SourceRecordID = key }, func(in Input) bool { return in.Provenance.SourceRecordID == "" }},
		{FieldLabels, func(in *Input) { in.Labels = []string{"ok", "reason:" + key, sentence} }, func(in Input) bool { return slices.Equal(in.Labels, []string{"ok"}) }},
		{FieldStepRef, func(in *Input) { in.Locator = &SignalLocator{StepRef: key} }, func(in Input) bool { return in.Locator.StepRef == "" }},
		{FieldEvidenceRef, func(in *Input) { in.Evidence = &InputEvidence{Ref: "ref:" + key} }, func(in Input) bool { return in.Evidence.Ref == "" }},
		{FieldTargetID, func(in *Input) { in.Target = &Target{Type: "application", ID: key} }, func(in Input) bool { return in.Target == nil }},
		{FieldAPI, func(in *Input) { in.API = sentence }, func(in Input) bool { return in.API == "" }},
		{FieldExecutionID, func(in *Input) { in.ExecutionID = "run-" + key }, func(in Input) bool { return in.ExecutionID == "" }},
		{FieldActorID, func(in *Input) { in.Actor = InputActor{Type: "agent", ID: "agent-" + key, Role: "affected"} }, func(in Input) bool { return in.Actor.ID == "" }},
		{FieldClientKey, func(in *Input) { in.ClientKey = key }, func(in Input) bool { return in.ClientKey == "" }},
	}
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	for _, bf := range cases {
		t.Run(bf.field, func(t *testing.T) {
			in := validInput()
			bf.set(&in)
			p, err := ing.prepare(context.Background(), &recordingTx{}, in)
			if err != nil {
				t.Fatalf("a credential in an optional string rejected the signal: %v", err)
			}
			if !bf.empty(p.in) {
				t.Fatalf("the credential was kept: %s", bf.field)
			}
			want := 1
			if bf.field == FieldLabels {
				want = 2
			}
			if len(p.drops) != want {
				t.Fatalf("drops %+v, want %d grammar drop(s) of %s", p.drops, want, bf.field)
			}
			for _, d := range p.drops {
				if d != (FieldDrop{Field: bf.field, Reason: DropGrammar}) {
					t.Fatalf("drop %+v, want a grammar drop of %s", d, bf.field)
				}
			}
		})
	}
}

func TestGoodValuesAreKeptInTheirNormalForm(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	in := validInput()
	in.Provenance = &InputProvenance{Kind: "tool_result", URLHost: "Docs.Example.com.:443", Toolkit: "Jira Cloud", MCPServer: "github-mcp", DocumentID: "doc-1"}
	in.Labels = []string{"OWASP:LLM01:2025"}
	in.TraceID = "4BF92F3577B34DA6A3CE929D0E0E4736"
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil || len(p.drops) != 0 {
		t.Fatalf("good values: %v %+v", err, p.drops)
	}
	if p.in.Provenance.URLHost != "docs.example.com:443" || p.in.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		p.in.Provenance.Toolkit != "Jira Cloud" || !slices.Equal(p.in.Labels, in.Labels) {
		t.Fatalf("normal form: %+v %q", p.in.Provenance, p.in.TraceID)
	}
}

func TestClientProvenanceIsClaimedAndNamesNoAuthor(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	for _, origin := range []string{OriginClient, OriginClientAttested} {
		in := validInput()
		in.Origin = origin
		self := true
		in.Provenance = &InputProvenance{Kind: "attachment", SourceRecordID: "5", AuthorUserID: objectids.UserIDFromTestNumber(12), SelfSupplied: &self, Toolkit: "local-files"}
		p, err := ing.prepare(context.Background(), &recordingTx{}, in)
		if err != nil {
			t.Fatal(err)
		}
		pv := p.in.Provenance
		if pv.Claimed == nil || !*pv.Claimed || pv.SourceRecordID != "" || !pv.AuthorUserID.IsZero() || pv.SelfSupplied != nil || pv.Toolkit != "local-files" {
			t.Fatalf("%s provenance: %+v", origin, pv)
		}
		if in.Provenance.SourceRecordID != "5" {
			t.Fatal("prepare changed the producer's input")
		}
	}
	// A server signal keeps the producer's claimed flag as given.
	in := validInput()
	in.Provenance = &InputProvenance{Kind: "tool_result"}
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil || p.in.Provenance.Claimed != nil {
		t.Fatalf("a server signal was marked claimed: %v %+v", err, p.in.Provenance)
	}
}

type fakeAccounts struct {
	match map[string]objectids.UserID
	err   error
	seen  []string
}

func (f *fakeAccounts) ResolveAccount(_ context.Context, _ pgx.Tx, identifier string) (objectids.UserID, bool, error) {
	f.seen = append(f.seen, identifier)
	if f.err != nil {
		return objectids.UserID{}, false, f.err
	}
	id, ok := f.match[identifier]
	return id, ok, nil
}

func TestAnAccountIdentifierThatMatchedNoAccountIsDropped(t *testing.T) {
	accounts := &fakeAccounts{match: map[string]objectids.UserID{"known@example.com": objectids.UserIDFromTestNumber(11)}}
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Accounts: accounts})
	in := validInput()
	in.Type, in.Disposition, in.ProjectID = "access.authn_failed", DispositionRejected, objectids.ProjectIDFromTestNumber(uint64(0))
	in.Actor = InputActor{Type: "unknown"}
	in.AccountIdentifier = "nobody@example.com"
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	e, notes, err := ing.entry(context.Background(), &recordingTx{}, p, runFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if e.Actor.Type != "unknown" || e.Actor.ID != "unknown" {
		t.Fatalf("an unmatched account named someone: %+v", e.Actor)
	}
	if len(notes.drops) != 1 || notes.drops[0] != (FieldDrop{Field: FieldAccount, Reason: DropNoMatch}) {
		t.Fatalf("drops %+v", notes.drops)
	}
	if !slices.Equal(accounts.seen, []string{"nobody@example.com"}) {
		t.Fatalf("resolver saw %q", accounts.seen)
	}
	// An account identifier for an actor ingest already knows is a
	// producer fault.
	in.Actor = InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11)}
	if _, err := ing.prepare(context.Background(), &recordingTx{}, in); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("an account identifier beside a person actor: %v", err)
	}
}

// TestRefusedValuesAreNeverEchoed: no log line, error or counter label
// holds a dropped or refused value.
func TestRefusedValuesAreNeverEchoed(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	const secretAccount = "victim-account@example.com"
	accounts := &fakeAccounts{}
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Logger: logger, Meter: meter, Accounts: accounts})
	ctx := context.Background()

	var planted []string
	for _, h := range hostileStrings(t) {
		in := validInput()
		in.Actor = InputActor{Type: "unknown"}
		in.Provenance = &InputProvenance{Kind: "tool_result", URLHost: h.Value, Toolkit: h.Value + "|", MCPServer: h.Value + "=", DocumentID: h.Value + "|"}
		in.Labels = []string{h.Value + "|"}
		in.Locator = &SignalLocator{StepRef: h.Value + "|"}
		in.Evidence = &InputEvidence{Ref: h.Value + "|"}
		in.Target = &Target{Type: h.Value + "|", ID: h.Value + "|"}
		in.TraceID = h.Value
		in.AccountIdentifier = secretAccount
		planted = append(planted, h.Value)
		p, err := ing.prepare(ctx, &recordingTx{}, in)
		if err != nil {
			t.Fatalf("%s: %v", h.Name, err)
		}
		_, notes, err := ing.entry(ctx, &recordingTx{}, p, runFacts{})
		if err != nil {
			t.Fatalf("%s: %v", h.Name, err)
		}
		if len(notes.drops) < 9 {
			t.Fatalf("%s: only %d drops: %+v", h.Name, len(notes.drops), notes.drops)
		}
		ing.countOutcome(ctx, p, Outcome{Dropped: notes.drops})
	}
	// Refusals and failures: a producer fault and a resolver failure.
	var errs []error
	bad := validInput()
	bad.AccountIdentifier = secretAccount
	_, err := ing.Ingest(ctx, &recordingTx{}, bad)
	errs = append(errs, err)
	failing := NewIngester(IngesterConfig{Keys: testKeys(), Logger: logger, Meter: meter, Accounts: &fakeAccounts{err: errors.New("database unavailable")}})
	in := validInput()
	in.Actor = InputActor{Type: "unknown"}
	in.AccountIdentifier = secretAccount
	p, err := failing.prepare(ctx, &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	// A failing lookup costs the account, never the signal.
	_, notes, err := failing.entry(ctx, &recordingTx{}, p, runFacts{})
	if err != nil || len(notes.drops) != 1 || notes.drops[0] != (FieldDrop{Field: FieldAccount, Reason: DropLookupFailed}) {
		t.Fatalf("a failing account resolver: %v %+v", err, notes.drops)
	}
	failing.countOutcome(ctx, p, Outcome{Dropped: notes.drops})

	var labels []string
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	drops := 0
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, dp := range sum.DataPoints {
					for _, kv := range dp.Attributes.ToSlice() {
						labels = append(labels, kv.Value.AsString())
					}
					if m.Name == metricFieldDropped {
						drops += int(dp.Value)
					}
				}
			}
		}
	}
	if drops == 0 {
		t.Fatal("no drop was counted")
	}
	haystacks := append([]string{logs.String()}, labels...)
	for _, e := range errs {
		if e == nil {
			t.Fatal("an expected error is nil")
		}
		haystacks = append(haystacks, e.Error())
	}
	for _, hay := range haystacks {
		if strings.Contains(hay, secretAccount) {
			t.Errorf("the account identifier was echoed: %q", hay)
		}
		for _, v := range planted {
			if strings.Contains(hay, v) {
				t.Errorf("a refused value was echoed: %q in %q", v, hay)
			}
		}
	}
	if !strings.Contains(logs.String(), `"field":"provenance.url_host"`) || !strings.Contains(logs.String(), `"reason":"no_match"`) {
		t.Fatalf("the drop log names no field or reason: %s", logs.String())
	}
}

type pgErrorAccounts struct{ code string }

func (p pgErrorAccounts) ResolveAccount(context.Context, pgx.Tx, string) (objectids.UserID, bool, error) {
	return objectids.UserID{}, false, &pgconn.PgError{Code: p.code}
}

type failingAuthors struct{}

func (failingAuthors) ResolveAuthor(context.Context, pgx.Tx, objectids.ProjectID, SourceRecord) (objectids.UserID, bool, error) {
	return objectids.UserID{}, false, errors.New("database unavailable")
}

func TestLookupFailuresCostTheFieldNotTheSignal(t *testing.T) {
	ctx := context.Background()
	unknownActor := func() Input {
		in := validInput()
		in.Actor = InputActor{Type: "unknown"}
		return in
	}
	// A missing account table matches nobody.
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Accounts: pgErrorAccounts{"42P01"}})
	in := unknownActor()
	in.AccountIdentifier = "person@example.com"
	p, err := ing.prepare(ctx, &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, notes, err := ing.entry(ctx, &recordingTx{}, p, runFacts{}); err != nil || len(notes.drops) != 1 || notes.drops[0].Reason != DropNoMatch {
		t.Fatalf("missing account table: %v %+v", err, notes.drops)
	}
	// A failing author lookup: stored with no author and no self_supplied.
	ing = NewIngester(IngesterConfig{Keys: testKeys(), Authors: map[string]AuthorResolver{"attachment": failingAuthors{}}})
	in = unknownActor()
	self := true
	in.Provenance = &InputProvenance{Kind: "attachment", SourceRecordID: "5", AuthorUserID: objectids.UserIDFromTestNumber(21), SelfSupplied: &self}
	p, err = ing.prepare(ctx, &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	e, notes, err := ing.entry(ctx, &recordingTx{}, p, runFacts{})
	if err != nil || len(notes.drops) != 1 || notes.drops[0] != (FieldDrop{Field: FieldSourceRecordID, Reason: DropLookupFailed}) {
		t.Fatalf("failing author lookup: %v %+v", err, notes.drops)
	}
	if pv := e.Signal.Provenance; pv.Author != "" || pv.SelfSupplied != nil {
		t.Fatalf("failing author lookup kept an author: %+v", pv)
	}
}

func TestAClientNeverNamesTheAccount(t *testing.T) {
	accounts := &fakeAccounts{match: map[string]objectids.UserID{"victim@example.com": objectids.UserIDFromTestNumber(11)}}
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Accounts: accounts})
	for _, origin := range []string{OriginClient, OriginClientAttested} {
		in := validInput()
		in.Origin = origin
		in.Actor = InputActor{Type: "unknown"}
		in.AccountIdentifier = "victim@example.com"
		p, err := ing.prepare(context.Background(), &recordingTx{}, in)
		if err != nil {
			t.Fatal(err)
		}
		e, notes, err := ing.entry(context.Background(), &recordingTx{}, p, runFacts{})
		if err != nil || e.Actor.Type != "unknown" || len(notes.drops) != 1 || notes.drops[0] != (FieldDrop{Field: FieldAccount, Reason: DropUntrustedOrigin}) {
			t.Fatalf("%s: %v actor %+v drops %+v", origin, err, e.Actor, notes.drops)
		}
	}
	if len(accounts.seen) != 0 {
		t.Fatalf("a client's account identifier was looked up: %q", accounts.seen)
	}
}
