package objectids_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const canonical = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

// kind is one id type seen through plain functions, so that one table checks all eight.
type kind struct {
	name     string
	parse    func(string) (string, bool, error) // text, valid
	json     func(string) (string, error)       // unmarshal text, marshal again
	testText func(uint64) string
	order    func(a, b string) int
	scanText func(any) (string, error)
}

var refused = []string{
	"", "0", "7", "007", "-7", "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D", "0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d",
	"{0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d}", " 0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
	"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d ", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4dd",
	"0a1b2c3d_4e5f-4a6b-8c7d-9e0f1a2b3c4d", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4g", "urn:uuid:0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
}

func TestParseCanonicalOnly(t *testing.T) {
	for _, k := range kinds() {
		got, valid, err := k.parse(canonical)
		if err != nil || got != canonical || !valid {
			t.Errorf("%s: %q gives %q, %v, %v", k.name, canonical, got, valid, err)
		}
		for _, in := range refused {
			if _, _, err := k.parse(in); err == nil {
				t.Errorf("%s: %q was accepted", k.name, in)
			}
		}
	}
}

func TestNilGUIDParsesButIsNotValid(t *testing.T) {
	for _, k := range kinds() {
		got, valid, err := k.parse("00000000-0000-0000-0000-000000000000")
		if err != nil || valid || got != "00000000-0000-0000-0000-000000000000" {
			t.Errorf("%s: %q %v %v", k.name, got, valid, err)
		}
	}
}

func TestJSONIsAStringOfTheCanonicalForm(t *testing.T) {
	for _, k := range kinds() {
		if out, err := k.json(`"` + canonical + `"`); err != nil || out != `"`+canonical+`"` {
			t.Errorf("%s: %q %v", k.name, out, err)
		}
		if out, err := k.json("null"); err != nil || out != `"00000000-0000-0000-0000-000000000000"` {
			t.Errorf("%s null: %q %v", k.name, out, err)
		}
		for _, in := range []string{"7", "0", "7.5", "true", "{}", `"7"`, `""`, `"` + "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D" + `"`,
			`"00000000-0000-0000-0000-000000000000"`, "'" + canonical + "'", "`" + canonical + "`"} {
			if _, err := k.json(in); err == nil {
				t.Errorf("%s: JSON %s was accepted", k.name, in)
			}
		}
	}
}

func TestTestNumbersAndOrder(t *testing.T) {
	for _, k := range kinds() {
		if got := k.testText(42); got != "00000000-0000-0000-0000-000000000042" {
			t.Errorf("%s: %q", k.name, got)
		}
		if k.order(k.testText(1), k.testText(2)) >= 0 || k.order(k.testText(2), k.testText(1)) <= 0 || k.order(k.testText(3), k.testText(3)) != 0 {
			t.Errorf("%s: Compare is not an order", k.name)
		}
	}
}

func TestDatabaseReadsTextAndBytes(t *testing.T) {
	for _, k := range kinds() {
		if got, err := k.scanText(canonical); err != nil || got != canonical {
			t.Errorf("%s text: %q %v", k.name, got, err)
		}
		raw := []byte{0x0a, 0x1b, 0x2c, 0x3d, 0x4e, 0x5f, 0x4a, 0x6b, 0x8c, 0x7d, 0x9e, 0x0f, 0x1a, 0x2b, 0x3c, 0x4d}
		if got, err := k.scanText(raw); err != nil || got != canonical {
			t.Errorf("%s bytes: %q %v", k.name, got, err)
		}
		for _, bad := range []any{nil, int64(7), "7"} {
			if _, err := k.scanText(bad); err == nil {
				t.Errorf("%s: %#v was read", k.name, bad)
			}
		}
	}
}

