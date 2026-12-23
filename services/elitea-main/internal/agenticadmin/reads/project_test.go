package reads

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const probeSchema = `{"type":"object","properties":{
 "rows":{"type":"array","items":{"type":"object","properties":{
   "id":{"type":"integer"},
   "name":{"type":"string"},
   "email":{"type":"string","x-personal":"email"},
   "last_ip":{"type":"string","x-personal":"ip"},
   "description":{"type":"string"},
   "tags":{"type":"array","items":{"type":"string"}},
   "owner":{"type":"object","properties":{"id":{"type":"integer"},"contact_email":{"type":"string","x-personal":"email"},"note":{"type":"string"}}},
   "settings":{"type":"array","x-map":true,"items":{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"}}}}
 }}},
 "total":{"type":"integer"},
 "next_cursor":{"type":"string"}}}`

func probeView(t *testing.T, personal bool, style string) *View {
	t.Helper()
	n, err := parseSchema(json.RawMessage(probeSchema))
	if err != nil {
		t.Fatal(err)
	}
	paging := Paging{Style: style, Items: "rows", Total: "total", Next: "next_cursor", Max: 50}
	return &View{Name: "probe", Tool: "t", PersonalData: &personal, node: n, Paging: paging}
}

// Seeded values the answer must never hold unless asked for.
const (
	seedEmail  = "jane.doe@seed-example.test"
	seedEmail2 = "ops+alerts@corp.seed-example.test"
	seedIPv4   = "203.0.113.77"
	seedIPv6   = "2001:db8:85a3::8a2e:370:7334"
)

func probeBody() []byte {
	return []byte(fmt.Sprintf(`{"rows":[{
	  "id": 1, "name": "Jane", "email": %q, "last_ip": %q,
	  "description": "Contact %s or %s from %s and %s, thanks",
	  "tags": ["a", "mail %s"],
	  "owner": {"id": 9, "contact_email": %q, "note": "ping %s at %s"},
	  "settings": {"zeta": "z %s", "alpha": "a"},
	  "secret_token": "should-not-appear", "undeclared": {"deep": "%s"}
	}], "total": 1, "unlisted": %q}`,
		seedEmail, seedIPv4, seedEmail, seedEmail2, seedIPv4, seedIPv6, seedEmail2,
		seedEmail, seedEmail2, seedIPv4, seedIPv6, seedEmail, seedEmail))
}

