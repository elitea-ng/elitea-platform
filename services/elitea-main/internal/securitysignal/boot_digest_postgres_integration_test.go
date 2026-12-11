package securitysignal

// The start-up configuration digest and the security contact mail (ADR-0058
// decision 8, story E0.15b, issue 2641) against a real PostgreSQL: the first
// boot stores and raises nothing, an unchanged boot raises nothing, a changed
// chart value raises and names its key, a secret enters only as a
// fingerprint, simultaneous boots raise once, a rotated deployment HMAC key
// raises hmac_key_rotated, and a floor-type ledger row mails the contact
// once. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	bootWebhookKeys = "/mnt/audit-export/webhook-keys.json"
	// plantedSecret is the content of the webhook key file: it must never
	// reach a signal or the stored digest.
	plantedSecret = "planted-webhook-secret-5d2c9a71e0f34b8c"
)

var bootVariables = []BootVariable{
	{Name: EnabledEnv, Kind: BootValue},
	{Name: CoalescingWindowEnv, Kind: BootValue},
	{Name: "ELITEA_AUDIT_EXPORT_WEBHOOK_URL", Kind: BootValue},
	{Name: "ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE", Kind: BootSecretFile},
	{Name: bootSinksVar, Kind: BootSinksFile},
}

// The operator sinks file of the boot fixtures (ADR-0058 E4.1b).
const (
	bootSinksVar    = "ELITEA_AUDIT_EXPORT_SINKS_FILE"
	bootSinksFile   = "/etc/elitea/audit-export-sinks/sinks.json"
	bootSinksSecret = "/etc/elitea/audit-export-secrets/siem-keys.json"
)

func sinksFileDoc(siemURL string) string {
	return `{"secretsDir":"/etc/elitea/audit-export-secrets","sinks":[` +
		`{"name":"siem","type":"webhook","url":"` + siemURL + `","keysFile":"siem-keys.json"},` +
		`{"name":"archive","type":"webhook","url":"https://archive.example.test/in","keysFile":"siem-keys.json"}]}`
}

// bootConfig is one boot's environment and mounted files.
type bootConfig struct {
	env   map[string]string
	files map[string]string
}

func baseBoot() bootConfig {
	return bootConfig{
		env: map[string]string{
			EnabledEnv:                              "true",
			CoalescingWindowEnv:                     "60",
			"ELITEA_AUDIT_EXPORT_WEBHOOK_URL":       "https://siem.example.test/intake",
			"ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE": bootWebhookKeys,
		},
		files: map[string]string{bootWebhookKeys: plantedSecret},
	}
}

func (b bootConfig) with(name, value string) bootConfig {
	env := map[string]string{}
	for k, v := range b.env {
		env[k] = v
	}
	env[name] = value
	files := map[string]string{}
	for k, v := range b.files {
		files[k] = v
	}
	return bootConfig{env: env, files: files}
}

func (b bootConfig) digestConfig() BootDigestConfig {
	return BootDigestConfig{
		Variables: bootVariables,
		Lookup:    func(k string) (string, bool) { v, ok := b.env[k]; return v, ok },
		ReadFile: func(path string) ([]byte, error) {
			if v, ok := b.files[path]; ok {
				return []byte(v), nil
			}
			return nil, os.ErrNotExist
		},
		Now: func() time.Time { return time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) },
	}
}

func boot(t *testing.T, ing *Ingester, pool *pgxpool.Pool, b bootConfig) BootDigestResult {
	t.Helper()
	res, err := ing.CheckBootDigest(context.Background(), pool, b.digestConfig())
	if err != nil {
		t.Fatalf("CheckBootDigest: %v", err)
	}
	return res
}

func bootSignalCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return len(signalsOf(t, pool, TypeControlDisabled, TypeSinkChanged))
}

