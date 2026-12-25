package securityaudit

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

/* ── locked_roles (ADR-0059 R1.6 prerequisite) ────────────────────────── */

// r15Canonical is the canonical form of sampleAccessEvent at chain position
// 3 as origin/main wrote it before locked_roles existed (generated from
// that code). A chained event's hash is
// over these bytes, so an event without the fact must still encode to them.
const r15Canonical = `{"specversion":"1.0","id":"0192f0c1-7b6e-7c3a-8f00-000000000009",` +
	`"source":"elitea-main/test","type":"ai.elitea.security.v1.admin.access.changed","subject":"user/42",` +
	`"time":"2026-11-24T09:00:00Z","datacontenttype":"application/json","dataschema":"urn:elitea:security-audit:v1",` +
	`"partitionkey":"0","sequence":"00000000000000000003","ocsfclassuid":3005,"ocsfcategoryuid":3,` +
	`"data":{"tenant_project_id":0,"action":"admin.access.role_assignment","effect":"allow",` +
	`"reasons":["kind:role_assignment"],"principal_ref":"user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007","actor_chain":[],"resource_type":"user",` +
	`"resource_id":"42","authorization_epoch":0,"revocation_epoch":0,` +
	`"access":{"kind":"role_assignment","mode":"administration","source":"console",` +
	`"before":["editor"],"after":["admin","editor"]}}}`

// An event with no locked role encodes to the bytes R1.5 chained, so every
// stored event re-verifies; one with locked roles carries them last in the
// access object, and the verifier's recanonicalize gives the same bytes.
func TestAccessChangeLockedRolesAreAdditiveToTheChainedBytes(t *testing.T) {
	without, err := sampleAccessEvent().Canonical(3)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(without, []byte(r15Canonical)) {
		t.Fatalf("an event without locked roles changed its canonical bytes:\n got %s\nwant %s", without, r15Canonical)
	}
	if strings.Contains(string(without), "locked_roles") {
		t.Fatalf("an empty locked_roles is encoded: %s", without)
	}
	// A stored R1.5 row still decodes (recanonicalize refuses unknown fields,
	// so this also proves no field was renamed).
	if _, again, err := recanonicalize([]byte(r15Canonical)); err != nil || !bytes.Equal(again, []byte(r15Canonical)) {
		t.Fatalf("an R1.5 event does not recanonicalize to its bytes: %v\n%s", err, again)
	}

	event := sampleAccessEvent()
	event.Access.LockedRoles = []string{"admin"}
	with, err := event.Canonical(3)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"after":["admin","editor"],"locked_roles":["admin"]}`) {
		t.Fatalf("locked_roles is not the last field of access: %s", with)
	}
	_, again, err := recanonicalize(with)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, with) {
		t.Fatalf("recanonicalize changed the bytes:\n%s\n%s", with, again)
	}
}

func TestAccessChangeLockedRolesAreValidated(t *testing.T) {
	cases := map[string]func(*SecurityEvent){
		"empty item":   func(e *SecurityEvent) { e.Access.LockedRoles = []string{""} },
		"control char": func(e *SecurityEvent) { e.Access.LockedRoles = []string{"a\x00b"} },
		"secret shape": func(e *SecurityEvent) { e.Access.LockedRoles = []string{"Bearer abc"} },
		"too many":     func(e *SecurityEvent) { e.Access.LockedRoles = make([]string, maxAccessSetItems+1) },
		"other kind": func(e *SecurityEvent) {
			e.Access.Kind, e.Action = AccessRoleRenamed, AccessRoleRenamed.Action()
			e.Access.LockedRoles = []string{"admin"}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			event := sampleAccessEvent()
			change := *event.Access
			event.Access = &change
			mutate(&event)
			if err := event.Validate(); !errors.Is(err, ErrInvalidEvent) {
				t.Fatalf("Validate = %v, want ErrInvalidEvent", err)
			}
		})
	}
	for _, kind := range []AccessChangeKind{AccessRoleAssignment, AccessRolePermissions} {
		event := sampleAccessEvent()
		event.Access.Kind, event.Action = kind, kind.Action()
		event.Access.LockedRoles = []string{"admin", "super_admin"}
		if err := event.Validate(); err != nil {
			t.Fatalf("%s with locked roles: %v", kind, err)
		}
	}
}
