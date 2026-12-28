package securitysignal_test

// The identity half of the P0 exit (ADR-0058 E2.10, issue 2657): a burst of
// failed Form sign-ins reaches the test SIEM within 30 seconds, end to end,
// over the pieces Main composes:
//
//	the real Form sign-in handler (internal/api/browserauth) over the
//	production session, transaction and attempt stores
//	-> the request's access refusal sink (accesssignal.Middleware with
//	   securitysignal.AccessRefusalSignals, as cmd/elitea-main wires it)
//	-> the request-path buffer (pre-authentication budget and aggregation)
//	-> the ingester with the built-in rule evaluator (derived.authn_burst)
//	-> the ledger -> the signal relay of the audit export
//	-> the two environment sinks (siem_postgres_integration_test.go).
//
// One fake clock drives the buffer, the ingester and the rule windows, so
// ten failures spread over almost five minutes run in milliseconds; the
// relay runs on its own one-second interval, as composed. The only wall
// clock bound is the 30 seconds of the receiver wait.
//
// The burst's checks return the stage that lost a signal (the ledger row of
// the failures, the rule counter, the burst's ledger row, the relay cursor,
// the sink), so the negative control (the burst rule switched off, as an
// operator can) asserts that the proof fails and names the stage. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	browserapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/identity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browserflow"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authattempt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authflow"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The account under attack and what the attacker types. None of it may
// reach a sink in the clear.
const (
	burstLogin    = "burst-operator"
	burstPassword = "the-configured-password-0001"
	burstTyped    = "a-typed-wrong-password-0002"
	burstEmail    = "burst.operator@example.test"
	burstUserID   = 9301
	// burstClient is httptest's remote address, the client: the request
	// comes from no trusted proxy.
	burstClient = "192.0.2.1"
)

const burstRuleID = "derived.authn_burst"

type burstClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *burstClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *burstClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// ruleOff switches one rule off, as the security_signals section can.
type ruleOff string

func (r ruleOff) RuleOverride(id string) (rules.Override, bool) {
	if id != string(r) {
		return rules.Override{}, false
	}
	off := false
	return rules.Override{Enabled: &off}, true
}

// signInJourney is the composition under test over one database.
type signInJourney struct {
	pool   *pgxpool.Pool
	clock  *burstClock
	buffer *securitysignal.Buffer
	routes http.Handler
	stop   func()
}

