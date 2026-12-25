package egress_test

// The refusal signals of Main's egress guard (ADR-0058 E3.5a, issue 2373):
// every refusal reaches the observer once, with the shared table's reason,
// the host the caller named, the port and the surface; the observer never
// changes the error; a guard whose signal buffer never drains refuses in
// the same time as one with no signals at all.

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/addrcheck"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

type resolver map[string][]string

func (r resolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := r[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}
	return out, nil
}

type recorder struct {
	mu  sync.Mutex
	got []egress.Refusal
}

func (r *recorder) observe(_ context.Context, refusal egress.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, refusal)
}

func (r *recorder) all() []egress.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]egress.Refusal(nil), r.got...)
}

func testResolver() resolver {
	many := make([]string, addrcheck.MaxResolvedAddresses+1)
	for i := range many {
		many[i] = "93.184.216." + string(rune('0'+i%10))
	}
	return resolver{
		"public.example":   {"93.184.216.34"},
		"metadata.example": {"169.254.169.254"},
		"internal.example": {"10.1.2.3"},
		"pinned.example":   {"10.9.9.9"},
		"many.example":     many,
	}
}

func newGuard(t *testing.T, rec *recorder, opts ...egress.Option) *egress.Guard {
	t.Helper()
	allowlist, err := egresslib.Parse([]string{"10.9.9.9:8443"})
	if err != nil {
		t.Fatal(err)
	}
	opts = append([]egress.Option{egress.WithResolver(testResolver()), egress.WithRefusalObserver(rec.observe)}, opts...)
	return egress.NewForSurface(egress.SurfaceToolkitCheck, allowlist, opts...)
}

func TestEveryGuardRefusalIsObservedWithTheSharedReason(t *testing.T) {
	cases := []struct {
		name, url, host, port, reason string
		opts                          []egress.Option
	}{
		{name: "metadata address", url: "http://169.254.169.254/latest/meta-data/", host: "169.254.169.254", port: "80", reason: "address-not-public"},
		{name: "name of a metadata address", url: "https://metadata.example/x", host: "metadata.example", port: "443", reason: "address-not-public"},
		{name: "private address", url: "https://internal.example/", host: "internal.example", port: "443", reason: "address-not-public"},
		{name: "entry on another port", url: "https://pinned.example/", host: "pinned.example", port: "443", reason: "port-not-allowed"},
		{name: "scheme", url: "ftp://public.example/x", host: "public.example", port: "443", reason: "bad-target"},
		{name: "https only", url: "http://public.example/x", host: "public.example", port: "80", reason: "bad-target", opts: []egress.Option{egress.RequireHTTPS()}},
		{name: "no host", url: "https:///path", reason: "bad-target"},
		{name: "resolve failure", url: "https://nowhere.example/", host: "nowhere.example", port: "443", reason: "resolve-failed"},
		{name: "too many addresses", url: "https://many.example/", host: "many.example", port: "443", reason: "resolve-failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			g := newGuard(t, rec, tc.opts...)
			err := g.Validate(context.Background(), tc.url)
			if !errors.Is(err, egress.ErrDestinationRefused) {
				t.Fatalf("Validate = %v, want a refusal", err)
			}
			got := rec.all()
			if len(got) != 1 {
				t.Fatalf("observed %d refusals, want 1: %+v", len(got), got)
			}
			r := got[0]
			if r.Reason() != tc.reason || r.Host != tc.host || r.Port != tc.port || r.Surface != egress.SurfaceToolkitCheck {
				t.Fatalf("refusal = %+v (reason %q), want reason %q host %q port %q", r, r.Reason(), tc.reason, tc.host, tc.port)
			}
		})
	}
}

// The dial-time check (the transport) reports the same refusal, once per
// dial; a scheme refused by the transport's https-only check too.
func TestTheTransportReportsItsRefusals(t *testing.T) {
	rec := &recorder{}
	g := newGuard(t, rec)
	client := &http.Client{Transport: g.Transport()}
	if _, err := client.Get("http://169.254.169.254/latest/meta-data/"); !errors.Is(err, egress.ErrDestinationRefused) {
		t.Fatalf("Get = %v, want a refusal", err)
	}
	if got := rec.all(); len(got) != 1 || got[0].Reason() != "address-not-public" || got[0].Host != "169.254.169.254" || got[0].Port != "80" {
		t.Fatalf("observed %+v", got)
	}

	rec = &recorder{}
	g = newGuard(t, rec, egress.RequireHTTPS())
	if _, err := (&http.Client{Transport: g.Transport()}).Get("http://public.example/"); !errors.Is(err, egress.ErrDestinationRefused) {
		t.Fatalf("Get = %v, want a refusal", err)
	}
	if got := rec.all(); len(got) != 1 || got[0].Reason() != "bad-target" {
		t.Fatalf("observed %+v", got)
	}
}

// A destination the caller's own host list refused before the guard was
// asked is the same signal (the connection check, the Code workspace).
func TestHostNotAllowedReportsTheCallersRefusal(t *testing.T) {
	rec := &recorder{}
	g := newGuard(t, rec)
	g.HostNotAllowed(context.Background(), "https://user:secret@off-list.example:8443/a/path?token=x")
	g.HostNotAllowed(context.Background(), "https://203.0.113.9/")
	got := rec.all()
	if len(got) != 2 || got[0].Reason() != "host-not-allowed" || got[0].Host != "off-list.example" || got[0].Port != "8443" ||
		got[1].Reason() != "ip-literal-not-allowed" || got[1].Host != "203.0.113.9" {
		t.Fatalf("observed %+v", got)
	}
}

