package browsersession

// The session lifecycle audit (shared 0200) against the migrated table: the
// sweep stamps sessions past a deadline under the administrator's bounds,
// and the relay writes exactly one start and one end event per session into
// centry.audit_events, keyed by the non-secret reference, never the cookie.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	sessionstate "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/session"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

func TestPostgresLifecycleAuditsStartAndEveryEnd(t *testing.T) {
	pool := newBrowserSessionPool(t)
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	dial := &clock{now: time.Date(2026, time.October, 29, 9, 0, 0, 0, time.UTC)}
	bounds := Bounds{}
	manager, err := NewManager(store, Policy{IdleTimeout: 0, AbsoluteLifetime: 7 * 24 * time.Hour},
		WithClock(dial.Now), WithBounds(BoundsFunc(func(context.Context) (Bounds, error) { return bounds, nil })))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	idle, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(1), Email: "idle@example.test", Provider: ProviderOIDC})
	if err != nil {
		t.Fatal(err)
	}
	logout, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(2), Provider: ProviderSAML})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(3), Provider: ProviderForm}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RevokeUser(ctx, objectids.UserIDFromTestNumber(3)); err != nil {
		t.Fatal(err)
	}
	if err := manager.Revoke(ctx, logout); err != nil {
		t.Fatal(err)
	}

	// The administrator sets a 30-minute idle maximum; the idle session was
	// issued with none. Two hours later the sweep ends it at the deadline.
	bounds = Bounds{MaxIdleTimeout: 30 * time.Minute}
	lifecycle, err := NewLifecycle(pool, BoundsFunc(func(context.Context) (Bounds, error) { return bounds, nil }))
	if err != nil {
		t.Fatal(err)
	}
	lifecycle.now = func() time.Time { return dial.Now().Add(2 * time.Hour) }
	result, err := lifecycle.Pass(ctx)
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if result.Expired != 1 || result.Events != 6 {
		t.Fatalf("pass = %+v, want 1 expired and 6 events (3 starts, 3 ends)", result)
	}
	if again, err := lifecycle.Pass(ctx); err != nil || again != (LifecycleResult{}) {
		t.Fatalf("second pass = %+v, %v; want nothing (exactly once)", again, err)
	}

	idleID, _ := ParseCookieValue(idle)
	var ref int64
	var reason string
	var endedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT ref, end_reason, ended_at FROM elitea_auth.browser_sessions WHERE id_hash = sha256(convert_to($1, 'UTF8'))`,
		idleID).Scan(&ref, &reason, &endedAt); err != nil {
		t.Fatal(err)
	}
	if reason != EndIdle || !endedAt.Equal(dial.Now().Add(30*time.Minute)) {
		t.Fatalf("idle session ended %q at %s", reason, endedAt)
	}

	// The administrator removes the bound again. The row's own deadlines
	// are still ahead, but the sweep ended (and audited) it: it stays ended.
	bounds = Bounds{}
	if _, err := manager.Validate(ctx, idle); !errors.Is(err, ErrIdle) {
		t.Fatalf("Validate of a swept session after the bound was removed = %v, want ErrIdle", err)
	}

	rows, err := pool.Query(ctx, `