// newSignInJourney composes the Form plane, the signal path and the
// account. clientAttempts is the attempt limiter's per-client credential
// limit per minute; overrides may switch a rule off.
func newSignInJourney(t *testing.T, pool *pgxpool.Pool, clientAttempts int64, overrides rules.Overrides) *signInJourney {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email) VALUES ($1, $2)`, objectids.UserIDFromTestNumber(uint64(burstUserID)), burstEmail); err != nil {
		t.Fatalf("seed the account: %v", err)
	}
	clock := &burstClock{now: time.Now().UTC().Truncate(time.Second)}
	ev, err := rules.New(rules.Config{Now: clock.Now, Overrides: overrides})
	if err != nil {
		t.Fatal(err)
	}
	// The deployment has trusted proxy CIDRs: client keys are trusted.
	ev.SetClientKeysTrusted(true)
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest(), Now: clock.Now, Counters: ev})
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: ing, DB: pool, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	go buffer.Run(runCtx)

	sessions, err := authsession.NewPostgresStore(pool, authsession.Config{TTL: 24 * time.Hour, PreLoginTTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	transactions, err := authflow.NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	repository, err := identityrepo.NewPostgresRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	provisioner, err := identity.NewProvisionService(repository, identity.ProvisioningPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	flow, err := browserapp.NewService(sessions, transactions, provisioner, authsvc.NewPrincipalValidator(pool), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	form, err := browserapp.NewFormProvider(fmt.Appendf(nil, `{"users":[{"login":%q,"password":%q,"email":%q}]}`, burstLogin, burstPassword, burstEmail))
	if err != nil {
		t.Fatal(err)
	}
	// The production limiter, its policies at the code-owned values except
	// the per-client credential limit the shape needs.
	minute := authattempt.Policy{MaxAttempts: 120, Window: time.Minute}
	attempts, err := authattempt.NewPostgresAdmitter(pool, authattempt.Config{
		KeySecret: bytes.Repeat([]byte{7}, 32), Global: authattempt.Policy{MaxAttempts: 1000, Window: time.Minute},
		FormBegin: minute, FormCredentialClient: authattempt.Policy{MaxAttempts: clientAttempts, Window: time.Minute},
		FormCredentialLogin: authattempt.Policy{MaxAttempts: 25, Window: time.Minute},
		OIDCBegin:           minute, OIDCCallback: minute, SAMLBegin: minute, SAMLACS: minute,
		SealedCredential: authattempt.Policy{MaxAttempts: 10, Window: 15 * time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := browserapi.NewTrustedProxyResolver(browserapi.TrustedProxyConfig{
		TrustedProxyCIDRs: []string{"10.0.0.0/8"}, PublicOrigin: "https://elitea.example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	cookies, err := browserapi.NewCookiePolicy(browserapi.CookieConfig{
		Name: "centry_auth_session", Secure: true, SameSite: http.SameSiteLaxMode, Lifetime: 7 * 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := browserapi.NewHandler(flow, form, attempts, resolver, cookies, browserapi.Config{})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	// The sink and the client key every request carries (cmd/elitea-main:
	// accessRefusalSignals, accessRefusalClientKey).
	router.Use(accesssignal.Middleware(securitysignal.AccessRefusalSignals{Buffer: buffer}, func(r *http.Request) (string, bool) {
		key, err := resolver.ResolveClientKey(r)
		return key, err == nil
	}))
	router.Mount(browserapi.BasePath, handler.Routes())
	j := &signInJourney{pool: pool, clock: clock, buffer: buffer, routes: router}
	stopped := false
	j.stop = func() {
		if stopped {
			return
		}
		stopped = true
		sctx, scancel := context.WithTimeout(context.Background(), securitysignal.DefaultBufferShutdown)
		defer scancel()
		if err := buffer.Shutdown(sctx); err != nil {
			t.Errorf("buffer shutdown: %v", err)
		}
		cancel()
	}
	t.Cleanup(j.stop)
	return j
}

// signIn begins a Form sign-in and submits login and password; it returns
// the status of the submission.
func (j *signInJourney) signIn(t *testing.T, login, password string) int {
	t.Helper()
	begin := httptest.NewRecorder()
	j.routes.ServeHTTP(begin, httptest.NewRequest(http.MethodGet, browserapi.BasePath+browserapi.LoginPath+"?target_to=%2Fafter", nil))
	if begin.Code != http.StatusFound || len(begin.Result().Cookies()) != 1 {
		t.Fatalf("begin: status %d, %d cookies", begin.Code, len(begin.Result().Cookies()))
	}
	location, err := url.Parse(begin.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	transaction := location.Query().Get("target_to")
	if browserflow.ValidateTransactionID(transaction) != nil {
		t.Fatalf("transaction %q", transaction)
	}
	body := url.Values{"target": {transaction}, "login": {login}, "password": {password}}.Encode()
	req := httptest.NewRequest(http.MethodPost, browserapi.BasePath+browserapi.FormAuthorizePath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(begin.Result().Cookies()[0])
	rec := httptest.NewRecorder()
	j.routes.ServeHTTP(rec, req)
	return rec.Code
}

// settle hands everything the buffer accepted to the ledger: the clock
// moves past the last second (the aggregation table hands it over) and the
// buffer shuts down, which drains what it accepted.
func (j *signInJourney) settle() {
	j.clock.advance(2 * time.Second)
	j.stop()
}

// ledgerIDs are the event ids of the ledger rows of type typ.
func ledgerIDs(t *testing.T, pool *pgxpool.Pool, typ string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT event_id::text FROM elitea_runtime.security_signals WHERE signal_type = $1 ORDER BY id`, typ)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// tenFailures is the burst: ten failed sign-ins for the account from one
// client, 25 seconds apart on the fake clock (3 minutes 45 seconds). It
// returns when the tenth failure was answered.
func (j *signInJourney) tenFailures(t *testing.T) time.Time {
	t.Helper()
	for n := range 10 {
		if n > 0 {
			j.clock.advance(25 * time.Second)
		}
		if code := j.signIn(t, burstLogin, burstTyped); code != http.StatusFound {
			t.Fatalf("failed sign-in %d answered %d, want the redirect back to the form", n+1, code)
		}
	}
	return time.Now()
}

