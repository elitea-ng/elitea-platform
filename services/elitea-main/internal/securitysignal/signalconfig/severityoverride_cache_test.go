package signalconfig

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// overrideRows serves the key/value rows of one platform_config section.
type overrideRows struct {
	rows [][2]any
	i    int
}

func (r *overrideRows) Close()     {}
func (r *overrideRows) Err() error { return nil }
func (r *overrideRows) Next() bool { r.i++; return r.i <= len(r.rows) }
func (r *overrideRows) Scan(dest ...any) error {
	row := r.rows[r.i-1]
	*(dest[0].(*string)) = row[0].(string)
	*(dest[1].(*[]byte)) = row[1].([]byte)
	return nil
}

// fakeStore is a runner over a platform section whose read can be made to
// fail, counting the reads.
type fakeStore struct {
	overrides []string
	fail      atomic.Bool
	reads     atomic.Int32
}

func (s *fakeStore) run(ctx context.Context, fn func(platformconfig.QueryFunc) error) error {
	return fn(func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		s.reads.Add(1)
		if s.fail.Load() {
			return nil, errors.New("database unavailable")
		}
		raw, _ := json.Marshal(s.overrides)
		return &overrideRows{rows: [][2]any{{KeySecuritySignalsSeverityOverrides, raw}}}, nil
	})
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func newTestCache(clock *fakeClock) *SeverityOverrideCache {
	return NewSeverityOverrideCache(SeverityOverrideCacheConfig{TTL: 15 * time.Second, Now: clock.Now})
}

func effective(t *testing.T, c *SeverityOverrideCache, s *fakeStore) (securitysignal.Severity, error) {
	t.Helper()
	set, err := c.get(t.Context(), s.run)
	if err != nil {
		return "", err
	}
	return set.EffectiveSeverity(authzDenied, securitysignal.DispositionRejected, "", 0)
}

// Path 1: the first read (Prime at start-up) serves every signal until the
// TTL ends, with no further read; an Invalidate reads again at once.
func TestSeverityOverrideCacheServesFromMemory(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	cache, store := newTestCache(clock), &fakeStore{overrides: []string{authzDenied + "=high"}}
	for range 5 {
		if got, err := effective(t, cache, store); err != nil || got != securitysignal.SeverityHigh {
			t.Fatalf("got %s, %v", got, err)
		}
	}
	if store.reads.Load() != 1 {
		t.Fatalf("reads = %d, want 1 (no per-signal read)", store.reads.Load())
	}
	store.overrides = []string{authzDenied + "=critical"}
	cache.Invalidate()
	if got, _ := effective(t, cache, store); got != securitysignal.SeverityCritical {
		t.Fatalf("after Invalidate got %s, want critical", got)
	}
	store.overrides = []string{authzDenied + "=medium"}
	clock.now = clock.now.Add(16 * time.Second)
	if got, _ := effective(t, cache, store); got != securitysignal.SeverityMedium {
		t.Fatalf("after the TTL got %s, want medium", got)
	}
}

// Path 2: a failed refresh keeps the last good set, and does not read again
// until the backoff is over.
func TestSeverityOverrideCacheKeepsLastGoodOnRefreshFailure(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	cache, store := newTestCache(clock), &fakeStore{overrides: []string{authzDenied + "=high"}}
	if _, err := effective(t, cache, store); err != nil {
		t.Fatal(err)
	}
	store.fail.Store(true)
	clock.now = clock.now.Add(time.Minute)
	for range 3 {
		if got, err := effective(t, cache, store); err != nil || got != securitysignal.SeverityHigh {
			t.Fatalf("during a failing refresh got %s, %v; want the last good high", got, err)
		}
	}
	if store.reads.Load() != 2 {
		t.Fatalf("reads = %d, want 2 (one failed refresh, then the backoff)", store.reads.Load())
	}
	store.fail.Store(false)
	store.overrides = nil
	clock.now = clock.now.Add(overrideRefreshBackoff + time.Second)
	if got, _ := effective(t, cache, store); got != securitysignal.SeverityLow {
		t.Fatalf("after recovery got %s, want the registry low", got)
	}
}

// Path 3: when no set was ever read, the signal gets
// ErrSeverityOverridesUnavailable (ingest refuses it with a counted reason),
// never the registry severity in silence; a later good read serves.
func TestSeverityOverrideCacheFirstReadFailure(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	cache, store := newTestCache(clock), &fakeStore{}
	store.fail.Store(true)
	if _, err := effective(t, cache, store); err == nil {
		t.Fatal("a failed first read served a set")
	}
	_, _, err := cache.SeverityOverride(t.Context(), nil, 0, authzDenied, securitysignal.DispositionRejected, "")
	if !errors.Is(err, securitysignal.ErrSeverityOverridesUnavailable) {
		t.Fatalf("SeverityOverride before any read: err = %v", err)
	}
	store.fail.Store(false)
	if got, err := effective(t, cache, store); err != nil || got != securitysignal.SeverityLow {
		t.Fatalf("after a good read got %s, %v", got, err)
	}
	sev, ok, err := cache.SeverityOverride(t.Context(), nil, 0, authzDenied, securitysignal.DispositionRejected, "")
	if err != nil || ok || sev != securitysignal.SeverityLow {
		t.Fatalf("held set: %s %v %v", sev, ok, err)
	}
}