SELECT action, entity_type, entity_id, entity_name, COALESCE(user_email, '')
FROM centry.audit_events WHERE event_type = 'session' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	var idleEnd string
	for rows.Next() {
		var action, entityType, entityName, email string
		var entityID int64
		if err := rows.Scan(&action, &entityType, &entityID, &entityName, &email); err != nil {
			t.Fatal(err)
		}
		if entityType != AuditEntityType || entityID <= 0 {
			t.Fatalf("event %s names %s %d", action, entityType, entityID)
		}
		// ADR-0058 E11.1b: the relay names the person by user_id only.
		if email != "" {
			t.Fatalf("event %s stored user_email %q; the relay writes none", action, email)
		}
		for _, secret := range []string{idle, logout, idleID} {
			if entityName == secret {
				t.Fatal("an audit event carries the session credential")
			}
		}
		counts[action]++
		if action == AuditExpire && entityID == ref {
			idleEnd = entityName
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{AuditStart: 3, AuditExpire: 1, AuditLogout: 1, AuditRevoke: 1}
	for action, n := range want {
		if counts[action] != n {
			t.Errorf("%s events = %d, want %d (all: %v)", action, counts[action], n, counts)
		}
	}
	if idleEnd != "provider=oidc reason=idle" {
		t.Fatalf("idle expiry entity_name = %q", idleEnd)
	}
}

// ADR-0058 E10.3 (issue 2475): each plane's sign-in gives exactly one
// session.start naming the person and the plane, a logout, a revocation and
// an expiry each exactly one end event, and the event names the configured
// identity provider when the sign-in went through one (idp=<key>, shared
// 0314) and nothing else when it did not. No column of any event holds the
// cookie value, the session id or a provider's session index.
func TestPostgresLifecycleEventsNameThePlaneAndTheIdentityProvider(t *testing.T) {
	pool := newBrowserSessionPool(t)
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	dial := &clock{now: time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC)}
	manager, err := NewManager(store, Policy{IdleTimeout: 30 * time.Minute, AbsoluteLifetime: 24 * time.Hour},
		WithClock(dial.Now))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	const samlIndex = "_be9967abd904ddcae3c0eb4189adbe3f71e327cf93"
	sessions := []struct {
		user    objectids.UserID
		request NewSession
		end     func(cookie string) error
		start   string
		ended   string
		action  string
	}{
		// The store's provider `form`: the relay records it, though the
		// Form plane itself keeps its sessions in form_sessions and writes
		// no row here (see lifecycle.go).
		{user: objectids.UserIDFromTestNumber(11), request: NewSession{Email: "form@example.test", Provider: ProviderForm},
			end:   func(cookie string) error { return manager.Revoke(ctx, cookie) },
			start: "provider=form", ended: "provider=form", action: AuditLogout},
		{user: objectids.UserIDFromTestNumber(12), request: NewSession{Email: "oidc@example.test", Provider: ProviderOIDC, IdentityProvider: "corporate_sso"},
			end: func(string) error {
				_, err := manager.RevokeUser(ctx, objectids.UserIDFromTestNumber(12))
				return err
			},
			start: "provider=oidc idp=corporate_sso", ended: "provider=oidc idp=corporate_sso", action: AuditRevoke},
		{user: objectids.UserIDFromTestNumber(13), request: NewSession{Email: "saml@example.test", Provider: ProviderSAML, IdentityProvider: "partner_saml",
			ProviderSessionIndex: samlIndex},
			start: "provider=saml idp=partner_saml", ended: "provider=saml idp=partner_saml reason=idle", action: AuditExpire},
		// The environment-configured OIDC provider has no row: no idp.
		{user: objectids.UserIDFromTestNumber(14), request: NewSession{Email: "env@example.test", Provider: ProviderOIDC},
			start: "provider=oidc"},
		// A value outside the key form is never stored, so it cannot forge
		// a field of the entity name.
		{user: objectids.UserIDFromTestNumber(15), request: NewSession{Email: "forged@example.test", Provider: ProviderOIDC, IdentityProvider: "x reason=absolute"},
			start: "provider=oidc"},
	}
	secrets := []string{samlIndex}
	for i := range sessions {
		sessions[i].request.UserID = sessions[i].user
		cookie, err := manager.Create(ctx, sessions[i].request)
		if err != nil {
			t.Fatalf("create session of user %s: %v", sessions[i].user, err)
		}
		id, _ := ParseCookieValue(cookie)
		secrets = append(secrets, cookie, id)
		if sessions[i].end != nil {
			if err := sessions[i].end(cookie); err != nil {
				t.Fatalf("end session of user %s: %v", sessions[i].user, err)
			}
		}
	}

	lifecycle, err := NewLifecycle(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Forty minutes on: the SAML session passed its 30-minute idle window;
	// the two live OIDC sessions were touched by nothing either, so they
	// expire too, but they are not what this case asserts on.
	sessions[3].ended, sessions[3].action = "provider=oidc reason=idle", AuditExpire
	sessions[4].ended, sessions[4].action = "provider=oidc reason=idle", AuditExpire
	lifecycle.now = func() time.Time { return dial.Now().Add(40 * time.Minute) }
	if _, err := lifecycle.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	for _, session := range sessions {
		rows, err := pool.Query(ctx, `
SELECT action, entity_name, row_to_json(e)::text
FROM centry.audit_events AS e
WHERE event_type = 'session' AND user_guid = $1
ORDER BY id`, session.user)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var action, name, whole string
			if err := rows.Scan(&action, &name, &whole); err != nil {
				t.Fatal(err)
			}
			got = append(got, action+" "+name)
			for _, secret := range secrets {
				if strings.Contains(whole, secret) {
					t.Errorf("user %s: an audit event column holds a session secret or the provider's session index", session.user)
				}
			}
			for _, marker := range []string{"?", "code=", "state=", "nonce=", "token"} {
				if strings.Contains(name, marker) {
					t.Errorf("user %s: entity_name %q holds %q", session.user, name, marker)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := []string{AuditStart + " " + session.start, session.action + " " + session.ended}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("user %s events = %q, want %q", session.user, got, want)
		}
	}

	var stored int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.browser_sessions WHERE idp_id IS NOT NULL`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 2 {
		t.Fatalf("sessions with an identity provider = %d, want 2 (the forged key is not stored)", stored)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_auth.browser_sessions SET idp_id = 'x reason=absolute' WHERE user_id = '00000000-0000-0000-0000-000000000014'`); err == nil {
		t.Fatal("the column accepted a value outside the provider key form")
	}
}

// formState is a Form session state: a pre-login one for a nil person, a
// signed-in one otherwise.
func formState(user *objectids.UserID) sessionstate.State {
	provider := "form"
	state := sessionstate.State{
		SchemaVersion:      sessionstate.CurrentSchemaVersion,
		Provider:           &provider,
		ProviderAttributes: json.RawMessage(`{}`),
	}
	if user != nil {
		person := *user
		state.Done = true
		state.UserID = &person
	}
	return state
}

// ADR-0058 E10.3b (issue 3290): the Form plane's sessions live in
// elitea_auth.form_sessions, and the relay's second arm records them. A Form
// sign-in, a sign-out and an expiry each give exactly one event with the
// person, keyed by the row's ref, named provider=form; a re-entry of the
// password is the same session and gives no second start; a deactivation
// gives session.revoke, as for single sign-on; a pre-login row
// gives nothing; a relay transaction that does not commit writes nothing
// and leaves the event owed. No column of any event holds the cookie value
// or its hash.
func TestPostgresLifecycleRecordsFormSignInSignOutAndExpiry(t *testing.T) {
	pool := newBrowserSessionPool(t)
	store, err := authsession.NewPostgresStore(pool, authsession.Config{TTL: time.Hour, PreLoginTTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var secrets []string
	remember := func(id string) string {
		secrets = append(secrets, id, authsession.IDHash(id))
		return id
	}
	signIn := func(user objectids.UserID) string {
		t.Helper()
		preLogin, err := store.Create(ctx, formState(nil))
		if err != nil {
			t.Fatal(err)
		}
		remember(preLogin)
		id, err := store.RotateAndReplace(ctx, preLogin, formState(&user))
		if err != nil {
			t.Fatalf("sign in user %s: %v", user, err)
		}
		return remember(id)
	}
	refOf := func(id string) int64 {
		t.Helper()
		var ref int64
		if err := pool.QueryRow(ctx, `SELECT ref FROM elitea_auth.form_sessions WHERE id_hash = $1`,
			authsession.IDHash(id)).Scan(&ref); err != nil {
			t.Fatalf("read the ref: %v", err)
		}
		return ref
	}
	events := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE event_type = 'session'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	signedOut := signIn(objectids.UserIDFromTestNumber(21))
	expiring := signIn(objectids.UserIDFromTestNumber(22))
	reentering := signIn(objectids.UserIDFromTestNumber(23))
	revoked := signIn(objectids.UserIDFromTestNumber(25))
	refs := map[objectids.UserID]int64{objectids.UserIDFromTestNumber(21): refOf(signedOut), objectids.UserIDFromTestNumber(22): refOf(expiring), objectids.UserIDFromTestNumber(23): refOf(reentering), objectids.UserIDFromTestNumber(25): refOf(revoked)}
	pending, err := store.Create(ctx, formState(nil))
	if err != nil {
		t.Fatal(err)
	}
	remember(pending)
	abandoned, err := store.Create(ctx, formState(nil))
	if err != nil {
		t.Fatal(err)
	}
	remember(abandoned)
	if err := store.Delete(ctx, abandoned); err != nil {
		t.Fatal(err)
	}

	if _, err := store.ConsumeForLogout(ctx, signedOut); err != nil {
		t.Fatal(err)
	}
	user := objectids.UserIDFromTestNumber(23)
	reentered, err := store.RotateAndReplace(ctx, reentering, formState(&user))
	if err != nil {
		t.Fatal(err)
	}
	remember(reentered)

	// A relay transaction that never commits (a crash between the insert and
	// the commit) writes no event and leaves every event owed.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var takenRows, takenEvents int64
	if err := tx.QueryRow(ctx, relayFormSQL, lifecycleBatch).Scan(&takenRows, &takenEvents); err != nil {
		t.Fatal(err)
	}
	if takenEvents != 5 {
		t.Fatalf("the uncommitted relay wrote %d events, want 5 (4 starts and 1 logout)", takenEvents)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := events(); n != 0 {
		t.Fatalf("events after a rolled-back relay = %d, want 0", n)
	}

	// A deactivation revokes the person's Form sessions in its own
	// transaction (nativeauth.RevokeUserSessions, the hook every suspension
	// calls): one that rolls back ends nothing, one that commits ends the
	// session as revoked, and it stops authenticating at once.
	revoke := func(commit bool) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := nativeauth.RevokeUserSessions(ctx, tx, objectids.UserIDFromTestNumber(25), nativeauth.ReasonUserDeactivated, nil); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("revoke the sessions of user 25: %v", err)
		}
		if commit {
			err = tx.Commit(ctx)
		} else {
			err = tx.Rollback(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	revoke(false)
	if _, err := store.Read(ctx, revoked); err != nil {
		t.Fatalf("a rolled-back revocation ended the Form session: %v", err)
	}
	revoke(true)
	if _, err := store.Read(ctx, revoked); !errors.Is(err, authsession.ErrNotFound) {
		t.Fatalf("read of a revoked Form session = %v, want %v", err, authsession.ErrNotFound)
	}

	lifecycle, err := NewLifecycle(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := lifecycle.Pass(ctx)
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if result.Expired != 0 || result.Events != 6 {
		t.Fatalf("first pass = %+v, want 6 events (4 starts, 1 logout, 1 revoke)", result)
	}

	// A second re-entry after the start was recorded: the same session, no
	// second start. Then the expiring session and the pre-login row lapse.
	if _, err := store.RotateAndReplace(ctx, reentered, formState(&user)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE elitea_auth.form_sessions SET expires_at = now() - interval '1 minute'
		WHERE id_hash = ANY($1)`, []string{authsession.IDHash(expiring), authsession.IDHash(pending)}); err != nil {
		t.Fatal(err)
	}
	result, err = lifecycle.Pass(ctx)
	if err != nil {
		t.Fatalf("second Pass: %v", err)
	}
	if result.Expired != 1 || result.Events != 1 {
		t.Fatalf("second pass = %+v, want 1 expired and 1 event", result)
	}
	if again, err := lifecycle.Pass(ctx); err != nil || again != (LifecycleResult{}) {
		t.Fatalf("third pass = %+v, %v; want nothing (exactly once)", again, err)
	}

	want := map[objectids.UserID][]string{
		objectids.UserIDFromTestNumber(21): {AuditStart + " provider=form", AuditLogout + " provider=form"},
		objectids.UserIDFromTestNumber(22): {AuditStart + " provider=form", AuditExpire + " provider=form reason=absolute"},
		objectids.UserIDFromTestNumber(23): {AuditStart + " provider=form"},
		objectids.UserIDFromTestNumber(25): {AuditStart + " provider=form", AuditRevoke + " provider=form"},
	}
	for user, actions := range want {
		rows, err := pool.Query(ctx, `
SELECT action, entity_type, entity_id, entity_name, row_to_json(e)::text
FROM centry.audit_events AS e
WHERE event_type = 'session' AND user_guid = $1
ORDER BY id`, user)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var action, entityType, name, whole string
			var entityID int64
			if err := rows.Scan(&action, &entityType, &entityID, &name, &whole); err != nil {
				t.Fatal(err)
			}
			got = append(got, action+" "+name)
			if entityType != AuditEntityType || entityID != refs[user] {
				t.Errorf("user %s: event %s names %s %d, want %s %d", user, action, entityType, entityID,
					AuditEntityType, refs[user])
			}
			for _, secret := range secrets {
				if strings.Contains(whole, secret) {
					t.Errorf("user %s: an audit event column holds a Form session id or its hash", user)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, "|") != strings.Join(actions, "|") {
			t.Errorf("user %s events = %q, want %q", user, got, actions)
		}
	}
	if n := events(); n != 7 {
		t.Fatalf("session events = %d, want 7 (no event for a pre-login row)", n)
	}

	// The signed-out and expired rows owe nothing now, so the retention sweep
	// may delete them; the live session still owes its end.
	var recorded int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM elitea_auth.form_sessions
		WHERE user_id IN ('00000000-0000-0000-0000-000000000021', '00000000-0000-0000-0000-000000000022', '00000000-0000-0000-0000-000000000025') AND start_audited_at IS NOT NULL
		  AND ended_at IS NOT NULL AND end_audited_at IS NOT NULL`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 3 {
		t.Fatalf("fully recorded Form rows = %d, want 3", recorded)
	}
}

// One step that fails does not stop the others: with the administrator
// bounds unreadable, the browser sweep waits, and the Form arm still records
// a Form sign-in. The pass reports the failure.
func TestPostgresLifecycleStepsRunIndependently(t *testing.T) {
	pool := newBrowserSessionPool(t)
	store, err := authsession.NewPostgresStore(pool, authsession.Config{TTL: time.Hour, PreLoginTTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	preLogin, err := store.Create(ctx, formState(nil))
	if err != nil {
		t.Fatal(err)
	}
	user := objectids.UserIDFromTestNumber(31)
	if _, err := store.RotateAndReplace(ctx, preLogin, formState(&user)); err != nil {
		t.Fatal(err)
	}
	unreadable := errors.New("policy store down")
	lifecycle, err := NewLifecycle(pool, BoundsFunc(func(context.Context) (Bounds, error) { return Bounds{}, unreadable }))
	if err != nil {
		t.Fatal(err)
	}
	result, err := lifecycle.Pass(ctx)
	if !errors.Is(err, unreadable) {
		t.Fatalf("Pass error = %v, want the bounds failure", err)
	}
	if result.Events != 1 {
		t.Fatalf("pass = %+v, want the Form sign-in recorded despite the failed sweep", result)
	}
}

// A Form row a previous-release replica wrote names its person only in the
// record (user_id NULL). A deactivation still ends it, gives it its person,
// and the relay records its start and its revocation. An operator's "sign
// this person out everywhere" (Manager.RevokeUser) ends the person's Form
// sessions as revoked too.
func TestPostgresLifecycleRevokesFormSessionsOfEveryRelease(t *testing.T) {
	pool := newBrowserSessionPool(t)
	ctx := context.Background()
	forms, err := authsession.NewPostgresStore(pool, authsession.Config{TTL: time.Hour, PreLoginTTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	// As the previous release wrote it: no person column, no marks. A
	// provider attribute named user_id inside provider_attr is not the
	// person.
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at)
		VALUES (repeat('e', 64),
		        convert_to('{"schema_version":1,"done":true,"error":"","expiration":null,"provider":"form","provider_attr":{"user_id":"00000000-0000-0000-0000-000000000099"},"user_id":"00000000-0000-0000-0000-000000000041"}', 'UTF8'),
		        now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nativeauth.RevokeUserSessions(ctx, tx, objectids.UserIDFromTestNumber(99), nativeauth.ReasonUserDeactivated, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := nativeauth.RevokeUserSessions(ctx, tx, objectids.UserIDFromTestNumber(41), nativeauth.ReasonUserDeactivated, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var person *objectids.UserID
	var reason *string
	if err := pool.QueryRow(ctx, `SELECT user_id, end_reason FROM elitea_auth.form_sessions WHERE id_hash = repeat('e', 64)`).
		Scan(&person, &reason); err != nil {
		t.Fatal(err)
	}
	if person == nil || *person != objectids.UserIDFromTestNumber(41) || reason == nil || *reason != EndRevoked {
		t.Fatalf("the previous release's row after the deactivation: person %v, end %v; want 41, revoked", person, reason)
	}

	// Manager.RevokeUser of a person with a live Form session.
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(store, Policy{AbsoluteLifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	preLogin, err := forms.Create(ctx, formState(nil))
	if err != nil {
		t.Fatal(err)
	}
	user := objectids.UserIDFromTestNumber(42)
	live, err := forms.RotateAndReplace(ctx, preLogin, formState(&user))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RevokeUser(ctx, objectids.UserIDFromTestNumber(42)); err != nil {
		t.Fatal(err)
	}
	if _, err := forms.Read(ctx, live); !errors.Is(err, authsession.ErrNotFound) {
		t.Fatalf("read of a Form session after RevokeUser = %v, want %v", err, authsession.ErrNotFound)
	}

	lifecycle, err := NewLifecycle(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	for _, user := range []objectids.UserID{objectids.UserIDFromTestNumber(41), objectids.UserIDFromTestNumber(42)} {
		var got []string
		rows, err := pool.Query(ctx, `
			SELECT action || ' ' || entity_name FROM centry.audit_events
			WHERE event_type = 'session' AND user_guid = $1 ORDER BY id`, user)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			got = append(got, line)
		}
		rows.Close()
		want := AuditStart + " provider=form|" + AuditRevoke + " provider=form"
		if strings.Join(got, "|") != want {
			t.Errorf("user %s events = %q, want %q", user, got, want)
		}
	}
}
