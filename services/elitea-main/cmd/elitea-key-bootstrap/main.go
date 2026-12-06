// elitea-key-bootstrap creates the Kubernetes Secrets that hold the security
// signal keys (ADR-0058 decision 7 "Key bootstrap", story E0.14b, issue
// #2638). The chart runs it as a pre-install and pre-upgrade hook (E0.14c,
// #2639); this binary has no chart of its own.
//
// WHY. A key generated in a Helm template would roll on every Argo CD sync and
// change every pseudonym and every dedup_key. So the chart renders no key
// material, and this tool creates each missing key once and never touches an
// existing one.
//
// WHAT IT DOES. For each key group it is given it GETs the group's Secret.
// When the Secret is absent it generates every key of the group and creates
// the Secret with one POST, so a group is created whole or not at all; a 409
// (a racing run created it first) counts as done. It never PUTs or PATCHes a
// Secret and never completes or overwrites a key inside one: a Secret that
// exists with a key missing or unreadable is left alone and reported by name
// (the loaders of internal/securitysignal/keys then report that key missing).
// A rerun changes nothing and exits 0.
//
// The groups:
//
//   - main: the deployment HMAC key, the checkpoint, epoch link and reference
//     signing key, and the gateway's signing public keys (taken from the
//     gateway Secret, so the two always belong together);
//   - gateway: the content digest key and the gateway signing private key;
//   - one sink group per named operator sink: its pseudonym key.
//
// Symmetric keys are 32 bytes from crypto/rand written in base64; key pairs
// are Ed25519 (PKCS#8 and PKIX PEM), in the JSON key file formats of
// internal/securitysignal/keys.
//
// It never prints key bytes: not in a log line, not in an error and not in
// -dry-run, which generates nothing and names the Secrets and keys it would
// create. It talks to the Kubernetes API with the pod's service account token
// over the in-cluster TLS endpoint (as elitea-keda-cleanup does) and needs get
// and create on secrets in its own namespace, nothing else.
//
// Configuration, as a flag or the environment variable beside it (a flag
// wins):
//
//	-namespace           ELITEA_KEY_BOOTSTRAP_NAMESPACE           default: the service account's namespace
//	-main-secret         ELITEA_KEY_BOOTSTRAP_MAIN_SECRET         the main group's Secret; empty: no main group
//	-gateway-secret      ELITEA_KEY_BOOTSTRAP_GATEWAY_SECRET      the gateway group's Secret; empty: no gateway group
//	-sink-names          ELITEA_KEY_BOOTSTRAP_SINK_NAMES          operator sinks, separated by commas
//	-sink-secret-prefix  ELITEA_KEY_BOOTSTRAP_SINK_SECRET_PREFIX  a sink's Secret is <prefix><sink name>
//	-dry-run             ELITEA_KEY_BOOTSTRAP_DRY_RUN             "true": report, create nothing
//	-on-api-failure      ELITEA_KEY_BOOTSTRAP_ON_API_FAILURE      abort (default) or continue
//
// Exit codes: 0 done (every group created or already there, including one
// reported incomplete), 1 a Kubernetes API failure, 2 a configuration error.
//
// With -on-api-failure continue a Kubernetes API failure is logged as an
// error and the tool exits 0, so a hook that runs it does not abort an
// upgrade that would otherwise serve (E0.14c, #2639): the services start
// without the keys that were not created, and the loaders report them
// missing (posture, the key state metric). Only exit 1 changes; a
// configuration error still exits 2.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
)

const serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// The environment variables, one per flag.
const (
	namespaceEnv        = "ELITEA_KEY_BOOTSTRAP_NAMESPACE"
	mainSecretEnv       = "ELITEA_KEY_BOOTSTRAP_MAIN_SECRET"
	gatewaySecretEnv    = "ELITEA_KEY_BOOTSTRAP_GATEWAY_SECRET"
	sinkNamesEnv        = "ELITEA_KEY_BOOTSTRAP_SINK_NAMES"
	sinkSecretPrefixEnv = "ELITEA_KEY_BOOTSTRAP_SINK_SECRET_PREFIX"
	dryRunEnv           = "ELITEA_KEY_BOOTSTRAP_DRY_RUN"
	onAPIFailureEnv     = "ELITEA_KEY_BOOTSTRAP_ON_API_FAILURE"
)

// The values of -on-api-failure.
const (
	onAPIFailureAbort    = "abort"
	onAPIFailureContinue = "continue"
)

func main() {
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(os.Stdout, nil), nil))
	os.Exit(runMain(context.Background(), os.Args[1:], os.LookupEnv, serviceAccountDir, logger))
}

