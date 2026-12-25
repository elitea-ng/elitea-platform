package nativepolicy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type fakeLoader struct {
	policy platformconfig.NativeClientPolicy
	err    error
	calls  int
}

func (f *fakeLoader) load(context.Context) (platformconfig.NativeClientPolicy, error) {
	f.calls++
	return f.policy, f.err
}

type fakeClients []nativeauth.Client

func (f fakeClients) Clients(context.Context) ([]nativeauth.Client, error) { return f, nil }

func TestPolicyCachesForTTLAndInvalidates(t *testing.T) {
	loader := &fakeLoader{policy: platformconfig.DefaultNativeClientPolicy()}
	svc := NewWithLoader(loader.load, nil)
	now := time.Unix(1_000, 0)
	svc.SetClock(func() time.Time { return now })
	ctx := context.Background()

	if _, err := svc.Policy(ctx); err != nil {
		t.Fatal(err)
	}
	loader.policy.MinClientVersion = "2.5.0"
	got, _ := svc.Policy(ctx)
	// The default minimum is the contract minimum (ADR-0068), not empty.
	if got.MinClientVersion != "2.0.0" || loader.calls != 1 {
		t.Fatalf("within TTL the cached value is served: got %q after %d loads", got.MinClientVersion, loader.calls)
	}
	now = now.Add(CacheTTL)
	got, _ = svc.Policy(ctx)
	if got.MinClientVersion != "2.5.0" || loader.calls != 2 {
		t.Fatalf("after TTL the store is read: got %q after %d loads", got.MinClientVersion, loader.calls)
	}
	loader.policy.MinClientVersion = "3.0.0"
	svc.Invalidate()
	got, _ = svc.Policy(ctx)
	if got.MinClientVersion != "3.0.0" {
		t.Fatalf("Invalidate must force a read, got %q", got.MinClientVersion)
	}
}

func TestPolicyKeepsLastGoodOnFailureAndFailsCold(t *testing.T) {
	loader := &fakeLoader{err: errors.New("down")}
	svc := NewWithLoader(loader.load, nil)
	now := time.Unix(1_000, 0)
	svc.SetClock(func() time.Time { return now })
	ctx := context.Background()
	if _, err := svc.Policy(ctx); err == nil {
		t.Fatal("a cold cache over a failing store must return the error")
	}
	loader.err = nil
	loader.policy = platformconfig.DefaultNativeClientPolicy()
	loader.policy.RequireDeviceLock = true
	if _, err := svc.Policy(ctx); err != nil {
		t.Fatal(err)
	}
	loader.err = errors.New("down again")
	now = now.Add(CacheTTL)
	got, err := svc.Policy(ctx)
	if err != nil || !got.RequireDeviceLock {
		t.Fatalf("a failed refresh keeps the last good value: %+v, %v", got, err)
	}
	calls := loader.calls
	_, _ = svc.Policy(ctx)
	if loader.calls != calls {
		t.Fatal("a failed refresh re-arms the TTL: no query per request")
	}
}

