package repos

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
)

// The key of a credential use grant is three canonical GUIDs. Upper case,
// a number, a missing part and an extra part name no grant.
func TestParseGrantUseKeyReadsCanonicalGUIDsOnly(t *testing.T) {
	binding := objectids.New[objectids.ObjectID]()
	toolkit := objectids.New[objectids.ToolkitID]()
	reference := objectids.New[objectids.ObjectID]()
	key := idforms.GrantUseKey(binding.String(), toolkit.String(), reference.String())

	gotBinding, gotToolkit, gotReference, ok := parseGrantUseKey(key)
	if !ok || gotBinding != binding || gotToolkit != toolkit || gotReference != reference {
		t.Fatalf("parseGrantUseKey(%q) = %v %v %v %v", key, gotBinding, gotToolkit, gotReference, ok)
	}
	for name, bad := range map[string]string{
		"upper case":  strings.ToUpper(key),
		"a number":    idforms.GrantUseKey(binding.String(), "7", reference.String()),
		"two parts":   binding.String() + "/" + toolkit.String(),
		"four parts":  key + "/" + reference.String(),
		"empty":       "",
		"nil binding": idforms.GrantUseKey(objectids.ObjectID{}.String(), toolkit.String(), reference.String()),
	} {
		if _, _, _, ok := parseGrantUseKey(bad); ok {
			t.Errorf("%s: parseGrantUseKey(%q) read a key", name, bad)
		}
	}
}
