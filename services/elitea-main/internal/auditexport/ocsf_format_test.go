package auditexport_test

// The ocsf webhook format (ADR-0058 E4.6, issue 2393): every class in use
// validates against the vendored OCSF 1.1.0 schema, over the golden
// fixtures of E0.1a and one event per older source; metadata.version is
// the one constant; the rule for an absent required attribute; no
// placeholder in a required attribute; the json_array and ndjson framings
// parse at the mock intake with a signature over the exact bytes; a
// pseudonymous sink's OCSF holds no user id and no email; an event the
// mapper refuses is dead-lettered alone.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf/ocsftest"
)

var ocsfHookKey = exporttest.SigningKey{ID: "ocsf-1", Secret: []byte("ocsf-format-secret-ocsf-format-sec"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

func init() {
	if err := ocsf.RegisterWebhookFormat(); err != nil {
		panic(err)
	}
}

// project is the OCSF form of e, as the format writes it.
func project(t *testing.T, e auditexport.Event) map[string]any {
	t.Helper()
	v, err := ocsf.WebhookFormat().Project(e)
	if err != nil {
		t.Fatalf("%s: %v", e.EventType, err)
	}
	return ocsftest.ToDoc(t, v)
}

func classOf(doc map[string]any) int {
	n, _ := doc["class_uid"].(json.Number).Int64()
	return int(n)
}

// fixture reads one golden envelope of libs/jsonschema/audit/v1.
func fixture(t *testing.T, rel string) auditexport.Event {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ocsftest.RepoRoot(), "libs/jsonschema/audit/v2", rel))
	if err != nil {
		t.Fatal(err)
	}
	var e auditexport.Event
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return e
}

// signalOf is a valid signal envelope of a registered type.
func signalOf(t *testing.T, typ string, n int) auditexport.Event {
	t.Helper()
	reg := securitysignal.Builtin()
	ty, ok := reg.Lookup(typ)
	if !ok {
		t.Fatalf("%s is not registered", typ)
	}
	project := objectids.ProjectIDFromTestNumber(7)
	return auditexport.Event{
		Schema: auditexport.SchemaVersion, EventID: "0192f0c1-7b6e-7c3a-8f00-" + strings.Repeat("0", 12-len(strconv.Itoa(n))) + strconv.Itoa(n),
		Time: "2026-12-11T09:30:00Z", Source: auditexport.SourceSecuritySignal, EventType: "security_signal." + typ,
		Signal: &auditexport.Signal{
			Type: typ, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: ty.Category(),
			Severity: string(ty.Severity[0].Severity),
		},
		Tenant: auditexport.Tenant{ProjectID: &project},
		Actor:  auditexport.Actor{Type: "user", ID: "7f9b1a2c-3e4f-5a6b-7c8d-9e0f1a2b3c4d", Role: "subject"},
		Action: typ, Outcome: auditexport.OutcomeDeny, Details: map[string]any{},
		Chain: &auditexport.Chain{Partition: "7", Sequence: int64(n), PrevHash: strings.Repeat("0", 64), Hash: strings.Repeat("1", 64)},
	}
}

