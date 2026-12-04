package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// The groups. A sink's group is "sink:<name>".
const (
	groupMain    = "main"
	groupGateway = "gateway"
)

func sinkGroup(name string) string { return "sink:" + name }

// The data keys of the Secrets: each is the file name the chart mounts
// (E0.14c, #2639) and points the matching environment variable at.
const (
	// Main Secret: ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE.
	mainHMACKey = "hmac-key.json"
	// Main Secret: ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE.
	mainSigningKey = "signing-key.json"
	// Main Secret: ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE.
	mainGatewayPublicKeys = "gateway-public-keys.json"
	// Gateway Secret: ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE.
	gatewayContentDigestKey = "content-digest-key.json"
	// Gateway Secret: ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE.
	gatewaySigningKey = "signing-key.json"
)

// sinkKey is the data key of a sink's Secret: <sink name>.json, the file
// name ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR expects, so the sink Secrets can
// be projected into one directory without renaming.
func sinkKey(name string) string { return name + ".json" }

// keySpec is one key of a group and the format the loaders read it in.
type keySpec struct {
	name   string
	format keys.Format
}

// Outcomes of a group.
const (
	outcomeCreated       = "created"
	outcomeExists        = "exists"
	outcomeAlreadyExists = "already exists"
	outcomeWouldCreate   = "would create"
)

// result is what happened to one group.
type result struct {
	group   string
	secret  string
	outcome string
	// problems names each key of an existing Secret that is missing or
	// unreadable; the Secret is left unchanged.
	problems []string
}

type bootstrapper struct {
	api    secretsAPI
	cfg    config
	logger *slog.Logger
	keys   *generator
}

// run ensures every configured group. The gateway group goes first: the main
// group's gateway public keys are derived from the gateway Secret as it is
// after that step, whoever created it.
func (b *bootstrapper) run(ctx context.Context) ([]result, error) {
	var results []result
	var gatewayData map[string][]byte
	if b.cfg.gatewaySecret != "" {
		spec := []keySpec{{gatewayContentDigestKey, keys.FormatSymmetric}, {gatewaySigningKey, keys.FormatEd25519Private}}
		r, data, err := b.ensure(ctx, groupGateway, b.cfg.gatewaySecret, spec, b.generateGateway, nil, nil)
		if err != nil {
			return results, err
		}
		results = append(results, r)
		gatewayData = data
	}
	if b.cfg.mainSecret != "" {
		spec := []keySpec{{mainHMACKey, keys.FormatSymmetric}, {mainSigningKey, keys.FormatEd25519Private}}
		if b.cfg.gatewaySecret != "" {
			spec = append(spec, keySpec{mainGatewayPublicKeys, keys.FormatEd25519Public})
		}
		var verify func(map[string][]byte) []string
		if b.cfg.gatewaySecret != "" {
			verify = func(data map[string][]byte) []string {
				if gatewayData == nil || matchesGateway(data[mainGatewayPublicKeys], gatewayData[gatewaySigningKey]) {
					return nil
				}
				return []string{mainGatewayPublicKeys + ": does not hold the public key of the gateway signing key, so signals the gateway signs will not verify"}
			}
		}
		// A dry run reports what a real run would leave out: the gateway public
		// keys when the existing gateway Secret holds no readable signing key.
		plan := func() []string {
			if b.cfg.gatewaySecret == "" || gatewayData == nil {
				return nil
			}
			if _, err := publicFromPrivate(gatewayData[gatewaySigningKey]); err != nil {
				return []string{mainGatewayPublicKeys + ": would be left out, because the gateway Secret holds no readable signing key"}
			}
			return nil
		}
		r, _, err := b.ensure(ctx, groupMain, b.cfg.mainSecret, spec, func() (map[string][]byte, error) {
			return b.generateMain(gatewayData)
		}, verify, plan)
		if err != nil {
			return results, err
		}
		results = append(results, r)
	}
	for _, sink := range b.cfg.sinkNames {
		spec := []keySpec{{sinkKey(sink), keys.FormatSymmetric}}
		r, _, err := b.ensure(ctx, sinkGroup(sink), b.cfg.sinkSecretPrefix+sink, spec, func() (map[string][]byte, error) {
			file, err := b.keys.symmetric()
			if err != nil {
				return nil, err
			}
			return map[string][]byte{sinkKey(sink): file}, nil
		}, nil, nil)
		if err != nil {
			return results, err
		}
		results = append(results, r)
	}
	return results, nil
}

