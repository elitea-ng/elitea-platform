package securitysignal

// The gateway wire type, version 1 (#2345, #2349): Main decodes the bytes of
// the shared case file into the ingest value, refuses what does not fit,
// and checks the signed event time against the stream's max_age.

import (
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type wireInput struct {
	EventID     string              `json:"event_id"`
	Type        string              `json:"type"`
	Disposition string              `json:"disposition"`
	Detector    *SignalDetector     `json:"detector"`
	Labels      []string            `json:"labels"`
	ProjectID   objectids.ProjectID `json:"project_id,omitzero"`
	Actor       struct {
		Type   string           `json:"type"`
		UserID objectids.UserID `json:"user_id,omitzero"`
		Role   string           `json:"role"`
	} `json:"actor"`
	Target      *Target        `json:"target"`
	ExecutionID string         `json:"execution_id"`
	Time        time.Time      `json:"time"`
	Origin      string         `json:"origin"`
	Locator     *SignalLocator `json:"locator"`
	Provenance  *struct {
		Kind           string `json:"kind"`
		Toolkit        string `json:"toolkit"`
		DocumentID     string `json:"document_id"`
		SourceRecordID string `json:"source_record_id"`
		Digest         string `json:"digest"`
		URLHost        string `json:"url_host"`
	} `json:"provenance"`
	// AuthorClaim is the self_supplied claim ingest verifies (E1.18b).
	AuthorClaim bool `json:"author_claim"`
	// NoticeReference is the refusal's support reference (E6.8).
	NoticeReference string `json:"notice_reference"`
}

func TestDecodeGatewaySignalMatchesTheSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/gateway-signal-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name    string    `json:"name"`
			Subject string    `json:"subject"`
			Body    string    `json:"body"`
			Input   wireInput `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			in, err := DecodeGatewaySignal(c.Subject, c.Input.EventID, []byte(c.Body))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			want := Input{
				EventID: c.Input.EventID, Type: c.Input.Type, Disposition: Disposition(c.Input.Disposition),
				Detector: c.Input.Detector, Labels: c.Input.Labels, ProjectID: c.Input.ProjectID,
				Actor:  InputActor{Type: c.Input.Actor.Type, UserID: c.Input.Actor.UserID, Role: c.Input.Actor.Role},
				Target: c.Input.Target, ExecutionID: c.Input.ExecutionID, Time: c.Input.Time,
				Origin: c.Input.Origin, Locator: c.Input.Locator,
				// The component label of the signal counter (E0.11a).
				producer:        "gateway",
				authorClaim:     c.Input.AuthorClaim,
				NoticeReference: c.Input.NoticeReference,
			}
			if c.Input.Type == gatewayTypeEgressHostRefused {
				want.SourceService = GatewaySourceService
			}
			if p := c.Input.Provenance; p != nil {
				want.Provenance = &InputProvenance{Kind: p.Kind, Toolkit: p.Toolkit, DocumentID: p.DocumentID,
					SourceRecordID: p.SourceRecordID, Digest: p.Digest, URLHost: p.URLHost}
			}
			if !reflect.DeepEqual(in, want) {
				t.Fatalf("decoded\n%+v\nwant\n%+v", in, want)
			}
			if GatewaySignalSubject(in.Type) != c.Subject {
				t.Fatalf("subject of %s = %s, want %s", in.Type, GatewaySignalSubject(in.Type), c.Subject)
			}
		})
	}
}

func TestDecodeGatewaySignalRefusals(t *testing.T) {
	const id = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	const subject = "gateway.security.signal.v1.content_provider_refusal"
	good := `{"v":1,"event_id":"` + id + `","type":"content.provider_refusal","disposition":"blocked","time":"2026-12-04T10:11:12Z","origin":"server"}`
	if _, err := DecodeGatewaySignal(subject, id, []byte(good)); err != nil {
		t.Fatalf("the good body: %v", err)
	}
	const injectionSubject = "gateway.security.signal.v1.content_prompt_injection"
	injection := strings.Replace(good, "content.provider_refusal", "content.prompt_injection", 1)
	if _, err := DecodeGatewaySignal(injectionSubject, id, []byte(injection)); err != nil {
		t.Fatalf("the injection body: %v", err)
	}
	// An injection on a request a registered desktop signed (E9.11b).
	attested := strings.Replace(injection, `"origin":"server"`,
		`"origin":"client_attested","actor_role":"affected","user_id":"00000000-0000-0000-0000-000000000007","provenance":{"kind":"tool_result","toolkit":"list_files"}`, 1)
	if in, err := DecodeGatewaySignal(injectionSubject, id, []byte(attested)); err != nil || in.Origin != OriginClientAttested ||
		in.Actor.Role != "affected" || in.Provenance == nil || in.Provenance.Toolkit != "list_files" {
		t.Fatalf("the attested injection body: %+v, %v", in, err)
	}
	// A field Main does not know is ignored (a newer gateway may add one).
	if _, err := DecodeGatewaySignal(subject, id, []byte(strings.Replace(good, `"origin"`, `"new_field":3,"origin"`, 1))); err != nil {
		t.Fatalf("an unknown field: %v", err)
	}
	for _, c := range []struct {
		name, subject, eventID, body, field string
	}{
		{"not json", subject, id, `{"v":1`, "json"},
		{"two documents", subject, id, good + good, "json"},
		{"version 2", subject, id, strings.Replace(good, `"v":1`, `"v":2`, 1), "v"},
		{"another event id", subject, "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d", good, "event_id"},
		{"another subject", "gateway.security.signal.v1.content_secret", id, good, "subject"},
		{"client origin", subject, id, strings.Replace(good, `"server"`, `"client"`, 1), "origin"},
		{"affected actor on another type", subject, id, strings.Replace(good, `"origin"`, `"actor_role":"affected","origin"`, 1), "actor_role"},
		{"unknown actor role", subject, id, strings.Replace(good, `"origin"`, `"actor_role":"victim","origin"`, 1), "actor_role"},
		{"provenance on another type", subject, id, strings.Replace(good, `"origin"`, `"provenance":{"kind":"attachment"},"origin"`, 1), "provenance"},
		{"client origin on an injection", injectionSubject, id, strings.Replace(injection, `"server"`, `"client"`, 1), "origin"},
		// client_attested is an injection's origin only (ADR-0058 E9.11b).
		{"client_attested origin on another type", subject, id, strings.Replace(good, `"server"`, `"client_attested"`, 1), "origin"},
		{"unknown provenance kind", injectionSubject, id, strings.Replace(injection, `"origin"`, `"provenance":{"kind":"web page"},"origin"`, 1), "provenance"},
		{"plain digest", injectionSubject, id, strings.Replace(injection, `"origin"`, `"provenance":{"kind":"attachment","digest":"abc"},"origin"`, 1), "provenance"},
		{"no time", subject, id, strings.Replace(good, `"time":"2026-12-04T10:11:12Z",`, "", 1), "time"},
		{"negative user", subject, id, strings.Replace(good, `"origin"`, `"user_id":-1,"origin"`, 1), "id"},
		{"unknown stage", subject, id, strings.Replace(good, `"origin"`, `"stage":"prompt","origin"`, 1), "stage"},
		{"bad locator", subject, id, strings.Replace(good, `"origin":"server"`, `"origin":"server","locator":{"part_index":0,"start":9,"end":1}`, 1), "locator"},
		{"locator step outside the header rule", subject, id, strings.Replace(good, `"origin":"server"`, `"origin":"server","locator":{"part_index":0,"start":1,"end":9,"step":"a b"}`, 1), "locator"},
		{"locator step too long", subject, id, strings.Replace(good, `"origin":"server"`, `"origin":"server","locator":{"part_index":0,"start":1,"end":9,"step":"`+strings.Repeat("a", 129)+`"}`, 1), "locator"},
		{"seventeen labels", subject, id, strings.Replace(good, `"origin"`, `"labels":["a","a","a","a","a","a","a","a","a","a","a","a","a","a","a","a","a"],"origin"`, 1), "labels"},
	} {
		_, err := DecodeGatewaySignal(c.subject, c.eventID, []byte(c.body))
		var de *DecodeError
		if !errors.As(err, &de) || de.Field != c.field || !errors.Is(err, ErrNotDecodable) {
			t.Errorf("%s: err = %v, want a DecodeError on %s", c.name, err, c.field)
		}
	}
}

func TestRouteTemplateParametersBecomeLabelSafe(t *testing.T) {
	if got := routeLabel("/llm/v1/models/{id}"); got != "/llm/v1/models/:id" {
		t.Fatalf("routeLabel = %q", got)
	}
	if _, ok := Name("route:" + routeLabel("/llm/v1/models/{id}")); !ok {
		t.Fatal("the route label does not pass the label grammar")
	}
}

func TestGatewaySignalAgeWindow(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	maxAge := 7 * 24 * time.Hour
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{now, ""},
		{now.Add(-maxAge), ""},
		{now.Add(-maxAge - gatewaySignalSkew + time.Second), ""},
		{now.Add(-maxAge - gatewaySignalSkew - time.Second), AgeExpired},
		{now.Add(gatewaySignalSkew), ""},
		{now.Add(gatewaySignalSkew + time.Second), AgeFuture},
	} {
		if got := checkGatewaySignalAge(c.at, now, maxAge); got != c.want {
			t.Errorf("age of %v: %q, want %q", now.Sub(c.at), got, c.want)
		}
	}
}

func TestParseGatewaySignalMaxAge(t *testing.T) {
	for raw, want := range map[string]struct {
		d   time.Duration
		err bool
	}{
		"":       {DefaultGatewaySignalMaxAge, false},
		"  ":     {DefaultGatewaySignalMaxAge, false},
		"72h":    {72 * time.Hour, false},
		"168h":   {168 * time.Hour, false},
		"7 days": {DefaultGatewaySignalMaxAge, true},
		"-1h":    {DefaultGatewaySignalMaxAge, true},
		"0s":     {DefaultGatewaySignalMaxAge, true},
	} {
		d, err := ParseGatewaySignalMaxAge(raw)
		if d != want.d || (err != nil) != want.err {
			t.Errorf("%q: %v, %v; want %v, error %v", raw, d, err, want.d, want.err)
		}
	}
	if DefaultGatewaySignalMaxAge != 7*24*time.Hour {
		t.Fatal("the default max_age is the ADR's 7 days")
	}
}

// A route the gateway accepts always gives a signal Main stores: a mixed-
// case route is a label, a route too long once prefixed is left out, and
// the context labels give way to a full set of detector labels.
func TestContextLabelsNeverRefuseTheSignal(t *testing.T) {
	const id = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	const subject = "gateway.security.signal.v1.content_provider_refusal"
	body := func(extra string) []byte {
		return []byte(`{"v":1,"event_id":"` + id + `","type":"content.provider_refusal","disposition":"blocked",` + extra +
			`"time":"2026-12-04T10:11:12Z","origin":"server"}`)
	}
	long := "/" + strings.Repeat("a", 127)
	sixteen := `"labels":["l0","l1","l2","l3","l4","l5","l6","l7","l8","l9","l10","l11","l12","l13","l14","l15"],`
	for _, c := range []struct {
		name, extra string
		want        []string
	}{
		{"mixed case", `"stage":"input","route":"/llm/v1/Chat.Completions/{id}",`, []string{"stage:input", "route:/llm/v1/Chat.Completions/:id"}},
		{"route too long", `"stage":"output","route":"` + long + `",`, []string{"stage:output"}},
		{"no room", `"stage":"input","route":"/llm/v1/x",` + sixteen, nil},
	} {
		in, err := DecodeGatewaySignal(subject, id, body(c.extra))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := in.Labels
		if c.want == nil {
			if len(got) != maxLabels || got[0] != "l0" {
				t.Errorf("%s: labels %v, want the 16 detector labels only", c.name, got)
			}
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: labels %v, want %v", c.name, got, c.want)
		}
		for _, l := range got {
			if _, ok := Name(l); !ok {
				t.Errorf("%s: %q is not a label", c.name, l)
			}
		}
	}
}

// A user that is not the GUID of a user is a refused message, never a signal
// about nobody.
func TestDecodeGatewaySignalRefusesAUserThatCannotBeRead(t *testing.T) {
	raw, err := os.ReadFile("testdata/gateway-signal-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Subject string    `json:"subject"`
			Body    string    `json:"body"`
			Input   wireInput `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	c := doc.Cases[0]
	const good = `"user_id":"00000000-0000-0000-0000-000000000007"`
	if !strings.Contains(c.Body, good) {
		t.Fatalf("the first case has no user to replace: %s", c.Body)
	}
	for name, user := range map[string]string{
		"an old number": `"user_id":"00000000-0000-0000-0000-000000000007"`,
		"number text":   `"user_id":"00000000-0000-0000-0000-000000000007"`,
		"upper case":    `"user_id":"0000000A-0000-0000-0000-000000000007"`,
		"the nil GUID":  `"user_id":"00000000-0000-0000-0000-000000000000"`,
	} {
		if _, err := DecodeGatewaySignal(c.Subject, c.Input.EventID, []byte(strings.Replace(c.Body, good, user, 1))); err == nil {
			t.Errorf("%s: the message was accepted", name)
		}
	}
}
