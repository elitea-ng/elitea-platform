package platformconfig

import (
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestEntitlementExportSettingsFromValues(t *testing.T) {
	for _, test := range []struct {
		name   string
		values Values
		want   []objectids.ScimClientID
	}{
		{name: "never saved", values: Values{}, want: []objectids.ScimClientID{}},
		{name: "empty", values: Values{"scim_client_ids": []any{}}, want: []objectids.ScimClientID{}},
		{name: "listed", values: Values{"scim_client_ids": []any{"00000000-0000-0000-0000-000000000003", "00000000-0000-0000-0000-000000000009"}}, want: []objectids.ScimClientID{objectids.ScimClientIDFromTestNumber(3), objectids.ScimClientIDFromTestNumber(9)}},
		{name: "malformed entries narrow", values: Values{"scim_client_ids": []any{"3", float64(3), "00000000-0000-0000-0000-000000000000", 1.5, nil, "00000000-0000-0000-0000-000000000004"}},
			want: []objectids.ScimClientID{objectids.ScimClientIDFromTestNumber(4)}},
		{name: "not a list", values: Values{"scim_client_ids": "3"}, want: []objectids.ScimClientID{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := EntitlementExportSettingsFromValues(test.values)
			if !reflect.DeepEqual(got.SCIMClientIDs, test.want) {
				t.Fatalf("got %v, want %v", got.SCIMClientIDs, test.want)
			}
		})
	}
	if DefaultEntitlementExportSettings().AllowsSCIMClient(objectids.ScimClientIDFromTestNumber(1)) {
		t.Fatal("the default lists a client")
	}
	if !(EntitlementExportSettings{SCIMClientIDs: []objectids.ScimClientID{objectids.ScimClientIDFromTestNumber(2), objectids.ScimClientIDFromTestNumber(5)}}).AllowsSCIMClient(objectids.ScimClientIDFromTestNumber(5)) {
		t.Fatal("a listed client is refused")
	}
}

func TestValidateEntitlementExportValues(t *testing.T) {
	many := make([]any, MaxEntitlementExportSCIMClients+1)
	for index := range many {
		many[index] = objectids.ScimClientIDFromTestNumber(uint64(index + 1)).String()
	}
	for _, test := range []struct {
		name   string
		values Values
		want   string
	}{
		{name: "absent", values: Values{}},
		{name: "empty", values: Values{"scim_client_ids": []any{}}},
		{name: "valid", values: Values{"scim_client_ids": []any{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000012"}}},
		{name: "not an array", values: Values{"scim_client_ids": float64(1)}, want: "must be an array"},
		{name: "a number as text", values: Values{"scim_client_ids": []any{"1"}}, want: `[0] must be a SCIM client id (a GUID)`},
		{name: "the nil GUID", values: Values{"scim_client_ids": []any{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000000"}}, want: `[1] must be a SCIM client id (a GUID)`},
		{name: "a number", values: Values{"scim_client_ids": []any{float64(1)}}, want: "must be a SCIM client id (a GUID)"},
		{name: "too many", values: Values{"scim_client_ids": many}, want: "at most 64"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateEntitlementExportValues(test.values)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}