func encode(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// Decision 7: no e-mail address and no IP address in the WHOLE answer by
// default, nested objects, free text and undeclared fields included. The test
// searches the raw encoded answer for each seeded value.
func TestNoEmailOrIPInTheWholeAnswerByDefault(t *testing.T) {
	for _, personal := range []bool{true, false} {
		view := probeView(t, personal, PagingOffset)
		answer, err := view.Project(probeBody(), Page{Limit: 25}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		raw := encode(t, answer.Data)
		for _, seed := range []string{seedEmail, seedEmail2, seedIPv4, seedIPv6, "seed-example", "203.0.113", "2001:db8", "@"} {
			if strings.Contains(raw, seed) {
				t.Fatalf("personal=%v: the answer holds %q: %s", personal, seed, raw)
			}
		}
		for _, field := range []string{`"email"`, `"last_ip"`, `"contact_email"`, "secret_token", "undeclared", "unlisted"} {
			if strings.Contains(raw, field) {
				t.Fatalf("personal=%v: the answer holds %s: %s", personal, field, raw)
			}
		}
		if !strings.Contains(raw, RemovedEmail) || !strings.Contains(raw, RemovedIP) {
			t.Fatalf("the free text does not say what was removed: %s", raw)
		}
		if !strings.Contains(raw, `"name":"Jane"`) {
			t.Fatalf("the display name is gone: %s", raw)
		}
	}
}

// Asking for e-mail returns the e-mail fields and nothing more: IP addresses
// stay out, and an address in free text stays out.
func TestIncludeEmailReturnsOnlyTheEmailFields(t *testing.T) {
	view := probeView(t, true, PagingOffset)
	answer, err := view.Project(probeBody(), Page{Limit: 25}, Options{Include: []string{IncludeEmail}})
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(t, answer.Data)
	if !strings.Contains(raw, `"email":"`+seedEmail+`"`) || !strings.Contains(raw, `"contact_email":"`+seedEmail+`"`) {
		t.Fatalf("the e-mail fields are missing: %s", raw)
	}
	for _, seed := range []string{seedIPv4, seedIPv6, seedEmail2, "last_ip"} {
		if strings.Contains(raw, seed) {
			t.Fatalf("the answer holds %q: %s", seed, raw)
		}
	}
	if strings.Count(raw, seedEmail) != 2 {
		t.Fatalf("an address of the free text was kept: %s", raw)
	}
	answer, _ = view.Project(probeBody(), Page{Limit: 25}, Options{Include: []string{IncludeIP}})
	raw = encode(t, answer.Data)
	if !strings.Contains(raw, `"last_ip":"`+seedIPv4+`"`) || strings.Contains(raw, seedEmail) || strings.Contains(raw, "@") {
		t.Fatalf("ip only: %s", raw)
	}
}

// A view that is not a personal data view ignores a request for personal fields.
func TestIncludeHasNoEffectOnAViewThatIsNotPersonalData(t *testing.T) {
	view := probeView(t, false, PagingOffset)
	answer, err := view.Project(probeBody(), Page{Limit: 25}, Options{Include: []string{IncludeEmail, IncludeIP}})
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(t, answer.Data)
	if strings.Contains(raw, seedEmail) || strings.Contains(raw, seedIPv4) {
		t.Fatalf("personal data of a view that is not one: %s", raw)
	}
}

// User-controlled text only in string fields: a map of the answer becomes
// sorted entries, so no key is text of a person.
func TestMapKeysAreValuesNotKeys(t *testing.T) {
	view := probeView(t, false, PagingNone)
	body := []byte(`{"rows":[{"id":1,"settings":{"b":"1","a":"2","<script>":"x"}}]}`)
	answer, err := view.Project(body, Page{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(t, answer.Data)
	want := `"settings":[{"key":"\u003cscript\u003e","value":"x"},{"key":"a","value":"2"},{"key":"b","value":"1"}]`
	if !strings.Contains(raw, want) {
		t.Fatalf("got %s", raw)
	}
}

func TestStringsAreCappedCleanedAndCredentialsRemoved(t *testing.T) {
	view := probeView(t, false, PagingNone)
	long := strings.Repeat("é", MaxStringRunes+50)
	body, _ := json.Marshal(map[string]any{"rows": []any{map[string]any{
		"name": long, "description": "line one\nline\ttwo\x00\x1b[31m end",
		"tags": []string{"ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
	}}})
	answer, err := view.Project(body, Page{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	row := answer.Data.(map[string]any)["rows"].([]any)[0].(map[string]any)
	if got := []rune(row["name"].(string)); len(got) != MaxStringRunes+1 || got[len(got)-1] != '…' {
		t.Fatalf("name has %d runes", len(got))
	}
	if description := row["description"].(string); strings.ContainsAny(description, "\n\t\x00\x1b") {
		t.Fatalf("description = %q", description)
	}
	if tag := row["tags"].([]any)[0].(string); !strings.Contains(tag, "removed") {
		t.Fatalf("a credential-shaped value stayed: %q", tag)
	}
	if !answer.Truncated {
		t.Fatal("a cut string is a truncated answer")
	}
}

func TestFieldsOfTheWrongTypeAreDropped(t *testing.T) {
	view := probeView(t, false, PagingNone)
	body := []byte(`{"rows":[{"id":"not a number","name":{"nested":"x"},"description":5,"tags":"x"}]}`)
	answer, err := view.Project(body, Page{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if raw := encode(t, answer.Data); raw != `{"rows":[{}]}` {
		t.Fatalf("got %s", raw)
	}
	if _, err := view.Project([]byte(`["not","an","object"]`), Page{}, Options{}); err == nil {
		t.Fatal("an answer of another shape is an error")
	}
	if _, err := view.Project([]byte(`<html>`), Page{}, Options{}); err == nil {
		t.Fatal("a body that is not JSON is an error")
	}
}

// A bounded size, a clear marker and paging.
func TestAnswersAreBoundedAndSayTheyWereCut(t *testing.T) {
	view := probeView(t, false, PagingOffset)
	var rows []map[string]any
	for i := range 150 {
		rows = append(rows, map[string]any{"id": i, "description": strings.Repeat("x", 380)})
	}
	body, _ := json.Marshal(map[string]any{"rows": rows, "total": 400})
	answer, err := view.Project(body, Page{Limit: 150, Offset: 100}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if size := len(encode(t, answer.Data)); size > MaxAnswerBytes {
		t.Fatalf("%d bytes", size)
	}
	if !answer.Truncated || answer.Items == 0 || answer.Items >= 150 {
		t.Fatalf("truncated=%v items=%d", answer.Truncated, answer.Items)
	}
	if want := fmt.Sprint(100 + answer.Items); answer.NextCursor != want {
		t.Fatalf("next cursor %q, want %q", answer.NextCursor, want)
	}
	// The same body twice cuts the same way.
	again, _ := view.Project(body, Page{Limit: 150, Offset: 100}, Options{})
	if encode(t, again.Data) != encode(t, answer.Data) {
		t.Fatal("the cut is not deterministic")
	}
	// No more rows: no cursor.
	last, _ := view.Project([]byte(`{"rows":[{"id":1}],"total":1}`), Page{Limit: 25}, Options{})
	if last.NextCursor != "" || last.Truncated {
		t.Fatalf("last page: %+v", last)
	}
	// A full page with more behind it.
	body, _ = json.Marshal(map[string]any{"rows": rows[:25], "total": 400})
	more, _ := view.Project(body, Page{Limit: 25, Offset: 25}, Options{})
	if more.NextCursor != "50" {
		t.Fatalf("cursor = %q", more.NextCursor)
	}
}

func TestACursorViewPassesOnTheRoutesCursorOnlyWhenItIsSafe(t *testing.T) {
	view := probeView(t, false, PagingCursor)
	answer, _ := view.Project([]byte(`{"rows":[{"id":1}],"next_cursor":"MTc2NTA5NDU2NDExODMwMC40MTI"}`), Page{Limit: 25}, Options{})
	if answer.NextCursor != "MTc2NTA5NDU2NDExODMwMC40MTI" {
		t.Fatalf("cursor = %q", answer.NextCursor)
	}
	answer, _ = view.Project([]byte(`{"rows":[{"id":1}],"next_cursor":"a b<c>"}`), Page{Limit: 25}, Options{})
	if answer.NextCursor != "" {
		t.Fatalf("an unsafe cursor was passed on: %q", answer.NextCursor)
	}
}

func TestScrubPersonalFindsAddressesAndLeavesTimes(t *testing.T) {
	for input, want := range map[string]string{
		"mail a@b.example now":                    "mail [email removed] now",
		"from 10.0.0.1:8080 and ::1 ok":           "from [ip removed]:8080 and [ip removed] ok",
		"at 2026-12-22T10:20:30Z took 12:30:45":   "at 2026-12-22T10:20:30Z took 12:30:45",
		"version 1.2.3 build 999.999.999.999":     "version 1.2.3 build 999.999.999.999",
		"fe80::1%eth0 and 2001:db8::ff00:42:8329": "[ip removed]%eth0 and [ip removed]",
	} {
		if got := ScrubPersonal(input, false, ""); got != want {
			t.Errorf("ScrubPersonal(%q) = %q, want %q", input, got, want)
		}
	}
}

// The scrub and the credential check run on the whole value, before the cut to
// the length cap: a cut must not leave half an address.
func TestAnAddressAcrossTheCapIsRemovedWhole(t *testing.T) {
	p := &projector{allow: map[string]bool{}}
	text := strings.Repeat("a", MaxStringRunes-5) + " jane.doe@example.com tail"
	got := p.text(text, "")
	if strings.Contains(got, "jane") || strings.Contains(got, "@") || strings.Contains(got, "exa") {
		t.Fatalf("got %q", got[len(got)-30:])
	}
}

func TestScrubTakesWideFormsOfAddresses(t *testing.T) {
	for _, in := range []string{"jörg@müller.example", "192.168.001.010"} {
		out := ScrubPersonal("x "+in+" y", false, "")
		if strings.Contains(out, "rg@") || strings.Contains(out, "192") || strings.Contains(out, "@") {
			t.Errorf("%q -> %q", in, out)
		}
	}
}
