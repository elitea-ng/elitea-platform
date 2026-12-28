package clienttelemetry

import (
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestKindOfCallerFollowsTheCredential(t *testing.T) {
	for name, test := range map[string]struct {
		user auth.User
		want Kind
		ok   bool
	}{
		"sso browser session":  {auth.User{CredentialKind: auth.CredentialKindSession}, KindWeb, true},
		"form browser session": {auth.User{CredentialKind: auth.CredentialKindForm}, KindWeb, true},
		"sealed session":       {auth.User{CredentialKind: auth.CredentialKindSealed}, KindWeb, true},
		"native macos":         {auth.User{CredentialKind: auth.CredentialKindNative, NativePlatform: "macos"}, KindDesktop, true},
		"native windows":       {auth.User{CredentialKind: auth.CredentialKindNative, NativePlatform: "windows"}, KindDesktop, true},
		"native linux":         {auth.User{CredentialKind: auth.CredentialKindNative, NativePlatform: "linux"}, KindDesktop, true},
		"native ios":           {auth.User{CredentialKind: auth.CredentialKindNative, NativePlatform: "ios"}, KindMobile, true},
		"native android":       {auth.User{CredentialKind: auth.CredentialKindNative, NativePlatform: "android"}, KindMobile, true},
		"native other":         {auth.User{CredentialKind: auth.CredentialKindNative, NativePlatform: "other"}, "", false},
		"native no platform":   {auth.User{CredentialKind: auth.CredentialKindNative}, "", false},
		"personal token":       {auth.User{CredentialKind: auth.CredentialKindToken}, "", false},
		"run token":            {auth.User{CredentialKind: auth.CredentialKindRun}, "", false},
		"system token":         {auth.User{CredentialKind: auth.CredentialKindSystem}, "", false},
		"hand-built principal": {auth.User{UserID: "00000000-0000-0000-0000-000000000001"}, "", false},
		// A browser session whose platform field somehow says ios is still
		// web: only a native credential reads the platform.
		"session ignores platform": {auth.User{CredentialKind: auth.CredentialKindSession, NativePlatform: "ios"}, KindWeb, true},
	} {
		got, ok := KindOfCaller(test.user)
		if got != test.want || ok != test.ok {
			t.Errorf("%s: KindOfCaller = %q, %v; want %q, %v", name, got, ok, test.want, test.ok)
		}
	}
}

// TestKindOfCallerIgnoresAClientSuppliedKind: the principal a client could
// influence is a decoded or forwarded one. The two fields KindOfCaller reads
// are never serialised, so a body that claims a kind decodes to a principal
// with no kind at all.
func TestKindOfCallerIgnoresAClientSuppliedKind(t *testing.T) {
	var user auth.User
	claimed := `{"id":"1","user_id":"00000000-0000-0000-0000-000000000001","CredentialKind":"session","credential_kind":"native",` +
		`"NativePlatform":"ios","native_platform":"macos","kind":"desktop","client_kind":"desktop"}`
	if err := json.Unmarshal([]byte(claimed), &user); err != nil {
		t.Fatal(err)
	}
	if kind, ok := KindOfCaller(user); ok {
		t.Fatalf("a decoded principal claimed kind %q", kind)
	}
	// A real browser session that also claims "desktop" somewhere stays web.
	user.CredentialKind = auth.CredentialKindSession
	if kind, _ := KindOfCaller(user); kind != KindWeb {
		t.Fatalf("a browser session resolved to %q", kind)
	}
}

func TestPolicyForAnswersEachKind(t *testing.T) {
	policy := platformconfig.ClientTelemetryPolicy{
		Web: platformconfig.TelemetryRequired, Desktop: platformconfig.TelemetryDefaultOn,
		Mobile: platformconfig.TelemetryForbidden, Level: platformconfig.TelemetryLevelErrorsAndPerformance,
	}
	for kind, want := range map[Kind]string{
		KindWeb: platformconfig.TelemetryRequired, KindDesktop: platformconfig.TelemetryDefaultOn,
		KindMobile: platformconfig.TelemetryForbidden, Kind("watch"): platformconfig.TelemetryForbidden,
	} {
		if got := PolicyFor(policy, kind); got != want {
			t.Errorf("PolicyFor(%s) = %q, want %q", kind, got, want)
		}
	}
	entry := EntryFor(platformconfig.DefaultClientTelemetryPolicy(), KindDesktop)
	if entry != (platformconfig.ClientTelemetry{Policy: platformconfig.TelemetryDefaultOff, Level: platformconfig.TelemetryLevelErrors}) {
		t.Fatalf("default desktop entry = %+v", entry)
	}
}

// TestEntryForCallerFailsClosedForANativeSessionOfNoKind: a signed-out
// caller, a browser and a token get web; a native session gets its kind; a
// native session of platform `other` gets forbidden at the section's level,
// never the web entry.
func TestEntryForCallerFailsClosedForANativeSessionOfNoKind(t *testing.T) {
	policy := platformconfig.ClientTelemetryPolicy{
		Web: platformconfig.TelemetryDefaultOn, Desktop: platformconfig.TelemetryRequired,
		Mobile: platformconfig.TelemetryDefaultOff, Level: platformconfig.TelemetryLevelErrorsAndPerformance,
	}
	for name, test := range map[string]struct {
		user          auth.User
		authenticated bool
		want          string
	}{
		"signed out":     {auth.User{}, false, platformconfig.TelemetryDefaultOn},
		"browser":        {auth.User{UserID: "00000000-0000-0000-0000-000000000001", CredentialKind: auth.CredentialKindSession}, true, platformconfig.TelemetryDefaultOn},
		"personal token": {auth.User{UserID: "00000000-0000-0000-0000-000000000001", CredentialKind: auth.CredentialKindToken}, true, platformconfig.TelemetryDefaultOn},
		"desktop":        {auth.User{UserID: "00000000-0000-0000-0000-000000000001", CredentialKind: auth.CredentialKindNative, NativePlatform: "linux"}, true, platformconfig.TelemetryRequired},
		"mobile":         {auth.User{UserID: "00000000-0000-0000-0000-000000000001", CredentialKind: auth.CredentialKindNative, NativePlatform: "ios"}, true, platformconfig.TelemetryDefaultOff},
		"native other":   {auth.User{UserID: "00000000-0000-0000-0000-000000000001", CredentialKind: auth.CredentialKindNative, NativePlatform: "other"}, true, platformconfig.TelemetryForbidden},
		"native none":    {auth.User{UserID: "00000000-0000-0000-0000-000000000001", CredentialKind: auth.CredentialKindNative}, true, platformconfig.TelemetryForbidden},
	} {
		got := EntryForCaller(policy, test.user, test.authenticated)
		if got.Policy != test.want || got.Level != platformconfig.TelemetryLevelErrorsAndPerformance {
			t.Errorf("%s: entry = %+v, want %s at errors_and_performance", name, got, test.want)
		}
	}
}
