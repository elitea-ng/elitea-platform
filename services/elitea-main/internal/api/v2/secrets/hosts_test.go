package secrets

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const hostsVaultDoc = `{
  "secrets": {"api": "k1", "shared": "k2"},
  "hidden_secrets": {},
  "external_access": {"shared": true, "api": true},
  "allowed_hosts": {"api": ["api.example.com", "*.example.org"]}
}`

func encodedStored(t *testing.T, v vaultData) storedVault {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var stored storedVault
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

// Fails without the change: the handler's document dropped external_access and
// knew no allowed_hosts, so every write erased both.
func TestVaultDataKeepsExternalAccessAndHostsThroughAWrite(t *testing.T) {
	v := decodeVault(t, hostsVaultDoc)
	v.Secrets["new"] = "k3"
	stored := encodedStored(t, v)
	if !reflect.DeepEqual(stored.AllowedHosts["api"], []string{"api.example.com", "*.example.org"}) {
		t.Fatalf("a write dropped the list: %v", stored.AllowedHosts)
	}
	var flags map[string]bool
	if err := json.Unmarshal(stored.ExternalAccess, &flags); err != nil || !flags["shared"] || !flags["api"] {
		t.Fatalf("a write dropped external_access: %s, %v", stored.ExternalAccess, err)
	}
}

// Fails without the change: a rename left the list under the old name.
func TestRenameKeepsTheListAndFreesTheOldName(t *testing.T) {
	v := decodeVault(t, hostsVaultDoc)
	v.rename("api", "api2", "k1")
	if got := v.hostsOf("api2"); len(got) != 2 {
		t.Fatalf("the renamed secret lost its list: %v", got)
	}
	if got := v.hostsOf("api"); len(got) != 0 {
		t.Fatalf("the freed name keeps a list: %v", got)
	}
	stored := encodedStored(t, v)
	var flags map[string]bool
	if err := json.Unmarshal(stored.ExternalAccess, &flags); err != nil || flags["api"] || !flags["shared"] {
		t.Fatalf("the freed name keeps its sharing flag, or another flag was lost: %s", stored.ExternalAccess)
	}
}

// Fails without the change: a deleted secret left its list behind, and a new
// secret of the same name inherited it.
func TestForgetRemovesTheListAndTheSharingFlag(t *testing.T) {
	v := decodeVault(t, hostsVaultDoc)
	delete(v.Secrets, "api")
	v.forget("api")
	stored := encodedStored(t, v)
	if _, ok := stored.AllowedHosts["api"]; ok {
		t.Fatal("a deleted secret keeps its list")
	}
	var flags map[string]bool
	if err := json.Unmarshal(stored.ExternalAccess, &flags); err != nil || flags["api"] {
		t.Fatalf("a deleted secret keeps its sharing flag: %s", stored.ExternalAccess)
	}
}

func TestSetHostsWithAnEmptyListRemovesIt(t *testing.T) {
	v := decodeVault(t, hostsVaultDoc)
	v.setHosts("api", nil)
	if got := v.hostsOf("api"); len(got) != 0 || got == nil {
		t.Fatalf("hostsOf must be an empty, non-nil list: %#v", got)
	}
	if _, ok := encodedStored(t, v).AllowedHosts["api"]; ok {
		t.Fatal("an empty list is stored")
	}
}

func TestNormalizeHostsBodyRefusesWhatTheGrammarRefuses(t *testing.T) {
	for _, bad := range []string{"https://a.example.com", "a.example.com/path", "*", "*.com", "user@a.example.com"} {
		w := httptest.NewRecorder()
		if _, ok := normalizeHostsBody(w, []string{bad}); ok || w.Code != 400 {
			t.Errorf("%q was accepted (status %d)", bad, w.Code)
		}
	}
	w := httptest.NewRecorder()
	got, ok := normalizeHostsBody(w, []string{"API.Example.COM.", "*.Example.org", "api.example.com"})
	if !ok || !reflect.DeepEqual(got, []string{"*.example.org", "api.example.com"}) && !reflect.DeepEqual(got, []string{"api.example.com", "*.example.org"}) {
		t.Fatalf("a list is normalised and without duplicates: %v, %v", got, ok)
	}
}

// Fails without the change: the event did not exist. It carries both lists and
// never a value, and it is valid for the audit chain.
func TestHostsChangeEventNamesTheListsAsReasonCodes(t *testing.T) {
	event := hostsChangeEvent(objectids.ProjectIDFromTestNumber(7), "api", "user:1",
		[]string{"api.example.com"}, []string{"*.example.org"})
	for _, reason := range event.Reasons {
		if !securityaudit.IsReasonCode(reason) {
			t.Errorf("reason %q is not a reason code", reason)
		}
	}
	joined := strings.Join(event.Reasons, " ")
	for _, want := range []string{"old:api.example.com", "new:star.example.org"} {
		if !strings.Contains(joined, want) {
			t.Errorf("reasons %q lack %q", joined, want)
		}
	}
	if event.Action != ActionSecretHostsChanged || event.ResourceID != "api" {
		t.Errorf("event %+v", event)
	}
	many := make([]string, 40)
	for i := range many {
		many[i] = "h" + strings.Repeat("a", i%5) + ".example.com"
	}
	long := hostsChangeEvent(objectids.ProjectIDFromTestNumber(7), "api", "user:1", many, many)
	if len(long.Reasons) > 32 {
		t.Fatalf("a long list gives %d reasons, the event holds 32", len(long.Reasons))
	}
	for _, reason := range long.Reasons {
		if !securityaudit.IsReasonCode(reason) {
			t.Errorf("reason %q is not a reason code", reason)
		}
	}
}

func TestAnUnchangedListWritesNoEvent(t *testing.T) {
	audit := &hostsAudit{}
	audit.record("api", []string{"a.example.com"}, []string{"a.example.com"})
	if audit.changed {
		t.Fatal("an unchanged list is a change")
	}
	audit.record("api", nil, []string{"a.example.com"})
	if !audit.changed {
		t.Fatal("a new list is not a change")
	}
}
