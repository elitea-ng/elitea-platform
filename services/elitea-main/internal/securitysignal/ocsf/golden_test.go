package ocsf

// Golden events: one envelope per registry type and severity row, built
// from the registry with the fields its class reads, validated as an
// elitea.audit.v1 envelope and, in its OCSF form, against the vendored OCSF
// 1.1.0 schema; and one envelope per class with a missing required
// attribute, which must become a Detection Finding with no placeholder.

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const (
	repoRoot           = "../../../../.."
	envelopeSchemaPath = repoRoot + "/libs/jsonschema/audit/v2/event.schema.json"
	checkpointFixture  = repoRoot + "/libs/jsonschema/audit/v2/fixtures/chain_checkpoint.golden.json"
	surrogate          = "7f9b1a2c-3e4f-5a6b-7c8d-9e0f1a2b3c4d"
	recipient          = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f"
)

func envelopeSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := os.ReadFile(envelopeSchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	const id = "https://schemas.elitea.ai/audit/v2/event.schema.json"
	if err := c.AddResource(id, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile(id)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func validEnvelope(t *testing.T, schema *jsonschema.Schema, e auditexport.Event) {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Fatalf("%s: the golden envelope is not a valid elitea.audit.v1 event: %v", e.EventType, err)
	}
}

// signalEnvelope is a minimal valid envelope of one type and severity row.
func signalEnvelope(typ securitysignal.Type, row securitysignal.SeverityRow, n int) auditexport.Event {
	value := row.Value
	if typ.Attribute != nil && value == securitysignal.AnyValue {
		value = anyRowValue(typ, row.Disposition)
	}
	severity, err := typ.DefaultSeverity(row.Disposition, value)
	if err != nil {
		panic(err)
	}
	project := objectids.ProjectID(7)
	if typ.Category() == "platform" || typ.Category() == "derived" {
		project = 0
	}
	signal := &auditexport.Signal{
		Type: typ.Name, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: typ.Category(),
		Severity: string(severity), DefaultSeverity: string(severity), Disposition: string(row.Disposition),
		Attribution: "resolved", Origin: "server",
	}
	if typ.Attribute != nil {
		signal.Labels = []string{typ.Attribute.Name + ":" + value}
	}
	e := auditexport.Event{
		Schema: auditexport.SchemaVersion, EventID: eventID(n),
		Time:   time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Source: auditexport.SourceSecuritySignal, EventType: "security_signal." + typ.Name,
		Signal: signal, Tenant: testTenant(project),
		Actor:  auditexport.Actor{Type: "user", ID: surrogate, Role: "subject"},
		Action: typ.Name, Outcome: auditexport.OutcomeDeny, Details: map[string]any{},
		Correlation: &auditexport.Correlation{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"},
	}
	if typ.Name != "platform.sink_test" {
		e.Chain = &auditexport.Chain{
			Partition: securitysignal.PartitionFor(objectids.ProjectIDFromTestNumber(uint64(project))), Sequence: int64(n),
			PrevHash: strings.Repeat("0", 64), Hash: strings.Repeat("2", 64),
		}
	}
	return e
}

// withClassFields adds what the type's class reads, the way its producer
// writes it: the recipient and the role labels of a membership, the role
// and the change kind of a role change, the member events of a derived
// signal.
func withClassFields(e auditexport.Event) auditexport.Event {
	switch e.Signal.Type {
	case securitysignal.TypeAdminMembershipGranted:
		e.Target = &auditexport.Target{Type: "user", ID: recipient}
		e.Signal.Labels = append(e.Signal.Labels, securitysignal.LabelRole+"editor", securitysignal.LabelRole+"viewer")
	case securitysignal.TypeAdminRoleChanged:
		e.Signal.Labels = append(e.Signal.Labels, securitysignal.LabelKind+"role_permissions", securitysignal.LabelRole+"investigators")
	case securitysignal.TypeAgentAdminClientAuthorized:
		// The scopes the person gave the client are the privileges.
		e.Signal.Labels = append(e.Signal.Labels, securitysignal.LabelScope+"admin:read", securitysignal.LabelScope+"admin:write")
	case securitysignal.TypeAgentAdminRefused, securitysignal.TypeAgentAdminConfirmationDeclined,
		securitysignal.TypeAgentAdminCriticalApplied:
		// A call of an administration MCP client from outside: the tool and
		// the exported client address (ADR-0064 F.4, E7.4).
		e.Signal.API = "apply_plan"
		e.Signal.ClientAddress = securitysignal.ExportClientAddress(e.Signal.Type, "203.0.113.9", false)
	case "access.credential_denied":
		// A credential denied to a run: the worker called the credential
		// plane (#2366).
		e.Signal.API = "credential.use"
		e.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: "elitea-worker"}
	case "access.delegation_refused":
		// A delegation the worker refused (#2366).
		e.Signal.API = "delegation.agent_tool"
		e.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: "elitea-worker"}
	case "access.authz_denied":
		// A refused request from outside: the route template and the
		// exported client address (E7.4, #2432), truncated by default.
		e.Signal.API = "/api/v2/projects/{projectID}/applications"
		e.Signal.ClientAddress = securitysignal.ExportClientAddress(e.Signal.Type, "203.0.113.9", false)
	}
	if e.Signal.Category == "egress" {
		// A refusal by the egress proxy: the refused destination and the
		// workload that dialled.
		e.Signal.Provenance = &auditexport.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "exfil.example.com:443"}
		e.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: securitysignal.EgressProxySourceService}
	}
	if e.Signal.Category == securitysignal.DerivedCategory {
		e.Signal.Count = 6
		e.Signal.FirstSeen, e.Signal.LastSeen = "2026-12-03T08:00:00Z", "2026-12-03T09:29:00Z"
		e.Signal.Folded = []string{eventID(9001), eventID(9002)}
		e.Signal.Confidence = string(securitysignal.ConfidenceHigh)
	}
	return e
}

