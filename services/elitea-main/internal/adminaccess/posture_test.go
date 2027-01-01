package adminaccess_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The registry of R2.14a, R2.14b and R2.15: stable ids, known severities,
// fail before warn before info, and the checks of the three stories.
func TestThePostureRegistryIsValid(t *testing.T) {
	t.Parallel()
	checks := adminaccess.PostureChecks()
	if err := adminaccess.ValidatePostureChecks(checks); err != nil {
		t.Fatal(err)
	}
	want := map[string]adminaccess.PostureSeverity{
		adminaccess.PostureNoEmergencyPath:               adminaccess.PostureFail,
		adminaccess.PostureBreakGlassApprovalOff:         adminaccess.PostureFail,
		adminaccess.PostureSealedWithoutTrustedProxies:   adminaccess.PostureFail,
		adminaccess.PostureSealedCredentialExpired:       adminaccess.PostureFail,
		adminaccess.PostureNoNoticeChannel:               adminaccess.PostureFail,
		adminaccess.PostureTooFewApprovers:               adminaccess.PostureWarn,
		adminaccess.PostureNoIndependentReviewer:         adminaccess.PostureWarn,
		adminaccess.PostureUnreviewedElevations:          adminaccess.PostureWarn,
		adminaccess.PostureSealedCredentialExpiring:      adminaccess.PostureWarn,
		adminaccess.PostureUnboundSealedCredential:       adminaccess.PostureWarn,
		adminaccess.PostureSealedWithoutNetworkRange:     adminaccess.PostureInfo,
		adminaccess.PostureBuiltInNameCollision:          adminaccess.PostureFail,
		adminaccess.PostureBuiltInSetDrift:               adminaccess.PostureFail,
		adminaccess.PostureInheritTokens:                 adminaccess.PostureWarn,
		adminaccess.PostureCustomRoleLegacyPermission:    adminaccess.PostureWarn,
		adminaccess.PostureFormAdminBesideSingleSignOn:   adminaccess.PostureWarn,
		adminaccess.PostureLegacySystemRoleHeld:          adminaccess.PostureWarn,
		adminaccess.PostureInitialGlobalAdminsConfigured: adminaccess.PostureWarn,
		adminaccess.PosturePlaintextProviderCredentials:  adminaccess.PostureWarn,
		adminaccess.PostureSuperAdminHolders:             adminaccess.PostureInfo,
		adminaccess.PostureLegacySystemRoleExists:        adminaccess.PostureInfo,
		adminaccess.PostureLegacyFormatTokens:            adminaccess.PostureInfo,
		adminaccess.PostureReservedNamedBuckets:          adminaccess.PostureWarn,
		adminaccess.PostureObjectEncryptionOff:           adminaccess.PostureInfo,
	}
	rank := map[adminaccess.PostureSeverity]int{adminaccess.PostureFail: 0, adminaccess.PostureWarn: 1, adminaccess.PostureInfo: 2}
	last := 0
	for _, check := range checks {
		if severity, ok := want[check.ID]; !ok || severity != check.Severity {
			t.Errorf("%s is %s, want %s", check.ID, check.Severity, severity)
		}
		delete(want, check.ID)
		if rank[check.Severity] < last {
			t.Errorf("%s (%s) is listed after a less severe check", check.ID, check.Severity)
		}
		last = rank[check.Severity]
		if check.TextKey() != "admin.access.posture."+check.ID {
			t.Errorf("%s has the text key %q", check.ID, check.TextKey())
		}
	}
	for id := range want {
		t.Errorf("the registry has no %s", id)
	}
}

func TestThePostureRegistryRefusesABadCheck(t *testing.T) {
	t.Parallel()
	run := func(context.Context, adminaccess.PostureSources) (adminaccess.PostureFinding, error) {
		return adminaccess.PostureFinding{Pass: true}, nil
	}
	for name, checks := range map[string][]adminaccess.PostureCheck{
		"no id":            {{Severity: adminaccess.PostureFail, Run: run}},
		"a bad id":         {{ID: "Has-Caps", Severity: adminaccess.PostureFail, Run: run}},
		"a duplicate":      {{ID: "a", Severity: adminaccess.PostureFail, Run: run}, {ID: "a", Severity: adminaccess.PostureWarn, Run: run}},
		"unknown severity": {{ID: "a", Severity: "critical", Run: run}},
		"no read":          {{ID: "a", Severity: adminaccess.PostureInfo}},
	} {
		if err := adminaccess.ValidatePostureChecks(checks); err == nil {
			t.Errorf("ValidatePostureChecks accepted %s", name)
		}
	}
}