func TestMapKeyLogAndText(t *testing.T) {
	a, _ := objectids.ParseProjectID(canonical)
	seen := map[objectids.ProjectID]string{a: "one"}
	b, _ := objectids.ParseProjectID(canonical)
	if seen[b] != "one" {
		t.Fatal("equal ids are not the same key")
	}
	var zero objectids.ProjectID
	if !zero.IsZero() || zero.Valid() {
		t.Fatal("the zero value is a project")
	}
	if got := fmt.Sprintf("%s %v", a, a); got != canonical+" "+canonical {
		t.Fatalf("got %q", got)
	}
	if got := slog.AnyValue(a).Resolve().String(); got != canonical {
		t.Fatalf("slog writes %q", got)
	}
	var viaMap map[objectids.ProjectID]int
	if err := json.Unmarshal([]byte(`{"`+canonical+`":1}`), &viaMap); err != nil || viaMap[a] != 1 {
		t.Fatalf("map key: %v %v", viaMap, err)
	}
	if err := json.Unmarshal([]byte(`{"7":1}`), &viaMap); err == nil {
		t.Fatal("a number is a map key")
	}
}

func kinds() []kind {
	return []kind{
		kindOf("ProjectID", objectids.ParseProjectID, objectids.ProjectIDFromTestNumber),
		kindOf("ConversationID", objectids.ParseConversationID, objectids.ConversationIDFromTestNumber),
		kindOf("ApplicationID", objectids.ParseApplicationID, objectids.ApplicationIDFromTestNumber),
		kindOf("ApplicationVersionID", objectids.ParseApplicationVersionID, objectids.ApplicationVersionIDFromTestNumber),
		kindOf("ToolkitID", objectids.ParseToolkitID, objectids.ToolkitIDFromTestNumber),
		kindOf("SkillID", objectids.ParseSkillID, objectids.SkillIDFromTestNumber),
		kindOf("SkillVersionID", objectids.ParseSkillVersionID, objectids.SkillVersionIDFromTestNumber),
		kindOf("AgentTeamID", objectids.ParseAgentTeamID, objectids.AgentTeamIDFromTestNumber),
		kindOf("UserID", objectids.ParseUserID, objectids.UserIDFromTestNumber),
		kindOf("RoleID", objectids.ParseRoleID, objectids.RoleIDFromTestNumber),
		kindOf("MessageID", objectids.ParseMessageID, objectids.MessageIDFromTestNumber),
		kindOf("ParticipantID", objectids.ParseParticipantID, objectids.ParticipantIDFromTestNumber),
		kindOf("ConfigurationID", objectids.ParseConfigurationID, objectids.ConfigurationIDFromTestNumber),
		kindOf("ReleaseID", objectids.ParseReleaseID, objectids.ReleaseIDFromTestNumber),
		kindOf("ListingID", objectids.ParseListingID, objectids.ListingIDFromTestNumber),
		kindOf("BucketID", objectids.ParseBucketID, objectids.BucketIDFromTestNumber),
		kindOf("NotificationID", objectids.ParseNotificationID, objectids.NotificationIDFromTestNumber),
		kindOf("FolderID", objectids.ParseFolderID, objectids.FolderIDFromTestNumber),
		kindOf("ScopeID", objectids.ParseScopeID, objectids.ScopeIDFromTestNumber),
		kindOf("GroupID", objectids.ParseGroupID, objectids.GroupIDFromTestNumber),
		kindOf("TokenID", objectids.ParseTokenID, objectids.TokenIDFromTestNumber),
		kindOf("ScimClientID", objectids.ParseScimClientID, objectids.ScimClientIDFromTestNumber),
		kindOf("ScimGroupID", objectids.ParseScimGroupID, objectids.ScimGroupIDFromTestNumber),
	}
}

// id is what every id type offers; the tests need no more than this.
type id[T any] interface {
	~[16]byte
	Valid() bool
	Compare(T) int
	String() string
}

func kindOf[T id[T]](name string, parse func(string) (T, error), fromTest func(uint64) T) kind {
	scanner := func(src any) (string, error) {
		var v T
		if err := any(&v).(interface{ Scan(any) error }).Scan(src); err != nil {
			return "", err
		}
		return v.String(), nil
	}
	return kind{
		name: name,
		parse: func(s string) (string, bool, error) {
			v, err := parse(s)
			return v.String(), v.Valid(), err
		},
		json: func(s string) (string, error) {
			var v T
			if err := json.Unmarshal([]byte(s), &v); err != nil {
				return "", err
			}
			out, err := json.Marshal(v)
			return string(out), err
		},
		testText: func(n uint64) string { return fromTest(n).String() },
		order: func(a, b string) int {
			x, _ := parse(a)
			y, _ := parse(b)
			return x.Compare(y)
		},
		scanText: scanner,
	}
}