// The stored keys nothing applies yet are read by nothing outside this
// package and the admin section (and their subpackages): no file names
// their key constant or key string, and no file that reads the typed
// settings selects their field. When a story applies one, it removes the
// key from SecuritySignalPendingKeys, and this test stops guarding it.
func TestPendingSecuritySignalKeysAreReadByNothing(t *testing.T) {
	type guard struct{ constant, field string }
	guards := map[string]guard{
		KeySecuritySignalsEnabledCategories:   {"KeySecuritySignalsEnabledCategories", "EnabledCategories"},
		KeySecuritySignalsCoalescingWindow:    {"KeySecuritySignalsCoalescingWindow", "CoalescingWindow"},
		KeySecuritySignalsContentLevelCeiling: {"KeySecuritySignalsContentLevelCeiling", "ContentLevelCeiling"},
		KeySecuritySignalsDefaultIdentityMode: {"KeySecuritySignalsDefaultIdentityMode", "DefaultIdentityMode"},
		KeySecuritySignalsAddressTruncation:   {"KeySecuritySignalsAddressTruncation", "AddressTruncation"},
	}
	pending := SecuritySignalPendingKeys()
	if len(pending) != len(guards) {
		t.Fatalf("pending keys %v; update this test with the key a story applied", pending)
	}
	readsSettings := regexp.MustCompile(`signalconfig\.(SecuritySignalSettings\w*|DefaultSecuritySignalSettings)\b`)
	root := filepath.Join("..", "..", "..")
	allowed := []string{filepath.Join("internal", "securitysignal", "signalconfig"), filepath.Join("internal", "api", "v2", "admin")}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			for _, a := range allowed {
				if strings.HasPrefix(rel, a+string(filepath.Separator)) {
					return nil
				}
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			settings := readsSettings.Match(body)
			for key, g := range guards {
				if _, ok := pending[key]; !ok {
					t.Fatalf("%s is not pending; drop it from this test", key)
				}
				names := regexp.MustCompile(`signalconfig\.` + g.constant + `\b|"` + key + `"`)
				field := regexp.MustCompile(`\.` + g.field + `\b`)
				if names.Match(body) || (settings && field.Match(body)) {
					t.Errorf("%s reads %s, which SecuritySignalPendingKeys says nothing applies yet", rel, key)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A read that started before a save and finishes after it never serves the
// next signal: the save applies at once on this replica.
func TestSeverityOverrideCacheIgnoresAReadOlderThanTheSave(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	cache := newTestCache(clock)
	before := &fakeStore{overrides: []string{authzDenied + "=medium"}}
	if _, err := effective(t, cache, before); err != nil {
		t.Fatal(err)
	}
	cache.mu.Lock()
	started := cache.generation // a refresh begins here...
	cache.mu.Unlock()
	cache.Invalidate()                                                         // ...the save commits and drops the cache...
	if _, err := cache.refresh(t.Context(), before.run, started); err != nil { // ...and the old read lands.
		t.Fatal(err)
	}
	if _, _, hit := cache.CachedSeverityOverride(0, authzDenied, securitysignal.DispositionRejected, ""); hit {
		t.Fatal("a set read before the save is served from memory")
	}
	after := &fakeStore{overrides: []string{authzDenied + "=critical"}}
	if got, _ := effective(t, cache, after); got != securitysignal.SeverityCritical {
		t.Fatalf("after the save got %s, want critical", got)
	}
}

// With a background reader (the pool Prime keeps), a stale set is read
// again off the signal's path: the signal is served the held set at once
// and never reads on its own transaction.
func TestSeverityOverrideCacheRefreshesInTheBackground(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	cache := newTestCache(clock)
	background := &fakeStore{overrides: []string{authzDenied + "=high"}}
	cache.background = background.run
	if _, err := cache.get(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	background.overrides = []string{authzDenied + "=critical"}
	clock.now = clock.now.Add(time.Minute)
	signalTx := &fakeStore{}
	sev, _, hit := cache.CachedSeverityOverride(0, authzDenied, securitysignal.DispositionRejected, "")
	if !hit || sev != securitysignal.SeverityHigh {
		t.Fatalf("stale set: %s hit %v, want the held high at once", sev, hit)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, _ := effective(t, cache, signalTx); got == securitysignal.SeverityCritical {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background read never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if signalTx.reads.Load() != 0 {
		t.Fatalf("a signal read on its own transaction %d times", signalTx.reads.Load())
	}
}