// olderSources is one event per older source, mapped by the envelope's own
// mappers.
func olderSources(t *testing.T) map[string]auditexport.Event {
	t.Helper()
	stored, err := json.Marshal(map[string]any{
		"id": "0192f0c1-7b6e-7c3a-8f00-00000000a001", "type": "ai.elitea.security.v1.probe", "time": "2026-12-11T09:30:00Z",
		"ocsfclassuid": securityaudit.OCSFClassAPIActivity, "ocsfcategoryuid": securityaudit.OCSFCategoryApplicationActivity,
		"data": map[string]any{
			"tenant_project_id": 7, "action": "credential.use", "effect": "deny", "reasons": []string{"no_grant"},
			"principal_ref": "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000042", "workload_id": "spiffe://elitea.local/ns/elitea/sa/elitea-worker",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	security, err := auditexport.FromSecurityRecord(securityaudit.Record{Seq: 1, PartitionKey: "7", PartitionSeq: 1, Event: stored})
	if err != nil {
		t.Fatal(err)
	}
	user := objectids.UserIDFromTestNumber(42)
	admin := auditexport.FromAuditRow(auditexport.AuditRow{
		ID: 9, Timestamp: time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC), UserGUID: &user, EventType: "api",
		Action: "PUT /api/v2/admin/users/{id}", HTTPMethod: "PUT", HTTPRoute: "/api/v2/admin/users/{id}",
	})
	run := fixtureRunStep(t)
	return map[string]auditexport.Event{"security_audit": security, "admin_audit": admin, "run_step": run}
}

// fixtureRunStep is a run step envelope: the four-sources event of the
// identity tests.
func fixtureRunStep(t *testing.T) auditexport.Event {
	t.Helper()
	for _, e := range auditexport.FourSourcesForTest() {
		if e.Source == auditexport.SourceRunStep {
			e.OCSF = &auditexport.OCSF{ClassUID: securityaudit.OCSFClassAPIActivity, CategoryUID: securityaudit.OCSFCategoryApplicationActivity}
			return e
		}
	}
	t.Fatal("no run step")
	return auditexport.Event{}
}

// ocsfGoldens are the golden fixtures of E0.1a, one event per signal type,
// and one per older source.
func ocsfGoldens(t *testing.T) map[string]auditexport.Event {
	t.Helper()
	out := map[string]auditexport.Event{}
	for _, rel := range []string{
		"fixtures/chain_checkpoint.golden.json", "fixtures/chain_link.golden.json", "fixtures/platform_sink_test.golden.json",
		"fixtures/security_signal_full.golden.json", "fixtures/security_signal_minimal.golden.json",
		"testdata/admin_audit_role_use.golden.json", "testdata/admin_audit_no_roles.golden.json",
	} {
		out[rel] = fixture(t, rel)
	}
	for i, typ := range securitysignal.Builtin().Types() {
		out["type "+typ.Name] = signalOf(t, typ.Name, 100+i)
	}
	for name, e := range olderSources(t) {
		out["source "+name] = e
	}
	return out
}

func TestOCSFFormatValidatesEveryClassInUse(t *testing.T) {
	s := ocsftest.Load(t)
	seen := map[int]bool{}
	for name, e := range ocsfGoldens(t) {
		doc := project(t, e)
		seen[classOf(doc)] = true
		if problems := s.Validate(doc); len(problems) > 0 {
			t.Errorf("%s: the OCSF form does not validate: %v", name, problems)
		}
	}
	// The older sources fill API Activity; the minimal golden is a failed
	// sign-in for no account, a Detection Finding.
	for _, class := range []int{ocsf.ClassDetectionFinding, ocsf.ClassAPIActivity} {
		if !seen[class] {
			t.Errorf("no golden event maps to class %d", class)
		}
	}
}

func TestOCSFFormatMetadataVersionIsTheConstant(t *testing.T) {
	for name, e := range ocsfGoldens(t) {
		doc := project(t, e)
		meta, _ := doc["metadata"].(map[string]any)
		if meta["version"] != securitysignal.OCSFVersion {
			t.Errorf("%s: metadata.version %v, want %s", name, meta["version"], securitysignal.OCSFVersion)
		}
	}
}

func TestOCSFFormatFailedSignInForAnUnknownAccountIsAFindingWithNoUser(t *testing.T) {
	e := fixture(t, "fixtures/security_signal_minimal.golden.json")
	if e.Signal == nil || e.Signal.Type != "access.authn_failed" {
		t.Fatalf("the minimal golden is %+v, want a failed sign-in", e.Signal)
	}
	doc := project(t, e)
	if classOf(doc) != ocsf.ClassDetectionFinding {
		t.Fatalf("class %d, want a Detection Finding", classOf(doc))
	}
	if _, ok := doc["user"]; ok {
		t.Errorf("a failed sign-in for no account has a user: %v", doc["user"])
	}
	info, _ := doc["finding_info"].(map[string]any)
	if types, _ := info["types"].([]any); len(types) != 1 || types[0] != "access.authn_failed" {
		t.Errorf("finding_info.types %v", info["types"])
	}
}

func TestOCSFFormatEgressHostRefusedIsNetworkActivity(t *testing.T) {
	s := ocsftest.Load(t)
	for name, tc := range map[string]struct {
		prov   *auditexport.SignalProvenance
		labels []string
		svc    string
		dst    map[string]any
	}{
		"main": {prov: &auditexport.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "hooks.example.com:8443"},
			svc: securitysignal.MainSourceService, dst: map[string]any{"hostname": "hooks.example.com", "port": json.Number("8443")}},
		"egress proxy, an address": {prov: &auditexport.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "[2001:db8::1]:443"},
			svc: securitysignal.EgressProxySourceService, dst: map[string]any{"ip": "2001:db8::1", "port": json.Number("443")}},
		"worker, by labels": {labels: []string{securitysignal.LabelHost + "10.0.0.7", securitysignal.LabelPort + "5432"},
			svc: securitysignal.WorkerSourceService, dst: map[string]any{"ip": "10.0.0.7", "port": json.Number("5432")}},
	} {
		e := signalOf(t, "egress.host_refused", 1)
		e.Signal.Provenance, e.Signal.Labels = tc.prov, tc.labels
		e.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: tc.svc}
		doc := project(t, e)
		if classOf(doc) != ocsf.ClassNetworkActivity {
			t.Errorf("%s: class %d, want Network Activity", name, classOf(doc))
			continue
		}
		if problems := s.Validate(doc); len(problems) > 0 {
			t.Errorf("%s: %v", name, problems)
		}
		dst, _ := doc["dst_endpoint"].(map[string]any)
		for k, want := range tc.dst {
			if dst[k] != want {
				t.Errorf("%s: dst_endpoint.%s %v, want %v", name, k, dst[k], want)
			}
		}
		src, _ := doc["src_endpoint"].(map[string]any)
		if src["svc_name"] != tc.svc {
			t.Errorf("%s: src_endpoint %v", name, src)
		}
	}
}

