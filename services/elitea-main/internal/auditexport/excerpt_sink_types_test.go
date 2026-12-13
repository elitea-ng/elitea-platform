package auditexport

// The excerpt reaches each sink type only through its identity wrapper
// (sink_set.go wraps every type the same way): the syslog sink in both
// formats and a webhook that authenticates with OAuth2. A pseudonymous
// record drops it on every type; an identified syslog JSON record and an
// identified OAuth2 webhook carry it; CEF maps no evidence field at all.

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const sinkTypeExcerpt = "Hi, this is Maria Lopez about order 4471"

// forwarded records what the identity wrapper hands its inner sink.
type forwarded struct {
	mu     sync.Mutex
	name   string
	events []Event
}

func (f *forwarded) Name() string { return f.name }

func (f *forwarded) Send(_ context.Context, events []Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, events...)
	return nil
}

func excerptedSignal() []Event {
	e := fourSources()[3]
	s := *e.Signal
	s.Evidence = &SignalEvidence{Digest: plantedEvidence, Ref: "token", Excerpt: sinkTypeExcerpt}
	e.Signal = &s
	return []Event{e}
}

func TestExcerptOnSyslogFollowsTheIdentityMode(t *testing.T) {
	modes := fixedModes{"named": {Mode: IdentityIdentified}, "pseudo": {Mode: IdentityPseudonymous}}
	keySource := fixedPseudonymKeys{"pseudo": sinkKey("ka", "a")}
	subjects := fixedSubjects{plantedUser: plantedSurrogate}
	for _, format := range []string{FormatJSON, FormatCEF} {
		syslog := testSyslogSink(t, format, nil)
		for _, mode := range []string{"named", "pseudo"} {
			inner := &forwarded{name: mode}
			if err := NewIdentitySink(inner, mode, modes, keySource, subjects).Send(context.Background(), excerptedSignal()); err != nil {
				t.Fatal(err)
			}
			msg, err := syslog.message(inner.events[0])
			if err != nil {
				t.Fatal(err)
			}
			carried := strings.Contains(string(msg), "Maria Lopez")
			if want := format == FormatJSON && mode == "named"; carried != want {
				t.Errorf("%s/%s: excerpt on the wire = %v, want %v: %s", format, mode, carried, want, msg)
			}
			if mode == "pseudo" && format == FormatJSON && !strings.Contains(string(msg), securitysignal.LabelContentUnavailable+securitysignal.ContentUnavailablePseudonymous) {
				t.Errorf("pseudonymous syslog JSON has no pseudonymous label: %s", msg)
			}
		}
	}
}

func TestExcerptOnAnOAuth2WebhookFollowsTheIdentityMode(t *testing.T) {
	modes := fixedModes{"named": {Mode: IdentityIdentified}, "pseudo": {Mode: IdentityPseudonymous}}
	keySource := fixedPseudonymKeys{"pseudo": sinkKey("ka", "a")}
	subjects := fixedSubjects{plantedUser: plantedSurrogate}
	for _, mode := range []string{"named", "pseudo"} {
		h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientSecret}, secretCreds(testOAuthSecret))
		h.endpoint.RequireSecret(testOAuthSecret)
		if err := NewIdentitySink(h.sink, mode, modes, keySource, subjects).Send(context.Background(), excerptedSignal()); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		bodies := h.intake.AllBodies()
		if len(bodies) == 0 || h.intake.Refused() != 0 {
			t.Fatalf("%s: the OAuth2 intake got %d bodies, refused %d", mode, len(bodies), h.intake.Refused())
		}
		var all strings.Builder
		for _, b := range bodies {
			all.Write(b)
		}
		if carried := strings.Contains(all.String(), "Maria Lopez"); carried != (mode == "named") {
			t.Errorf("%s: excerpt delivered = %v", mode, carried)
		}
	}
}
