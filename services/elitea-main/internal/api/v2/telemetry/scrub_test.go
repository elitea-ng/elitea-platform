package telemetry

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The client scrubber's case file (E9.2): one table both suites read, so a
// drift between the client rules and the server's shows here. The file is
// read, never copied.
const clientCasesPath = "../../../../../../libs/ts/client-core/test/scrub-cases.json"

type clientCase struct {
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Expected json.RawMessage `json:"expected"`
}

func readClientCases(t *testing.T) []clientCase {
	t.Helper()
	raw, err := os.ReadFile(clientCasesPath)
	if err != nil {
		t.Fatalf("read the client scrubber's cases: %v", err)
	}
	var doc struct {
		Cases []clientCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Cases) == 0 {
		t.Fatalf("parse the client scrubber's cases: %v", err)
	}
	return doc.Cases
}

// caseRoutes is the API route table the cases' request breadcrumbs name.
func caseRoutes() *RouteTable {
	return NewStaticRouteTable("/api/v2/chat/{conversationID}", "/api/v2/agents/{agentID}")
}

// asMap answers a report as the generic JSON the case file holds, without
// the server-only level.
func asMap(t *testing.T, report Report) map[string]any {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	delete(out, "level")
	return out
}

func rawMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestClientScrubbedReportsPassUnchanged: what the client scrubber produced
// for each case is a report the server keeps byte for byte, with nothing
// scrubbed or dropped again. A client rule that the server's port lacks, or
// a server rule stricter than the client's on clean text, fails here.
func TestClientScrubbedReportsPassUnchanged(t *testing.T) {
	for _, tc := range readClientCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			report, out, err := parseReport(tc.Expected, caseRoutes())
			if err != nil {
				t.Fatalf("the client's output is refused: %v", err)
			}
			if out.scrubbed != 0 || out.droppedTotal() != 0 {
				t.Fatalf("the server changed a client-scrubbed report: scrubbed %d, dropped %v", out.scrubbed, out.dropped)
			}
			if got, want := asMap(t, report), rawMap(t, tc.Expected); !reflect.DeepEqual(got, want) {
				t.Fatalf("server = %v\nclient = %v", got, want)
			}
		})
	}
}

// withoutRoutes removes the routes of a report map and its breadcrumbs, and
// answers them in order (top level first).
func withoutRoutes(report map[string]any) []any {
	routes := []any{report["route"]}
	delete(report, "route")
	crumbs, _ := report["breadcrumbs"].([]any)
	for _, crumb := range crumbs {
		if fields, ok := crumb.(map[string]any); ok {
			routes = append(routes, fields["route"])
			delete(fields, "route")
		}
	}
	return routes
}

// TestServerScrubsRawInputAsTheClientDoes: a raw case input that is a report
// (the four required strings) gives the client's expected output on the
// server too. Routes are the one place the server is stricter: it drops a
// route that is not a template where the client cuts it to one, so a route
// either matches the client's or is absent.
func TestServerScrubsRawInputAsTheClientDoes(t *testing.T) {
	ran := 0
	for _, tc := range readClientCases(t) {
		report, _, err := parseReport(tc.Input, caseRoutes())
		if err != nil {
			continue // the client fills in missing required fields; the server refuses them
		}
		ran++
		t.Run(tc.Name, func(t *testing.T) {
			got, want := asMap(t, report), rawMap(t, tc.Expected)
			gotRoutes, wantRoutes := withoutRoutes(got), withoutRoutes(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("server = %v\nclient = %v", got, want)
			}
			if len(gotRoutes) != len(wantRoutes) {
				t.Fatalf("routes: server %v, client %v", gotRoutes, wantRoutes)
			}
			for i := range gotRoutes {
				if gotRoutes[i] != nil && gotRoutes[i] != wantRoutes[i] {
					t.Fatalf("route %d: server %v, client %v", i, gotRoutes[i], wantRoutes[i])
				}
			}
		})
	}
	if ran == 0 {
		t.Fatal("no case input was a report: the comparison ran on nothing")
	}
}

// TestScrubTextRemovesAV2PersonalAccessToken: the whole token goes, its
// prefix and id included, also when a message cut it short (issue 2960).
func TestScrubTextRemovesAV2PersonalAccessToken(t *testing.T) {
	for text, want := range map[string]string{
		"elitea_pat_42_-q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2": markerToken,
		"x elitea_pat_7_Ab3 y": "x " + markerToken + " y",
	} {
		if got := scrubText(text); got != want {
			t.Errorf("scrubText(%q) = %q, want %q", text, got, want)
		}
	}
}

// TestScrubTextIsIdempotent: running the rules twice gives the same text.
func TestScrubTextIsIdempotent(t *testing.T) {
	for _, text := range []string{
		"at fn (/Users/alice/app.js:1:2) Authorization: Bearer abc and eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln",
		`C:\Users\dave\x https://u:p@h.example.com/a?b=c#d password="x y" 0123456789abcdefABCDEF0123456789xyz`,
	} {
		once := scrubText(text)
		if twice := scrubText(once); twice != once {
			t.Fatalf("scrubText is not idempotent:\nonce  %q\ntwice %q", once, twice)
		}
		if holdsSecret(once) {
			t.Fatalf("a scrubbed text still reads as a secret: %q", once)
		}
	}
}
