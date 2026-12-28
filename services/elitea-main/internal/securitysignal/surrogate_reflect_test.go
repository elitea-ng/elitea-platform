package securitysignal

// The ledger and its chain never hold a user id or an email (ADR-0058
// decision 7, issue 2327). This test walks the Go row struct, the entry and
// the canonical chained form with reflect and fails on a field named like a
// person's identity, and on any string field that is not listed below as
// holding a surrogate, a keyed digest, an enumeration or an id. A new field
// must either be listed here, with the reason it cannot hold a person's
// identity, or the test fails.

import (
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Field classes.
const (
	classSurrogate = "surrogate" // an issued subject surrogate; validate and Append enforce it
	classDigest    = "digest"    // a keyed digest "<key id>:<hex>"; validate enforces the form
	classEnum      = "enum"      // a closed or registry-checked enumeration
	classID        = "id"        // an id of a non-person object (event, run, agent, project...)
	classOther     = "other"     // listed with its reason
)

// stringFields lists every string (or []string) field reachable from Row,
// Entry and Canonical, as "Type.Field", with its class and why it cannot
// hold a user id or an email.
var stringFields = map[string]struct{ class, reason string }{
	"Row.Partition": {classID, "the project GUID, the nil GUID for the platform; a number for an old closed chain"},
	"Row.EventID":   {classID, "the signal's uuid"},

	"Entry.EventID":               {classID, "the signal's uuid"},
	"Entry.ClientKeyDigest":       {classDigest, "keyed digest of the client key"},
	"Entry.ClientKeyPrefixDigest": {classDigest, "keyed digest of the client key's /24 or /48 (rule counters only, not stored)"},
	"Entry.ClientKey": {classOther, "the limiter's clear client address, a side column outside the chain, " +
		"only on an access.* signal; nulled on erasure, truncated by the address sweeper"},

	"Canonical.Form":            {classEnum, "the constant CanonicalForm"},
	"Canonical.Partition":       {classID, "the project GUID, the nil GUID for the platform"},
	"Canonical.ProjectGUID":     {classID, "the project GUID, the nil GUID for the platform"},
	"Canonical.EventID":         {classID, "the signal's uuid"},
	"Canonical.Time":            {classOther, "a timestamp in timeLayout"},
	"Canonical.ClientKeyDigest": {classDigest, "keyed digest of the client key"},

	"Actor.Type": {classEnum, "actorTypes"},
	"Actor.ID": {classSurrogate, "an issued surrogate for a person (user, principal); " +
		"an agent's application id, or a system reference refused when it is a number; never an email"},
	"Actor.Role": {classEnum, "subject or affected"},

	"Target.Type": {classEnum, "the target kind (application, or user for a person)"},
	"Target.ID": {classSurrogate, "the agent (application) id, or, for a person target (type user), an issued " +
		"surrogate: a producer names a person by Input.TargetUserID only (checkInputShape), validate and Append " +
		"enforce the surrogate"},
	"Target.ReleaseID": {classID, "the agent release id"},

	"Correlation.CorrelationID":  {classID, "the execution id"},
	"Correlation.ConversationID": {classID, "the conversation uuid"},
	"Correlation.TraceID":        {classID, "the trace id"},

	"Signal.Type":            {classEnum, "registry type"},
	"Signal.TaxonomyVersion": {classEnum, "registry version"},
	"Signal.Category":        {classEnum, "first segment of the type"},
	"Signal.Severity":        {classEnum, "Severity"},
	"Signal.DefaultSeverity": {classEnum, "Severity"},
	"Signal.Confidence":      {classEnum, "Confidence"},
	"Signal.Disposition":     {classEnum, "Disposition"},
	"Signal.Attribution":     {classEnum, "resolved, unresolved, stale_lease, reconciled"},
	"Signal.Labels":          {classEnum, "bounded detector labels and reason codes, never matched text"},
	"Signal.FirstSeen":       {classOther, "a timestamp"},
	"Signal.LastSeen":        {classOther, "a timestamp"},
	"Signal.Folded":          {classID, "event, run and conversation uuids"},
	"Signal.DedupKey":        {classDigest, "keyed dedup key"},
	"Signal.Origin":          {classEnum, "server, client, client_attested"},
	"Signal.API":             {classOther, "a route template or an operation name, validated against the Name grammar at ingest"},
	"SignalEndpoint.SvcName": {classEnum, "SourceServices"},

	"SignalDetector.Component": {classEnum, "the detecting component"},
	"SignalDetector.Name":      {classEnum, "the detector name"},
	"SignalDetector.Type":      {classEnum, "the detector type"},

	"SignalProvenance.Kind":       {classEnum, "provenance kind"},
	"SignalProvenance.Toolkit":    {classID, "toolkit id"},
	"SignalProvenance.MCPServer":  {classID, "MCP server id"},
	"SignalProvenance.DocumentID": {classID, "document id"},
	"SignalProvenance.URLHost":    {classOther, "a host name, validated against its grammar at ingest"},
	"SignalProvenance.Author":     {classSurrogate, "an issued surrogate of the author"},
	"SignalProvenance.Digest":     {classDigest, "keyed digest of the untrusted part"},

	"SignalLocator.StepRef": {classID, "the step reference"},

	"SignalEvidence.Digest": {classDigest, "keyed digest of the stored artifact"},
	"SignalEvidence.Ref":    {classID, "a signed capability reference"},
}

// forbiddenName matches a field or tag that names a person's identity.
var forbiddenName = regexp.MustCompile(`(?i)^(user_?id|e_?mail|actor_?id|principal)$`)

func walkStringFields(t *testing.T, typ reflect.Type, seen map[reflect.Type]bool, found map[string]bool) {
	t.Helper()
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || seen[typ] || typ.PkgPath() != reflect.TypeFor[Entry]().PkgPath() {
		return
	}
	seen[typ] = true
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		for _, name := range []string{f.Name, tag} {
			if name != "" && forbiddenName.MatchString(name) {
				t.Errorf("%s.%s: a field named %q can hold a person's identity", typ.Name(), f.Name, name)
			}
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.String {
			key := typ.Name() + "." + f.Name
			found[key] = true
			if _, ok := stringFields[key]; !ok {
				t.Errorf("%s is a string field that is not listed as a surrogate, digest, enumeration or id", key)
			}
		}
		walkStringFields(t, f.Type, seen, found)
	}
}

func TestLedgerAndChainHoldNoUserIDOrEmail(t *testing.T) {
	seen, found := map[reflect.Type]bool{}, map[string]bool{}
	for _, typ := range []reflect.Type{reflect.TypeFor[Row](), reflect.TypeFor[Entry](), reflect.TypeFor[Canonical]()} {
		walkStringFields(t, typ, seen, found)
	}
	for key := range stringFields {
		if !found[key] {
			t.Errorf("%s is listed but no longer exists: remove it", key)
		}
	}
}

// TestEverySurrogateFieldIsEnforced: a field listed as a surrogate must be
// refused when it holds a user id or an email, and checked against the
// subjects table by Append.
func TestEverySurrogateFieldIsEnforced(t *testing.T) {
	set := map[string]func(*Entry, string){
		"Actor.ID": func(e *Entry, v string) { e.Actor.ID = v },
		"SignalProvenance.Author": func(e *Entry, v string) {
			e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: v}
		},
		// A person target (type user); an agent target keeps its id.
		"Target.ID": func(e *Entry, v string) { e.Target = &Target{Type: "user", ID: v} },
	}
	var listed []string
	for key, f := range stringFields {
		if f.class == classSurrogate {
			listed = append(listed, key)
		}
	}
	slices.Sort(listed)
	if want := []string{"Actor.ID", "SignalProvenance.Author", "Target.ID"}; !slices.Equal(listed, want) {
		t.Fatalf("surrogate fields %v: add the new one to this test", listed)
	}
	for key, put := range set {
		for _, v := range []string{"42", "alice@example.com", "alice"} {
			e := testEntry(3, 1)
			put(&e, v)
			if err := e.validate(); !errors.Is(err, ErrInvalidEntry) {
				t.Fatalf("%s = %q accepted: %v", key, v, err)
			}
		}
		e := testEntry(3, 1)
		put(&e, testSurrogate)
		found := false
		for _, f := range e.subjectSurrogates() {
			found = found || f.surrogate == testSurrogate
		}
		if !found {
			t.Fatalf("%s is not checked against the subjects table", key)
		}
	}
}

