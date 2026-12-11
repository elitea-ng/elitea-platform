package auditexport

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type staticKeys []securitysignal.DigestKey

func (s staticKeys) DigestKeys() ([]securitysignal.DigestKey, error) {
	if len(s) == 0 {
		return nil, errors.New("no key")
	}
	return s, nil
}

var policyKey = securitysignal.DigestKey{ID: "hmac-1", Secret: []byte("deployment-hmac-key-of-the-policy-test"), Created: time.Unix(1, 0)}

// policyProbeSink counts sends that reached the receiver.
type policyProbeSink struct{ sent int }

func (r *policyProbeSink) Name() string { return "siem" }
func (r *policyProbeSink) Send(context.Context, []Event) error {
	r.sent++
	return nil
}

func adminSink(target string, options map[string]any, credentials ...string) TargetSink {
	s := TargetSink{Origin: SinkOriginAdministrator, Type: SinkTypeWebhook, Target: target, Options: options}
	for _, c := range credentials {
		s.Credentials = append(s.Credentials, []byte(c))
	}
	return s
}

// A public host that is not on the list is refused at save and at send; the
// send case is a sink saved while its host was listed, then the list
// changed.
func TestTargetPolicyRefusesAnUnlistedHostAtSaveAndSend(t *testing.T) {
	listed := TargetPolicy{Targets: []AllowedTarget{{Host: "siem.acme.example"}}}
	sink := adminSink("https://siem.acme.example:8088/services/collector", nil)
	if err := listed.Check(sink); err != nil {
		t.Fatalf("a listed tenant host was refused: %v", err)
	}
	other := adminSink("https://intake.attacker.example/in", nil)
	if err := listed.Check(other); !errors.Is(err, ErrTargetNotAllowed) {
		t.Fatalf("an unlisted public host at save: %v", err)
	}

	current := listed
	receiver := &policyProbeSink{}
	checked := TargetCheckedSink{Sink: receiver, Policy: func() TargetPolicy { return current }, Target: sink}
	if err := checked.Send(context.Background(), nil); err != nil || receiver.sent != 1 {
		t.Fatalf("a send to a listed host: %v (sent %d)", err, receiver.sent)
	}
	current = TargetPolicy{Targets: []AllowedTarget{{Host: "other.acme.example"}}}
	if err := checked.Send(context.Background(), nil); !errors.Is(err, ErrTargetNotAllowed) || receiver.sent != 1 {
		t.Fatalf("a send after the entry was removed: %v (sent %d)", err, receiver.sent)
	}
}

