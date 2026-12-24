package objectids_test

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const uuidOID, uuidArrayOID = pgtype.UUIDOID, pgtype.UUIDArrayOID

func roundTrip[T any](t *testing.T, m *pgtype.Map, oid uint32, format int16, in T, out any) {
	t.Helper()
	buf, err := m.Encode(oid, format, in, nil)
	if err != nil {
		t.Fatalf("encode %T: %v", in, err)
	}
	if err := m.Scan(oid, format, buf, out); err != nil {
		t.Fatalf("scan into %T: %v", out, err)
	}
}

func TestPgxWritesAndReadsAUUIDColumn(t *testing.T) {
	m := pgtype.NewMap()
	want, _ := objectids.ParseToolkitID(canonical)
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		var got objectids.ToolkitID
		roundTrip(t, m, uuidOID, format, want, &got)
		if got != want {
			t.Errorf("format %d: %s", format, got)
		}
	}
	// The wire form is the bytes of the GUID.
	buf, _ := m.Encode(uuidOID, pgtype.BinaryFormatCode, want, nil)
	if len(buf) != 16 || buf[0] != 0x0a || buf[15] != 0x4d {
		t.Errorf("binary form % x", buf)
	}
}

func TestPgxZeroIsTheNilGUIDAndNULLNeedsAPointer(t *testing.T) {
	m := pgtype.NewMap()
	var zero objectids.ProjectID
	buf, err := m.Encode(uuidOID, pgtype.BinaryFormatCode, zero, nil)
	if err != nil || len(buf) != 16 || buf[0] != 0 {
		t.Fatalf("the zero value: % x %v", buf, err)
	}
	// NULL into a plain id is an error.
	var plain objectids.ProjectID
	if err := m.Scan(uuidOID, pgtype.BinaryFormatCode, nil, &plain); err == nil {
		t.Error("NULL was read into a plain id")
	}
	// NULL into a pointer is nil; a value is a pointer to it.
	var ptr *objectids.ProjectID
	if err := m.Scan(uuidOID, pgtype.BinaryFormatCode, nil, &ptr); err != nil || ptr != nil {
		t.Errorf("NULL into a pointer: %v %v", ptr, err)
	}
	id, _ := objectids.ParseProjectID(canonical)
	buf, _ = m.Encode(uuidOID, pgtype.BinaryFormatCode, id, nil)
	if err := m.Scan(uuidOID, pgtype.BinaryFormatCode, buf, &ptr); err != nil || ptr == nil || *ptr != id {
		t.Errorf("a value into a pointer: %v %v", ptr, err)
	}
	// A nil pointer is written as NULL.
	var none *objectids.ProjectID
	buf, err = m.Encode(uuidOID, pgtype.BinaryFormatCode, none, nil)
	if err != nil || buf != nil {
		t.Errorf("a nil pointer: % x %v", buf, err)
	}
}

func TestPgxArrays(t *testing.T) {
	m := pgtype.NewMap()
	a := objectids.ApplicationIDFromTestNumber(1)
	b := objectids.ApplicationIDFromTestNumber(2)
	in := []objectids.ApplicationID{a, b}
	var out []objectids.ApplicationID
	roundTrip(t, m, uuidArrayOID, pgtype.BinaryFormatCode, in, &out)
	if len(out) != 2 || out[0] != a || out[1] != b {
		t.Errorf("binary: %v", out)
	}
	out = nil
	roundTrip(t, m, uuidArrayOID, pgtype.TextFormatCode, in, &out)
	if len(out) != 2 || out[0] != a || out[1] != b {
		t.Errorf("text: %v", out)
	}
	// An array with a NULL element is refused for plain ids, and read for pointers.
	var withNull []*objectids.ApplicationID
	buf, _ := m.Encode(uuidArrayOID, pgtype.BinaryFormatCode, []*objectids.ApplicationID{&a, nil}, nil)
	if err := m.Scan(uuidArrayOID, pgtype.BinaryFormatCode, buf, &withNull); err != nil || len(withNull) != 2 || withNull[1] != nil || *withNull[0] != a {
		t.Errorf("pointers: %v %v", withNull, err)
	}
	var plain []objectids.ApplicationID
	if err := m.Scan(uuidArrayOID, pgtype.BinaryFormatCode, buf, &plain); err == nil {
		t.Error("a NULL element was read into a plain id")
	}
	// A nil slice is NULL; an empty one is an empty array.
	if buf, err := m.Encode(uuidArrayOID, pgtype.BinaryFormatCode, []objectids.ApplicationID(nil), nil); err != nil || buf != nil {
		t.Errorf("nil slice: % x %v", buf, err)
	}
}