func storedDigest(t *testing.T, pool *pgxpool.Pool) []byte {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT value::text FROM centry.platform_config WHERE section = $1 AND key = $2`, BootDigestSection, BootDigestKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBootDigestFirstBootStoresAndAChangedValueRaises(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys()})

	res := boot(t, ing, pool, baseBoot())
	if !res.FirstBoot || res.Swapped || bootSignalCount(t, pool) != 0 {
		t.Fatalf("first boot: %+v, %d signals", res, bootSignalCount(t, pool))
	}
	if res := boot(t, ing, pool, baseBoot()); res.FirstBoot || res.Swapped || bootSignalCount(t, pool) != 0 {
		t.Fatalf("an unchanged boot: %+v, %d signals", res, bootSignalCount(t, pool))
	}

	res = boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "600"))
	if !res.Swapped || res.Raised != 1 {
		t.Fatalf("a changed chart value: %+v", res)
	}
	got := signalsOf(t, pool, TypeControlDisabled)
	if len(got) != 1 || !hasLabel(got[0], LabelChange+ChangeHelmValueChanged) || !hasLabel(got[0], LabelKey+CoalescingWindowEnv) {
		t.Fatalf("platform.control_disabled = %+v, want helm_value_changed naming %s", got, CoalescingWindowEnv)
	}
	if hasLabel(got[0], LabelKey+EnabledEnv) {
		t.Fatalf("an unchanged key is named: %+v", got[0])
	}
	if n := len(signalsOf(t, pool, TypeSinkChanged)); n != 0 {
		t.Fatalf("%d platform.sink_changed for a main.securitySignals change", n)
	}
	// The next boot with the same values raises nothing more.
	if res := boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "600")); res.Swapped || bootSignalCount(t, pool) != 1 {
		t.Fatalf("a boot after the change: %+v, %d signals", res, bootSignalCount(t, pool))
	}
}

func TestBootDigestSinkVariableAndSecretContent(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC))
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Now: clock.Now})
	boot(t, ing, pool, baseBoot())

	res := boot(t, ing, pool, baseBoot().with("ELITEA_AUDIT_EXPORT_WEBHOOK_URL", "https://other-siem.example.test/intake"))
	if !res.Swapped {
		t.Fatalf("a changed sink variable: %+v", res)
	}
	sink := signalsOf(t, pool, TypeSinkChanged)
	if len(sink) != 1 || !hasLabel(sink[0], LabelKey+"ELITEA_AUDIT_EXPORT_WEBHOOK_URL") {
		t.Fatalf("platform.sink_changed = %+v", sink)
	}
	if n := len(signalsOf(t, pool, TypeControlDisabled)); n != 0 {
		t.Fatalf("%d platform.control_disabled for an operator sink change", n)
	}

	rotated := baseBoot().with("ELITEA_AUDIT_EXPORT_WEBHOOK_URL", "https://other-siem.example.test/intake")
	rotated.files[bootWebhookKeys] = plantedSecret + "-rotated"
	// A later start, past the coalescing window of the first change (a
	// repeat inside it folds into the first row, as every repeat does).
	clock.Set(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	res = boot(t, ing, pool, rotated)
	if !res.Swapped || !slices.Contains(res.SinkKeys, "ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE#content") {
		t.Fatalf("a changed secret file: %+v", res)
	}
	sink = signalsOf(t, pool, TypeSinkChanged)
	found := false
	for _, s := range sink {
		found = found || hasLabel(s, LabelKey+"ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE#content")
	}
	if !found {
		t.Fatalf("no signal names the secret file: %+v", sink)
	}
	// The secret's bytes are in no signal and not in the stored digest.
	rows, err := pool.Query(context.Background(), `SELECT canonical FROM elitea_runtime.security_signals`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var canonical []byte
		if err := rows.Scan(&canonical); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(canonical, []byte(plantedSecret)) {
			t.Fatal("a signal holds the secret file's content")
		}
	}
	if bytes.Contains(storedDigest(t, pool), []byte(plantedSecret)) {
		t.Fatal("the stored digest holds the secret file's content")
	}
}

func TestBootDigestSimultaneousBootsRaiseOnce(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	boot(t, ing, pool, baseBoot())

	changed := baseBoot().with(CoalescingWindowEnv, "120")
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		swapped int
		errs    []error
	)
	start := make(chan struct{})
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			// Each replica has its own ingester, as two pods do.
			res, err := NewIngester(IngesterConfig{Keys: testKeys()}).CheckBootDigest(context.Background(), pool, changed.digestConfig())
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			if res.Swapped {
				swapped++
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("boots failed: %v", errs)
	}
	if swapped != 1 {
		t.Fatalf("%d replicas swapped the digest, want 1", swapped)
	}
	if n := len(signalsOf(t, pool, TypeControlDisabled)); n != 1 {
		t.Fatalf("%d platform.control_disabled from two simultaneous boots, want 1", n)
	}
}

// rotatingKeys is a deployment key source whose key changes.
type rotatingKeys struct {
	mu   sync.Mutex
	keys []DigestKey
}

func (r *rotatingKeys) DigestKeys() ([]DigestKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.keys) == 0 {
		return nil, errors.New("no key")
	}
	return slices.Clone(r.keys), nil
}

func TestBootDigestRaisesHMACKeyRotatedOncePerChange(t *testing.T) {
	pool := newLedgerPool(t, 4)
	keys := &rotatingKeys{keys: []DigestKey{{ID: "dk-2026-11", Secret: bytes.Repeat([]byte("a"), 32), Created: time.Unix(1, 0)}}}
	ing := NewIngester(IngesterConfig{Keys: keys})
	boot(t, ing, pool, baseBoot())

	keys.mu.Lock()
	keys.keys = append(keys.keys, DigestKey{ID: "dk-2026-12", Secret: bytes.Repeat([]byte("b"), 32), Created: time.Unix(2, 0)})
	keys.mu.Unlock()
	res := boot(t, ing, pool, baseBoot())
	if !res.Swapped || !res.HMACKeyRotated {
		t.Fatalf("a rotated deployment key: %+v", res)
	}
	got := signalsOf(t, pool, TypeControlDisabled)
	if len(got) != 1 || !hasLabel(got[0], LabelChange+ChangeHMACKeyRotated) {
		t.Fatalf("platform.control_disabled = %+v, want one hmac_key_rotated", got)
	}
	// The secret file's content is unchanged: keyed under another key it
	// cannot be compared, and is not reported as changed.
	if len(res.SinkKeys) != 0 {
		t.Fatalf("a key rotation reported sink keys %v", res.SinkKeys)
	}
	if res := boot(t, ing, pool, baseBoot()); res.Swapped || len(signalsOf(t, pool, TypeControlDisabled)) != 1 {
		t.Fatalf("a second boot with the same key raised again: %+v", res)
	}
}

func TestBootDigestStoreSwitchOff(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	boot(t, ing, pool, baseBoot())
	res := boot(t, ing, pool, baseBoot().with(EnabledEnv, "false"))
	if !res.StoreDisabled {
		t.Fatalf("the store switch turned off: %+v", res)
	}
	var changes []string
	for _, s := range signalsOf(t, pool, TypeControlDisabled) {
		for _, c := range []string{ChangeHelmValueChanged, ChangeStoreDisabled} {
			if hasLabel(s, LabelChange+c) {
				changes = append(changes, c)
			}
		}
	}
	slices.Sort(changes)
	if !slices.Equal(changes, []string{ChangeHelmValueChanged, ChangeStoreDisabled}) {
		t.Fatalf("changes %v, want helm_value_changed and store_disabled", changes)
	}
}

// recordingContactMailer records the mails it is asked to send.
type recordingContactMailer struct {
	mu   sync.Mutex
	sent []ContactMail
}

func (r *recordingContactMailer) SendContactMail(_ context.Context, m ContactMail) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}

func TestFloorTypeRowMailsTheContactOnce(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), ContactMail: true})
	boot(t, ing, pool, baseBoot())
	boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "300"))
	// A signal that is not a floor type queues no mail.
	in := validInput()
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := ing.Ingest(context.Background(), tx, in)
		return err
	}); err != nil {
		t.Fatalf("ingest a non-floor signal: %v", err)
	}

	mailer := &recordingContactMailer{}
	d := &ContactMailDispatcher{DB: pool, Mailer: mailer}
	sent, failed, err := d.Dispatch(context.Background())
	if err != nil || sent != 1 || failed != 0 {
		t.Fatalf("Dispatch = %d sent, %d failed, %v; want one", sent, failed, err)
	}
	m := mailer.sent[0]
	if m.Type != TypeControlDisabled || m.Severity == "" || m.SignalID <= 0 || m.EventID == "" {
		t.Fatalf("the mail = %+v", m)
	}
	if sent, _, err := d.Dispatch(context.Background()); err != nil || sent != 0 {
		t.Fatalf("a second pass sent %d (%v): a row mails once", sent, err)
	}
}

func TestNoContactQueuesNoMail(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	boot(t, ing, pool, baseBoot())
	boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "300"))
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_contact_mail_outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d mail rows with no contact set", n)
	}
}

// A value turned off, back on and off again raises every time: the event id
// seed holds both digests, so the third change is no duplicate of the first.
func TestBootDigestRaisesARepeatedChangeEveryTime(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC))
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Now: clock.Now})
	boot(t, ing, pool, baseBoot())
	for n, b := range []bootConfig{baseBoot().with(CoalescingWindowEnv, "600"), baseBoot(), baseBoot().with(CoalescingWindowEnv, "600")} {
		clock.Set(time.Date(2026, 12, 7, 9+n, 0, 0, 0, time.UTC))
		if res := boot(t, ing, pool, b); !res.Swapped || res.Raised != 1 {
			t.Fatalf("change %d: %+v", n, res)
		}
	}
	if got := len(signalsOf(t, pool, TypeControlDisabled)); got != 3 {
		t.Fatalf("%d platform.control_disabled for three changes, want 3", got)
	}
}

// Without the deployment key, a start after a keyed digest compares and
// stores nothing; the next start with the key raises what changed.
func TestBootDigestDefersWithoutTheKey(t *testing.T) {
	pool := newLedgerPool(t, 4)
	keys := &rotatingKeys{keys: []DigestKey{{ID: "dk-1", Secret: bytes.Repeat([]byte("a"), 32), Created: time.Unix(1, 0)}}}
	ing := NewIngester(IngesterConfig{Keys: keys})
	boot(t, ing, pool, baseBoot())
	before := storedDigest(t, pool)

	keys.mu.Lock()
	saved := keys.keys
	keys.keys = nil
	keys.mu.Unlock()
	replaced := baseBoot()
	replaced.files[bootWebhookKeys] = plantedSecret + "-replaced"
	res := boot(t, ing, pool, replaced)
	if !res.Deferred || res.Swapped || bootSignalCount(t, pool) != 0 {
		t.Fatalf("a start without the key: %+v, %d signals", res, bootSignalCount(t, pool))
	}
	if !bytes.Equal(before, storedDigest(t, pool)) {
		t.Fatal("a start without the key replaced the keyed digest")
	}

	keys.mu.Lock()
	keys.keys = saved
	keys.mu.Unlock()
	res = boot(t, ing, pool, replaced)
	if !res.Swapped || !slices.Contains(res.SinkKeys, "ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE#content") {
		t.Fatalf("the next start with the key: %+v", res)
	}
}

// failingContactMailer fails until ok is set.
type failingContactMailer struct {
	mu   sync.Mutex
	ok   bool
	sent int
}

func (f *failingContactMailer) SendContactMail(context.Context, ContactMail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ok {
		return errors.New("relay unavailable")
	}
	f.sent++
	return nil
}

func outboxRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_contact_mail_outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// waitLease waits out a lease of the shortened step.
func waitLease() { time.Sleep(50 * time.Millisecond) }

func TestContactMailFailedSendIsRetriedThenAbandoned(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), ContactMail: true})
	boot(t, ing, pool, baseBoot())
	boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "300"))
	if n := outboxRows(t, pool); n != 1 {
		t.Fatalf("%d mail rows, want 1", n)
	}
	mailer := &failingContactMailer{}
	d := &ContactMailDispatcher{DB: pool, Mailer: mailer, LeaseStep: time.Millisecond}

	if sent, failed, err := d.Dispatch(context.Background()); err != nil || sent != 0 || failed != 1 {
		t.Fatalf("a failed send: %d sent, %d failed, %v", sent, failed, err)
	}
	if n := outboxRows(t, pool); n != 1 {
		t.Fatalf("a failed send deleted the row (%d left)", n)
	}
	waitLease()
	mailer.mu.Lock()
	mailer.ok = true
	mailer.mu.Unlock()
	if sent, _, err := d.Dispatch(context.Background()); err != nil || sent != 1 {
		t.Fatalf("the retry: %d sent, %v", sent, err)
	}
	if n := outboxRows(t, pool); n != 0 || mailer.sent != 1 {
		t.Fatalf("after the retry: %d rows, %d mails", n, mailer.sent)
	}

	// A mail that never goes out is dropped after its last attempt.
	boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "900"))
	down := &failingContactMailer{}
	d = &ContactMailDispatcher{DB: pool, Mailer: down, LeaseStep: time.Millisecond}
	for range MaxContactMailAttempts {
		if _, _, err := d.Dispatch(context.Background()); err != nil {
			t.Fatal(err)
		}
		waitLease()
	}
	if n := outboxRows(t, pool); n != 0 {
		t.Fatalf("%d rows after the last attempt, want the mail dropped", n)
	}
	// A cancelled context leases nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sent, failed, err := d.Dispatch(ctx); sent+failed != 0 || err != nil {
		t.Fatalf("a cancelled pass: %d sent, %d failed, %v", sent, failed, err)
	}
}

// A mail that cannot be queued never fails the signal it belongs to.
func TestContactMailQueueFailureKeepsTheSignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), ContactMail: true})
	boot(t, ing, pool, baseBoot())
	if _, err := pool.Exec(context.Background(), `DROP TABLE elitea_runtime.security_contact_mail_outbox`); err != nil {
		t.Fatal(err)
	}
	res := boot(t, ing, pool, baseBoot().with(CoalescingWindowEnv, "300"))
	if !res.Swapped || res.Raised != 1 || len(signalsOf(t, pool, TypeControlDisabled)) != 1 {
		t.Fatalf("with no outbox the signal was not stored: %+v", res)
	}
}

// A changed operator sink between two starts raises one platform.sink_changed
// naming that sink, and no signal holds the target or the secret
// (ADR-0058 E4.1b, issue 2660).
func TestBootDigestNamesTheChangedOperatorSink(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	first := baseBoot().with(bootSinksVar, bootSinksFile)
	first.files[bootSinksFile] = sinksFileDoc("https://siem.example.test/in")
	first.files[bootSinksSecret] = plantedSecret
	boot(t, ing, pool, first)
	if n := bootSignalCount(t, pool); n != 0 {
		t.Fatalf("%d signals on the first start", n)
	}

	second := first.with(bootSinksVar, bootSinksFile)
	second.files[bootSinksFile] = sinksFileDoc("https://moved-siem.example.test/in?token=query-secret")
	res := boot(t, ing, pool, second)
	if !res.Swapped || !slices.Contains(res.SinkKeys, bootSinksVar+SinkKeySegment+"siem") {
		t.Fatalf("a changed sink entry: %+v", res)
	}
	if slices.Contains(res.SinkKeys, bootSinksVar+SinkKeySegment+"archive") {
		t.Fatalf("an unchanged sink entry is named: %+v", res.SinkKeys)
	}
	sink := signalsOf(t, pool, TypeSinkChanged)
	if len(sink) != 1 || !hasLabel(sink[0], LabelKey+bootSinksVar+SinkKeySegment+"siem") {
		t.Fatalf("platform.sink_changed = %+v, want one naming the siem sink", sink)
	}
	rows, err := pool.Query(context.Background(), `SELECT canonical FROM elitea_runtime.security_signals`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var canonical []byte
		if err := rows.Scan(&canonical); err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{plantedSecret, "moved-siem", "query-secret"} {
			if bytes.Contains(canonical, []byte(leak)) {
				t.Fatalf("a signal holds %q", leak)
			}
		}
	}
}