// missingRequired is one event per class with a missing required
// attribute: each must be a Detection Finding with its own type and no
// placeholder.
func missingRequired(t *testing.T) map[string]auditexport.Event {
	t.Helper()
	authn := signalOf(t, "access.authn_failed", 1)
	authn.Actor = auditexport.Actor{Type: "unknown", ID: "unknown", Role: "subject"}
	member := signalOf(t, securitysignal.TypeAdminMembershipGranted, 2)
	role := signalOf(t, securitysignal.TypeAdminRoleChanged, 3)
	api := signalOf(t, "access.authz_denied", 4)
	egressNoHost := signalOf(t, "egress.token_invalid", 5)
	egressNoHost.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: securitysignal.EgressProxySourceService}
	unspecified := signalOf(t, "egress.host_refused", 7)
	unspecified.Signal.Provenance = &auditexport.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "0.0.0.0:443"}
	unspecified.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: securitysignal.EgressProxySourceService}
	unknownHost := signalOf(t, "egress.host_refused", 8)
	unknownHost.Signal.Labels = []string{securitysignal.LabelHost + "Unknown"}
	unknownHost.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: securitysignal.WorkerSourceService}
	egressNoWorkload := signalOf(t, "egress.host_refused", 6)
	egressNoWorkload.Signal.Provenance = &auditexport.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "x.example.com"}
	older := olderSources(t)
	security := older["security_audit"]
	security.Details = auditexport.SecurityAuditDetails{Reasons: []string{}}
	unknownActor := older["admin_audit"]
	unknownActor.Actor = auditexport.Actor{Type: "unknown", ID: "unknown"}
	return map[string]auditexport.Event{
		"3002 without user": authn, "3005 without user": member, "3004 without entity": role,
		"6003 without src_endpoint": api, "4001 without dst_endpoint": egressNoHost, "4001 without src_endpoint": egressNoWorkload,
		"4001 to the unspecified address": unspecified, "4001 to a placeholder host": unknownHost,
		"security_audit without a workload": security, "admin_audit without a person": unknownActor,
		"admin_audit (no caller)": older["admin_audit"], "run_step (no caller)": older["run_step"],
	}
}

func TestOCSFFormatAMissingRequiredAttributeGivesAFinding(t *testing.T) {
	s := ocsftest.Load(t)
	for name, e := range missingRequired(t) {
		doc := project(t, e)
		if classOf(doc) != ocsf.ClassDetectionFinding {
			t.Errorf("%s: class %d, want a Detection Finding", name, classOf(doc))
			continue
		}
		want := e.EventType
		if e.Signal != nil {
			want = e.Signal.Type
		}
		info, _ := doc["finding_info"].(map[string]any)
		if types, _ := info["types"].([]any); len(types) != 1 || types[0] != want {
			t.Errorf("%s: finding_info.types %v, want [%s]", name, info["types"], want)
		}
		for _, attr := range []string{"user", "actor", "api", "src_endpoint", "dst_endpoint", "entity", "privileges"} {
			if _, ok := doc[attr]; ok {
				t.Errorf("%s: %s is set: %v", name, attr, doc[attr])
			}
		}
		if problems := s.Validate(doc); len(problems) > 0 {
			t.Errorf("%s: %v", name, problems)
		}
	}
}