// TestEveryDigestFieldRefusesAClearValue: a field listed as a digest only
// takes the keyed form, so a clear identity cannot be chained there.
func TestEveryDigestFieldRefusesAClearValue(t *testing.T) {
	set := map[string]func(*Entry, string){
		"Entry.ClientKeyDigest":       func(e *Entry, v string) { e.ClientKeyDigest = v },
		"Entry.ClientKeyPrefixDigest": func(e *Entry, v string) { e.ClientKeyPrefixDigest = v },
		"Canonical.ClientKeyDigest":   func(e *Entry, v string) { e.ClientKeyDigest = v },
		"Signal.DedupKey":             func(e *Entry, v string) { e.Signal.DedupKey = v },
		"SignalProvenance.Digest": func(e *Entry, v string) {
			e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Digest: v}
		},
		"SignalEvidence.Digest": func(e *Entry, v string) { e.Signal.Evidence = &SignalEvidence{Digest: v} },
	}
	for key, f := range stringFields {
		if f.class != classDigest {
			continue
		}
		put, ok := set[key]
		if !ok {
			t.Fatalf("digest field %s: add it to this test", key)
		}
		for _, v := range []string{"42", "alice@example.com", "k1:alice@example.com"} {
			e := testEntry(3, 1)
			put(&e, v)
			if err := e.validate(); !errors.Is(err, ErrInvalidEntry) {
				t.Fatalf("%s = %q accepted: %v", key, v, err)
			}
		}
	}
}
