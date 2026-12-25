package dbaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type stubRuleLoader struct {
	rules map[string]FrozenRule
	err   error
}

func (s stubRuleLoader) LoadFrozenRule(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, ruleName string) (FrozenRule, error) {
	if s.err != nil {
		return FrozenRule{}, s.err
	}
	rule, ok := s.rules[ruleName]
	if !ok {
		return FrozenRule{}, ErrPolicyDenied
	}
	return rule, nil
}

func TestFreezeSnapshotSortsDeduplicatesAndVerifies(t *testing.T) {
	t.Parallel()

	r1 := validReadRule()
	r2 := validWriteRule()
	loader := stubRuleLoader{rules: map[string]FrozenRule{
		r1.Name: {
			Name:             r1.Name,
			RuleID:           r1.ID,
			Revision:         r1.Revision,
			Dialect:          r1.Dialect,
			DatabaseName:     r1.DatabaseName,
			Mode:             r1.Mode,
			ConfigurationID:  r1.ConfigurationID,
			SQLConfiguration: map[string]any{"host": "db.example.com", "username": "etl", "password": "{{secret.PG_PASS}}"},
			PolicyDigest:     r1.PolicyDigest(),
		},
		r2.Name: {
			Name:             r2.Name,
			RuleID:           r2.ID,
			Revision:         r2.Revision,
			Dialect:          r2.Dialect,
			DatabaseName:     r2.DatabaseName,
			Mode:             r2.Mode,
			MarkerTable:      r2.MarkerTable,
			ConfigurationID:  r2.ConfigurationID,
			SQLConfiguration: map[string]any{"host": "mysql.example.com", "username": "etl", "password": "{{secret.MY_PASS}}"},
			PolicyDigest:     r2.PolicyDigest(),
		},
	}}

	// Empty rule list returns nil snapshot.
	empty, err := FreezeSnapshot(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), nil, loader)
	if err != nil || empty != nil {
		t.Fatalf("empty snapshot = %+v, %v", empty, err)
	}

	snap, err := FreezeSnapshot(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), []string{r1.Name, r2.Name, r1.Name}, loader)
	if err != nil {
		t.Fatalf("FreezeSnapshot: %v", err)
	}
	if len(snap.Rules) != 2 || snap.Rules[0].Name != r2.Name || snap.Rules[1].Name != r1.Name {
		t.Fatalf("rules not deduplicated and sorted: %+v", snap.Rules)
	}
	if err := snap.Verify(objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)); err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	// Wrong version fails closed.
	if err := snap.Verify(objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(42)); !errors.Is(err, ErrPolicyDenied) {
		t.Fatalf("Verify with wrong version = %v, want ErrPolicyDenied", err)
	}

	// SEC-5E2-04: tampering with ANY policy-bearing field fails Verify even if BindingDigest is untouched.
	tamperCases := []struct {
		name   string
		mutate func(*FrozenRule)
	}{
		{"revision", func(r *FrozenRule) { r.Revision++ }},
		{"mode escalated read->write", func(r *FrozenRule) { r.Mode = ModeWrite; r.MarkerTable = DefaultMarkerTable }},
		{"database_name", func(r *FrozenRule) { r.DatabaseName = "other_db" }},
		{"dialect", func(r *FrozenRule) { r.Dialect = DialectMySQL }},
		{"marker_table", func(r *FrozenRule) { r.MarkerTable = "injected_table" }},
		{"marker_table sql injection", func(r *FrozenRule) { r.MarkerTable = "t; DROP TABLE x" }},
		{"policy_digest", func(r *FrozenRule) { r.PolicyDigest = strings.Repeat("0", 64) }},
	}
	for _, tc := range tamperCases {
		t.Run("tamper_"+tc.name, func(t *testing.T) {
			copySnap := *snap
			copySnap.Rules = append([]FrozenRule(nil), snap.Rules...)
			// Mutate the read rule (index 1: warehouse_pg.read) or write rule (index 0: warehouse_mysql.load).
			idx := 1
			if strings.HasPrefix(tc.name, "marker_table") {
				idx = 0
			}
			tc.mutate(&copySnap.Rules[idx])
			if err := copySnap.Verify(objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)); !errors.Is(err, ErrPolicyDenied) {
				t.Fatalf("Verify accepted tampered %s: err=%v", tc.name, err)
			}
		})
	}
}

func TestFreezeSnapshotRefusesOverLimitAndMismatchedPolicyDigest(t *testing.T) {
	t.Parallel()
	names := make([]string, MaxRulesPerProject+1)
	for i := range names {
		names[i] = fmt.Sprintf("rule_%03d", i)
	}
	if _, err := FreezeSnapshot(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), names, stubRuleLoader{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over-limit snapshot err = %v, want ErrInvalid", err)
	}

	r1 := validReadRule()
	badLoader := stubRuleLoader{rules: map[string]FrozenRule{
		r1.Name: {
			Name:             r1.Name,
			RuleID:           r1.ID,
			Revision:         r1.Revision,
			Dialect:          r1.Dialect,
			DatabaseName:     "tampered_db",
			Mode:             r1.Mode,
			ConfigurationID:  r1.ConfigurationID,
			SQLConfiguration: map[string]any{"host": "db.example.com", "username": "etl", "password": "{{secret.PG_PASS}}"},
			PolicyDigest:     r1.PolicyDigest(),
		},
	}}
	if _, err := FreezeSnapshot(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), []string{r1.Name}, badLoader); !errors.Is(err, ErrPolicyDenied) {
		t.Fatalf("mismatched PolicyDigest at FreezeSnapshot err = %v, want ErrPolicyDenied", err)
	}
}

