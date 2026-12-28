package securityaudit

// The entries written by 8.x still verify (the check of the audit chain reads
// the stored form of every event as it was chained).
//
// The bytes of these tests are made with copies of the types of v8.0.0 (the
// v8* types below, verbatim from `git show v8.0.0:.../event.go`,
// `.../elevation.go` and `.../access_changed.go`), not with today's types: an
// old row is evidence and its hash covers the bytes that version wrote.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type v8Envelope struct {
	SpecVersion     string      `json:"specversion"`
	ID              string      `json:"id"`
	Source          string      `json:"source"`
	Type            string      `json:"type"`
	Subject         string      `json:"subject,omitempty"`
	Time            string      `json:"time"`
	DataContentType string      `json:"datacontenttype"`
	DataSchema      string      `json:"dataschema"`
	PartitionKey    string      `json:"partitionkey"`
	Sequence        string      `json:"sequence"`
	OCSFClassUID    int         `json:"ocsfclassuid"`
	OCSFCategoryUID int         `json:"ocsfcategoryuid"`
	Data            v8EventData `json:"data"`
}

type v8EventData struct {
	TenantProjectID      int64            `json:"tenant_project_id"`
	Action               string           `json:"action"`
	Effect               string           `json:"effect,omitempty"`
	Reasons              []string         `json:"reasons"`
	PrincipalRef         string           `json:"principal_ref,omitempty"`
	ActorChain           []string         `json:"actor_chain"`
	ActorFidelity        string           `json:"actor_fidelity,omitempty"`
	CallingApplicationID string           `json:"calling_application_id,omitempty"`
	AuthenticationRef    string           `json:"authentication_ref,omitempty"`
	AgentBindingID       string           `json:"agent_binding_id,omitempty"`
	AuthorityID          string           `json:"authority_id,omitempty"`
	MandateRef           string           `json:"mandate_ref,omitempty"`
	DelegationRef        string           `json:"delegation_ref,omitempty"`
	GrantRef             string           `json:"grant_ref,omitempty"`
	WorkloadID           string           `json:"workload_id,omitempty"`
	ExecutionID          string           `json:"execution_id,omitempty"`
	InvocationID         string           `json:"invocation_id,omitempty"`
	DecisionID           string           `json:"decision_id,omitempty"`
	ResourceType         string           `json:"resource_type,omitempty"`
	ResourceID           string           `json:"resource_id,omitempty"`
	PolicyRevisionID     string           `json:"policy_revision_id,omitempty"`
	AuthorizationEpoch   int64            `json:"authorization_epoch"`
	RevocationEpoch      int64            `json:"revocation_epoch"`
	Arrangement          string           `json:"arrangement,omitempty"`
	CorrelationID        string           `json:"correlation_id,omitempty"`
	ChainHead            string           `json:"chain_head,omitempty"`
	ChainLength          int64            `json:"chain_length,omitempty"`
	ToolName             string           `json:"tool_name,omitempty"`
	ToolkitName          string           `json:"toolkit_name,omitempty"`
	ArgumentsDigest      string           `json:"arguments_digest,omitempty"`
	Access               *v8AccessData    `json:"access,omitempty"`
	Elevation            *v8ElevationData `json:"elevation,omitempty"`
}