func eventID(n int) string {
	s := []byte("000000000000")
	for i := len(s) - 1; n > 0 && i >= 0; i-- {
		s[i] = byte('0' + n%10)
		n /= 10
	}
	return "0192f0c1-7b6e-7c3a-8f00-" + string(s)
}

// expectedClass is the class a golden event gets: the table's, or 2004 for
// a type with a pending attribute.
func expectedClass(t *testing.T, name string) int {
	t.Helper()
	class, ok := ClassFor(name)
	if !ok {
		t.Fatalf("%s has no class", name)
	}
	for _, attr := range Classes[class].Required {
		if _, pending := Pending[TypeAttribute{name, attr}]; pending {
			return ClassDetectionFinding
		}
	}
	return class
}

type golden struct {
	name     string
	envelope auditexport.Event
	class    int
}

// goldens is every golden event: one per type and severity row, one per
// class with a missing required attribute, and the checkpoint.
func goldens(t *testing.T) []golden {
	t.Helper()
	var out []golden
	n := 0
	for _, typ := range securitysignal.Builtin().Types() {
		for _, row := range typ.Severity {
			n++
			out = append(out, golden{typ.Name + "/" + string(row.Disposition) + "/" + row.Value,
				withClassFields(signalEnvelope(typ, row, n)), expectedClass(t, typ.Name)})
		}
	}
	for _, m := range missing(t) {
		out = append(out, golden{m.name, m.envelope, ClassDetectionFinding})
	}
	out = append(out, golden{"chain.checkpoint", checkpoint(t), ClassDetectionFinding})
	return out
}

type missingCase struct {
	name     string
	envelope auditexport.Event
	// absent are the class attributes the event must not hold.
	absent []string
}