// A permitted destination and a call whose context already ended report
// nothing; an observer's panic never reaches the caller.
func TestNoSignalWithoutARefusalAndAPanickingObserverIsContained(t *testing.T) {
	rec := &recorder{}
	g := newGuard(t, rec)
	if err := g.Validate(context.Background(), "https://public.example/"); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_ = g.Validate(cancelled, "https://internal.example/")
	if got := rec.all(); len(got) != 0 {
		t.Fatalf("observed %+v, want nothing", got)
	}

	panicking := egress.NewForSurface(egress.SurfaceWebhook, nil, egress.WithResolver(testResolver()),
		egress.WithRefusalObserver(func(context.Context, egress.Refusal) { panic("observer") }))
	plain := egress.New(nil, egress.WithResolver(testResolver()))
	for _, u := range []string{"https://internal.example/", "ftp://x.example/", "https://nowhere.example/", ""} {
		want := plain.Validate(context.Background(), u)
		got := panicking.Validate(context.Background(), u)
		if got == nil || want == nil || got.Error() != want.Error() {
			t.Fatalf("%q: error %v with a panicking observer, %v without", u, got, want)
		}
	}
}

// The process observer reaches a guard with none of its own and gets the
// project the request carries; a guard's own observer wins.
func TestTheProcessObserverAndTheRequestProject(t *testing.T) {
	rec := &recorder{}
	t.Cleanup(egress.InstallRefusalObserver(rec.observe))
	g := egress.NewForSurface(egress.SurfaceWebhook, nil, egress.WithResolver(testResolver()))
	_ = g.Validate(egress.WithProject(context.Background(), objectids.ProjectIDFromTestNumber(77)), "https://internal.example/")
	_ = g.Validate(context.Background(), "https://internal.example/")
	got := rec.all()
	if len(got) != 2 || got[0].ProjectID != objectids.ProjectIDFromTestNumber(77) || !got[1].ProjectID.IsZero() || got[0].Surface != egress.SurfaceWebhook {
		t.Fatalf("observed %+v", got)
	}
	own := &recorder{}
	_ = newGuard(t, own).Validate(context.Background(), "https://internal.example/")
	if len(own.all()) != 1 || len(rec.all()) != 2 {
		t.Fatalf("own %d process %d, want the guard's own observer only", len(own.all()), len(rec.all()))
	}
	if g.WithSurface(egress.SurfaceGovernedMCP).Surface() != egress.SurfaceGovernedMCP || g.Surface() != egress.SurfaceWebhook {
		t.Fatal("WithSurface changed the original guard")
	}
}

// The production observer offers egress.host_refused to the buffer; with a
// buffer whose ingest never returns, 1 000 refusals each answer at once with
// the error the guard returns without signals.
func TestARefusalFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	buffer, stalled := signaltest.StalledBuffer(t)
	signals := securitysignal.EgressRefusalSignals{Buffer: buffer}
	g := egress.NewForSurface(egress.SurfaceToolkitCheck, nil, egress.WithResolver(testResolver()),
		egress.WithRefusalObserver(signals.Observe))
	plain := egress.New(nil, egress.WithResolver(testResolver()))
	want := plain.Validate(context.Background(), "http://169.254.169.254/")
	signaltest.RequireRefusalsNeverWait(t, stalled, 1000, 2*time.Second, func(ctx context.Context, _ int) int {
		err := g.Validate(ctx, "http://169.254.169.254/")
		if err == nil || err.Error() != want.Error() {
			return http.StatusInternalServerError
		}
		return http.StatusForbidden
	}, signaltest.StatusIs(http.StatusForbidden))
}

// The signal the production observer derives: the type, the reason and
// surface labels, the destination as host:port, no path, query or address.
func TestTheDerivedSignalHoldsTheHostAndTheReasonOnly(t *testing.T) {
	r := egress.Refusal{Surface: egress.SurfaceToolkitCheck, Verdict: addrcheck.VerdictForbidden, Host: "metadata.example", Port: "443", ProjectID: objectids.ProjectIDFromTestNumber(9)}
	in, ok := securitysignal.EgressRefusalInput(r, objectids.UserIDFromTestNumber(42), time.Now())
	if !ok {
		t.Fatal("no signal")
	}
	if in.Type != "egress.host_refused" || in.Disposition != securitysignal.DispositionBlocked || in.ProjectID != objectids.ProjectIDFromTestNumber(9) ||
		in.Provenance == nil || in.Provenance.URLHost != "metadata.example:443" || in.Provenance.Kind != securitysignal.ProvenanceKindEgress ||
		strings.Join(in.Labels, ",") != "reason:address-not-public,surface:toolkit_check" || in.Actor.UserID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("input = %+v", in)
	}
	if _, ok := securitysignal.EgressRefusalInput(egress.Refusal{Verdict: addrcheck.VerdictForbidden}, objectids.UserID{}, time.Time{}); ok {
		t.Fatal("a refusal without a surface derived a signal")
	}
	if _, ok := securitysignal.EgressRefusalInput(egress.Refusal{Surface: egress.SurfaceWebhook, Verdict: "nope"}, objectids.UserID{}, time.Time{}); ok {
		t.Fatal("a verdict outside the table derived a signal")
	}
}
