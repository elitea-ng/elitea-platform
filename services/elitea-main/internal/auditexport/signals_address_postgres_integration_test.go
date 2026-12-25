package auditexport_test

// The client address on the signal export (ADR-0058 E0.8a issue 2335 with
// E7.4 issue 2432), through the real relay over a real ledger: an access.*
// row's clear client key reaches the exported event as Signal.ClientAddress
// in the form the Security Signals key address_truncation gives, read per
// batch, and OCSF src_endpoint.ip carries the bare address with the prefix
// in unmapped.src_endpoint.prefix. A non-access signal, an erased person's
// row and a row whose person is pending erasure export no address; the
// elitea envelope never carries one.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

// captureSink keeps every event the relay sends, by event id.
type captureSink struct {
	mu     sync.Mutex
	events map[string]auditexport.Event
}

func (*captureSink) Name() string { return "otlp" }

func (c *captureSink) Send(_ context.Context, events []auditexport.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range events {
		c.events[e.EventID] = e
	}
	return nil
}

func (c *captureSink) get(t *testing.T, eventID string) auditexport.Event {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.events[eventID]
	if !ok {
		t.Fatalf("event %s was not exported", eventID)
	}
	return e
}

type addressedSignal struct {
	signalType, disposition, category string
	actor                             securitysignal.Actor
	clientKey                         string
}

// appendAddressed appends one signal in its own transaction and returns its
// event id.
func appendAddressed(t *testing.T, pool *pgxpool.Pool, s addressedSignal) string {
	t.Helper()
	e := securitysignal.Entry{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](7), Actor: s.actor, ClientKey: s.clientKey,
		Signal: securitysignal.Signal{
			Type: s.signalType, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: s.category,
			Severity: securitysignal.SeverityLow, Disposition: securitysignal.Disposition(s.disposition),
			API: "/api/v2/projects/{projectID}/applications",
		},
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppender(nil).Append(context.Background(), tx, e)
		return err
	}); err != nil {
		t.Fatalf("append %s: %v", s.signalType, err)
	}
	return e.EventID
}

func surrogateOf(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) string {
	t.Helper()
	var surrogate string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		surrogate, err = securitysignal.SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatalf("surrogate of %s: %v", userID, err)
	}
	return surrogate
}

// endpointOf maps e to OCSF: its class, src_endpoint.ip and
// unmapped.src_endpoint.prefix.
func endpointOf(t *testing.T, e auditexport.Event) (class int, ip, prefix string) {
	t.Helper()
	out, err := ocsf.Map(e, securitysignal.Builtin())
	if err != nil {
		t.Fatalf("Map %s: %v", e.EventID, err)
	}
	if out.SrcEndpoint != nil {
		ip = out.SrcEndpoint.IP
	}
	if m, ok := out.Unmapped["src_endpoint"].(map[string]any); ok {
		prefix, _ = m["prefix"].(string)
	}
	return out.ClassUID, ip, prefix
}