// missing is one golden event per class with a missing required attribute
// (ADR-0058 decision 1, "The rule for an absent required attribute").
func missing(t *testing.T) []missingCase {
	t.Helper()
	reg := securitysignal.Builtin()
	build := func(name string, n int) auditexport.Event {
		typ, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		return withClassFields(signalEnvelope(typ, typ.Severity[0], n))
	}
	// 3002: a failed sign-in for an account that does not exist names no one.
	authn := build("access.authn_failed", 8001)
	authn.Actor = auditexport.Actor{Type: "unknown", ID: "unknown", Role: "subject"}
	// 3005: a membership whose recipient was withheld (pending erasure).
	membership := build(securitysignal.TypeAdminMembershipGranted, 8002)
	membership.Target = nil
	// 3004: a role change whose role name failed the label grammar.
	role := build(securitysignal.TypeAdminRoleChanged, 8003)
	role.Signal.Labels = slices.DeleteFunc(role.Signal.Labels, func(l string) bool { return strings.HasPrefix(l, securitysignal.LabelRole) })
	// 6003: a gateway rate limit names its route but no person and, until
	// the signed identity names the caller, no src_endpoint.
	rateLimited := build("resource.rate_limited", 8004)
	rateLimited.Actor = auditexport.Actor{Type: "system", ID: "llm-gateway", Role: "subject"}
	// 4001: an invalid run token with no destination.
	token := build("egress.token_invalid", 8005)
	token.Signal.Provenance = nil
	// 4001: a refusal whose producer named no workload.
	noWorkload := build("egress.host_refused", 8010)
	noWorkload.Signal.SrcEndpoint = nil
	// 4001: a destination that is neither an address nor a hostname.
	badHost := build("egress.host_refused", 8011)
	badHost.Signal.Provenance.URLHost = "under_score.example:443"
	// 6003: a refused remote agent assertion is a call from outside: it
	// names its operation, and without an exported client address (the
	// address was not resolved, or the relay set none) it has no
	// src_endpoint.
	inbound := build("access.delegation_refused", 8006)
	inbound.Signal.API, inbound.Signal.SrcEndpoint = "mcp.endpoint", nil
	// 6003: a credential denied to an agent session names no person.
	session := build("access.credential_denied", 8007)
	session.Actor = auditexport.Actor{Type: "system", ID: "agent-identity-broker", Role: "subject"}
	// An agent.session deny does not record who asked: no src_endpoint.
	session.Signal.API, session.Signal.SrcEndpoint = "agent_session.open", nil
	// 6003: a delegation the worker refused has the calling agent as its
	// actor, not a person: a Detection Finding although api and
	// src_endpoint are present.
	agentCaller := build("access.delegation_refused", 8008)
	agentCaller.Actor = auditexport.Actor{Type: "agent", ID: "2", Role: "subject"}
	// 6003: a refused request whose client address was not resolved.
	noAddress := build("access.authz_denied", 8009)
	noAddress.Signal.ClientAddress = ""
	// 3003: a client authorized with no scope label has no privileges.
	noScopes := build(securitysignal.TypeAgentAdminClientAuthorized, 8012)
	noScopes.Signal.Labels = slices.DeleteFunc(noScopes.Signal.Labels, func(l string) bool { return strings.HasPrefix(l, securitysignal.LabelScope) })
	// 6003: a refusal of an administration MCP call whose client address
	// was not resolved.
	noClientAddress := build(securitysignal.TypeAgentAdminRefused, 8013)
	noClientAddress.Signal.ClientAddress = ""
	return []missingCase{
		{"3003 without privileges", noScopes, []string{"privileges", "group"}},
		{"6003 administration refusal without an address", noClientAddress, []string{"actor", "api", "src_endpoint"}},
		{"6003 refused request without an address", noAddress, []string{"actor", "api", "src_endpoint"}},
		{"3002 without user", authn, []string{"user"}},
		{"3005 without user", membership, []string{"user", "privileges"}},
		{"3004 without entity", role, []string{"entity"}},
		{"6003 without a person actor and src_endpoint", rateLimited, []string{"actor", "api", "src_endpoint"}},
		{"4001 without dst_endpoint", token, []string{"dst_endpoint", "src_endpoint"}},
		{"4001 without src_endpoint", noWorkload, []string{"dst_endpoint", "src_endpoint"}},
		{"4001 with a destination that is no host", badHost, []string{"dst_endpoint", "src_endpoint"}},
		{"6003 from outside without src_endpoint", inbound, []string{"actor", "api", "src_endpoint"}},
		{"6003 without a person actor", session, []string{"actor", "api", "src_endpoint"}},
		{"6003 worker-refused delegation with an agent actor", agentCaller, []string{"actor", "api", "src_endpoint"}},
	}
}