// ensure makes sure one group's Secret exists. It returns the Secret's data as
// it is now (nil in a dry run that would create it). It never updates a
// Secret. verify, when set, adds problems that span keys (the main Secret's
// gateway public keys against the gateway Secret). plan, when set, gives a
// dry run's problems with the Secret it would create.
func (b *bootstrapper) ensure(ctx context.Context, group, name string, spec []keySpec, generate func() (map[string][]byte, error), verify func(map[string][]byte) []string, plan func() []string) (result, map[string][]byte, error) {
	inspect := func(data map[string][]byte) []string {
		problems := check(data, spec)
		if verify != nil {
			problems = append(problems, verify(data)...)
		}
		return problems
	}
	r := result{group: group, secret: name}
	names := specNames(spec)
	existing, err := b.api.get(ctx, b.cfg.namespace, name)
	switch {
	case err == nil:
		r.outcome = outcomeExists
		r.problems = inspect(existing.Data)
		b.report(r, names)
		return r, existing.Data, nil
	case !errors.Is(err, errNotFound):
		return r, nil, fmt.Errorf("read the Secret %s of the %s group: %w", name, group, err)
	}
	if b.cfg.dryRun {
		r.outcome = outcomeWouldCreate
		if plan != nil {
			r.problems = plan()
		}
		b.report(r, names)
		return r, nil, nil
	}
	// Generate first: a failed POST leaves nothing behind, and the one POST
	// carries every key of the group.
	data, err := generate()
	if err != nil {
		return r, nil, fmt.Errorf("generate the keys of the %s group: %w", group, err)
	}
	err = b.api.create(ctx, &secret{
		APIVersion: "v1",
		Kind:       "Secret",
		Metadata: secretMeta{
			Name:        name,
			Namespace:   b.cfg.namespace,
			Labels:      secretLabels,
			Annotations: map[string]string{secretAnnotation: secretAnnotationValue},
		},
		Type: "Opaque",
		Data: data,
	})
	switch {
	case err == nil:
		r.outcome = outcomeCreated
		r.problems = inspect(data)
		b.report(r, specNames(present(spec, data)))
		return r, data, nil
	case !errors.Is(err, errAlreadyExists):
		return r, nil, fmt.Errorf("create the Secret %s of the %s group: %w", name, group, err)
	}
	// A racing run created it between the GET and the POST: its keys win, and
	// ours are dropped unseen.
	existing, err = b.api.get(ctx, b.cfg.namespace, name)
	if err != nil {
		return r, nil, fmt.Errorf("read the Secret %s of the %s group after a racing create: %w", name, group, err)
	}
	r.outcome = outcomeAlreadyExists
	r.problems = inspect(existing.Data)
	b.report(r, names)
	return r, existing.Data, nil
}

func specNames(spec []keySpec) []string {
	out := make([]string, len(spec))
	for n, k := range spec {
		out[n] = k.name
	}
	return out
}

func present(spec []keySpec, data map[string][]byte) []keySpec {
	var out []keySpec
	for _, k := range spec {
		if _, ok := data[k.name]; ok {
			out = append(out, k)
		}
	}
	return out
}

// report logs a group's outcome with Secret and key names only.
func (b *bootstrapper) report(r result, keyNames []string) {
	attrs := []any{"group", r.group, "secret", r.secret, "namespace", b.cfg.namespace, "outcome", r.outcome, "keys", keyNames}
	switch {
	case len(r.problems) > 0 && r.outcome == outcomeWouldCreate:
		b.logger.Warn("dry run: the Secret would be created with keys left out; this tool never completes a Secret later",
			append(attrs, "problems", r.problems)...)
	case len(r.problems) > 0:
		b.logger.Warn("the Secret has keys missing or unreadable; this tool never completes or changes a Secret, and the services report those keys missing",
			append(attrs, "problems", r.problems)...)
	case r.outcome == outcomeWouldCreate:
		b.logger.Info("dry run: the Secret would be created", attrs...)
	case r.outcome == outcomeCreated:
		b.logger.Info("the Secret is created", attrs...)
	case r.outcome == outcomeAlreadyExists:
		b.logger.Info("the Secret already exists: a racing run created it", attrs...)
	default:
		b.logger.Info("the Secret already exists; nothing to do", attrs...)
	}
}

// check names each key of spec that data lacks or that its loader refuses.
func check(data map[string][]byte, spec []keySpec) []string {
	var problems []string
	for _, k := range spec {
		raw, ok := data[k.name]
		if !ok {
			problems = append(problems, k.name+": missing")
			continue
		}
		if parseErr(k.format, raw) != nil {
			problems = append(problems, k.name+": unreadable")
		}
	}
	return problems
}

func parseErr(format keys.Format, raw []byte) error {
	var err error
	switch format {
	case keys.FormatSymmetric:
		_, err = keys.ParseSymmetric(raw)
	case keys.FormatEd25519Private:
		_, err = keys.ParsePrivate(raw)
	case keys.FormatEd25519Public:
		_, err = keys.ParsePublic(raw)
	default:
		err = fmt.Errorf("unknown format %q", format)
	}
	return err
}

func (b *bootstrapper) generateGateway() (map[string][]byte, error) {
	digest, err := b.keys.symmetric()
	if err != nil {
		return nil, err
	}
	private, _, err := b.keys.ed25519Pair()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{gatewayContentDigestKey: digest, gatewaySigningKey: private}, nil
}