// runMain is main without the process: it returns the exit code.
func runMain(ctx context.Context, args []string, lookup func(string) (string, bool), saDir string, logger *slog.Logger) int {
	cfg, err := parseConfig(args, lookup, func() (string, error) { return readNamespace(saDir) })
	if err != nil {
		logger.Error("elitea-key-bootstrap: configuration", "error", err)
		return 2
	}
	api, err := inCluster(lookup, saDir)
	if err != nil {
		logger.Error("elitea-key-bootstrap: the Kubernetes API", "error", err)
		return cfg.apiFailureExit(logger)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	b := &bootstrapper{api: api, cfg: cfg, logger: logger, keys: newGenerator(nil, nil)}
	if _, err := b.run(ctx); err != nil {
		logger.Error("elitea-key-bootstrap failed", "error", err)
		return cfg.apiFailureExit(logger)
	}
	return 0
}

// apiFailureExit is the exit code of a Kubernetes API failure: 1, or 0 with
// -on-api-failure continue (after a line that says the keys not created
// stay missing).
func (c config) apiFailureExit(logger *slog.Logger) int {
	if !c.continueOnAPIFailure {
		return 1
	}
	logger.Error("elitea-key-bootstrap: continuing after a Kubernetes API failure (" + onAPIFailureEnv + "=continue); " +
		"the keys it did not create stay missing and the services report them missing until a later run creates them")
	return 0
}

type config struct {
	namespace        string
	mainSecret       string
	gatewaySecret    string
	sinkNames        []string
	sinkSecretPrefix string
	dryRun           bool
	// continueOnAPIFailure exits 0 on a Kubernetes API failure.
	continueOnAPIFailure bool
}

// parseConfig reads the flags, falling back to the environment, and checks
// every name. namespace is read only when neither names one.
func parseConfig(args []string, lookup func(string) (string, bool), namespace func() (string, error)) (config, error) {
	env := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	fs := flag.NewFlagSet("elitea-key-bootstrap", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ns := fs.String("namespace", env(namespaceEnv), "the namespace of the Secrets")
	mainSecret := fs.String("main-secret", env(mainSecretEnv), "the main group's Secret")
	gatewaySecret := fs.String("gateway-secret", env(gatewaySecretEnv), "the gateway group's Secret")
	sinkNames := fs.String("sink-names", env(sinkNamesEnv), "operator sinks, separated by commas")
	sinkPrefix := fs.String("sink-secret-prefix", env(sinkSecretPrefixEnv), "a sink's Secret is <prefix><sink name>")
	dryRun := fs.Bool("dry-run", false, "report what would be created; create nothing")
	onAPIFailure := fs.String("on-api-failure", env(onAPIFailureEnv), "abort (exit 1) or continue (exit 0) on a Kubernetes API failure")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	// The environment is read only when the flag is not given: a flag wins,
	// even over an environment value that does not parse.
	dryRunFlag := false
	fs.Visit(func(f *flag.Flag) { dryRunFlag = dryRunFlag || f.Name == "dry-run" })
	if raw := env(dryRunEnv); !dryRunFlag && raw != "" {
		switch strings.ToLower(raw) {
		case "true", "1", "yes":
			*dryRun = true
		case "false", "0", "no":
		default:
			return config{}, fmt.Errorf("%s must be true or false", dryRunEnv)
		}
	}
	switch strings.ToLower(strings.TrimSpace(*onAPIFailure)) {
	case "", onAPIFailureAbort:
	case onAPIFailureContinue:
	default:
		return config{}, fmt.Errorf("%s must be abort or continue", onAPIFailureEnv)
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg := config{
		namespace:        strings.TrimSpace(*ns),
		mainSecret:       strings.TrimSpace(*mainSecret),
		gatewaySecret:    strings.TrimSpace(*gatewaySecret),
		sinkSecretPrefix: strings.TrimSpace(*sinkPrefix),
		dryRun:           *dryRun,

		continueOnAPIFailure: strings.EqualFold(strings.TrimSpace(*onAPIFailure), onAPIFailureContinue),
	}
	if cfg.namespace == "" {
		n, err := namespace()
		if err != nil {
			return config{}, fmt.Errorf("no namespace: set %s or run in a pod: %w", namespaceEnv, err)
		}
		cfg.namespace = n
	}
	if !dnsLabel.MatchString(cfg.namespace) {
		return config{}, fmt.Errorf("the namespace %q is not a Kubernetes namespace name", cfg.namespace)
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(*sinkNames, ",") {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		// The rule of internal/securitysignal/keys: a sink name is a DNS
		// label, so its key file name and its Secret name are safe.
		if !dnsLabel.MatchString(name) {
			return config{}, fmt.Errorf("the sink name %q is not a DNS label", name)
		}
		seen[name] = true
		cfg.sinkNames = append(cfg.sinkNames, name)
	}
	if len(cfg.sinkNames) > 0 && cfg.sinkSecretPrefix == "" {
		return config{}, fmt.Errorf("%s is required with %s: a sink's Secret is <prefix><sink name>", sinkSecretPrefixEnv, sinkNamesEnv)
	}
	names := map[string]string{}
	for _, s := range cfg.secrets() {
		if !secretName(s.name) {
			return config{}, fmt.Errorf("the Secret name %q of the %s group is not a Kubernetes object name", s.name, s.group)
		}
		if other, dup := names[s.name]; dup {
			return config{}, fmt.Errorf("the %s and %s groups name the same Secret %q", other, s.group, s.name)
		}
		names[s.name] = s.group
	}
	if len(names) == 0 {
		return config{}, fmt.Errorf("no key group: set %s, %s or %s", mainSecretEnv, gatewaySecretEnv, sinkNamesEnv)
	}
	return cfg, nil
}

type namedSecret struct{ group, name string }

// secrets lists the configured groups' Secrets.
func (c config) secrets() []namedSecret {
	var out []namedSecret
	if c.gatewaySecret != "" {
		out = append(out, namedSecret{groupGateway, c.gatewaySecret})
	}
	if c.mainSecret != "" {
		out = append(out, namedSecret{groupMain, c.mainSecret})
	}
	for _, sink := range c.sinkNames {
		out = append(out, namedSecret{sinkGroup(sink), c.sinkSecretPrefix + sink})
	}
	return out
}

func readNamespace(dir string) (string, error) {
	raw, err := os.ReadFile(dir + "/namespace")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}