// burstReached checks the identity half of the P0 exit after the burst and
// returns the error that names the stage that lost it.
func burstReached(t *testing.T, j *signInJourney, siem *testSIEM, tenth time.Time) error {
	t.Helper()
	failed := ledgerIDs(t, j.pool, securitysignal.TypeAuthnFailed)
	if len(failed) == 0 {
		return errors.New("stage: ledger row (access.authn_failed): the failed sign-ins left no ledger row")
	}
	bursts := ledgerIDs(t, j.pool, securitysignal.TypeAuthnBurst)
	if len(bursts) != 1 {
		var members int64
		if err := j.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_counters WHERE rule_id = $1`, burstRuleID).Scan(&members); err != nil {
			return fmt.Errorf("stage: rule counter (%s): unreadable: %w", burstRuleID, err)
		}
		if members == 0 {
			return fmt.Errorf("stage: rule counter (%s): the rule counted no member of %d failure rows", burstRuleID, len(failed))
		}
		return fmt.Errorf("stage: ledger row (%s): %d burst rows, want 1; the rule counted %d members", burstRuleID, len(bursts), members)
	}
	return siem.delivered(tenth, append(failed, bursts...)...)
}

// requirePrivateFailures checks what the failure rows hold: the reason,
// the platform partition, the account as a pseudonym.
func requirePrivateFailures(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT partition, convert_from(canonical, 'UTF8')::jsonb #>> '{signal,labels}',
       COALESCE(convert_from(canonical, 'UTF8')::jsonb #>> '{target,type}', ''),
       COALESCE(convert_from(canonical, 'UTF8')::jsonb #>> '{target,id}', '')
  FROM elitea_runtime.security_signals WHERE signal_type = $1`, securitysignal.TypeAuthnFailed)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var partition, labels, targetType, targetID string
		if err := rows.Scan(&partition, &labels, &targetType, &targetID); err != nil {
			t.Fatal(err)
		}
		if partition != securitysignal.PartitionFor(objectids.ProjectIDFromTestNumber(uint64(0))) {
			t.Errorf("a failure in partition %s, want the platform partition %s", partition, securitysignal.PartitionFor(objectids.ProjectIDFromTestNumber(uint64(0))))
		}
		if !strings.Contains(labels, securitysignal.LabelReason+string(browserapp.SignInBadCredentials)) {
			t.Errorf("a failure's labels %s name no reason %s", labels, browserapp.SignInBadCredentials)
		}
		if targetType != "user" || targetID == "" || strings.Contains(targetID, "@") || targetID == objectids.UserIDFromTestNumber(burstUserID).String() {
			t.Errorf("a failure names the account as %s %q, want the person's pseudonym", targetType, targetID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// requireNothingInTheClear searches every body a sink sent for what the
// attacker typed, the account's address and the client address.
func requireNothingInTheClear(t *testing.T, siem *testSIEM) {
	t.Helper()
	bodies := siem.bodies()
	if len(bodies) == 0 {
		t.Fatal("the sinks sent nothing to search")
	}
	for _, body := range bodies {
		for _, secret := range []string{burstLogin, burstTyped, burstPassword, burstEmail, burstClient} {
			if bytes.Contains(body, []byte(secret)) {
				t.Fatalf("a sink body holds %q in the clear", secret)
			}
		}
	}
}

func TestABurstOfFailedSignInsReachesTheTestSIEM(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	siem := startSIEM(t, pool, siemOn)
	j := newSignInJourney(t, pool, 20, nil)
	tenth := j.tenFailures(t)
	j.settle()
	if err := burstReached(t, j, siem, tenth); err != nil {
		t.Fatal(err)
	}
	t.Logf("the failures and the burst reached both sinks %v after the tenth failure", time.Since(tenth))
	requirePrivateFailures(t, pool)
	requireNothingInTheClear(t, siem)
}

// The same run on an upgraded database with the switch unset: nothing
// leaves, and the condition the start-up notice and the posture banner
// show holds for each environment sink: signals off by the upgrade default.
func TestWithTheSwitchUnsetAfterAnUpgradeTheBurstStaysHome(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	siem := startSIEM(t, pool, siemConfig{gate: true, signals: "", fresh: false})
	j := newSignInJourney(t, pool, 20, nil)
	j.tenFailures(t)
	j.settle()
	if n := len(ledgerIDs(t, pool, securitysignal.TypeAuthnBurst)); n != 1 {
		t.Fatalf("%d bursts in the ledger, want 1: the run must differ only by the switch", n)
	}
	// Three relay passes (the interval is one second) send nothing.
	siem.otlp.AssertNoEvent(t, 3*time.Second)
	siem.webhook.AssertNoEvent(t, 3*time.Second)

	rows, err := pool.Query(context.Background(), `SELECT name, signals_enabled, seeded_fresh FROM elitea_runtime.audit_export_sinks WHERE origin = 'operator' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sinks := 0
	for rows.Next() {
		var name string
		var column, fresh *bool
		if err := rows.Scan(&name, &column, &fresh); err != nil {
			t.Fatal(err)
		}
		sinks++
		if on, why := auditexport.SignalSwitch(nil, column, fresh); on || why != auditexport.SignalSwitchUpgrade {
			t.Errorf("sink %s: switch %v (%s), want off by %s", name, on, why, auditexport.SignalSwitchUpgrade)
		}
		notice := false
		for _, line := range strings.Split(siem.logs.String(), "\n") {
			notice = notice || (strings.Contains(line, "security signals are off for this sink") && strings.Contains(line, `"sink":"`+name+`"`) &&
				strings.Contains(line, string(auditexport.SignalSwitchUpgrade)) && strings.Contains(line, auditexport.SignalsSettingName))
		}
		if !notice {
			t.Errorf("no start-up notice for sink %s naming %s and %s; log:\n%s", name, auditexport.SignalSwitchUpgrade, auditexport.SignalsSettingName, siem.logs.String())
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if sinks != 2 {
		t.Fatalf("%d environment sink records, want 2", sinks)
	}
}

// A client the limiter refuses gives access.authn_throttled, which reaches
// both sinks.
func TestAThrottledClientReachesTheTestSIEM(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	siem := startSIEM(t, pool, siemOn)
	j := newSignInJourney(t, pool, 2, nil)
	for n := range 2 {
		if code := j.signIn(t, burstLogin, burstTyped); code != http.StatusFound {
			t.Fatalf("admitted sign-in %d answered %d", n+1, code)
		}
	}
	var refusedAt time.Time
	for n := range 3 {
		j.clock.advance(time.Second)
		if code := j.signIn(t, burstLogin, burstTyped); code != http.StatusTooManyRequests {
			t.Fatalf("sign-in %d over the client limit answered %d, want 429", n+3, code)
		}
		refusedAt = time.Now()
	}
	j.settle()
	throttled := ledgerIDs(t, pool, securitysignal.TypeAuthnThrottled)
	if len(throttled) == 0 {
		t.Fatal("stage: ledger row (access.authn_throttled): the limiter's refusals left no ledger row")
	}
	siem.requireDelivered(t, refusedAt, throttled...)
	requireNothingInTheClear(t, siem)
}

// Negative control: with the burst rule switched off the proof fails, and
// says where the burst was lost.
func TestTheBurstProofFailsNamingTheStageWithTheRuleOff(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	siem := startSIEM(t, pool, siemOn)
	j := newSignInJourney(t, pool, 20, ruleOff(burstRuleID))
	tenth := j.tenFailures(t)
	j.settle()
	err := burstReached(t, j, siem, tenth)
	if err == nil {
		t.Fatal("the proof passed with the burst rule switched off")
	}
	if !strings.Contains(err.Error(), "stage: rule counter ("+burstRuleID+")") && !strings.Contains(err.Error(), "stage: ledger row ("+burstRuleID+")") {
		t.Fatalf("the failure names no stage of the burst: %v", err)
	}
	t.Logf("negative control: %v", err)
}