// generateMain makes the main group's keys. The gateway public keys are
// derived from the gateway Secret's signing key when the gateway group is
// configured; when that key is missing or unreadable the file is left out
// (the main Secret is then reported incomplete, never filled later).
func (b *bootstrapper) generateMain(gatewayData map[string][]byte) (map[string][]byte, error) {
	hmac, err := b.keys.symmetric()
	if err != nil {
		return nil, err
	}
	private, _, err := b.keys.ed25519Pair()
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{mainHMACKey: hmac, mainSigningKey: private}
	if b.cfg.gatewaySecret != "" {
		if public, err := publicFromPrivate(gatewayData[gatewaySigningKey]); err == nil {
			out[mainGatewayPublicKeys] = public
		} else {
			b.logger.Warn("the gateway Secret holds no readable signing key, so the main Secret is created without the gateway public keys",
				"main_secret", b.cfg.mainSecret, "gateway_secret", b.cfg.gatewaySecret)
		}
	}
	return out, nil
}

// generator makes key files in the formats of internal/securitysignal/keys.
type generator struct {
	rand io.Reader
	now  func() time.Time
}

func newGenerator(r io.Reader, now func() time.Time) *generator {
	if r == nil {
		r = rand.Reader
	}
	if now == nil {
		now = time.Now
	}
	return &generator{rand: r, now: now}
}

// fileKey is one key of a key file, fields in the documented order.
type fileKey struct {
	ID         string `json:"id"`
	Secret     string `json:"secret,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	PublicKey  string `json:"public_key,omitempty"`
	Created    string `json:"created"`
}

func encodeFile(list ...fileKey) ([]byte, error) {
	return json.Marshal(struct {
		Keys []fileKey `json:"keys"`
	}{list})
}

// keyID is <year>-<month>-<8 hex>: the month a reader can see, the random
// part so two keys made in one month differ.
func (g *generator) keyID(now time.Time) (string, error) {
	var b [4]byte
	if _, err := io.ReadFull(g.rand, b[:]); err != nil {
		return "", errors.New("read random bytes for a key id")
	}
	return now.UTC().Format("2006-01") + "-" + hex.EncodeToString(b[:]), nil
}

// symmetric is a key file of one 32-byte random secret, written in base64.
func (g *generator) symmetric() ([]byte, error) {
	now := g.now()
	id, err := g.keyID(now)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := io.ReadFull(g.rand, raw); err != nil {
		return nil, errors.New("read random bytes for a secret")
	}
	return encodeFile(fileKey{ID: id, Secret: base64.StdEncoding.EncodeToString(raw), Created: now.UTC().Format(time.RFC3339)})
}

// ed25519Pair is a private key file and the matching public key file.
func (g *generator) ed25519Pair() (private, public []byte, err error) {
	now := g.now()
	id, err := g.keyID(now)
	if err != nil {
		return nil, nil, err
	}
	pub, priv, err := ed25519.GenerateKey(g.rand)
	if err != nil {
		return nil, nil, errors.New("generate an Ed25519 key")
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, errors.New("encode an Ed25519 private key")
	}
	created := now.UTC().Format(time.RFC3339)
	private, err = encodeFile(fileKey{ID: id, PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), Created: created})
	if err != nil {
		return nil, nil, err
	}
	public, err = publicFile([]keys.PublicKey{{ID: id, Key: pub, Created: now}})
	return private, public, err
}

// publicFromPrivate is the public key file of every key in a private key
// file, with the same ids and created times.
func publicFromPrivate(raw []byte) ([]byte, error) {
	if raw == nil {
		return nil, errors.New("no private key file")
	}
	private, err := keys.ParsePrivate(raw)
	if err != nil {
		return nil, err
	}
	list := make([]keys.PublicKey, len(private))
	for n, k := range private {
		pub, _ := k.Key.Public().(ed25519.PublicKey)
		list[n] = keys.PublicKey{ID: k.ID, Key: pub, Created: k.Created}
	}
	return publicFile(list)
}

func publicFile(list []keys.PublicKey) ([]byte, error) {
	out := make([]fileKey, len(list))
	for n, k := range list {
		der, err := x509.MarshalPKIXPublicKey(k.Key)
		if err != nil {
			return nil, errors.New("encode an Ed25519 public key")
		}
		out[n] = fileKey{ID: k.ID, PublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), Created: k.Created.UTC().Format(time.RFC3339)}
	}
	return encodeFile(out...)
}

// matchesGateway: every key of the gateway's private key file has its public
// key, under its id, in the main Secret's public key file. Extra public keys
// (one being retired) are fine.
func matchesGateway(publicRaw, privateRaw []byte) bool {
	private, err := keys.ParsePrivate(privateRaw)
	if err != nil {
		// An unreadable gateway key is reported on the gateway group.
		return true
	}
	public, err := keys.ParsePublic(publicRaw)
	if err != nil {
		// Missing or unreadable: reported by check on the main group.
		return true
	}
	for _, k := range private {
		want, _ := k.Key.Public().(ed25519.PublicKey)
		found := false
		for _, p := range public {
			if p.ID == k.ID && bytes.Equal(p.Key, want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
