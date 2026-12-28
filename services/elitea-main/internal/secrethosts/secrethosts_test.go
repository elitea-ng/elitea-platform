package secrethosts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

type vectors struct {
	Entries []struct {
		In    string `json:"in"`
		Out   string `json:"out"`
		Error bool   `json:"error"`
	} `json:"entries"`
	Matches []struct {
		List    []string `json:"list"`
		URL     string   `json:"url"`
		Allowed bool     `json:"allowed"`
	} `json:"matches"`
}

func loadVectors(t *testing.T) vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The same file is read by the web client's matcher test, so the form warning
// and the server agree.
func TestEntryVectors(t *testing.T) {
	for _, c := range loadVectors(t).Entries {
		got, err := NormalizeEntry(c.In)
		if c.Error {
			if err == nil {
				t.Errorf("%q: want an error, got %q", c.In, got)
			}
			continue
		}
		if err != nil || got != c.Out {
			t.Errorf("%q: got %q, %v; want %q", c.In, got, err, c.Out)
		}
	}
}

func TestMatchVectors(t *testing.T) {
	for _, c := range loadVectors(t).Matches {
		if got := Allows(c.List, c.URL); got != c.Allowed {
			t.Errorf("%v %q: got %v, want %v", c.List, c.URL, got, c.Allowed)
		}
	}
}

func TestNormalizeListBoundsAndDedupes(t *testing.T) {
	got, err := NormalizeList([]string{"A.example.com", "a.example.com.", "b.example.com"})
	if err != nil || !reflect.DeepEqual(got, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	many := make([]string, MaxEntries+1)
	for i := range many {
		many[i] = "h.example.com"
	}
	if _, err := NormalizeList(many); err == nil {
		t.Fatal("a list over the bound must be refused")
	}
	if empty, err := NormalizeList(nil); err != nil || len(empty) != 0 {
		t.Fatalf("an empty list is no binding: %v, %v", empty, err)
	}
}

func TestCheckNamesSecretAndHost(t *testing.T) {
	list := []string{"api.example.com"}
	if err := Check("TOKEN", list, []string{"https://api.example.com/x"}); err != nil {
		t.Fatalf("a listed host works: %v", err)
	}
	var refusal *Refusal
	err := Check("TOKEN", list, []string{"https://api.example.com/x", "https://other.example/"})
	if !errors.As(err, &refusal) || refusal.Kind != KindNotListed || refusal.Host != "other.example" || refusal.Secret != "TOKEN" {
		t.Fatalf("want a refusal naming TOKEN and other.example, got %v", err)
	}
	if err := Check("TOKEN", list, nil); !errors.As(err, &refusal) || refusal.Kind != KindNoDestination {
		t.Fatalf("no destination must refuse, got %v", err)
	}
}

func TestDestinationsInReadsAddressesNotText(t *testing.T) {
	doc := map[string]any{
		"url":         "https://a.example.com/mcp",
		"description": "see https://docs.example.com for help",
		"headers":     map[string]any{"Referer": "https://ignored.example/"},
		"nested":      map[string]any{"token_url": "auth.example.com/token", "note": "https://b.example.com"},
		"list":        []any{map[string]any{"base_url": "https://c.example.com"}},
		"unexpanded":  "https://{{secret.HOST}}/",
	}
	want := []string{"https://b.example.com", "https://c.example.com", "https://auth.example.com/token", "https://a.example.com/mcp"}
	got := DestinationsIn(doc)
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing %q in %v", w, got)
		}
	}
}

func TestContextCarriesDestinations(t *testing.T) {
	ctx := WithDestinations(context.Background(), "https://a.example.com")
	ctx = WithDestinations(ctx, "https://b.example.com")
	if got := DestinationsFrom(ctx); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if DestinationsFrom(context.Background()) != nil {
		t.Fatal("a bare context carries none")
	}
}

func TestCheckCoversAFixedWildcard(t *testing.T) {
	if err := Check("K", []string{"*.googleapis.com"}, []string{"*.googleapis.com"}); err != nil {
		t.Fatalf("a covering entry works: %v", err)
	}
	if err := Check("K", []string{"a.googleapis.com"}, []string{"*.googleapis.com"}); err == nil {
		t.Fatal("one host does not cover a wildcard")
	}
}

func TestDeclare(t *testing.T) {
	hosts, kind := Declare("jira_configuration", map[string]any{"base_url": "https://acme.atlassian.net"})
	if kind != DeclHosts || len(hosts) != 3 {
		t.Fatalf("jira cloud names its host and the two Atlassian hosts: %v %v", hosts, kind)
	}
	if hosts, kind := Declare("github", map[string]any{}); kind != DeclHosts || len(hosts) != 1 || hosts[0] != "https://api.github.com" {
		t.Fatalf("github defaults to its API host: %v %v", hosts, kind)
	}
	if _, kind := Declare("openapi", map[string]any{"token_url": "https://t.example.com/x"}); kind != DeclNone {
		t.Fatalf("openapi with no base address names no destination: %v", kind)
	}
	if _, kind := Declare("jira", map[string]any{"base_url": "https://{{secret.H}}/"}); kind != DeclUnresolved {
		t.Fatalf("a field that holds a reference is unresolved: %v", kind)
	}
	if _, kind := Declare("memory", nil); kind != DeclNone {
		t.Fatalf("a type with no network destination: %v", kind)
	}
	if _, kind := Declare("no_such_type", nil); kind != DeclUnknown {
		t.Fatalf("an unknown type: %v", kind)
	}
	hosts, _ = Declare("sql", map[string]any{"host": "db.example.com", "port": float64(5432)})
	if len(hosts) != 1 || hosts[0] != "tcp://db.example.com:5432" {
		t.Fatalf("sql joins host and port: %v", hosts)
	}
}

// Every type the worker serves has a row: a new type without one fails here.
func TestEveryServedToolkitTypeIsClassified(t *testing.T) {
	raw, err := os.ReadFile("../runtimecomposition/current_rust_worker_toolkit_capability_snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Types []string `json:"supported_tool_types"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil || len(snapshot.Types) == 0 {
		t.Fatalf("snapshot: %v", err)
	}
	for _, typ := range snapshot.Types {
		if _, ok := lookupType(typ); !ok {
			t.Errorf("toolkit type %q has no destination declaration; add it to the table", typ)
		}
	}
}

func TestRefusalCodesAreRegistered(t *testing.T) {
	raw, err := os.ReadFile("../../../../libs/go/faults/registry/main.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []Kind{KindNotListed, KindNoDestination, KindListRequired, KindUnreadable} {
		code := string((&Refusal{Secret: "s", Host: "h", Kind: kind}).Code())
		if !strings.Contains(string(raw), `"code": "`+code+`"`) {
			t.Errorf("the code %s of %s is not in the registry", code, kind)
		}
	}
}
