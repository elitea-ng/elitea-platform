package notify_test

// The immediate e-mail channel of the notification routes (ADR-0058
// decision 9, E5.6c, issue 2672) against the whole migration history
// (shared 0338 seeds the default route with bell and email, 0358 adds the
// e-mail states): the real composer over a fake transport. A high signal of
// medium confidence reaches the default recipients once on each channel,
// however often the dispatcher runs; a transport failure leaves the
// e-mail retriable, up to the bound, and does not block the bell; an
// unconfigured transport and a shadow deployment suppress it; a row left
// sending by a stopped replica is failed and never sent again; the e-mail
// of an erasure-pending subject's signal names nobody. Skipped without
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	transport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

// fakeTransport records what it accepted, or refuses every message with
// fail.
type fakeTransport struct {
	mu   sync.Mutex
	sent []transport.Message
	fail error
}

func (f *fakeTransport) Send(_ context.Context, m transport.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeTransport) messages() []transport.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func composerOver(t *testing.T, tr transport.Transport, suppressed bool) *mailer.Composer {
	t.Helper()
	c, err := mailer.New(mailer.Config{Transport: tr, Suppressed: suppressed, PublicBaseURL: "https://ai.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newMailDispatcher(t *testing.T, pool *pgxpool.Pool, m notify.Mailer) *notify.Dispatcher {
	t.Helper()
	d, err := notify.NewDispatcher(notify.DispatcherConfig{DB: pool, Now: func() time.Time { return passHour }, Mailer: m,
		ProjectViews: projectViews(pool)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// emailRow is one e-mail delivery row.
type emailRow struct {
	user     objectids.UserID
	state    string
	reason   *string
	attempts int
}

func emailRows(t *testing.T, pool *pgxpool.Pool, eventID string) []emailRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT recipient_user_id, state, suppressed_reason, attempts
  FROM elitea_runtime.security_signal_notification_deliveries
 WHERE channel = 'email' AND signal_event_id = $1::uuid
 ORDER BY recipient_user_id`, eventID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []emailRow
	for rows.Next() {
		var r emailRow
		if err := rows.Scan(&r.user, &r.state, &r.reason, &r.attempts); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// makeDue moves every pending e-mail's next attempt into the past, as if
// its backoff had run out.
func makeDue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET next_attempt_at = clock_timestamp() - interval '1 second'
 WHERE channel = 'email' AND state = 'pending'`); err != nil {
		t.Fatal(err)
	}
}

func recipientsWithAddress(t *testing.T, pool *pgxpool.Pool, ids []objectids.UserID) []objectids.UserID {
	t.Helper()
	var out []objectids.UserID
	for _, id := range ids {
		if count(t, pool, `SELECT count(*) FROM public.auth_core__user WHERE id = $1 AND coalesce(email, '') <> ''`, id) == 1 {
			out = append(out, id)
		}
	}
	return out
}

func TestAHighSignalReachesTheDefaultRecipientsOnceOnBellAndEmail(t *testing.T) {
	pool := newCorpusPool(t)
	existing := administrationHolders(t, pool)
	auditor := createUser(t, pool, "mail-auditor@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	want := sorted(existing, []objectids.UserID{auditor})
	withAddress := recipientsWithAddress(t, pool, want)

	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
	tr := &fakeTransport{}
	d := newMailDispatcher(t, pool, composerOver(t, tr, false))
	res := runOnce(t, d)
	if res.Notified != len(want) || res.Email.Queued != len(want) || res.Email.Sent != len(withAddress) {
		t.Fatalf("first pass: %+v, want %d bell, %d queued, %d sent", res, len(want), len(want), len(withAddress))
	}
	// Twice more, and two replicas at once: no second e-mail.
	runOnce(t, d)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := newMailDispatcher(t, pool, composerOver(t, tr, false)).RunOnce(context.Background()); err != nil {
				t.Errorf("concurrent RunOnce: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := recipientsOf(bellRows(t, pool, `meta->>'signal_id' = $1`, high)); !slices.Equal(got, want) {
		t.Fatalf("bell reached %v, want each of %v once", got, want)
	}
	sent := tr.messages()
	if len(sent) != len(withAddress) {
		t.Fatalf("sent %d e-mails, want one per recipient with an address (%d)", len(sent), len(withAddress))
	}
	seen := map[string]int{}
	for _, m := range sent {
		seen[m.To.Address]++
		for _, wantText := range []string{"content.prompt_injection", "Severity: high", "Confidence: medium",
			"https://ai.example.test/admin/app/security/signals/" + high} {
			if !strings.Contains(m.Text, wantText) {
				t.Fatalf("e-mail lacks %q:\n%s", wantText, m.Text)
			}
		}
	}
	for address, n := range seen {
		if n != 1 {
			t.Fatalf("%s received %d e-mails", address, n)
		}
	}
	if seen["mail-auditor@autotest.local"] != 1 {
		t.Fatalf("the auditor received no e-mail: %v", seen)
	}
	for _, r := range emailRows(t, pool, high) {
		noAddress := r.state == "suppressed" && r.reason != nil && *r.reason == notify.SuppressedNoAddress
		if r.state != "sent" && !noAddress {
			t.Fatalf("e-mail delivery %+v, want sent", r)
		}
		if r.attempts != 1 {
			t.Fatalf("e-mail delivery %+v sent in %d attempts, want 1", r, r.attempts)
		}
	}
}

func TestATransportFailureIsRetriedAndDoesNotBlockTheBell(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "mail-retry@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})

	tr := &fakeTransport{fail: errors.New("relay refused the connection")}
	d := newMailDispatcher(t, pool, composerOver(t, tr, false))
	res := runOnce(t, d)
	if res.Email.Retried == 0 || res.Email.Sent != 0 {
		t.Fatalf("first pass: %+v, want retried e-mails", res)
	}
	if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, high, auditor); len(rows) != 1 {
		t.Fatalf("a failed e-mail blocked the bell: %d rows", len(rows))
	}
	auditorRow := func() emailRow {
		for _, r := range emailRows(t, pool, high) {
			if r.user == auditor {
				return r
			}
		}
		t.Fatal("no e-mail delivery for the auditor")
		return emailRow{}
	}
	if r := auditorRow(); r.state != "pending" || r.attempts != 1 {
		t.Fatalf("after a failure %+v, want pending after 1 attempt", r)
	}
	// Not due yet: the next pass sends nothing.
	if res := runOnce(t, d); res.Email.Retried != 0 || res.Email.Failed != 0 {
		t.Fatalf("a pass inside the backoff sent: %+v", res)
	}
	// Due again, the transport recovered: one e-mail, recorded sent.
	makeDue(t, pool)
	tr.mu.Lock()
	tr.fail = nil
	tr.mu.Unlock()
	runOnce(t, d)
	if r := auditorRow(); r.state != "sent" || r.attempts != 2 {
		t.Fatalf("after the recovery %+v, want sent after 2 attempts", r)
	}

	// A second signal whose sends always fail: failed after the bound.
	other := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "critical", confidence: "high"})
	tr.mu.Lock()
	tr.fail = errors.New("relay refused the connection")
	tr.mu.Unlock()
	for range notify.MaxEmailAttempts + 2 {
		runOnce(t, d)
		makeDue(t, pool)
	}
	for _, r := range emailRows(t, pool, other) {
		if r.user == auditor && (r.state != "failed" || r.attempts != notify.MaxEmailAttempts) {
			t.Fatalf("after the bound %+v, want failed after %d attempts", r, notify.MaxEmailAttempts)
		}
	}
	if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, other, auditor); len(rows) != 1 {
		t.Fatalf("failed e-mails blocked the bell: %d rows", len(rows))
	}
}

func TestAnUnconfiguredTransportOrAShadowDeploymentSuppressesTheEmail(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "mail-null@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")

	for _, tc := range []struct {
		name   string
		mail   *mailer.Composer
		reason string
	}{
		{"not configured", composerOver(t, transport.NullTransport{}, false), notify.SuppressedNotConfigured},
		{"shadow", composerOver(t, &fakeTransport{}, true), notify.SuppressedShadow},
	} {
		high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
		res := runOnce(t, newMailDispatcher(t, pool, tc.mail))
		if res.Email.Suppressed.Of(tc.reason) == 0 || res.Email.Sent != 0 {
			t.Fatalf("%s: %+v, want suppressed %s", tc.name, res, tc.reason)
		}
		for _, r := range emailRows(t, pool, high) {
			if r.user == auditor && (r.state != "suppressed" || r.reason == nil || *r.reason != tc.reason) {
				t.Fatalf("%s: delivery %+v, want suppressed %s (never sent)", tc.name, r, tc.reason)
			}
		}
		if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, high, auditor); len(rows) != 1 {
			t.Fatalf("%s: the bell was not written: %d rows", tc.name, len(rows))
		}
	}
}