func TestOCSFFormatNoRequiredAttributeHoldsAPlaceholder(t *testing.T) {
	s := ocsftest.Load(t)
	all := ocsfGoldens(t)
	for name, e := range missingRequired(t) {
		all["missing "+name] = e
	}
	for name, e := range all {
		for _, p := range s.PlaceholdersInRequired(project(t, e)) {
			t.Errorf("%s: %s", name, p)
		}
	}
	// The list itself catches what it names.
	for _, v := range []string{"Unknown", " n/a ", "-", "0.0.0.0", "00000000-0000-0000-0000-000000000000", ""} {
		if !ocsftest.IsPlaceholder(v) {
			t.Errorf("%q is not caught", v)
		}
	}
}

func loopbackClient(t *testing.T) *http.Client {
	t.Helper()
	allowlist, err := egress.ParseAllowlist([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: egress.New(allowlist).RoundTripper(), Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func ocsfSink(t *testing.T, url, framing string) *auditexport.WebhookSink {
	t.Helper()
	sink, err := auditexport.NewWebhookSink(auditexport.WebhookConfig{
		URL: url, Client: loopbackClient(t), BatchSize: 100, MaxAttempts: 1, Format: auditexport.FormatOCSF, Framing: framing,
		Keys: func() ([]auditexport.SigningKey, error) {
			return []auditexport.SigningKey{{ID: ocsfHookKey.ID, Secret: ocsfHookKey.Secret, Created: ocsfHookKey.Created}}, nil
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return sink
}

// bodyEvents parses one body in its framing.
func bodyEvents(t *testing.T, framing string, body []byte) []map[string]any {
	t.Helper()
	var raws [][]byte
	switch framing {
	case auditexport.FramingNDJSON:
		if !bytes.HasSuffix(body, []byte("\n")) {
			t.Fatalf("ndjson body does not end in a line feed")
		}
		raws = bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n"))
	default:
		var arr []json.RawMessage
		if err := json.Unmarshal(body, &arr); err != nil {
			t.Fatalf("json_array body: %v", err)
		}
		for _, r := range arr {
			raws = append(raws, r)
		}
	}
	out := make([]map[string]any, 0, len(raws))
	for _, r := range raws {
		doc, err := ocsftest.Decode(r)
		if err != nil {
			t.Fatalf("event %s: %v", r, err)
		}
		out = append(out, doc)
	}
	return out
}

func TestOCSFFormatInEachFramingParsesAndVerifies(t *testing.T) {
	s := ocsftest.Load(t)
	events := []auditexport.Event{
		fixture(t, "fixtures/security_signal_full.golden.json"),
		fixture(t, "fixtures/chain_checkpoint.golden.json"),
		olderSources(t)["security_audit"],
	}
	for _, framing := range []string{auditexport.FramingJSONArray, auditexport.FramingNDJSON} {
		t.Run(framing, func(t *testing.T) {
			// The mock intake verifies the HMAC over the exact body bytes and
			// parses the framing; a body it cannot parse or verify is refused.
			recv := exporttest.NewWebhookReceiver(t, ocsfHookKey)
			if err := ocsfSink(t, recv.URL(), framing).Send(context.Background(), events); err != nil {
				t.Fatal(err)
			}
			batches := recv.Batches()
			if len(batches) != 1 || batches[0].Framing != framing {
				t.Fatalf("batches %d, framing %v", len(batches), batches)
			}
			b := batches[0]
			if got := b.Headers.Get(exporttest.HeaderBatchID); got == "" {
				t.Error("no batch id header")
			}
			// The intake recorded the batch only after it verified it; check
			// the signature again over the recorded bytes.
			if exporttest.SignatureHeader(ocsfHookKey.Secret, time.Unix(signedAt(t, b.Headers), 0), b.Body) != b.Headers.Get(exporttest.HeaderSignature) {
				t.Error("the signature does not cover the exact body bytes")
			}
			docs := bodyEvents(t, framing, b.Body)
			if len(docs) != len(events) {
				t.Fatalf("%d events, want %d", len(docs), len(events))
			}
			for i, doc := range docs {
				if _, ok := doc["schema"]; ok {
					t.Errorf("event %d is an elitea envelope, not OCSF", i)
				}
				meta, _ := doc["metadata"].(map[string]any)
				if meta["uid"] != events[i].EventID {
					t.Errorf("event %d: metadata.uid %v, want %s", i, meta["uid"], events[i].EventID)
				}
				if problems := s.Validate(doc); len(problems) > 0 {
					t.Errorf("event %d: %v", i, problems)
				}
			}
		})
	}
}

func signedAt(t *testing.T, h http.Header) int64 {
	t.Helper()
	ts, _, _ := strings.Cut(strings.TrimPrefix(h.Get(exporttest.HeaderSignature), "t="), ",")
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		t.Fatalf("signature header %q", h.Get(exporttest.HeaderSignature))
	}
	return n
}

func TestOCSFFormatRefusesTheEnvelopeFraming(t *testing.T) {
	_, err := auditexport.NewWebhookSink(auditexport.WebhookConfig{
		URL: "https://x.invalid", Client: &http.Client{}, Format: auditexport.FormatOCSF, Framing: auditexport.FramingEnvelope,
		Keys: func() ([]auditexport.SigningKey, error) { return nil, nil },
	})
	if err == nil {
		t.Fatal("ocsf in the envelope framing was accepted")
	}
}

func TestPseudonymousOCSFSinkHoldsNoUserIDAndNoEmail(t *testing.T) {
	recv := exporttest.NewWebhookReceiver(t, ocsfHookKey)
	sink := auditexport.PseudonymousSinkForTest(ocsfSink(t, recv.URL(), auditexport.FramingJSONArray), "pseudo")
	events := auditexport.FourSourcesForTest()
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	n := 0
	for _, b := range recv.Batches() {
		raw = append(raw, b.Body...)
		n += len(bodyEvents(t, auditexport.FramingJSONArray, b.Body))
	}
	if n != len(events) {
		t.Fatalf("received %d events, want %d", n, len(events))
	}
	// A workload's SPIFFE id (src_endpoint.uid of a security_audit event)
	// names a service, never a person, so it is sent as it is.
	for _, needle := range []string{auditexport.PlantedUserForTest.String(), auditexport.PlantedEmailForTest, auditexport.PlantedSurrogateForTest} {
		if bytes.Contains(raw, []byte(needle)) {
			t.Errorf("the pseudonymous OCSF payload holds %q", needle)
		}
	}
}

type memoryLetters struct{ events []auditexport.Event }

func (m *memoryLetters) RecordDeadLetters(_ context.Context, _ string, events []auditexport.Event, _ string, _ int) error {
	m.events = append(m.events, events...)
	return nil
}

func TestOCSFFormatDeadLettersOnlyTheEventItCannotMap(t *testing.T) {
	recv := exporttest.NewWebhookReceiver(t, ocsfHookKey)
	letters := &memoryLetters{}
	sink := auditexport.Wrap(ocsfSink(t, recv.URL(), auditexport.FramingNDJSON), auditexport.PipelineConfig{
		DeadLetters: letters, MaxPermanentAttempts: 1, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	good := olderSources(t)["admin_audit"]
	bad := signalOf(t, "access.authz_denied", 9)
	bad.Time = "not a time"
	after := fixture(t, "fixtures/security_signal_full.golden.json")
	events := []auditexport.Event{good, bad, after}
	for range 4 {
		err := sink.Send(context.Background(), events)
		if err == nil {
			break
		}
		var permanent *auditexport.PermanentError
		if !errors.As(err, &permanent) {
			t.Fatalf("send: %v", err)
		}
	}
	if len(letters.events) != 1 || letters.events[0].EventID != bad.EventID {
		t.Fatalf("dead letters %v, want only the unmappable event", letters.events)
	}
	for _, e := range []auditexport.Event{good, after} {
		if recv.Delivered(e.EventID) == 0 {
			// The mock intake keys deliveries by event_id, which an OCSF
			// event does not have: count metadata.uid in the bodies.
			if !bytes.Contains(bytes.Join(recv.AllBodies(), nil), []byte(`"uid":"`+e.EventID+`"`)) {
				t.Errorf("%s was not delivered", e.EventID)
			}
		}
	}
}