func TestMinimumForIsTheHigherOfPolicyAndClient(t *testing.T) {
	loader := &fakeLoader{policy: platformconfig.DefaultNativeClientPolicy()}
	loader.policy.MinClientVersion = "1.5.0"
	clients := fakeClients{
		{ClientID: "ai.elitea.ios", Enabled: true, MinClientVersion: "2.0.0"},
		{ClientID: "ai.elitea.android", Enabled: true, MinClientVersion: "1.0.0"},
		{ClientID: "ai.elitea.desktop", Enabled: true},
		{ClientID: "ai.elitea.old", Enabled: false, MinClientVersion: "9.0.0"},
	}
	svc := NewWithLoader(loader.load, clients)
	ctx := context.Background()
	for id, want := range map[string]string{
		"ai.elitea.ios":     "2.0.0", // the client raises the floor
		"ai.elitea.android": "1.5.0", // a lower client minimum cannot lower it
		"ai.elitea.desktop": "1.5.0",
		"unknown":           "1.5.0",
	} {
		got, err := svc.MinimumFor(ctx, id)
		if err != nil || got != want {
			t.Errorf("MinimumFor(%s) = %q, %v; want %q", id, got, err, want)
		}
	}
	_, mins, err := svc.Minimums(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ai.elitea.ios": "2.0.0", "ai.elitea.android": "1.5.0", "ai.elitea.desktop": "1.5.0"}
	if len(mins) != len(want) {
		t.Fatalf("Minimums = %v, want %v (disabled clients absent)", mins, want)
	}
	for id, v := range want {
		if mins[id] != v {
			t.Errorf("Minimums[%s] = %q, want %q", id, mins[id], v)
		}
	}

	loader.policy.MinClientVersion = ""
	svc.Invalidate()
	_, mins, _ = svc.Minimums(ctx)
	if len(mins) != 2 || mins["ai.elitea.ios"] != "2.0.0" || mins["ai.elitea.android"] != "1.0.0" {
		t.Fatalf("without a policy minimum only clients with their own appear: %v", mins)
	}
}

func TestDecorateResolvesTheClientsMinimum(t *testing.T) {
	loader := &fakeLoader{policy: platformconfig.DefaultNativeClientPolicy()}
	loader.policy.MinClientVersion = "1.0.0"
	loader.policy.RequireDeviceLock = true
	svc := NewWithLoader(loader.load, fakeClients{{ClientID: "ai.elitea.ios", Enabled: true, MinClientVersion: "1.2.0"}})
	body := map[string]any{"access_token": "x"}
	if err := svc.Decorate(context.Background(), "ai.elitea.ios", "ios", body); err != nil {
		t.Fatal(err)
	}
	policy, ok := body["client_policy"].(platformconfig.NativeClientPolicy)
	if !ok || policy.MinClientVersion != "1.2.0" || !policy.RequireDeviceLock || body["access_token"] != "x" {
		t.Fatalf("decorated body = %+v", body)
	}
	broken := NewWithLoader((&fakeLoader{err: errors.New("down")}).load, nil)
	body = map[string]any{}
	if err := broken.Decorate(context.Background(), "ai.elitea.ios", "ios", body); err == nil {
		t.Fatal("a cold failing store must report the error")
	}
	if _, present := body["client_policy"]; present {
		t.Fatal("no policy may be invented when none could be read")
	}
}

// TestInvalidateDuringRefreshIsNotOverwritten pins the refresh/Invalidate race:
// a refresh that read the store BEFORE an admin save must not store its stale
// result with a fresh TTL after the save's Invalidate; the next read goes to
// the store again.
func TestInvalidateDuringRefreshIsNotOverwritten(t *testing.T) {
	stale := platformconfig.DefaultNativeClientPolicy()
	saved := platformconfig.DefaultNativeClientPolicy()
	saved.MinClientVersion = "9.0.0"

	var svc *Service
	calls := 0
	svc = NewWithLoader(func(context.Context) (platformconfig.NativeClientPolicy, error) {
		calls++
		if calls == 1 {
			// The read happened; the admin save commits and invalidates
			// before this refresh stores its result.
			svc.Invalidate()
			return stale, nil
		}
		return saved, nil
	}, nil)
	now := time.Unix(1_000, 0)
	svc.SetClock(func() time.Time { return now })
	ctx := context.Background()

	if _, err := svc.Policy(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Policy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.MinClientVersion != "9.0.0" || calls != 2 {
		t.Fatalf("a refresh racing Invalidate must not arm the TTL over the stale value: got %q after %d loads", got.MinClientVersion, calls)
	}
}

// TestDecorateCarriesTheTelemetryEntryOfTheDevicesKind: the entry follows the
// session's platform, and a platform with no kind carries none.
func TestDecorateCarriesTheTelemetryEntryOfTheDevicesKind(t *testing.T) {
	loader := &fakeLoader{policy: platformconfig.DefaultNativeClientPolicy()}
	loader.policy.Telemetry = platformconfig.ClientTelemetryPolicy{
		Web: platformconfig.TelemetryForbidden, Desktop: platformconfig.TelemetryRequired,
		Mobile: platformconfig.TelemetryDefaultOn, Level: platformconfig.TelemetryLevelErrorsAndPerformance,
	}
	svc := NewWithLoader(loader.load, nil)
	for platform, want := range map[string]string{
		"macos": platformconfig.TelemetryRequired, "windows": platformconfig.TelemetryRequired,
		"linux": platformconfig.TelemetryRequired, "ios": platformconfig.TelemetryDefaultOn,
		"android": platformconfig.TelemetryDefaultOn,
	} {
		body := map[string]any{}
		if err := svc.Decorate(context.Background(), "client", platform, body); err != nil {
			t.Fatal(err)
		}
		policy := body["client_policy"].(platformconfig.NativeClientPolicy)
		if policy.ClientTelemetry == nil || policy.ClientTelemetry.Policy != want ||
			policy.ClientTelemetry.Level != platformconfig.TelemetryLevelErrorsAndPerformance {
			t.Errorf("%s: client_telemetry = %+v, want policy %s", platform, policy.ClientTelemetry, want)
		}
	}
	body := map[string]any{}
	if err := svc.Decorate(context.Background(), "client", "other", body); err != nil {
		t.Fatal(err)
	}
	if got := body["client_policy"].(platformconfig.NativeClientPolicy).ClientTelemetry; got != nil {
		t.Fatalf("a platform with no kind must carry no entry, got %+v", got)
	}
}

// TestASavedTelemetryPolicyReachesTheNextTokenResponse: the admin save of the
// client_telemetry section invalidates this cache (admin handler), so the
// next token response carries the saved policy without a restart and without
// waiting for CacheTTL.
func TestASavedTelemetryPolicyReachesTheNextTokenResponse(t *testing.T) {
	loader := &fakeLoader{policy: platformconfig.DefaultNativeClientPolicy()}
	svc := NewWithLoader(loader.load, nil)
	now := time.Unix(1_000, 0)
	svc.SetClock(func() time.Time { return now })
	ctx := context.Background()
	desktopPolicy := func() string {
		body := map[string]any{}
		if err := svc.Decorate(ctx, "ai.elitea.desktop", "macos", body); err != nil {
			t.Fatal(err)
		}
		return body["client_policy"].(platformconfig.NativeClientPolicy).ClientTelemetry.Policy
	}
	if got := desktopPolicy(); got != platformconfig.TelemetryDefaultOff {
		t.Fatalf("default desktop policy = %q", got)
	}
	loader.policy.Telemetry.Desktop = platformconfig.TelemetryForbidden
	svc.Invalidate() // what the admin save of client_telemetry calls
	if got := desktopPolicy(); got != platformconfig.TelemetryForbidden {
		t.Fatalf("after a save the next token response carries %q, want forbidden", got)
	}
}

// The deployment-wide minimum is a version of the apps, and the discovery
// document names the apps only.
func TestAnMCPClientHasNoAppMinimum(t *testing.T) {
	loader := &fakeLoader{policy: platformconfig.DefaultNativeClientPolicy()}
	loader.policy.MinClientVersion = "1.5.0"
	svc := NewWithLoader(loader.load, fakeClients{
		{ClientID: "ai.elitea.desktop", Enabled: true},
		{ClientID: "test.agent", Enabled: true, Kind: nativeauth.KindMCP},
	})
	if got, err := svc.MinimumFor(t.Context(), "test.agent"); err != nil || got != "" {
		t.Fatalf("MinimumFor = %q, %v", got, err)
	}
	if _, mins, err := svc.Minimums(t.Context()); err != nil || len(mins) != 1 || mins["ai.elitea.desktop"] != "1.5.0" {
		t.Fatalf("Minimums = %v, %v", mins, err)
	}
}

// A deployment that saved a minimum below client contract 2.0 (1.0.0, or
// nothing) is read back, and published in the discovery document and the token
// response, as the contract minimum: what the admin screen shows is what the
// 426 gate enforces.
func TestASavedMinimumBelowTheContractReadsBackAsTheContractMinimum(t *testing.T) {
	for _, values := range []platformconfig.Values{
		{platformconfig.KeyNativeMinClientVersion: "1.0.0"},
		{},
	} {
		policy := platformconfig.NativeClientPolicyFromValues(values)
		svc := NewWithLoader((&fakeLoader{policy: policy}).load, fakeClients{{ClientID: "ai.elitea.ios", Enabled: true}})
		ctx := context.Background()
		read, err := svc.Policy(ctx)
		if err != nil || read.MinClientVersion != "2.0.0" {
			t.Fatalf("policy minimum = %q, %v; want 2.0.0", read.MinClientVersion, err)
		}
		public, minimums, err := svc.Minimums(ctx)
		if err != nil || public.MinClientVersion != "2.0.0" || minimums["ai.elitea.ios"] != "2.0.0" {
			t.Fatalf("discovery = %q %v, %v; want 2.0.0 everywhere", public.MinClientVersion, minimums, err)
		}
		body := map[string]any{}
		if err := svc.Decorate(ctx, "ai.elitea.ios", "ios", body); err != nil {
			t.Fatal(err)
		}
		if got := body["client_policy"].(platformconfig.NativeClientPolicy).MinClientVersion; got != "2.0.0" {
			t.Fatalf("token response minimum = %q, want 2.0.0", got)
		}
	}
}