func TestSignalExportCarriesTheClientAddressInTheConfiguredForm(t *testing.T) {
	pool := auditexport.NewExportPoolForTest(t)
	ctx := context.Background()
	// centry.platform_config comes from the bootstrap schema, not the
	// ledgered corpus the test database holds.
	if _, err := pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`); err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{events: map[string]auditexport.Event{}}
	relay, err := auditexport.NewSignalsRelay(pool, auditexport.AuditEventsConfig{
		Sinks: []auditexport.Sink{sink}, BatchSize: 50, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	person := securitysignal.Actor{Type: "user", ID: surrogateOf(t, pool, objectids.UserIDFromTestNumber(101)), Role: "subject"}
	erased := securitysignal.Actor{Type: "user", ID: surrogateOf(t, pool, objectids.UserIDFromTestNumber(102)), Role: "subject"}
	pending := securitysignal.Actor{Type: "user", ID: surrogateOf(t, pool, objectids.UserIDFromTestNumber(103)), Role: "subject"}
	denied := func(actor securitysignal.Actor, key string) addressedSignal {
		return addressedSignal{"access.authz_denied", "rejected", "access", actor, key}
	}
	// appendSet appends one signal of each case and erases and marks
	// pending the people of the last two.
	type set struct{ v4, v6, resource, erased, pending string }
	appendSet := func() set {
		s := set{
			v4:       appendAddressed(t, pool, denied(person, "203.0.113.9")),
			v6:       appendAddressed(t, pool, denied(person, "2001:db8:1:2::/64")),
			resource: appendAddressed(t, pool, addressedSignal{"resource.budget_exceeded", "throttled", "resource", person, ""}),
			erased:   appendAddressed(t, pool, denied(erased, "198.51.100.7")),
			pending:  appendAddressed(t, pool, denied(pending, "192.0.2.5")),
		}
		// The resource row gets a clear key behind the appender's back:
		// the export must still carry none for a type that is not access.*.
		if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signals SET client_key = '203.0.113.9' WHERE event_id = $1::uuid`, s.resource); err != nil {
			t.Fatal(err)
		}
		return s
	}
	truncated := appendSet()
	// Erasure clears the person's clear keys (securitysignal.Delete); a
	// person pending erasure keeps them for the hold, and the export must
	// still carry none.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return securitysignal.Delete(ctx, tx, objectids.UserIDFromTestNumber(102)) }); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = '00000000-0000-0000-0000-000000000103'`); err != nil {
		t.Fatal(err)
	}
	var pendingKey string
	if err := pool.QueryRow(ctx, `SELECT coalesce(client_key, '') FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, truncated.pending).Scan(&pendingKey); err != nil || pendingKey != "192.0.2.5" {
		t.Fatalf("the pending person's row lost its clear key before the export: %q %v", pendingKey, err)
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	type want struct{ address, ip, prefix string }
	check := func(mode string, s set, v4, v6 want) {
		t.Helper()
		for _, c := range []struct {
			name, eventID string
			want          want
		}{
			{"access v4", s.v4, v4}, {"access v6", s.v6, v6},
			{"resource", s.resource, want{}}, {"erased", s.erased, want{}}, {"pending erasure", s.pending, want{}},
		} {
			e := sink.get(t, c.eventID)
			if e.Signal.ClientAddress != c.want.address {
				t.Errorf("%s %s: ClientAddress %q, want %q", mode, c.name, e.Signal.ClientAddress, c.want.address)
			}
			class, ip, prefix := endpointOf(t, e)
			if ip != c.want.ip || prefix != c.want.prefix {
				t.Errorf("%s %s: OCSF class %d ip %q prefix %q, want ip %q prefix %q", mode, c.name, class, ip, prefix, c.want.ip, c.want.prefix)
			}
			if c.want.ip != "" && class != ocsf.ClassAPIActivity {
				t.Errorf("%s %s: OCSF class %d, want API Activity", mode, c.name, class)
			}
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			for _, clear := range []string{"203.0.113", "2001:db8:1", "198.51.100", "192.0.2."} {
				if strings.Contains(string(raw), clear) {
					t.Errorf("%s %s: the elitea envelope holds an address: %s", mode, c.name, raw)
				}
			}
		}
		if e := sink.get(t, s.pending); e.Actor.ID != "unknown" {
			t.Errorf("%s: the pending person exported actor id %q", mode, e.Actor.ID)
		}
	}
	check("truncated", truncated,
		want{"203.0.113.0/24", "203.0.113.0", "203.0.113.0/24"},
		want{"2001:db8:1::/48", "2001:db8:1::", "2001:db8:1::/48"})

	// Switching address_truncation to full applies from the next batch.
	if _, err := pool.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', 'address_truncation', '"full"', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = false WHERE user_id = '00000000-0000-0000-0000-000000000103'`); err != nil {
		t.Fatal(err)
	}
	erased = securitysignal.Actor{Type: "user", ID: surrogateOf(t, pool, objectids.UserIDFromTestNumber(104)), Role: "subject"}
	full := appendSet()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return securitysignal.Delete(ctx, tx, objectids.UserIDFromTestNumber(104)) }); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = '00000000-0000-0000-0000-000000000103'`); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	check("full", full,
		want{"203.0.113.9", "203.0.113.9", ""},
		want{"2001:db8:1:2::/64", "2001:db8:1:2::", "2001:db8:1:2::/64"})
}