// With an empty list no administrator or project sink passes, and operator
// sinks are not subject to the list.
func TestEmptyTargetListAdmitsOnlyOperatorSinks(t *testing.T) {
	empty := TargetPolicy{}
	for _, origin := range []string{SinkOriginAdministrator, SinkOriginProject} {
		if err := empty.Check(TargetSink{Origin: origin, Type: SinkTypeWebhook, Target: "https://siem.example.com/in"}); !errors.Is(err, ErrTargetNotAllowed) {
			t.Errorf("an %s sink passed an empty list: %v", origin, err)
		}
	}
	if err := empty.Check(TargetSink{Origin: SinkOriginOperator, Type: SinkTypeWebhook, Target: "https://siem.example.com/in"}); err != nil {
		t.Errorf("an operator sink was checked against the list: %v", err)
	}
	// The factory serves an operator record without the check and a record
	// of another origin behind it, whatever the list says later.
	fake := &fakeBuilt{built: map[string]int{}, closed: map[string]int{}, fail: map[string]error{}}
	f := &SinkFactory{build: fake.build, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	sinks := f.For(context.Background(), []StoredSink{
		{ID: "o", Name: "op", Type: SinkTypeWebhook, Origin: SinkOriginOperator, Target: "https://siem.example.com/in", Version: 1},
		{ID: "a", Name: "adm", Type: SinkTypeWebhook, Origin: SinkOriginAdministrator, Target: "https://siem.example.com/in", Version: 1},
	})
	if err := sinks[0].Send(context.Background(), testEvents(1, 1)); err != nil {
		t.Fatalf("the operator sink: %v", err)
	}
	if err := sinks[1].Send(context.Background(), testEvents(1, 1)); !errors.Is(err, ErrTargetNotAllowed) {
		t.Fatalf("the administrator sink with no list: %v", err)
	}
}

// The factory checks an administrator sink before every send with the
// credentials its builder built it with: the sink built with the approved
// key sends to the shared host, one built without a key is refused.
func TestSinkFactoryChecksTheBuiltCredentials(t *testing.T) {
	approved := CredentialFingerprint(policyKey, []byte("dd-api-key-approved"))
	policy := TargetPolicy{Keys: staticKeys{policyKey}, Targets: []AllowedTarget{
		{Host: "http-intake.logs.datadoghq.eu", CredentialFingerprints: []string{approved}},
	}}
	build := func(_ context.Context, r StoredSink) (builtSink, error) {
		b := builtSink{sink: &flakySink{name: r.Name}}
		if r.Name == "keyed" {
			b.credentials = [][]byte{[]byte("dd-api-key-approved")}
		}
		return b, nil
	}
	f := &SinkFactory{build: build, Targets: func() TargetPolicy { return policy }, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	target := "https://http-intake.logs.datadoghq.eu/api/v2/logs"
	sinks := f.For(context.Background(), []StoredSink{
		{ID: "k", Name: "keyed", Type: SinkTypeWebhook, Origin: SinkOriginAdministrator, Target: target, Version: 1},
		{ID: "n", Name: "keyless", Type: SinkTypeWebhook, Origin: SinkOriginAdministrator, Target: target, Version: 1},
	})
	if err := sinks[0].Send(context.Background(), testEvents(1, 1)); err != nil {
		t.Fatalf("the sink built with the approved key: %v", err)
	}
	if err := sinks[1].Send(context.Background(), testEvents(1, 1)); !errors.Is(err, ErrCredentialNotApproved) {
		t.Fatalf("the sink built without a key: %v", err)
	}
}

// A sink for a shared intake host whose API key does not match the pinned
// fingerprint is refused at save and at send; a matching one passes. A
// match by host alone is never enough for a shared host.
func TestSharedHostNeedsAnApprovedCredential(t *testing.T) {
	approved := CredentialFingerprint(policyKey, []byte("dd-api-key-approved"))
	current := TargetPolicy{Keys: staticKeys{policyKey}, Targets: []AllowedTarget{
		{Host: "http-intake.logs.datadoghq.eu", CredentialFingerprints: []string{approved}},
	}}
	target := "https://http-intake.logs.datadoghq.eu/api/v2/logs"
	if err := current.Check(adminSink(target, nil, "dd-api-key-approved")); err != nil {
		t.Fatalf("the approved key was refused: %v", err)
	}
	for name, sink := range map[string]TargetSink{
		"another key": adminSink(target, nil, "dd-api-key-personal"),
		"no key":      adminSink(target, nil),
	} {
		if err := current.Check(sink); !errors.Is(err, ErrCredentialNotApproved) {
			t.Errorf("%s at save: %v", name, err)
		}
	}
	receiver := &policyProbeSink{}
	checked := TargetCheckedSink{Sink: receiver, Policy: func() TargetPolicy { return current }, Target: adminSink(target, nil, "dd-api-key-personal")}
	if err := checked.Send(context.Background(), nil); !errors.Is(err, ErrCredentialNotApproved) || receiver.sent != 0 {
		t.Fatalf("a send with a key that is not approved: %v (sent %d)", err, receiver.sent)
	}
	// The error never carries the key.
	if err := current.Check(adminSink(target, nil, "dd-api-key-personal")); strings.Contains(err.Error(), "personal") {
		t.Fatalf("the refusal names the credential: %v", err)
	}
	// Without the deployment key nothing is approved.
	if err := (TargetPolicy{Targets: current.Targets}).Check(adminSink(target, nil, "dd-api-key-approved")); !errors.Is(err, ErrNoFingerprintKey) {
		t.Fatalf("a fingerprint check without the key: %v", err)
	}
	// The fingerprint is keyed: another deployment key gives another value.
	other := securitysignal.DigestKey{ID: "hmac-1", Secret: []byte("another-deployment-hmac-key-entirely")}
	if CredentialFingerprint(other, []byte("dd-api-key-approved")) == approved {
		t.Fatal("the fingerprint does not depend on the key")
	}
}

// A Logs Ingestion sink with another data collection rule id (or Entra
// tenant) than the entry is refused.
func TestLogsIngestionSinkMustMatchThePinnedIDs(t *testing.T) {
	host := "acme-dce-1a2b.westeurope-1.ingest.monitor.azure.com"
	p := TargetPolicy{Targets: []AllowedTarget{{Host: host, DataCollectionRuleID: "dcr-0123", EntraTenantID: "tenant-a"}}}
	target := "https://" + host + "/dataCollectionRules/dcr-0123/streams/Custom-Elitea"
	ok := map[string]any{OptionDataCollectionRuleID: "dcr-0123", OptionEntraTenantID: "tenant-a"}
	if err := p.Check(adminSink(target, ok)); err != nil {
		t.Fatalf("the pinned ids were refused: %v", err)
	}
	for name, opts := range map[string]map[string]any{
		"another rule":   {OptionDataCollectionRuleID: "dcr-9999", OptionEntraTenantID: "tenant-a"},
		"another tenant": {OptionDataCollectionRuleID: "dcr-0123", OptionEntraTenantID: "tenant-b"},
		"no ids":         nil,
	} {
		if err := p.Check(adminSink(target, opts)); !errors.Is(err, ErrTargetNotAllowed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Main refuses to start with a wildcard on a multi-tenant vendor domain in
// the file (the chart refuses it at render), naming the entry; a Logs
// Ingestion host without ids, and fingerprints without the deployment key,
// are refused too.
func TestAllowedTargetsFileRefusals(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
		hasKey           bool
	}{
		{"splunk wildcard", `{"targets":[{"host":"*.splunkcloud.com"}]}`, "allowedTargets[0] (*.splunkcloud.com)", true},
		{"datadog wildcard", `{"targets":[{"host":"acme.example.com"},{"host":"*.datadoghq.com"}]}`, "allowedTargets[1] (*.datadoghq.com)", true},
		{"vendor subdomain wildcard", `{"targets":[{"host":"*.logs.datadoghq.eu"}]}`, "datadoghq.eu", true},
		{"vendor host without fingerprints", `{"targets":[{"host":"http-intake.logs.datadoghq.com"}]}`, "allowedTargets[0] (http-intake.logs.datadoghq.com): a host on the multi-tenant vendor domain datadoghq.com needs credentialFingerprints", true},
		{"bare vendor domain without fingerprints", `{"targets":[{"host":"splunkcloud.com"}]}`, "splunkcloud.com needs credentialFingerprints", true},
		{"logs ingestion without ids", `{"targets":[{"host":"x.westeurope-1.ingest.monitor.azure.com"}]}`, "dataCollectionRuleId and entraTenantId", true},
		{"bad fingerprint", `{"targets":[{"host":"intake.example.com","credentialFingerprints":["abc"]}]}`, "credentialFingerprints", true},
		{"fingerprint without the key", `{"targets":[{"host":"intake.example.com","credentialFingerprints":["k:` + strings.Repeat("a", 64) + `"]}]}`, "ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE", false},
		{"scheme in host", `{"targets":[{"host":"https://acme.example.com"}]}`, "host must be", true},
		{"unknown key", `{"targets":[{"host":"acme.example.com","apiKey":"x"}]}`, "expected JSON", true},
	} {
		path := filepath.Join(t.TempDir(), "allowed-targets.json")
		if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ConfigFromEnvWith(func(k string) (string, bool) {
			if k == EnvAllowedTargetsFile {
				return path, true
			}
			return "", false
		}, ConfigOptions{HasDigestKey: c.hasKey})
		if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal naming %q", c.name, err, c.want)
		}
	}
}

// A reader that needs only the sinks and the grace (step retention) leaves
// the allowlist unread, so an entry that pins fingerprints does not stop
// it for want of the deployment key; the boot reads it with the key.
func TestConfigSkipsTheAllowlistForASinksOnlyReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowed-targets.json")
	body := `{"targets":[{"host":"http-intake.logs.datadoghq.eu","credentialFingerprints":["k:` + strings.Repeat("a", 64) + `"]}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	lookup := func(k string) (string, bool) {
		if k == EnvAllowedTargetsFile {
			return path, true
		}
		return "", false
	}
	cfg, err := ConfigFromEnvWith(lookup, ConfigOptions{SkipAllowedTargets: true})
	if err != nil || len(cfg.AllowedTargets) != 0 {
		t.Fatalf("a sinks-only read: %v (targets %v)", err, cfg.AllowedTargets)
	}
	if cfg, err = ConfigFromEnvWith(lookup, ConfigOptions{HasDigestKey: true}); err != nil || len(cfg.AllowedTargets) != 1 {
		t.Fatalf("the boot read with the key: %v (targets %v)", err, cfg.AllowedTargets)
	}
}

// Every sink type dials through the guarded resolver: the stream dialer of
// a syslog sink refuses a private address the egress allowlist does not
// name, and dials one it names.
func TestGuardedDialerRefusesAPrivateAddress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	refusing, err := NewGuardedDialer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, addr := range []string{ln.Addr().String(), "10.1.2.3:6514", "169.254.169.254:6514"} {
		if _, err := refusing.DialContext(ctx, "tcp", addr); !errors.Is(err, egress.ErrDestinationRefused) {
			t.Errorf("a syslog dial to %s: %v, want a refusal", addr, err)
		}
	}
	naming, err := NewGuardedDialer([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := naming.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("a dial to a private address the allowlist names: %v", err)
	}
	_ = conn.Close()
}
