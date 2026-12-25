package notify_test

// The delivery engine of the notification routes (ADR-0058 E5.6b, issue
// 2671) against a database built from the whole migration history (shared
// 0338 seeds the default route, 0353 the high-water mark): a high signal of
// medium confidence reaches the default recipients on the bell exactly once
// (twice RunOnce, two dispatchers at once); with no Security auditor the
// super_admin and admin holders are its recipients; a high signal of low
// confidence reaches nobody and stays in the ledger; a platform-partition
// signal reaches an auditor with no project membership on a row with a NULL
// project_id; the rate cap sends 20, one "more signals" notice and counts 79
// suppressed of 100, across a restart; an erased or erasure-pending subject
// is never named. Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

// passHour is the dispatcher's clock: every pass of a test is in one hour.
var passHour = time.Date(2026, 12, 7, 10, 20, 0, 0, time.UTC)

func newDispatcher(t *testing.T, pool *pgxpool.Pool, batch int) *notify.Dispatcher {
	t.Helper()
	d, err := notify.NewDispatcher(notify.DispatcherConfig{DB: pool, Batch: batch,
		Now: func() time.Time { return passHour }, ProjectViews: projectViews(pool)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func runOnce(t *testing.T, d *notify.Dispatcher) notify.DispatchResult {
	t.Helper()
	res, err := d.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	return res
}

// signalSpec is one ledger row to append.
type signalSpec struct {
	project    int64
	typ        string
	severity   securitysignal.Severity
	confidence securitysignal.Confidence
	// personUserID, when set, makes the actor that person (by surrogate).
	personUserID objectids.UserID
}

// appendSignal appends one committed ledger row and returns its event id.
func appendSignal(t *testing.T, pool *pgxpool.Pool, s signalSpec) string {
	t.Helper()
	ctx := context.Background()
	eventID := uuid.NewString()
	category, _, _ := strings.Cut(s.typ, ".")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		actor := securitysignal.Actor{Type: "system", ID: "elitea-main"}
		if s.personUserID.Valid() {
			surrogate, err := securitysignal.SurrogateFor(ctx, tx, s.personUserID)
			if err != nil {
				return err
			}
			actor = securitysignal.Actor{Type: "user", ID: surrogate, Role: "subject"}
		}
		var detector *securitysignal.SignalDetector
		if s.confidence != "" {
			detector = &securitysignal.SignalDetector{Component: "elitea-llm-gateway", Name: "fixture", Type: "pattern"}
		}
		_, err := securitysignal.NewAppender(nil).Append(ctx, tx, securitysignal.Entry{
			EventID: eventID, Time: passHour, ProjectID: objectids.ProjectIDFromTestNumber(uint64(s.project)), Actor: actor,
			Signal: securitysignal.Signal{
				Type: s.typ, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: category,
				Severity: s.severity, Confidence: s.confidence, Detector: detector, Origin: securitysignal.OriginServer,
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append %s: %v", s.typ, err)
	}
	return eventID
}

// bellRow is one stored security_signal notification.
type bellRow struct {
	userID    objectids.UserID
	projectID *objectids.ProjectID
	meta      map[string]any
	raw       string
}

func bellRows(t *testing.T, pool *pgxpool.Pool, where string, args ...any) []bellRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT user_id::bigint, project_id, meta::text FROM centry.notifications
 WHERE event_type = 'security_signal' AND `+where+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (bellRow, error) {
		var b bellRow
		if err := row.Scan(&b.userID, &b.projectID, &b.raw); err != nil {
			return b, err
		}
		return b, json.Unmarshal([]byte(b.raw), &b.meta)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func recipientsOf(rows []bellRow) []objectids.UserID {
	var out []objectids.UserID
	for _, r := range rows {
		out = append(out, r.userID)
	}
	slices.SortFunc(out, objectids.UserID.Compare)
	return out
}

func TestAHighSignalReachesTheDefaultRecipientsOnceOnTheBell(t *testing.T) {
	pool := newCorpusPool(t)
	existing := administrationHolders(t, pool)
	superAdmin := createUser(t, pool, "bell-super@autotest.local", false)
	assignRole(t, pool, superAdmin, "super_admin", "administration")
	admin := createUser(t, pool, "bell-admin@autotest.local", false)
	assignRole(t, pool, admin, "admin", "administration")
	if count(t, pool, `
SELECT count(*) FROM public.auth_core__user_role ur JOIN public.auth_core__role r ON r.id = ur.role_id
WHERE r.mode = 'administration' AND r.name = 'security_auditor'`) != 0 {
		t.Fatal("the fixture has a Security auditor")
	}
	want := sorted(existing, []objectids.UserID{superAdmin, admin})

	high := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "medium"})
	low := appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high", confidence: "low"})

	d := newDispatcher(t, pool, 0)
	if res := runOnce(t, d); res.Skipped || res.Notified != len(want) {
		t.Fatalf("first pass: %+v, want %d notified", res, len(want))
	}
	if res := runOnce(t, d); res.Notified != 0 || res.Notices != 0 {
		t.Fatalf("second pass sent again: %+v", res)
	}
	// Two dispatchers at once (two replicas): nothing is sent twice.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := newDispatcher(t, pool, 0).RunOnce(context.Background()); err != nil {
				t.Errorf("concurrent RunOnce: %v", err)
			}
		}()
	}
	wg.Wait()

	rows := bellRows(t, pool, `meta->>'signal_id' = $1`, high)
	// With no Security auditor, the super_admin and the admin holders are
	// the recipients, each exactly once.
	if got := recipientsOf(rows); !slices.Equal(got, want) {
		t.Fatalf("the high signal reached %v, want each of %v once", got, want)
	}
	for _, r := range rows {
		if r.projectID == nil || *r.projectID != objectids.ProjectIDFromTestNumber(7) {
			t.Fatalf("row of a project 7 signal has project_id %v", r.projectID)
		}
		m := r.meta
		if m["kind"] != notify.MetaKindSignal || m["signal_type"] != "content.prompt_injection" || m["severity"] != "high" ||
			m["confidence"] != "medium" || m["category"] != "content" || m["project_id"] != objectids.ProjectIDFromTestNumber(7).String() || m["scope"] != notify.ScopeCentral {
			t.Fatalf("meta %s", r.raw)
		}
		if m["link"] != "/security/signals/"+high+"?scope=central" {
			t.Fatalf("link %v", m["link"])
		}
		if channels, _ := m["channels"].([]any); len(channels) != 2 || channels[0] != "bell" || channels[1] != "email" {
			t.Fatalf("channels %v, want the default route's bell and email", m["channels"])
		}
		if _, named := m["subject"]; named {
			t.Fatalf("a signal about no person names a subject: %s", r.raw)
		}
	}

	// A high signal of low confidence reaches nobody, and is in the ledger.
	if rows := bellRows(t, pool, `meta->>'signal_id' = $1`, low); len(rows) != 0 {
		t.Fatalf("a low-confidence signal reached %v", recipientsOf(rows))
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, low); n != 1 {
		t.Fatalf("the low-confidence signal is not in the ledger (%d)", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries WHERE signal_event_id = $1::uuid`, high); n != len(want) {
		t.Fatalf("%d delivery rows for the high signal, want %d", n, len(want))
	}
}

func TestAPlatformSignalReachesAnAuditorWithNoProject(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "bell-auditor@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	if n := count(t, pool, `SELECT count(*) FROM public.auth_core__user_role ur
JOIN public.auth_core__role r ON r.id = ur.role_id WHERE ur.user_id = $1 AND r.mode <> 'administration'`, auditor); n != 0 {
		t.Fatalf("the auditor holds %d project role(s)", n)
	}
	// A floor-type signal of the platform partition: the default route
	// takes every floor type.
	platform := appendSignal(t, pool, signalSpec{project: 0, typ: "platform.control_disabled", severity: "high"})
	if !securitysignal.IsFloorType("platform.control_disabled") {
		t.Fatal("the fixture type is not a floor type")
	}
	runOnce(t, newDispatcher(t, pool, 0))

	rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, platform, auditor)
	if len(rows) != 1 {
		t.Fatalf("the auditor got %d rows, want 1", len(rows))
	}
	r := rows[0]
	if r.projectID != nil || r.meta["project_id"] != nil {
		t.Fatalf("a platform signal's row has project_id %v, meta %v; want NULL", r.projectID, r.meta["project_id"])
	}
	if r.meta["link"] != "/security/signals/"+platform+"?scope=central" || r.meta["scope"] != notify.ScopeCentral {
		t.Fatalf("link %v scope %v", r.meta["link"], r.meta["scope"])
	}
	// A project user named on a route, without the central permission, is
	// in the recipient scope (scope.go): nothing of a project they may not
	// view, nothing of the platform partition, whatever the route matches.
	member := createUser(t, pool, "bell-member@autotest.local", false)
	if _, err := notify.NewStore(pool).CreateRoute(context.Background(), notify.Route{
		Name: "named member", Enabled: true, MinSeverity: "high", MinConfidence: "medium",
		IncludeFloorTypes: true, Recipients: notify.Recipients{Kind: notify.RecipientUsers, UserIDs: []objectids.UserID{member}},
		Channels: []notify.Channel{notify.ChannelBell}, RateCapPerHour: 20,
	}); err != nil {
		t.Fatal(err)
	}
	appendSignal(t, pool, signalSpec{project: 9, typ: "content.prompt_injection", severity: "critical", confidence: "high"})
	platform2 := appendSignal(t, pool, signalSpec{project: 0, typ: "platform.control_disabled", severity: "high"})
	runOnce(t, newDispatcher(t, pool, 0))
	if rows := bellRows(t, pool, `user_id = $1`, member); len(rows) != 0 {
		t.Fatalf("a named user with no view in project 9 got %d rows: %+v", len(rows), rows)
	}
	// Given the project view in 9, the next signal of 9 reaches them with the
	// project scope; one of project 11, where they hold nothing, and a
	// platform one still do not.
	grantProjectView(t, pool, member, 9)
	project := appendSignal(t, pool, signalSpec{project: 9, typ: "content.prompt_injection", severity: "critical", confidence: "high"})
	other := appendSignal(t, pool, signalSpec{project: 11, typ: "content.prompt_injection", severity: "critical", confidence: "high"})
	platform3 := appendSignal(t, pool, signalSpec{project: 0, typ: "platform.control_disabled", severity: "high"})
	runOnce(t, newDispatcher(t, pool, 0))
	if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, project, member); len(rows) != 1 ||
		rows[0].meta["link"] != "/security/signals/"+project+"?scope=project&project="+objectids.ProjectIDFromTestNumber(9).String() {
		t.Fatalf("the project user's row: %+v", rows)
	}
	// The signal of 9 skipped before the grant is not back-filled as a
	// rule; a pass that re-reads it within its overlap window decides it
	// again under the scope of that moment, so it is not asserted either
	// way. Project 11 and the platform never reach the member.
	for name, id := range map[string]string{"project 11": other,
		"a platform": platform2, "a later platform": platform3} {
		if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, id, member); len(rows) != 0 {
			t.Fatalf("%s signal reached the project user: %+v", name, rows)
		}
	}
}

func TestTheRateCapSendsTwentyOneNoticeAndCountsTheRest(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	recipient := createUser(t, pool, "bell-capped@autotest.local", false)
	assignRole(t, pool, recipient, "security_auditor", "administration")
	route, err := notify.NewStore(pool).DefaultRoute(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 100 derived signals in the hour, delivered by two dispatchers: the
	// second is a restart in the same hour, with a small page.
	for i := range 100 {
		appendSignal(t, pool, signalSpec{project: 7, typ: "derived.prompt_attack_burst", severity: "high"})
		if i == 49 {
			runOnce(t, newDispatcher(t, pool, 0))
		}
	}
	runOnce(t, newDispatcher(t, pool, 17))
	runOnce(t, newDispatcher(t, pool, 0))

	mine := bellRows(t, pool, `user_id = $1`, recipient)
	var signals, notices int
	for _, r := range mine {
		switch r.meta["kind"] {
		case notify.MetaKindSignal:
			signals++
		case notify.MetaKindMoreSignals:
			notices++
			if r.meta["link"] != "/security/signals?scope=central" || r.projectID != nil {
				t.Fatalf("the notice links to %v with project_id %v; want the central list on a platform row", r.meta["link"], r.projectID)
			}
		}
	}
	if signals != 20 || notices != 1 {
		t.Fatalf("the recipient got %d signal notifications and %d notices, want 20 and 1", signals, notices)
	}
	var sent, suppressed int
	var noticeSent bool
	if err := pool.QueryRow(ctx, `
SELECT sent, suppressed, more_notice_sent FROM elitea_runtime.security_signal_notification_counters
 WHERE route_id = $1 AND recipient_user_id = $2 AND hour_start = $3 AND class = 'standard'`,
		route.ID, recipient, passHour.Truncate(time.Hour)).Scan(&sent, &suppressed, &noticeSent); err != nil {
		t.Fatalf("read the counter row: %v", err)
	}
	if sent != 20 || suppressed != 79 || !noticeSent {
		t.Fatalf("counter sent %d suppressed %d notice %v, want 20, 79 and true", sent, suppressed, noticeSent)
	}
	// Every signal is still in the ledger, and every delivery is recorded.
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = 'derived.prompt_attack_burst'`); n != 100 {
		t.Fatalf("%d derived signals in the ledger, want 100", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries
WHERE recipient_user_id = $1 AND state = 'suppressed'`, recipient); n != 79 {
		t.Fatalf("%d suppressed delivery rows, want 79", n)
	}

	// Floor-type signals have their own counter: one still reaches the
	// capped recipient.
	floor := appendSignal(t, pool, signalSpec{project: 0, typ: "platform.control_disabled", severity: "high"})
	runOnce(t, newDispatcher(t, pool, 0))
	if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, floor, recipient); len(rows) != 1 {
		t.Fatalf("a floor-type signal over the standard cap reached the recipient %d times, want 1", len(rows))
	}
}

func TestAnErasedOrErasurePendingSubjectIsNeverNamed(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	auditor := createUser(t, pool, "bell-reader@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	// A project user named on a route: never shown a name.
	member := createUser(t, pool, "bell-member-reader@autotest.local", false)
	if _, err := notify.NewStore(pool).CreateRoute(ctx, notify.Route{
		Name: "named member", Enabled: true, MinSeverity: "high", MinConfidence: "medium",
		IncludeFloorTypes: true, Recipients: notify.Recipients{Kind: notify.RecipientUsers, UserIDs: []objectids.UserID{member}},
		Channels: []notify.Channel{notify.ChannelBell}, RateCapPerHour: 20,
	}); err != nil {
		t.Fatal(err)
	}

	// The member may view project 7, where the signals are (scope.go).
	grantProjectView(t, pool, member, 7)

	people := map[string]objectids.UserID{}
	for _, name := range []string{"live", "pending", "erased"} {
		people[name] = createUser(t, pool, fmt.Sprintf("bell-subject-%s@autotest.local", name), false)
	}
	signals := map[string]string{}
	for name, user := range people {
		signals[name] = appendSignal(t, pool, signalSpec{project: 7, typ: "content.prompt_injection", severity: "high",
			confidence: "high", personUserID: user})
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, people["pending"]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, people["erased"]); err != nil {
		t.Fatal(err)
	}
	runOnce(t, newDispatcher(t, pool, 0))

	for name, eventID := range signals {
		rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, eventID, auditor)
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows", name, len(rows))
		}
		r := rows[0]
		email := fmt.Sprintf("bell-subject-%s@autotest.local", name)
		switch name {
		case "live":
			// createUser sets the name to the e-mail: the live person is
			// named to the central viewer, in meta.subject only.
			if r.meta["subject"] != email {
				t.Fatalf("live subject %v, want %q", r.meta["subject"], email)
			}
			if msg := r.meta["message"].(string); strings.Contains(msg, email) || !strings.Contains(msg, notify.APerson) {
				t.Fatalf("live message %q names the person or does not say %q", msg, notify.APerson)
			}
			if ref, _ := r.meta["subject_ref"].(string); ref == "" {
				t.Fatalf("live row has no subject_ref: %s", r.raw)
			}
		default:
			if r.meta["subject"] != notify.APerson || strings.Contains(r.raw, email) {
				t.Fatalf("%s subject is named: %s", name, r.raw)
			}
			if !strings.Contains(r.meta["message"].(string), notify.APerson) {
				t.Fatalf("%s message %q does not say %q", name, r.meta["message"], notify.APerson)
			}
		}
	}
	// The project user is never shown the name, live or not.
	for name, eventID := range signals {
		rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, eventID, member)
		if len(rows) != 1 || rows[0].meta["subject"] != notify.APerson || strings.Contains(rows[0].raw, "bell-subject-") {
			t.Fatalf("%s: the project user's row %+v", name, rows)
		}
	}

	// The account delete erases the live person: their stored name becomes
	// "a person" in the same transaction.
	var erasure securitysignal.Erasure
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		erasure, err = securitysignal.NewEraser(securitysignal.ErasureConfig{}).EraseUsers(ctx, tx, []objectids.UserID{people["live"]})
		return err
	}); err != nil {
		t.Fatalf("erase the live person: %v", err)
	}
	if erasure.NotificationsUnnamed != 1 {
		t.Fatalf("%d bell rows unnamed, want the auditor's 1", erasure.NotificationsUnnamed)
	}
	rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, signals["live"], auditor)
	if len(rows) != 1 || rows[0].meta["subject"] != notify.APerson || strings.Contains(rows[0].raw, "bell-subject-live") {
		t.Fatalf("after the erasure the auditor's row is %+v", rows)
	}
}

// appendPlatformAt appends one floor-type platform signal with an appender
// whose rotation clock reads at, and returns its row.
func appendPlatformAt(t *testing.T, pool *pgxpool.Pool, at time.Time) securitysignal.Row {
	t.Helper()
	ctx := context.Background()
	var row securitysignal.Row
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = securitysignal.NewAppenderWithClock(nil, func() time.Time { return at }).Append(ctx, tx, securitysignal.Entry{
			EventID: uuid.NewString(), Time: time.Now(), Actor: securitysignal.Actor{Type: "system", ID: "elitea-main"},
			Signal: securitysignal.Signal{
				Type: "platform.control_disabled", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "platform",
				Severity: "high", Origin: securitysignal.OriginServer,
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append a platform signal: %v", err)
	}
	return row
}

// An epoch link row (a chain record, written when the platform partition
// rotates) is never read as a signal: it is not examined, not delivered
// and not notified.
func TestAnEpochLinkIsNeverNotified(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "bell-link@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")

	first := appendPlatformAt(t, pool, time.Now())
	// At the platform partition's boundary the appender writes the epoch
	// link before the signal.
	second := appendPlatformAt(t, pool, securitysignal.EpochBoundary(securitysignal.PlatformPartition, first.RecordedAt))
	if second.Epoch != first.Epoch+1 {
		t.Fatalf("the partition did not rotate: epochs %d and %d", first.Epoch, second.Epoch)
	}
	var link string
	if err := pool.QueryRow(context.Background(),
		`SELECT event_id::text FROM elitea_runtime.security_signals WHERE signal_type = 'chain.epoch_link'`).Scan(&link); err != nil {
		t.Fatalf("read the epoch link: %v", err)
	}

	res := runOnce(t, newDispatcher(t, pool, 0))
	if res.Examined != 2 {
		t.Fatalf("the pass examined %d rows, want the 2 signals and not the link", res.Examined)
	}
	if rows := bellRows(t, pool, `meta->>'signal_id' = $1`, link); len(rows) != 0 {
		t.Fatalf("the epoch link was notified to %v", recipientsOf(rows))
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_deliveries WHERE signal_event_id = $1::uuid`, link); n != 0 {
		t.Fatalf("%d delivery rows for the epoch link", n)
	}
	for _, row := range []securitysignal.Row{first, second} {
		if rows := bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, row.EventID, auditor); len(rows) != 1 {
			t.Fatalf("signal %s reached the auditor %d times, want 1", row.EventID, len(rows))
		}
	}
}