func TestMaterializedSQLCredentialValidationAndRedaction(t *testing.T) {
	t.Parallel()

	const sentinel = "SUPER-SECRET-DB-PASS-98765"
	cred, err := ParseMaterializedSQLCredential(DialectPostgres, map[string]any{
		"host":     "pg.example.com",
		"port":     nil,
		"username": "warehouse_ro",
		"password": sentinel,
	})
	if err != nil {
		t.Fatalf("ParseMaterializedSQLCredential: %v", err)
	}
	if cred.Port != 5432 || cred.Host != "pg.example.com" || cred.Username != "warehouse_ro" || cred.Password() != sentinel {
		t.Fatalf("unexpected credential fields: port=%d host=%s", cred.Port, cred.Host)
	}
	for _, formatted := range []string{cred.String(), cred.GoString(), fmt.Sprintf("%v", cred), fmt.Sprintf("%+v", cred)} {
		if strings.Contains(formatted, sentinel) || strings.Contains(formatted, "pg.example.com") {
			t.Fatalf("formatted credential leaked sensitive data: %s", formatted)
		}
	}
	if _, err := json.Marshal(cred); err == nil {
		t.Fatal("MaterializedSQLCredential allowed JSON marshaling")
	}
	cred.Zero()
	if cred.Password() != "" {
		t.Fatal("Zero did not clear password")
	}

	// Unresolved secret placeholders (password or username), dialect mismatch,
	// bad port (incl. float64 overflow), IPv6 zone IDs, padded hosts, C1 control chars.
	for _, bad := range []map[string]any{
		{"host": "pg.example.com", "username": "u", "password": "{{secret.PG_PASS}}"},
		{"host": "pg.example.com", "username": "{{secret.ADMIN_USER}}", "password": "ok"},
		{"host": "pg.example.com", "username": "u", "password": "ok", "dialect": "mysql"},
		{"host": "pg.example.com", "port": 0, "username": "u", "password": "ok"},
		{"host": "pg.example.com", "port": 70000, "username": "u", "password": "ok"},
		{"host": "pg.example.com", "port": float64(1e20), "username": "u", "password": "ok"},
		{"host": "pg.example.com.", "username": "u", "password": "ok"},
		{"host": " pg.example.com ", "username": "u", "password": "ok"},
		{"host": "fe80::1%eth0", "username": "u", "password": "ok"},
		{"host": "::1%lo0", "username": "u", "password": "ok"},
		{"host": "bad host", "username": "u", "password": "ok"},
		{"host": "pg.example.com", "username": "u\n", "password": "ok"},
		{"host": "pg.example.com", "username": "u\u0085x", "password": "ok"},
		{"host": "pg.example.com", "username": "u", "password": "a\x00b"},
	} {
		if _, err := ParseMaterializedSQLCredential(DialectPostgres, bad); !errors.Is(err, ErrPolicyDenied) {
			t.Errorf("bad config %v = %v, want ErrPolicyDenied", bad, err)
		}
	}

	// ParseSQLTarget also rejects username {{secret.*}}, padded host, IPv6 zone, C1 controls, and huge float64 port.
	for _, bad := range []map[string]any{
		{"host": "pg.example.com", "username": "{{secret.ADMIN_USER}}"},
		{"host": " pg.example.com ", "username": "etl"},
		{"host": "fe80::1%eth0", "username": "etl"},
		{"host": "pg.example.com", "username": "etl\u0085"},
		{"host": "pg.example.com", "port": float64(1e20), "username": "etl"},
	} {
		if _, _, err := ParseSQLTarget(DialectPostgres, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseSQLTarget(%v) = %v, want ErrInvalid", bad, err)
		}
	}
}

// The digests are the bytes the Rust worker computes: the policy wire carries
// the project as a GUID string, and the binding frames the GUID text of the
// application, the version and the project. The values were computed apart
// from this code (SHA-256 over the domain and the framing in the comments of
// FrozenRuleBindingDigest).
func TestRuleDigestsCarryGUIDText(t *testing.T) {
	t.Parallel()
	rule := validReadRule()
	if got := string(rule.PolicyWire()); !strings.Contains(got, `"project_id":"00000000-0000-0000-0000-000000000001"`) {
		t.Fatalf("policy wire = %s", got)
	}
	const wantPolicy = "6af7d0f70c3e5c6bc2eb595061cac5da42302dedcd5fae576736c38aa899c3d6"
	if got := rule.PolicyDigest(); got != wantPolicy {
		t.Fatalf("policy digest = %s, want %s", got, wantPolicy)
	}
	snapshot := FrozenSnapshot{
		ProjectID:     rule.ProjectID,
		ApplicationID: objectids.ApplicationIDFromTestNumber(31).String(),
		VersionID:     objectids.ApplicationVersionIDFromTestNumber(41).String(),
	}
	frozen := FrozenRule{Name: rule.Name, RuleID: rule.ID, Revision: rule.Revision, ConfigurationID: rule.ConfigurationID, PolicyDigest: wantPolicy}
	const wantBinding = "50dc2a2d70dddc3bb8bb5e9a9b9531e09e59569d687af59fb6555b489f3f40a4"
	if got := FrozenRuleBindingDigest(snapshot, frozen); got != wantBinding {
		t.Fatalf("binding digest = %s, want %s", got, wantBinding)
	}
	// A rule stored with a number as its project is refused.
	wire := strings.Replace(string(rule.PolicyWire()), `"00000000-0000-0000-0000-000000000001"`, `1`, 1)
	if _, err := DecodePolicyWire([]byte(wire)); err == nil {
		t.Fatal("a numeric project in a stored rule was accepted")
	}
	if decoded, err := DecodePolicyWire(rule.PolicyWire()); err != nil || decoded.ProjectID != rule.ProjectID {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}
}