type v8ElevationData struct {
	Action       string `json:"action"`
	Source       string `json:"source"`
	ElevationID  string `json:"elevation_id,omitempty"`
	UserID       int64  `json:"user_id,omitempty"`
	Level        string `json:"level,omitempty"`
	Path         string `json:"path,omitempty"`
	ReasonCode   string `json:"reason_code,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	EndReason    string `json:"end_reason,omitempty"`
	NoteID       string `json:"note_id,omitempty"`
	NoteLength   *int   `json:"note_length,omitempty"`
	CredentialID string `json:"credential_id,omitempty"`
}

type v8AccessData struct {
	Kind        string            `json:"kind"`
	Mode        string            `json:"mode,omitempty"`
	Source      string            `json:"source,omitempty"`
	Before      []string          `json:"before"`
	After       []string          `json:"after"`
	Fields      []string          `json:"fields,omitempty"`
	ElevationID string            `json:"elevation_id,omitempty"`
	ReasonCode  string            `json:"reason_code,omitempty"`
	Membership  *v8MembershipData `json:"membership,omitempty"`
	LockedRoles []string          `json:"locked_roles,omitempty"`
}

type v8MembershipData struct {
	ActorIsMember        bool `json:"actor_is_member"`
	MemberHoldsAdminRole bool `json:"member_holds_admin_role"`
	Bulk                 bool `json:"bulk"`
}

// v9ElevationData is the shape of 9.0.0 and 9.0.1: the person is a GUID.
type v9ElevationData struct {
	UserID objectids.UserID `json:"user_id,omitzero"`
}

const (
	v8ElevationUser = 45
	v8Seq           = 5
)

var v8Prev = Hash{9, 9, 9}

// v8Row is the entry 5 of a chain, as 8.x wrote it (stored as jsonb gives it
// back: keys reordered), with its hash over the bytes of v8.
func v8Row(t *testing.T, typ EventType, data v8EventData) (StoredRow, []byte) {
	t.Helper()
	class := ocsfClasses[typ]
	subject := ""
	if data.ResourceType != "" && data.ResourceID != "" {
		subject = data.ResourceType + "/" + data.ResourceID
	}
	const id = "0192f0c1-7b6e-7c3a-8f00-00000000000a"
	written, err := json.Marshal(v8Envelope{
		SpecVersion: SpecVersion, ID: id, Source: "elitea-main/test", Type: string(typ), Subject: subject,
		Time:            time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		DataContentType: DataContentType, DataSchema: DataSchema, PartitionKey: "0", Sequence: FormatSequence(v8Seq),
		OCSFClassUID: class, OCSFCategoryUID: class / 1000, Data: data,
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := ChainHash(v8Prev, written)
	return StoredRow{
		Seq: 105, PartitionKey: "0", PartitionSeq: v8Seq, EventID: id,
		Event: asJSONB(t, written), PrevHash: v8Prev[:], Hash: hash[:],
	}, written
}

// asJSONB is what the database gives back for a stored event: the same value
// with the keys in another order.
func asJSONB(t *testing.T, written []byte) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(written))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func checkEntry5(row StoredRow) *Break {
	return NewChainVerifier("0", v8Seq, v8Prev).Check(row)
}

func v8Data(action string) v8EventData {
	return v8EventData{
		TenantProjectID: 0, Action: action, Effect: "allow", Reasons: []string{"grant.matched"},
		PrincipalRef: "user:7", ActorChain: []string{"agent:a1", "user:7"}, ActorFidelity: "native_act",
		AuthenticationRef: "pat:991", ResourceType: "user", ResourceID: "45", AuthorizationEpoch: 4, RevocationEpoch: 2,
		CorrelationID: "trace-1",
	}
}

func v8ElevationEvent(action ElevationAction) v8EventData {
	step := &v8ElevationData{
		Action: string(action), Source: ElevationSourceConsole, ElevationID: sampleElevationID, UserID: v8ElevationUser,
		Level: "admin", Path: "approved", ReasonCode: "incident", ExpiresAt: "2026-11-24T10:00:00Z",
	}
	switch action {
	case ElevationEnded:
		step.EndReason = "holder"
	case ElevationExpired:
		step.EndReason, step.Source = "expired", ElevationSourceSystem
	case ElevationNoteAdded:
		length := 12
		step.NoteID, step.NoteLength = "note-7", &length
	case ElevationCredentialIssued, ElevationCredentialRevoked:
		step = &v8ElevationData{Action: string(action), Source: ElevationSourceOperator, CredentialID: "cred-3", Level: "super_admin"}
	case ElevationCredentialUsed:
		step.CredentialID, step.Path = "cred-3", "sealed"
	case ElevationLocalAdminSignin:
		step = &v8ElevationData{Action: string(action), Source: ElevationSourceConsole, UserID: v8ElevationUser}
	}
	data := v8Data(action.EventAction())
	data.Elevation = step
	if step.UserID == 0 {
		data.ResourceType, data.ResourceID = "sealed_credential", "cred-3"
	}
	return data
}

// The cause of the false break: the reader of a stored event decodes the
// elevation step, and since 9.0.0 its person is a GUID. The bytes of 8.x hold
// a number there, so the decode failed and the chain was reported broken at
// the entry although its hash is right.
func TestAnElevationEntryOfV8HoldsANumberAndItsHashIsRight(t *testing.T) {
	row, written := v8Row(t, TypeAdminElevation, v8ElevationEvent(ElevationStarted))
	if !strings.Contains(string(written), `"user_id":45,`) {
		t.Fatalf("the bytes of v8 hold no number: %s", written)
	}
	want := ChainHash(v8Prev, written)
	if !bytes.Equal(row.Hash, want[:]) {
		t.Fatal("the stored hash is not the hash of the bytes v8 wrote")
	}
	var v9 struct {
		Data struct {
			Elevation v9ElevationData `json:"elevation"`
		} `json:"data"`
	}
	if err := json.Unmarshal(row.Event, &v9); err == nil {
		t.Fatal("the shape of 9.0.0 decodes a number as the person: the cause is not this")
	}
	if brk := checkEntry5(row); brk != nil {
		t.Fatalf("the entry written by 8.x does not verify: %+v", brk)
	}
	_, again, err := recanonicalize(row.Event)
	if err != nil || !bytes.Equal(again, written) {
		t.Fatalf("the stored event does not recanonicalise to the bytes that were hashed: %v\n%s\n%s", err, again, written)
	}
}

// One golden entry with the bytes written out, so a change of a tag, of the
// order or of the number form shows as a diff of text. The same data through
// the copied types of v8 gives the same bytes.
func TestAnElevationEntryOfV8InTheBytesItWasWrittenIn(t *testing.T) {
	const written = `{"specversion":"1.0","id":"0192f0c1-7b6e-7c3a-8f00-00000000000a","source":"elitea-main/test",` +
		`"type":"ai.elitea.security.v1.admin.elevation","subject":"elevation/0b7c2d4e-0000-4000-8000-000000000001",` +
		`"time":"2026-11-24T09:00:00Z","datacontenttype":"application/json","dataschema":"urn:elitea:security-audit:v1",` +
		`"partitionkey":"0","sequence":"00000000000000000005","ocsfclassuid":3005,"ocsfcategoryuid":3,` +
		`"data":{"tenant_project_id":0,"action":"admin.elevation.started","effect":"allow",` +
		`"reasons":["action:started","source:console"],"principal_ref":"user:7","actor_chain":[],` +
		`"resource_type":"elevation","resource_id":"0b7c2d4e-0000-4000-8000-000000000001",` +
		`"authorization_epoch":0,"revocation_epoch":0,` +
		`"elevation":{"action":"started","source":"console","elevation_id":"0b7c2d4e-0000-4000-8000-000000000001",` +
		`"user_id":45,"level":"admin","path":"approved","reason_code":"incident"}}}`
	row, built := v8Row(t, TypeAdminElevation, v8EventData{
		Action: "admin.elevation.started", Effect: "allow", Reasons: []string{"action:started", "source:console"},
		PrincipalRef: "user:7", ActorChain: []string{}, ResourceType: "elevation", ResourceID: sampleElevationID,
		Elevation: &v8ElevationData{Action: "started", Source: ElevationSourceConsole, ElevationID: sampleElevationID,
			UserID: v8ElevationUser, Level: "admin", Path: "approved", ReasonCode: "incident"},
	})
	if string(built) != written {
		t.Fatalf("the types of v8 give other bytes:\n%s\n%s", built, written)
	}
	hash := ChainHash(v8Prev, []byte(written))
	if !bytes.Equal(row.Hash, hash[:]) {
		t.Fatal("hash")
	}
	if brk := checkEntry5(row); brk != nil {
		t.Fatalf("%+v", brk)
	}
}

// Every event type, every elevation action and every access change kind as 8.x
// wrote them verifies and recanonicalises to its own bytes.
func TestEveryEntryOfV8StillVerifies(t *testing.T) {
	check := func(t *testing.T, typ EventType, data v8EventData) {
		t.Helper()
		row, written := v8Row(t, typ, data)
		if brk := checkEntry5(row); brk != nil {
			t.Fatalf("%+v", brk)
		}
		if _, again, err := recanonicalize(row.Event); err != nil || !bytes.Equal(again, written) {
			t.Fatalf("recanonicalize: %v", err)
		}
	}
	for typ := range ocsfClasses {
		if typ == TypeAdminElevation || typ == TypeAdminAccessChanged {
			continue
		}
		t.Run(string(typ), func(t *testing.T) { check(t, typ, v8Data("probe.run")) })
	}
	for _, action := range ElevationActions() {
		t.Run("elevation/"+string(action), func(t *testing.T) { check(t, TypeAdminElevation, v8ElevationEvent(action)) })
	}
	for _, kind := range AccessChangeKinds() {
		t.Run("access/"+string(kind), func(t *testing.T) {
			data := v8Data(kind.Action())
			data.Access = &v8AccessData{
				Kind: string(kind), Mode: "administration", Source: "console", Before: []string{"viewer"}, After: []string{"admin"},
				Fields: []string{"roles"}, ElevationID: sampleElevationID, ReasonCode: "incident",
				Membership: &v8MembershipData{ActorIsMember: true, Bulk: true}, LockedRoles: []string{"administration:super_admin"},
			}
			check(t, TypeAdminAccessChanged, data)
			data.Access = &v8AccessData{Kind: string(kind), Before: []string{}, After: []string{}}
			check(t, TypeAdminAccessChanged, data)
		})
	}
}

// Strictness stays: an old entry is verified byte for byte, so a changed
// number, another form of the number and a GUID of the wrong schema break the
// chain; so does a number in a new entry.
func TestAnElevationEntryThatDiffersFromWhatWasWrittenBreaksTheChain(t *testing.T) {
	row, written := v8Row(t, TypeAdminElevation, v8ElevationEvent(ElevationStarted))
	reshape := func(from, to string) StoredRow {
		changed := bytes.Replace(written, []byte(from), []byte(to), 1)
		if bytes.Equal(changed, written) {
			t.Fatalf("%q is not in the bytes", from)
		}
		return StoredRow{Seq: row.Seq, PartitionKey: "0", PartitionSeq: v8Seq, EventID: row.EventID,
			Event: asJSONB(t, changed), PrevHash: row.PrevHash, Hash: row.Hash}
	}
	// the hash stays the one of the original bytes
	if brk := checkEntry5(reshape(`"user_id":45`, `"user_id":46`)); brk == nil || !strings.Contains(brk.Reason, "hash does not match") {
		t.Fatalf("a changed number: %+v", brk)
	}
	if brk := checkEntry5(reshape(`"user_id":45`, `"user_id":"00000000-0000-4000-8000-00000000002d"`)); brk == nil || !strings.Contains(brk.Reason, "hash does not match") {
		t.Fatalf("a number replaced by a GUID: %+v", brk)
	}
	// the hash is of the changed bytes: the form itself is refused
	rehash := func(from, to string) *Break {
		changed := bytes.Replace(written, []byte(from), []byte(to), 1)
		hash := ChainHash(v8Prev, changed)
		return checkEntry5(StoredRow{Seq: row.Seq, PartitionKey: "0", PartitionSeq: v8Seq, EventID: row.EventID,
			Event: asJSONB(t, changed), PrevHash: row.PrevHash, Hash: hash[:]})
	}
	for name, form := range map[string]string{
		"a fraction": `45.5`, "a zero": `0`, "a negative": `-45`, "a string number": `"45"`,
		"an exponent": `4.5e1`, "a boolean": `true`, "an object": `{}`,
	} {
		brk := rehash(`"user_id":45`, `"user_id":`+form)
		if brk == nil || !strings.Contains(brk.Reason, "does not decode") {
			t.Errorf("%s: %+v", name, brk)
		}
	}
	// The number form is a form of the schema v1 only.
	event := sampleElevationEvent(sampleElevationChange(ElevationStarted)).OnPlatform()
	canonical, err := event.Canonical(v8Seq)
	if err != nil {
		t.Fatal(err)
	}
	guid := objectids.UserIDFromTestNumber(42).String()
	if !bytes.Contains(canonical, []byte(`"user_id":"`+guid+`"`)) || !bytes.Contains(canonical, []byte(DataSchemaV2)) {
		t.Fatalf("a new entry: %s", canonical)
	}
	verifyNew := func(canonical []byte) *Break {
		hash := ChainHash(v8Prev, canonical)
		return NewChainVerifier(event.PartitionKey(), v8Seq, v8Prev).Check(StoredRow{
			Seq: 1, PartitionKey: event.PartitionKey(), PartitionSeq: v8Seq, EventID: event.ID,
			Event: asJSONB(t, canonical), PrevHash: v8Prev[:], Hash: hash[:]})
	}
	if brk := verifyNew(canonical); brk != nil {
		t.Fatalf("an entry written today: %+v", brk)
	}
	withNumber := bytes.Replace(canonical, []byte(`"user_id":"`+guid+`"`), []byte(`"user_id":42`), 1)
	if brk := verifyNew(withNumber); brk == nil || !strings.Contains(brk.Reason, "data schema") {
		t.Fatalf("a number in an entry of the GUID chains: %+v", brk)
	}
}

// A 9.0 installation that never had an old chain wrote the elevation entries
// on the old partition name, in the schema v1, with the person as a GUID. They
// verify as they are, as they did before this change.
func TestAnElevationEntryOfV9OnTheOldPartitionNameStillVerifies(t *testing.T) {
	event := sampleElevationEvent(sampleElevationChange(ElevationStarted))
	canonical, err := event.Canonical(v8Seq)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(canonical, []byte(DataSchema)) || !bytes.Contains(canonical, []byte(`"user_id":"`)) {
		t.Fatalf("%s", canonical)
	}
	hash := ChainHash(v8Prev, canonical)
	row := StoredRow{Seq: 1, PartitionKey: "0", PartitionSeq: v8Seq, EventID: event.ID,
		Event: asJSONB(t, canonical), PrevHash: v8Prev[:], Hash: hash[:]}
	if brk := checkEntry5(row); brk != nil {
		t.Fatalf("%+v", brk)
	}
}