func TestEveryTypeIsAUUID(t *testing.T) {
	m := pgtype.NewMap()
	check := func(name string, in, out any) {
		roundTrip(t, m, uuidOID, pgtype.BinaryFormatCode, in, out)
		_ = name
	}
	var p objectids.ProjectID
	var c objectids.ConversationID
	var v objectids.ApplicationVersionID
	var s objectids.SkillID
	var sv objectids.SkillVersionID
	var team objectids.AgentTeamID
	var o objectids.ObjectID
	var user objectids.UserID
	var role objectids.RoleID
	var msg objectids.MessageID
	var part objectids.ParticipantID
	var cfg objectids.ConfigurationID
	var rel objectids.ReleaseID
	var lst objectids.ListingID
	var bkt objectids.BucketID
	var ntf objectids.NotificationID
	var fld objectids.FolderID
	check("project", objectids.ProjectIDFromTestNumber(1), &p)
	check("chat", objectids.ConversationIDFromTestNumber(2), &c)
	check("version", objectids.ApplicationVersionIDFromTestNumber(3), &v)
	check("skill", objectids.SkillIDFromTestNumber(4), &s)
	check("skill version", objectids.SkillVersionIDFromTestNumber(5), &sv)
	check("team", objectids.AgentTeamIDFromTestNumber(6), &team)
	check("object", objectids.ObjectIDFromTestNumber(7), &o)
	check("user", objectids.UserIDFromTestNumber(10), &user)
	check("role", objectids.RoleIDFromTestNumber(11), &role)
	check("message", objectids.MessageIDFromTestNumber(12), &msg)
	check("participant", objectids.ParticipantIDFromTestNumber(13), &part)
	check("configuration", objectids.ConfigurationIDFromTestNumber(14), &cfg)
	check("release", objectids.ReleaseIDFromTestNumber(15), &rel)
	check("listing", objectids.ListingIDFromTestNumber(16), &lst)
	check("bucket", objectids.BucketIDFromTestNumber(17), &bkt)
	check("notification", objectids.NotificationIDFromTestNumber(18), &ntf)
	check("folder", objectids.FolderIDFromTestNumber(19), &fld)
	if user.String() != "00000000-0000-0000-0000-000000000010" || fld.String() != "00000000-0000-0000-0000-000000000019" {
		t.Errorf("%s %s", user, fld)
	}
	if p.String() != "00000000-0000-0000-0000-000000000001" || o.String() != "00000000-0000-0000-0000-000000000007" || team.String() != "00000000-0000-0000-0000-000000000006" {
		t.Errorf("%s %s %s", p, o, team)
	}
}

func TestJSONOmitzeroAndNull(t *testing.T) {
	type body struct {
		Project objectids.ProjectID  `json:"project_id,omitzero"`
		Team    *objectids.ProjectID `json:"team_id"`
		Always  objectids.SkillID    `json:"skill_id"`
	}
	out, err := json.Marshal(body{})
	if err != nil || string(out) != `{"team_id":null,"skill_id":"00000000-0000-0000-0000-000000000000"}` {
		t.Fatalf("%s %v", out, err)
	}
	id := objectids.ProjectIDFromTestNumber(5)
	out, _ = json.Marshal(body{Project: id, Team: &id})
	if want := `{"project_id":"00000000-0000-0000-0000-000000000005","team_id":"00000000-0000-0000-0000-000000000005","skill_id":"00000000-0000-0000-0000-000000000000"}`; string(out) != want {
		t.Fatalf("%s", out)
	}
	var in body
	if err := json.Unmarshal([]byte(`{"project_id":null,"team_id":null}`), &in); err != nil || !in.Project.IsZero() || in.Team != nil {
		t.Fatalf("null: %+v %v", in, err)
	}
	if err := json.Unmarshal([]byte(`{"project_id":7}`), &in); err == nil {
		t.Fatal("a number was read")
	}
}

func TestPGConversions(t *testing.T) {
	id := objectids.ToolkitIDFromTestNumber(9)
	v := objectids.PG(id)
	if !v.Valid || v.Bytes != id {
		t.Fatal("PG")
	}
	if back, ok := objectids.FromPG[objectids.ToolkitID](v); !ok || back != id {
		t.Fatal("FromPG")
	}
	if _, ok := objectids.FromPG[objectids.ToolkitID](objectids.PGOpt[objectids.ToolkitID](nil)); ok {
		t.Fatal("NULL is an id")
	}
	if p := objectids.FromPGOpt[objectids.ToolkitID](objectids.PG(objectids.ToolkitID{})); p != nil {
		t.Fatal("the nil GUID is an object")
	}
	if p := objectids.FromPGOpt[objectids.ToolkitID](v); p == nil || *p != id {
		t.Fatal("FromPGOpt")
	}
	list := objectids.PGs([]objectids.ToolkitID{id, id})
	if back, ok := objectids.FromPGs[objectids.ToolkitID](list); !ok || len(back) != 2 || back[1] != id {
		t.Fatal("lists")
	}
	if _, ok := objectids.FromPGs[objectids.ToolkitID]([]pgtype.UUID{{}}); ok {
		t.Fatal("a NULL element")
	}
	if objectids.PGs([]objectids.ToolkitID(nil)) != nil {
		t.Fatal("nil list")
	}
}