// Only a fail that does not pass is a failure; a check that cannot read its
// source fails the whole list rather than leave a silent hole.
func TestOnlyAFailingFailCheckIsAFailure(t *testing.T) {
	t.Parallel()
	finding := func(pass bool) func(context.Context, adminaccess.PostureSources) (adminaccess.PostureFinding, error) {
		return func(context.Context, adminaccess.PostureSources) (adminaccess.PostureFinding, error) {
			return adminaccess.PostureFinding{Pass: pass}, nil
		}
	}
	results, err := adminaccess.RunPosture(t.Context(), adminaccess.PostureSources{}, []adminaccess.PostureCheck{
		{ID: "f", Severity: adminaccess.PostureFail, Run: finding(false)},
		{ID: "w", Severity: adminaccess.PostureWarn, Run: finding(false)},
		{ID: "i", Severity: adminaccess.PostureInfo, Run: finding(false)},
		{ID: "p", Severity: adminaccess.PostureFail, Run: finding(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if want := result.Check.ID == "f"; result.Failed() != want {
			t.Errorf("%s: Failed() = %v, want %v", result.Check.ID, result.Failed(), want)
		}
		if result.Facts.Roles == nil || result.Facts.People == nil {
			t.Errorf("%s: nil facts lists", result.Check.ID)
		}
	}
	_, err = adminaccess.RunPosture(t.Context(), adminaccess.PostureSources{}, []adminaccess.PostureCheck{
		{ID: "broken", Severity: adminaccess.PostureInfo,
			Run: func(context.Context, adminaccess.PostureSources) (adminaccess.PostureFinding, error) {
				return adminaccess.PostureFinding{}, errors.New("unreadable")
			}},
	})
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("an unreadable check: %v, want the list to fail naming it", err)
	}
}

// Issue 3719: the plain-text provider credential check names counts per
// project and never a value; no source reads as "did not look", and a failing
// source fails the list.
func TestPlaintextProviderCredentialsCheck(t *testing.T) {
	t.Parallel()
	var check adminaccess.PostureCheck
	for _, c := range adminaccess.PostureChecks() {
		if c.ID == adminaccess.PosturePlaintextProviderCredentials {
			check = c
		}
	}
	run := func(src func(context.Context) ([]adminaccess.PlaintextCredentialCount, error)) (adminaccess.PostureFinding, error) {
		return check.Run(t.Context(), adminaccess.PostureSources{PlaintextCredentials: src})
	}
	clear, err := run(func(context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
		return []adminaccess.PlaintextCredentialCount{{ProjectID: objectids.ProjectIDFromTestNumber(3), Rows: 0}}, nil
	})
	if err != nil || !clear.Pass {
		t.Fatalf("no rows: %+v, %v, want a pass", clear, err)
	}
	found, err := run(func(context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
		return []adminaccess.PlaintextCredentialCount{{ProjectID: objectids.ProjectIDFromTestNumber(9), Rows: 1}, {ProjectID: objectids.ProjectIDFromTestNumber(4), Rows: 2}}, nil
	})
	if err != nil || found.Pass || found.Facts.Count != 3 {
		t.Fatalf("rows: %+v, %v, want attention with 3 rows", found, err)
	}
	if !strings.Contains(found.Text, "project "+objectids.ProjectIDFromTestNumber(4).String()+": 2, project "+objectids.ProjectIDFromTestNumber(9).String()+": 1") {
		t.Fatalf("text %q does not list the projects in order with their counts", found.Text)
	}
	unmeasured, err := run(nil)
	if err != nil || !unmeasured.Pass || !strings.Contains(unmeasured.Text, "did not look") {
		t.Fatalf("no source: %+v, %v, want a pass that says it did not look", unmeasured, err)
	}
	if _, err := run(func(context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
		return nil, errors.New("unreadable")
	}); err == nil {
		t.Fatal("a failing source must fail the check")
	}
}
