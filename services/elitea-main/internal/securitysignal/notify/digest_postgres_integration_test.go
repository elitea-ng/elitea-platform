package notify_test

// The daily digest channel of the notification routes (ADR-0058 decision 9,
// E5.7, issue 2409) against the whole migration history (shared 0372 adds
// the digest hour and the digests table): a fake clock and a fake
// transport. Signals of two severities on a digest route send nothing at
// once; advancing the clock past the digest hour sends exactly one digest
// to each recipient with the right counts; a further day with no new
// signal sends none; two passes in the same hour, and two replicas at
// once, send one digest; deleting a person removes their digests. Skipped
// without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	transport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// clock is a fake clock the test advances.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

func newClockedDispatcher(t *testing.T, pool *pgxpool.Pool, c *clock, m notify.Mailer) *notify.Dispatcher {
	t.Helper()
	d, err := notify.NewDispatcher(notify.DispatcherConfig{DB: pool, Now: c.Now, Mailer: m, ProjectViews: projectViews(pool)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// digestRoute creates a route of the email_digest channel only, to named
// users, at the default digest hour.
func digestRoute(t *testing.T, pool *pgxpool.Pool, users ...objectids.UserID) notify.Route {
	t.Helper()
	route, err := notify.NewStore(pool).CreateRoute(context.Background(), notify.Route{
		Name: "daily digest", Enabled: true, MinSeverity: securitysignal.SeverityHigh,
		MinConfidence: securitysignal.ConfidenceMedium,
		Recipients:    notify.Recipients{Kind: notify.RecipientUsers, UserIDs: users},
		Channels:      []notify.Channel{notify.ChannelEmailDigest}, RateCapPerHour: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// No hour given: the default, never midnight; an update with no hour
	// keeps the stored one.
	if route.DigestHour() != 8 {
		t.Fatalf("digest hour %d, want 8", route.DigestHour())
	}
	nine := 9
	route.DigestHourUTC = &nine
	if route, err = notify.NewStore(pool).UpdateRoute(context.Background(), route); err != nil || route.DigestHour() != 9 {
		t.Fatalf("update to 9: %v %v", route.DigestHourUTC, err)
	}
	route.DigestHourUTC = nil
	if route, err = notify.NewStore(pool).UpdateRoute(context.Background(), route); err != nil || route.DigestHour() != 9 {
		t.Fatalf("update with no hour: %v %v, want 9 kept", route.DigestHourUTC, err)
	}
	eight := 8
	route.DigestHourUTC = &eight
	if route, err = notify.NewStore(pool).UpdateRoute(context.Background(), route); err != nil || route.DigestHour() != 8 {
		t.Fatalf("update back to 8: %v %v", route.DigestHourUTC, err)
	}
	return route
}

// digestsTo are the digest messages a transport accepted for one address.
func digestsTo(tr *fakeTransport, address string) []transport.Message {
	var out []transport.Message
	for _, m := range tr.messages() {
		if m.To.Address == address && strings.Contains(m.Subject, "daily security digest") {
			out = append(out, m)
		}
	}
	return out
}

func TestADigestRouteSendsOneDigestADayWithTheRightCounts(t *testing.T) {
	pool := newCorpusPool(t)
	// A rerun of the migration changes nothing.
	body, err := fs.ReadFile(migrations.Files, "shared/0372_security_signal_daily_digest.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("rerun 0372: %v", err)
	}
	a := createUser(t, pool, "digest-a@autotest.local", false)
	b := createUser(t, pool, "digest-b@autotest.local", false)
	route := digestRoute(t, pool, a, b)
	// Named users without the central view: the recipient scope (scope.go)
	// sends them only the signals of projects they may view.
	for _, user := range []objectids.UserID{a, b} {
		grantProjectView(t, pool, user, 7)
		grantProjectView(t, pool, user, 9)
	}

	c := &clock{now: time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)}
	tr := &fakeTransport{}
	d := newClockedDispatcher(t, pool, c, composerOver(t, tr, false))
	// Two severities, two types; over the route's cap of 1, which the
	// digest is not subject to. A low-confidence signal matches nothing.
	for _, s := range []signalSpec{
		{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"},
		{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "high"},
		{project: 9, typ: "content.jailbreak", severity: "critical", confidence: "high"},
		{project: 9, typ: "content.jailbreak", severity: "critical", confidence: "low"},
	} {
		appendSignal(t, pool, s)
	}
	res := runOnce(t, d)
	if res.Digest.Queued != 6 || res.Digest.Digests != 0 || res.Digest.Sent != 0 {
		t.Fatalf("first pass: %+v, want 6 queued, no digest", res.Digest)
	}
	if n := len(digestsTo(tr, "digest-a@autotest.local")) + len(digestsTo(tr, "digest-b@autotest.local")); n != 0 {
		t.Fatalf("%d digests before the digest hour", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE route_id = $1 AND channel = 'email_digest' AND state = 'pending_digest'
   AND next_attempt_at = '2026-12-07 08:00:00+00'`, route.ID); n != 6 {
		t.Fatalf("%d deliveries wait for 08:00 UTC, want 6", n)
	}
	// The route sends no bell and no immediate e-mail.
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE route_id = $1 AND channel <> 'email_digest'`, route.ID); n != 0 {
		t.Fatalf("the digest route delivered %d rows on other channels", n)
	}

	// Past the digest hour: one digest each, with the counts.
	c.Set(time.Date(2026, 12, 7, 8, 5, 0, 0, time.UTC))
	res = runOnce(t, d)
	if res.Digest.Digests != 2 || res.Digest.Digested != 6 || res.Digest.Sent != 2 {
		t.Fatalf("digest pass: %+v, want 2 digests of 6 deliveries sent", res.Digest)
	}
	for _, address := range []string{"digest-a@autotest.local", "digest-b@autotest.local"} {
		got := digestsTo(tr, address)
		if len(got) != 1 {
			t.Fatalf("%s got %d digests, want 1", address, len(got))
		}
		m := got[0]
		for _, want := range []string{"3 security signals", "critical: 1", "high: 2", "content.prompt_injection: 2",
			"content.jailbreak: 1", "Sign in to review the signals."} {
			if !strings.Contains(m.Text, want) {
				t.Fatalf("%s's digest lacks %q:\n%s", address, want, m.Text)
			}
		}
		// Counts only: no signal id, no project, no link for a recipient
		// without the central view.
		for _, leak := range []string{"project", "/security/signals", "digest-"} {
			if strings.Contains(m.Text, leak) || strings.Contains(m.HTML, leak) {
				t.Fatalf("%s's digest carries %q:\n%s", address, leak, m.Text)
			}
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE route_id = $1 AND channel = 'email_digest' AND state = 'digested'`, route.ID); n != 6 {
		t.Fatalf("%d deliveries digested, want 6", n)
	}

	// A further day with no new signal: nothing.
	c.Set(time.Date(2026, 12, 8, 8, 5, 0, 0, time.UTC))
	if res := runOnce(t, d); res.Digest.Digests != 0 || res.Digest.Sent != 0 {
		t.Fatalf("a day with no signal: %+v", res.Digest)
	}
	if n := len(digestsTo(tr, "digest-a@autotest.local")); n != 1 {
		t.Fatalf("%d digests after an empty day, want still 1", n)
	}
}

// The recipient scope is applied again when the digest is folded: a person
// whose project view was revoked after their deliveries were queued gets a
// digest without that project's signals, and a person left with none gets
// no digest at all.
func TestADigestCarriesNoSignalOfARevokedProject(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	a := createUser(t, pool, "digest-revoked-one@autotest.local", false)
	b := createUser(t, pool, "digest-revoked-all@autotest.local", false)
	route := digestRoute(t, pool, a, b)
	grantProjectView(t, pool, a, 7)
	grantProjectView(t, pool, a, 9)
	grantProjectView(t, pool, b, 9)

	c := &clock{now: time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)}
	tr := &fakeTransport{}
	d := newClockedDispatcher(t, pool, c, composerOver(t, tr, false))
	for _, sig := range []signalSpec{
		{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"},
		{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "high"},
		{project: 9, typ: "content.jailbreak", severity: "critical", confidence: "high"},
	} {
		appendSignal(t, pool, sig)
	}
	if res := runOnce(t, d); res.Digest.Queued != 4 {
		t.Fatalf("queued %d digest deliveries, want 4 (three to a, one to b)", res.Digest.Queued)
	}

	// Before the digest hour, both lose the view of project 9.
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__project_user_role WHERE project_id = $2 AND user_id = ANY($1::uuid[])`,
		[]objectids.UserID{a, b}, objectids.ProjectIDFromTestNumber(9)); err != nil {
		t.Fatal(err)
	}
	c.Set(time.Date(2026, 12, 7, 8, 5, 0, 0, time.UTC))
	res := runOnce(t, d)
	if res.Digest.Digests != 1 || res.Digest.Digested != 2 || res.Digest.Sent != 1 || res.Digest.Suppressed.NotRecipient != 2 {
		t.Fatalf("digest pass: %+v, want one digest of 2 sent and 2 deliveries suppressed not_recipient", res.Digest)
	}
	got := digestsTo(tr, "digest-revoked-one@autotest.local")
	if len(got) != 1 {
		t.Fatalf("a got %d digests, want 1", len(got))
	}
	if !strings.Contains(got[0].Text, "2 security signals") {
		t.Fatalf("a's digest does not count the 2 signals of project 7:\n%s", got[0].Text)
	}
	for _, leak := range []string{"content.jailbreak", "critical: "} {
		if strings.Contains(got[0].Text, leak) || strings.Contains(got[0].HTML, leak) {
			t.Fatalf("a's digest counts the revoked project's signal (%q):\n%s", leak, got[0].Text)
		}
	}
	if n := len(digestsTo(tr, "digest-revoked-all@autotest.local")); n != 0 {
		t.Fatalf("b, left with no signal, got %d digests", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_digests
 WHERE route_id = $1 AND recipient_user_id = $2`, route.ID, b); n != 0 {
		t.Fatalf("b has %d digest rows, want none", n)
	}
	for _, user := range []objectids.UserID{a, b} {
		if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE route_id = $1 AND recipient_user_id = $2 AND channel = 'email_digest'
   AND state = 'suppressed' AND suppressed_reason = 'not_recipient'`, route.ID, user); n != 1 {
			t.Fatalf("user %s: %d deliveries suppressed not_recipient, want 1 (the project 9 signal)", user, n)
		}
	}
}

func TestTwoPassesInTheSameHourSendOneDigest(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	a := createUser(t, pool, "digest-twice@autotest.local", false)
	route := digestRoute(t, pool, a)
	grantProjectView(t, pool, a, 7)

	c := &clock{now: time.Date(2026, 12, 7, 7, 0, 0, 0, time.UTC)}
	tr := &fakeTransport{}
	appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
	runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))

	c.Set(time.Date(2026, 12, 7, 8, 1, 0, 0, time.UTC))
	runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))
	runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))
	// Two replicas at once in the same hour.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := newClockedDispatcher(t, pool, c, composerOver(t, tr, false)).RunOnce(ctx); err != nil {
				t.Errorf("concurrent RunOnce: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := len(digestsTo(tr, "digest-twice@autotest.local")); n != 1 {
		t.Fatalf("%d digests in one hour, want 1", n)
	}

	// A delivery that becomes due in the same hour after the digest was
	// recorded (a replica whose clock was behind) waits for the next
	// hour's digest rather than add a second one to this hour.
	late := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "critical", confidence: "high"})
	runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_notification_deliveries
   SET next_attempt_at = '2026-12-07 08:00:00+00' WHERE signal_event_id = $1::uuid`, late); err != nil {
		t.Fatal(err)
	}
	runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))
	if n := len(digestsTo(tr, "digest-twice@autotest.local")); n != 1 {
		t.Fatalf("%d digests in one hour after a late delivery, want 1", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_digests
 WHERE route_id = $1`, route.ID); n != 1 {
		t.Fatalf("%d digest rows, want 1", n)
	}

	// Deleting the person removes their digests and digest deliveries.
	erased, err := notify.RemoveUsers(ctx, pool, []objectids.UserID{a})
	if err != nil || erased.Digests != 1 {
		t.Fatalf("RemoveUsers = %+v, %v; want 1 digest removed", erased, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE recipient_user_id = $1`, a); n != 0 {
		t.Fatalf("%d deliveries of the deleted person remain", n)
	}
}

// At fold time the route and the person are checked as they are then: a
// route disabled, or a person no longer its recipient, gets no digest and
// its due deliveries are suppressed; the finished digests past the
// retention are deleted.
func TestADigestIsNotSentForAChangedRouteOrAFormerRecipient(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	store := notify.NewStore(pool)
	kept := createUser(t, pool, "digest-kept@autotest.local", false)
	dropped := createUser(t, pool, "digest-dropped@autotest.local", false)
	stays := digestRoute(t, pool, kept, dropped)
	goes := digestRoute(t, pool, kept)
	grantProjectView(t, pool, kept, 7)
	grantProjectView(t, pool, dropped, 7)

	c := &clock{now: time.Date(2026, 12, 7, 7, 0, 0, 0, time.UTC)}
	tr := &fakeTransport{}
	appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
	runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))

	// Before the digest hour: one person leaves the first route, the
	// second route is disabled.
	stays.Recipients.UserIDs = []objectids.UserID{kept}
	if _, err := store.UpdateRoute(ctx, stays); err != nil {
		t.Fatal(err)
	}
	goes.Enabled = false
	if _, err := store.UpdateRoute(ctx, goes); err != nil {
		t.Fatal(err)
	}
	c.Set(time.Date(2026, 12, 7, 8, 1, 0, 0, time.UTC))
	res := runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false)))
	if res.Digest.Digests != 1 || res.Digest.Suppressed.NotRecipient != 1 || res.Digest.Suppressed.RouteChanged != 1 {
		t.Fatalf("fold: %+v, want 1 digest, 1 not_recipient, 1 route_changed", res.Digest)
	}
	if n := len(digestsTo(tr, "digest-dropped@autotest.local")); n != 0 {
		t.Fatalf("a former recipient got %d digests", n)
	}
	if n := len(digestsTo(tr, "digest-kept@autotest.local")); n != 1 {
		t.Fatalf("the kept recipient got %d digests, want 1 (the enabled route's)", n)
	}
	for _, tc := range []struct {
		route  objectids.ObjectID
		user   objectids.UserID
		reason string
	}{{stays.ID, dropped, notify.SuppressedNotRecipient}, {goes.ID, kept, notify.SuppressedRouteChanged}} {
		if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE route_id = $1 AND recipient_user_id = $2 AND state = 'suppressed' AND suppressed_reason = $3`,
			tc.route, tc.user, tc.reason); n != 1 {
			t.Fatalf("route %d user %s: %d deliveries suppressed %s, want 1", tc.route, tc.user, n, tc.reason)
		}
	}

	// The retention deletes the finished digest and the finished
	// deliveries once they are old.
	for _, table := range []string{"digests", "deliveries"} {
		if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_notification_`+table+
			` SET created_at = clock_timestamp() - interval '31 days'`); err != nil {
			t.Fatal(err)
		}
	}
	if res := runOnce(t, newClockedDispatcher(t, pool, c, composerOver(t, tr, false))); res.Digest.Pruned != 4 {
		t.Fatalf("pruned %d, want the digest and the three finished deliveries", res.Digest.Pruned)
	}
}