func checkpoint(t *testing.T) auditexport.Event {
	t.Helper()
	raw, err := os.ReadFile(checkpointFixture)
	if err != nil {
		t.Fatal(err)
	}
	var e auditexport.Event
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func mapped(t *testing.T, e auditexport.Event) (Event, map[string]any) {
	t.Helper()
	out, err := Map(e, nil)
	if err != nil {
		t.Fatalf("%s: %v", e.EventType, err)
	}
	return out, toDoc(t, out)
}

func TestGoldenEventsValidateInTheirOCSFForm(t *testing.T) {
	envSchema := envelopeSchema(t)
	s := loadSchema(t)
	seen := map[int]bool{}
	for _, g := range goldens(t) {
		validEnvelope(t, envSchema, g.envelope)
		out, doc := mapped(t, g.envelope)
		if out.ClassUID != g.class {
			t.Errorf("%s: class %d, want %d", g.name, out.ClassUID, g.class)
		}
		seen[out.ClassUID] = true
		if problems := s.Validate(doc); len(problems) > 0 {
			t.Errorf("%s: the OCSF form does not validate: %v", g.name, problems)
		}
		if out.TypeUID != out.ClassUID*100+out.ActivityID {
			t.Errorf("%s: type_uid %d", g.name, out.TypeUID)
		}
	}
	// Every class whose required attributes all have a source is produced.
	// A producer story that gives a source to a pending attribute and
	// removes its Pending entries must also teach fill the class, or this
	// fails: removing an exemption is never a no-op.
	for uid, c := range Classes {
		fillable := true
		for _, attr := range c.Required {
			if Sources[uid][attr] == "" {
				fillable = false
			}
		}
		if fillable && !seen[uid] {
			t.Errorf("no golden event maps to class %d, whose required attributes all have a source", uid)
		}
	}
}

func TestAMissingRequiredAttributeGivesADetectionFindingWithoutPlaceholder(t *testing.T) {
	for _, m := range missing(t) {
		out, doc := mapped(t, m.envelope)
		if out.ClassUID != ClassDetectionFinding || out.FindingInfo == nil {
			t.Errorf("%s: class %d, want a Detection Finding", m.name, out.ClassUID)
			continue
		}
		if !slices.Equal(out.FindingInfo.Types, []string{m.envelope.Signal.Type}) {
			t.Errorf("%s: finding_info.types %v", m.name, out.FindingInfo.Types)
		}
		for _, attr := range m.absent {
			if _, ok := doc[attr]; ok {
				t.Errorf("%s: %s is set: %v", m.name, attr, doc[attr])
			}
		}
	}
}

func TestMetadataVersionIsTheOneConstant(t *testing.T) {
	for _, g := range goldens(t) {
		if out, _ := mapped(t, g.envelope); out.Metadata.Version != securitysignal.OCSFVersion {
			t.Errorf("%s: metadata.version %q", g.name, out.Metadata.Version)
		}
	}
	// No other Go source of services/elitea-main that speaks of OCSF spells
	// the version as a string literal. Tests are left out, and so are files
	// that never name OCSF: an unrelated version string (a client or a
	// protocol version) that happens to be equal is not the OCSF version.
	quoted := `"` + securitysignal.OCSFVersion + `"`
	root := "../../.."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if filepath.Base(path) == "ocsf_version.go" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, []byte(quoted)) && bytes.Contains(bytes.ToLower(raw), []byte("ocsf")) {
			t.Errorf("%s spells the OCSF version %s: use securitysignal.OCSFVersion", path, quoted)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestChainCheckpointIsAnInfoDetectionFinding(t *testing.T) {
	out, _ := mapped(t, checkpoint(t))
	if out.ClassUID != ClassDetectionFinding || out.FindingInfo == nil ||
		!slices.Equal(out.FindingInfo.Types, []string{CheckpointType}) || out.SeverityID != 1 || out.Severity != "Informational" {
		t.Fatalf("checkpoint: %+v", out)
	}
}

func TestNoMappedEventHoldsAPlaceholderInARequiredAttribute(t *testing.T) {
	s := loadSchema(t)
	for _, g := range goldens(t) {
		_, doc := mapped(t, g.envelope)
		for _, p := range s.PlaceholdersInRequired(doc) {
			t.Errorf("%s: %s", g.name, p)
		}
	}
}

func TestDerivedFindingListsItsContributingEvents(t *testing.T) {
	typ, _ := securitysignal.Builtin().Lookup(securitysignal.TypeAdminMembershipSpread)
	out, _ := mapped(t, withClassFields(signalEnvelope(typ, typ.Severity[0], 1)))
	var ids []string
	for _, r := range out.FindingInfo.RelatedEvents {
		ids = append(ids, r.UID)
	}
	if !slices.Equal(ids, []string{eventID(9001), eventID(9002)}) || out.ConfidenceID != 3 || out.Count != 6 {
		t.Fatalf("derived finding: related %v confidence %d count %d", ids, out.ConfidenceID, out.Count)
	}
}

func TestConfidenceMapsToConfidenceID(t *testing.T) {
	typ, _ := securitysignal.Builtin().Lookup("content.secret")
	for confidence, want := range map[string]int{"low": 1, "medium": 2, "high": 3, "": 0} {
		e := signalEnvelope(typ, typ.Severity[0], 1)
		e.Signal.Confidence = confidence
		if out, _ := mapped(t, e); out.ConfidenceID != want {
			t.Errorf("confidence %q: confidence_id %d, want %d", confidence, out.ConfidenceID, want)
		}
	}
}

// The R1.6 producer's own signals fill 3004 and 3005: the role labels and
// the recipient are what the producer writes, not what the test invents.
func TestAdminAccessProducerFillsItsClass(t *testing.T) {
	cases := []struct {
		subjectType, subjectID string
		project                objectids.ProjectID
		change                 securityaudit.AccessChange
		class                  int
	}{
		{"role", "administration:investigators", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRolePermissions, Mode: "administration", Before: []string{"a"}, After: []string{"a", "b"}}, ClassEntityManagement},
		{"user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{}}, ClassUserAccessManagement},
	}
	s := loadSchema(t)
	for _, tc := range cases {
		event := securityaudit.NewAdminAccessChanged(securityaudit.AdminAccessChanged{
			ActorUserID: 7, SubjectType: tc.subjectType, SubjectID: tc.subjectID, TenantProjectID: objectids.ProjectIDFromTestNumber(uint64(tc.project)), Change: tc.change,
		})
		event.ID, event.Time = "0193a3f1-7c2e-7b6a-9d10-3c4e5f6a7b8c", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		in, ok := securitysignal.DeriveAdminAccessSignal(event)
		if !ok {
			t.Fatalf("%s: no signal", tc.change.Kind)
		}
		typ, _ := securitysignal.Builtin().Lookup(in.Type)
		e := signalEnvelope(typ, securitysignal.SeverityRow{Disposition: in.Disposition, Value: in.AttributeValue}, 1)
		e.Signal.Labels = in.Labels
		if in.TargetUserID > 0 {
			// Ingest replaces the user id by its surrogate.
			e.Target = &auditexport.Target{Type: "user", ID: recipient}
		}
		out, doc := mapped(t, e)
		if out.ClassUID != tc.class {
			t.Errorf("%s: class %d, want %d", tc.change.Kind, out.ClassUID, tc.class)
		}
		if problems := s.Validate(doc); len(problems) > 0 {
			t.Errorf("%s: %v", tc.change.Kind, problems)
		}
	}
}

func TestAuthenticationStatusFollowsTheType(t *testing.T) {
	for name, want := range map[string]int{
		"access.authn_failed": statusFailure, "access.authn_throttled": statusFailure,
		securitysignal.TypeAdminLocalSignin: statusSuccess,
	} {
		typ, _ := securitysignal.Builtin().Lookup(name)
		e := signalEnvelope(typ, typ.Severity[0], 1)
		// Whatever the disposition says, a failed attempt is never a success.
		e.Signal.Disposition = string(securitysignal.DispositionObserved)
		if out, _ := mapped(t, e); out.ClassUID != ClassAuthentication || out.StatusID != want {
			t.Errorf("%s: class %d status %d, want status %d", name, out.ClassUID, out.StatusID, want)
		}
	}
}

func TestEntityManagementNamesOneRoleOrIsAFinding(t *testing.T) {
	typ, _ := securitysignal.Builtin().Lookup(securitysignal.TypeAdminRoleChanged)
	build := func(kind string, roles ...string) auditexport.Event {
		e := signalEnvelope(typ, typ.Severity[0], 1)
		e.Signal.Labels = append(e.Signal.Labels, securitysignal.LabelKind+kind)
		for _, r := range roles {
			e.Signal.Labels = append(e.Signal.Labels, securitysignal.LabelRole+r)
		}
		return e
	}
	if out, _ := mapped(t, build("role_assignment", "helpdesk")); out.ClassUID != ClassEntityManagement || out.Entity.Name != "helpdesk" || out.ActivityID != 3 {
		t.Errorf("one role assigned: %+v", out)
	}
	if out, _ := mapped(t, build("role_created", "investigators")); out.ActivityID != 1 || out.TypeUID != 300401 {
		t.Errorf("role created: activity %d", out.ActivityID)
	}
	if out, _ := mapped(t, build("role_deleted", "investigators")); out.ActivityID != 4 {
		t.Errorf("role deleted: activity %d", out.ActivityID)
	}
	out, doc := mapped(t, build("role_assignment", "auditor", "helpdesk"))
	if out.ClassUID != ClassDetectionFinding || doc["entity"] != nil {
		t.Errorf("two roles: class %d entity %v, want a Detection Finding", out.ClassUID, doc["entity"])
	}
}

func TestAnUnknownTypeIsExportedAsAFindingTitledByItsType(t *testing.T) {
	typ, _ := securitysignal.Builtin().Lookup("content.secret")
	for _, name := range []string{"content.new_kind", "access.new_kind"} {
		e := signalEnvelope(typ, typ.Severity[0], 1)
		e.Signal.Type, e.Signal.Category = name, strings.SplitN(name, ".", 2)[0]
		out, doc := mapped(t, e)
		if out.ClassUID != ClassDetectionFinding || out.FindingInfo.Title != name || !slices.Equal(out.FindingInfo.Types, []string{name}) {
			t.Errorf("%s: %+v", name, out.FindingInfo)
		}
		if problems := loadSchema(t).Validate(doc); len(problems) > 0 {
			t.Errorf("%s: %v", name, problems)
		}
	}
	if _, err := Map(auditexport.Event{Time: "2026-12-03T09:30:00Z", Source: auditexport.SourceSecuritySignal}, nil); err != ErrNoEventID {
		t.Errorf("no event id: %v", err)
	}
}

// The derived refusals of #2366 are API Activity with a failure status: the
// principal, the operation and the calling workload, and no placeholder.
func TestDerivedRefusalsFillAPIActivity(t *testing.T) {
	for _, name := range []string{"access.credential_denied", "access.delegation_refused"} {
		typ, _ := securitysignal.Builtin().Lookup(name)
		out, _ := mapped(t, withClassFields(signalEnvelope(typ, typ.Severity[0], 7001)))
		if out.ClassUID != ClassAPIActivity || out.StatusID != statusFailure || out.ActivityID != activityOther {
			t.Fatalf("%s: class %d status %d activity %d", name, out.ClassUID, out.StatusID, out.ActivityID)
		}
		if out.Actor == nil || out.Actor.User == nil || out.Actor.User.UID != surrogate {
			t.Fatalf("%s: actor %+v", name, out.Actor)
		}
		if out.API == nil || out.API.Operation == "" || out.SrcEndpoint == nil || out.SrcEndpoint.SvcName != "elitea-worker" {
			t.Fatalf("%s: api %+v src_endpoint %+v", name, out.API, out.SrcEndpoint)
		}
	}
}

// A failed sign-in that named a known account has an unknown actor and the
// account as its target: the Authentication user is that account (#2357).
func TestAFailedSignInForAKnownAccountNamesItAsTheUser(t *testing.T) {
	typ, _ := securitysignal.Builtin().Lookup("access.authn_failed")
	e := withClassFields(signalEnvelope(typ, typ.Severity[0], 1))
	e.Actor = auditexport.Actor{Type: "unknown", ID: "unknown", Role: "subject"}
	e.Target = &auditexport.Target{Type: "user", ID: "s_target"}
	out, _ := mapped(t, e)
	if out.ClassUID != ClassAuthentication || out.User == nil || out.User.UID != "s_target" || out.StatusID != statusFailure {
		t.Fatalf("class %d user %+v status %d", out.ClassUID, out.User, out.StatusID)
	}
}

// anyRowValue is a value an event of the AnyValue row of disposition can
// carry: "other" for an open attribute, else a value of the closed set with
// no row of its own (resource.suspended's start: manual).
func anyRowValue(typ securitysignal.Type, disposition securitysignal.Disposition) string {
	for _, v := range typ.Attribute.Values {
		if !slices.ContainsFunc(typ.Severity, func(r securitysignal.SeverityRow) bool {
			return r.Disposition == disposition && r.Value == v
		}) {
			return v
		}
	}
	return "other"
}

// ADR-0064 F.4: each agentic administration type maps to its class. The
// client authorization is Authorize Session with the scopes as privileges,
// a refusal and a declined confirmation are failed API Activity, a critical
// apply is a successful one, and the derived burst is a Detection Finding.
func TestAgentAdministrationTypesMapToTheirClass(t *testing.T) {
	want := map[string]int{
		securitysignal.TypeAgentAdminClientAuthorized:     ClassAuthorizeSession,
		securitysignal.TypeAgentAdminRefused:              ClassAPIActivity,
		securitysignal.TypeAgentAdminCriticalApplied:      ClassAPIActivity,
		securitysignal.TypeAgentAdminConfirmationDeclined: ClassAPIActivity,
		securitysignal.TypeAgentAdminRefusalBurst:         ClassDetectionFinding,
	}
	if ClassAuthorizeSession != 3003 {
		t.Fatalf("Authorize Session is class %d, want 3003", ClassAuthorizeSession)
	}
	reg := securitysignal.Builtin()
	n := 7000
	for name, class := range want {
		typ, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		for _, row := range typ.Severity {
			n++
			out, _ := mapped(t, withClassFields(signalEnvelope(typ, row, n)))
			if out.ClassUID != class {
				t.Errorf("%s/%s: class %d, want %d", name, row.Value, out.ClassUID, class)
			}
		}
	}
	applied, _ := reg.Lookup(securitysignal.TypeAgentAdminCriticalApplied)
	out, _ := mapped(t, withClassFields(signalEnvelope(applied, applied.Severity[0], 7100)))
	if out.StatusID != statusSuccess || out.ActivityName != "Apply" {
		t.Errorf("a critical apply: status %d activity %q, want success Apply", out.StatusID, out.ActivityName)
	}
	refused, _ := reg.Lookup(securitysignal.TypeAgentAdminRefused)
	out, _ = mapped(t, withClassFields(signalEnvelope(refused, refused.Severity[0], 7101)))
	if out.StatusID != statusFailure || out.ActivityName != "Refuse" {
		t.Errorf("a refusal: status %d activity %q, want failure Refuse", out.StatusID, out.ActivityName)
	}
	authorized, _ := reg.Lookup(securitysignal.TypeAgentAdminClientAuthorized)
	out, _ = mapped(t, withClassFields(signalEnvelope(authorized, authorized.Severity[0], 7102)))
	if !slices.Equal(out.Privileges, []string{"admin:read", "admin:write"}) || out.User == nil {
		t.Errorf("an authorized client: user %v privileges %v", out.User, out.Privileges)
	}
}

// testTenant is the tenant of an envelope event for a test project number; 0 is
// the platform, which has no project.
func testTenant(project int64) auditexport.Tenant {
	if project == 0 {
		return auditexport.Tenant{}
	}
	text := objectids.ProjectIDFromTestNumber(uint64(project)).String()
	return auditexport.Tenant{ProjectGUID: &text}
}