func TestAnEmailLeftSendingIsFailedAndNeverSentAgain(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "mail-lease@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
	// A replica without a mailer claims nothing; one with a mailer that
	// stopped mid-send is simulated by the row it would leave.
	tr := &fakeTransport{fail: errors.New("relay refused the connection")}
	d := newMailDispatcher(t, pool, composerOver(t, tr, false))
	runOnce(t, d)
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'sending', lease_until = clock_timestamp() - interval '1 second'
 WHERE channel = 'email' AND signal_event_id = $1::uuid`, high); err != nil {
		t.Fatal(err)
	}
	tr.mu.Lock()
	tr.fail = nil
	tr.mu.Unlock()
	res := runOnce(t, d)
	if res.Email.Failed == 0 || res.Email.Sent != 0 {
		t.Fatalf("pass after the stop: %+v, want the interrupted sends failed", res)
	}
	for _, r := range emailRows(t, pool, high) {
		if r.state != "failed" {
			t.Fatalf("interrupted delivery %+v, want failed", r)
		}
	}
	if n := len(tr.messages()); n != 0 {
		t.Fatalf("an interrupted e-mail was sent again (%d messages)", n)
	}
}

func TestTheEmailOfAnErasurePendingSubjectNamesNobody(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	auditor := createUser(t, pool, "mail-reader@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	// createUser names a person by their address: the marker to look for.
	const subjectAddress = "mail-subject-pending@autotest.local"
	subject := createUser(t, pool, subjectAddress, false)
	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high",
		confidence: "high", personUserID: subject})
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, subject); err != nil {
		t.Fatal(err)
	}
	tr := &fakeTransport{}
	runOnce(t, newMailDispatcher(t, pool, composerOver(t, tr, false)))

	var got *transport.Message
	for _, m := range tr.messages() {
		if m.To.Address == "mail-reader@autotest.local" && strings.Contains(m.Text, high) {
			got = &m
		}
	}
	if got == nil {
		t.Fatal("the auditor received no e-mail of the signal")
	}
	for _, part := range []string{got.Subject, got.Text, got.HTML} {
		if strings.Contains(part, subjectAddress) {
			t.Fatalf("the e-mail names the erasure-pending person:\n%s", part)
		}
	}
	if !strings.Contains(got.Text, "A person is involved; this message does not name them.") {
		t.Fatalf("the e-mail does not say a person is involved:\n%s", got.Text)
	}
	// The stored payload names nobody either.
	if n := count(t, pool, `
SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE channel = 'email' AND signal_event_id = $1::uuid AND payload::text LIKE '%' || $2 || '%'`, high, subjectAddress); n != 0 {
		t.Fatalf("%d stored e-mails name the person", n)
	}
}

// A pass that delivered only the bell (a replica of the previous release,
// or one without a mailer) does not cost the recipient the e-mail: the next
// pass with a mailer reads the signal again within its overlap, claims the
// e-mail and sends it, without a second bell.
func TestAnEmailIsQueuedWhenAnEarlierPassDeliveredOnlyTheBell(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "mail-bell-first@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})

	if res := runOnce(t, newMailDispatcher(t, pool, nil)); res.Notified == 0 || res.Email.Queued != 0 {
		t.Fatalf("bell-only pass: %+v", res)
	}
	if rows := emailRows(t, pool, high); len(rows) != 0 {
		t.Fatalf("a pass without a mailer claimed e-mails: %+v", rows)
	}
	tr := &fakeTransport{}
	res := runOnce(t, newMailDispatcher(t, pool, composerOver(t, tr, false)))
	if res.Notified != 0 || res.Email.Queued == 0 || res.Email.Sent == 0 {
		t.Fatalf("pass with a mailer: %+v, want the e-mails queued and sent, no second bell", res)
	}
	sentTo := map[string]bool{}
	for _, m := range tr.messages() {
		sentTo[m.To.Address] = true
	}
	if !sentTo["mail-bell-first@autotest.local"] {
		t.Fatalf("the auditor got no e-mail: %v", sentTo)
	}
	bells := 0
	for _, user := range recipientsOf(bellRows(t, pool, `meta->>'signal_id' = $1`, high)) {
		if user == auditor {
			bells++
		}
	}
	if bells != 1 {
		t.Fatalf("the auditor has %d bell notifications, want 1", bells)
	}
}

// hookTransport runs a hook with its first message, then accepts.
type hookTransport struct {
	fakeTransport
	once sync.Once
	hook func(m transport.Message)
}

func (h *hookTransport) Send(ctx context.Context, m transport.Message) error {
	h.once.Do(func() { h.hook(m) })
	return h.fakeTransport.Send(ctx, m)
}

// A row of the batch whose lease another pass expired while this pass was
// still sending earlier rows (a slow transport) is not sent: the pass
// renews each row's lease just before its send and skips a row that is no
// longer its own.
func TestARowExpiredMidBatchIsNotSent(t *testing.T) {
	pool := newCorpusPool(t)
	for _, name := range []string{"mail-batch-a@autotest.local", "mail-batch-b@autotest.local"} {
		user := createUser(t, pool, name, false)
		assignRole(t, pool, user, "security_auditor", "administration")
	}
	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
	// The first pass claims every e-mail and fails them all, so they wait,
	// pending, for the second.
	failing := &fakeTransport{fail: errors.New("relay refused the connection")}
	runOnce(t, newMailDispatcher(t, pool, composerOver(t, failing, false)))
	makeDue(t, pool)
	pending := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE channel = 'email' AND state = 'pending' AND signal_event_id = $1::uuid`, high)
	if pending < 2 {
		t.Fatalf("%d pending e-mails, want at least 2", pending)
	}
	// While the second pass sends its first row, another pass expires the
	// rest of its batch.
	tr := &hookTransport{hook: func(m transport.Message) {
		if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'failed', lease_until = NULL, next_attempt_at = NULL
 WHERE channel = 'email' AND state = 'sending'
   AND recipient_user_id NOT IN (SELECT u.id FROM public.auth_core__user AS u WHERE u.email = $1)`, m.To.Address); err != nil {
			t.Error(err)
		}
	}}
	res := runOnce(t, newMailDispatcher(t, pool, composerOver(t, tr, false)))
	if n := len(tr.messages()); n != 1 || res.Email.Sent != 1 {
		t.Fatalf("sent %d e-mails (%+v), want only the row sent before the expiry", n, res)
	}
	sent := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
 WHERE channel = 'email' AND state = 'sent' AND signal_event_id = $1::uuid`, high)
	if sent != 1 {
		t.Fatalf("%d rows marked sent, want 1", sent)
	}
}
