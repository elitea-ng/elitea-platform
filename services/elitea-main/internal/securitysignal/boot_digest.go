package securitysignal

// The start-up configuration digest (ADR-0058 decision 8 "Chart values are
// not database writes", story E0.15b, issue 2641).
//
// A chart value is not a database write, so changing one produces no
// config.changed event, yet it can switch detection or a sink off. At
// start-up Main fingerprints the effective configuration of the ADR (the
// variables cmd/elitea-main lists: every ELITEA_SECURITY_SIGNALS_* one and
// the ELITEA_AUDIT_EXPORT_* ones that change what leaves) and
// compares the result with the one the last boot stored in
// centry.platform_config (section security_signals_boot, key config_digest):
//
//   - nothing stored (the first boot, or the first after the upgrade): the
//     digest is stored and nothing is raised, except store_disabled when the
//     store switch is already off;
//   - the same digest: nothing;
//   - a difference: platform.control_disabled with the change
//     helm_value_changed naming the changed main.securitySignals variables,
//     platform.sink_changed naming the changed ELITEA_AUDIT_EXPORT_*
//     variables of the two environment sinks, platform.control_disabled with
//     store_disabled when the store switch went off, and
//     platform.control_disabled with hmac_key_rotated when the id of the
//     deployment HMAC key changed (once per change).
//
// The store switch is applied since #3317. A digest stored before that
// (StoreSwitchApplied false) with the switch already off saw no change,
// though the switch now drops signals it used to keep: the first boot that
// applies it raises store_disabled once, even with an unchanged digest, so
// a switch-off always has its floor-type signal.
//
// Only one replica raises: the new digest is stored with one compare-and-swap
// statement (UPDATE ... WHERE value = the value read) in the transaction that
// ingests the signals, so of several replicas booting the same change at once
// one swaps and raises and the others swap nothing. Two replicas that boot
// with different values (a rolling upgrade from old to new pods) swap the
// digest back and forth and raise on each swap; the runbook says so.
//
// What is stored is fingerprints, never a value. A plain variable enters as
// SHA-256 over its name and value. A secret-valued variable (the content of
// a mounted key, header or key directory) enters as HMAC under the
// deployment HMAC key, so a guessable secret is not exposed by a plain hash;
// without that key it enters as present or absent only, and a change of
// presence is raised with the label fingerprint:unavailable. The path of such
// a variable is a plain variable of its own. The deployment HMAC key file's
// content is covered by its key id, not fingerprinted with itself.
//
// A failed ingest rolls the swap back, so the change is raised at a later
// boot instead of being lost (with the deployment key missing every signal is
// refused: posture and the key state metric name the key).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The platform configuration row of the last boot's digest.
const (
	BootDigestSection = "security_signals_boot"
	BootDigestKey     = "config_digest"
)

// SinkVariablePrefix marks the variables of the two environment sinks
// (main.auditExport and the ELITEA_AUDIT_EXPORT_* entries of main.env).
const SinkVariablePrefix = "ELITEA_AUDIT_EXPORT_"

// BootVariableKind says how a variable enters the digest.
type BootVariableKind int

const (
	// BootValue: the value itself is the configuration.
	BootValue BootVariableKind = iota
	// BootSecretFile: the value is the path of a mounted secret file; the
	// path is a plain value and the file's content a secret.
	BootSecretFile
	// BootSecretDir: the value is a directory of mounted secret files; the
	// path is a plain value and every regular file in it (name and content)
	// a secret.
	BootSecretDir
	// BootSinksFile: the value is the operator sinks file of the audit
	// export (ELITEA_AUDIT_EXPORT_SINKS_FILE, ADR-0058 E4.1a/E4.1b). Its
	// whole content is a secret as for BootSecretFile, and each entry
	// enters on its own, under <name>#sink:<sink name>, as a keyed
	// fingerprint of the entry and of the content of the secret files it
	// names (in its secretsDir): a changed entry is named by its sink, never
	// by a value.
	BootSinksFile
)

// SinkKeySegment is the part of a digest key that names one operator sink.
const SinkKeySegment = "#sink:"

// BootVariable is one variable the digest covers.
type BootVariable struct {
	Name string
	Kind BootVariableKind
}

// BootDigestConfig configures CheckBootDigest.
type BootDigestConfig struct {
	Variables []BootVariable
	// Lookup reads the environment; nil reads nothing.
	Lookup func(string) (string, bool)
	// ReadFile reads a secret file; nil reads the file system, at most
	// maxBootSecretBytes.
	ReadFile func(path string) ([]byte, error)
	// ReadDir lists a secret directory's regular files by name; nil reads
	// the file system.
	ReadDir func(path string) ([]string, error)
	// Now is the signal time; nil means time.Now.
	Now func() time.Time
}

// BootDigestResult says what a check did.
type BootDigestResult struct {
	// FirstBoot: nothing was stored, and this boot stored the digest.
	FirstBoot bool
	// Swapped: this replica stored a changed digest (and raised).
	Swapped bool
	// ControlKeys and SinkKeys name the changed variables (the content of a
	// secret variable as <name>#content).
	ControlKeys []string
	SinkKeys    []string
	// HMACKeyRotated: the deployment HMAC key id changed.
	HMACKeyRotated bool
	// StoreDisabled: the store switch went from on to off, or is off at the
	// first boot or the first boot that applies it (#3317).
	StoreDisabled bool
	// Raised counts the signals stored (a duplicate event id is not counted).
	Raised int
	// Deferred: the deployment key could not be read while the stored digest
	// was keyed, so nothing was compared or stored; the next start with the
	// key compares against the last keyed digest, so no change is lost.
	Deferred bool

	// controlBlind and sinkBlind: a secret of that plane was compared as
	// present or absent only.
	controlBlind, sinkBlind bool
}

// The labels of a start-up digest signal.
const (
	// LabelKey names a changed variable.
	LabelKey = "key:"
	// LabelKeysMore counts the changed variables past the label bound.
	LabelKeysMore = "keys_more:"
	// LabelFingerprintUnavailable says a secret was compared as present or
	// absent only, because the deployment HMAC key was not held.
	LabelFingerprintUnavailable = "fingerprint:unavailable"
)

// maxBootKeyLabels bounds the key labels of one signal next to the change
// label, the count label and the fingerprint label (maxLabels is 16).
const maxBootKeyLabels = 12

// maxBootSecretBytes bounds one secret file read for its fingerprint.
const maxBootSecretBytes = 1 << 20

// bootDigestDoc is the stored value.
type bootDigestDoc struct {
	Version   int               `json:"version"`
	Digest    string            `json:"digest"`
	HMACKeyID string            `json:"hmac_key_id"`
	Keys      map[string]string `json:"keys"`
	// Generation counts the stored changes; it seeds the event ids, so a
	// value changed back and forth is a new change every time.
	Generation int64 `json:"generation"`
	// StoreSwitchApplied: the digest was stored by a release that applies
	// the store switch (#3317). Not part of Digest.
	StoreSwitchApplied bool `json:"store_switch_applied,omitempty"`
}

const bootDigestVersion = 1

// Fingerprint forms of a secret's content.
const (
	contentSuffix     = "#content"
	contentPresent    = "present"
	contentAbsent     = "absent"
	keyedContentLabel = "elitea.boot.secret.v1"
	plainValueLabel   = "elitea.boot.value.v1"
)

var bootDigestNamespace = uuid.MustParse("2b7d4e61-0c9f-5a3b-8d12-7e4f6a9c0b35")

// storeSwitchOff is the store switch value that turns the store off.
const storeSwitchOff = "false"

// CheckBootDigest compares the effective configuration with the last
// boot's and raises what changed, through this ingester, in the transaction
// that stores the new digest.
func (i *Ingester) CheckBootDigest(ctx context.Context, db TxBeginner, cfg BootDigestConfig) (BootDigestResult, error) {
	if db == nil {
		return BootDigestResult{}, errors.New("start-up digest: no database")
	}
	now := time.Now
	if cfg.Now != nil {
		now = cfg.Now
	}
	current := i.bootFingerprints(cfg)
	encoded, err := json.Marshal(current)
	if err != nil {
		return BootDigestResult{}, fmt.Errorf("start-up digest: encode: %w", err)
	}
	var res BootDigestResult
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		res = BootDigestResult{}
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT value FROM centry.platform_config WHERE section = $1 AND key = $2`,
			BootDigestSection, BootDigestKey).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			tag, err := tx.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::text::jsonb, now() AT TIME ZONE 'UTC', 'elitea-main')
ON CONFLICT (section, key) DO NOTHING`, BootDigestSection, BootDigestKey, string(encoded))
			if err != nil || tag.RowsAffected() != 1 {
				return err
			}
			res.FirstBoot = true
			if !storeIsOff(current) {
				return nil
			}
			// An install that starts with the store off: the switch-off
			// still gets its floor-type signal.
			res.StoreDisabled = true
			return i.raiseBootSignals(ctx, tx, &res, "first\x00"+current.Digest, now())
		}
		if err != nil {
			return fmt.Errorf("read the last digest: %w", err)
		}
		var stored bootDigestDoc
		readable := json.Unmarshal(raw, &stored) == nil && stored.Version == bootDigestVersion
		// An unchanged digest raises nothing, unless it was stored before
		// the store switch was applied and the switch is off.
		if readable && stored.Digest == current.Digest && (stored.StoreSwitchApplied || !storeIsOff(current)) {
			return nil
		}
		if readable && stored.HMACKeyID != "" && current.HMACKeyID == "" {
			// Without the key, secrets compare by presence only: storing
			// that as the baseline would hide a secret or key replaced
			// meanwhile. The missing key shows on posture and its metric.
			res.Deferred = true
			return nil
		}
		if readable {
			current.Generation = stored.Generation + 1
		}
		next, err := json.Marshal(current)
		if err != nil {
			return fmt.Errorf("encode the digest: %w", err)
		}
		tag, err := tx.Exec(ctx, `
UPDATE centry.platform_config
   SET value = $3::text::jsonb, updated_at = now() AT TIME ZONE 'UTC', updated_by = 'elitea-main'
 WHERE section = $1 AND key = $2 AND value = $4::text::jsonb`,
			BootDigestSection, BootDigestKey, string(next), string(raw))
		if err != nil {
			return fmt.Errorf("store the digest: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil // another replica swapped first and raised
		}
		res.Swapped = true
		if !readable {
			// A digest this release cannot read is replaced without a
			// signal: nothing can be named.
			i.logger.WarnContext(ctx, "security signal start-up digest of an unknown form replaced; nothing compared")
			return nil
		}
		compareBootDigests(stored, current, &res)
		// The id seed holds the generation and both digests: a value turned
		// off, back on and off again is a new change each time, never a
		// duplicate; two replicas swapping the same generation race on the
		// update above, and only one raises.
		seed := strconv.FormatInt(current.Generation, 10) + "\x00" + stored.Digest + "\x00" + current.Digest
		return i.raiseBootSignals(ctx, tx, &res, seed, now())
	})
	if err != nil {
		return BootDigestResult{}, fmt.Errorf("start-up digest: %w", err)
	}
	return res, nil
}

// raiseBootSignals ingests the signals of res in tx, counting the new ones.
func (i *Ingester) raiseBootSignals(ctx context.Context, tx pgx.Tx, res *BootDigestResult, seed string, at time.Time) error {
	for _, in := range bootSignals(*res, seed, at) {
		_, outcome, err := i.IngestWithOutcome(ctx, tx, in)
		if err != nil {
			return fmt.Errorf("raise %s: %w", in.Type, err)
		}
		if !outcome.Duplicate {
			res.Raised++
		}
	}
	return nil
}

// storeIsOff reports whether doc holds the store switch turned off.
func storeIsOff(doc bootDigestDoc) bool {
	return doc.Keys[EnabledEnv] == plainFingerprint(EnabledEnv, storeSwitchOff)
}

// bootFingerprints fingerprints the effective configuration.
func (i *Ingester) bootFingerprints(cfg BootDigestConfig) bootDigestDoc {
	lookup := cfg.Lookup
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	readFile := cfg.ReadFile
	if readFile == nil {
		readFile = readBootSecret
	}
	readDir := cfg.ReadDir
	if readDir == nil {
		readDir = listBootSecretDir
	}
	key, keyErr := currentDigestKey(i.keys)
	doc := bootDigestDoc{Version: bootDigestVersion, Keys: map[string]string{}, StoreSwitchApplied: true}
	if keyErr == nil {
		doc.HMACKeyID = key.ID
	}
	secret := func(name string, parts ...[]byte) string {
		if keyErr != nil {
			return contentPresent
		}
		fields := []string{name}
		for _, p := range parts {
			fields = append(fields, string(p))
		}
		return "k:" + keyedValue(key, keyedContentLabel, fields...)
	}
	for _, v := range cfg.Variables {
		raw, _ := lookup(v.Name)
		value := strings.TrimSpace(raw)
		if value == "" {
			continue // unset and empty are the default
		}
		doc.Keys[v.Name] = plainFingerprint(v.Name, value)
		switch v.Kind {
		case BootSecretFile:
			content, err := readFile(value)
			if err != nil {
				doc.Keys[v.Name+contentSuffix] = contentAbsent
				continue
			}
			doc.Keys[v.Name+contentSuffix] = secret(v.Name, content)
		case BootSinksFile:
			content, err := readFile(value)
			if err != nil {
				doc.Keys[v.Name+contentSuffix] = contentAbsent
				continue
			}
			doc.Keys[v.Name+contentSuffix] = secret(v.Name, content)
			for name, parts := range sinkEntries(content, readFile) {
				doc.Keys[v.Name+SinkKeySegment+name] = secret(v.Name+SinkKeySegment+name, parts...)
			}
		case BootSecretDir:
			names, err := readDir(value)
			if err != nil || len(names) == 0 {
				doc.Keys[v.Name+contentSuffix] = contentAbsent
				continue
			}
			sort.Strings(names)
			var parts [][]byte
			for _, n := range names {
				content, err := readFile(filepath.Join(value, n))
				if err != nil {
					content = []byte(contentAbsent)
				}
				parts = append(parts, []byte(n), content)
			}
			doc.Keys[v.Name+contentSuffix] = secret(v.Name, parts...)
		}
	}
	doc.Digest = digestOf(doc)
	return doc
}

// sinkEntries reads an operator sinks file loosely (Main validates it
// before the digest is taken): each entry by name, as its canonical JSON
// and the content of each secret file it names. An entry without a name,
// or a file that does not parse, gives nothing (the whole content still
// enters).
func sinkEntries(raw []byte, readFile func(string) ([]byte, error)) map[string][][]byte {
	var doc struct {
		SecretsDir string           `json:"secretsDir"`
		Sinks      []map[string]any `json:"sinks"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := map[string][][]byte{}
	for _, entry := range doc.Sinks {
		name, _ := entry["name"].(string)
		if _, ok := Name(name); !ok || len(name) > 64 {
			continue
		}
		canonical, err := json.Marshal(entry) // map keys are sorted
		if err != nil {
			continue
		}
		parts := [][]byte{canonical}
		files := map[string]bool{}
		for _, key := range []string{"keysFile", "headersFile"} {
			if f, ok := entry[key].(string); ok && f != "" {
				files[f] = true
			}
		}
		if options, ok := entry["options"].(map[string]any); ok {
			for _, key := range []string{"keysFile", "headersFile"} {
				if f, ok := options[key].(string); ok && f != "" {
					files[f] = true
				}
			}
		}
		names := make([]string, 0, len(files))
		for f := range files {
			names = append(names, f)
		}
		sort.Strings(names)
		for _, f := range names {
			if doc.SecretsDir == "" || filepath.Base(f) != f {
				continue
			}
			content, err := readFile(filepath.Join(doc.SecretsDir, f))
			if err != nil {
				content = []byte(contentAbsent)
			}
			parts = append(parts, []byte(f), content)
		}
		out[name] = parts
	}
	return out
}

// plainFingerprint is "v:<hex SHA-256(label, name, value)>".
func plainFingerprint(name, value string) string {
	h := sha256.New()
	writeBootField(h, plainValueLabel)
	writeBootField(h, name)
	writeBootField(h, value)
	return "v:" + hex.EncodeToString(h.Sum(nil))
}

func writeBootField(h hash.Hash, field string) {
	_, _ = h.Write([]byte(strconv.Itoa(len(field))))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(field))
}

// digestOf is the SHA-256 of the sorted entries and the key id.
func digestOf(doc bootDigestDoc) string {
	names := make([]string, 0, len(doc.Keys))
	for n := range doc.Keys {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	writeBootField(h, "hmac_key_id")
	writeBootField(h, doc.HMACKeyID)
	for _, n := range names {
		writeBootField(h, n)
		writeBootField(h, doc.Keys[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// compareBootDigests fills res with what changed from stored to current.
func compareBootDigests(stored, current bootDigestDoc, res *BootDigestResult) {
	names := map[string]bool{}
	for n := range stored.Keys {
		names[n] = true
	}
	for n := range current.Keys {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		before, after := stored.Keys[n], current.Keys[n]
		if before == after {
			continue
		}
		blind := false
		if strings.HasSuffix(n, contentSuffix) || strings.Contains(n, SinkKeySegment) {
			var changed bool
			if changed, blind = contentChanged(before, after); !changed {
				continue
			}
			// A sink entry that came or went is named whatever the key:
			// only a presence-only fingerprint is blind.
			if strings.Contains(n, SinkKeySegment) {
				blind = before == contentPresent || after == contentPresent
			}
		}
		if strings.HasPrefix(n, SinkVariablePrefix) {
			res.SinkKeys = append(res.SinkKeys, n)
			res.sinkBlind = res.sinkBlind || blind
		} else {
			res.ControlKeys = append(res.ControlKeys, n)
			res.controlBlind = res.controlBlind || blind
		}
	}
	// Off now, and either on before or stored by a release that did not
	// apply the switch (so it never raised the switch-off).
	res.StoreDisabled = storeIsOff(current) && (!storeIsOff(stored) || !stored.StoreSwitchApplied)
	res.HMACKeyRotated = stored.HMACKeyID != "" && current.HMACKeyID != "" && stored.HMACKeyID != current.HMACKeyID
}

// contentChanged compares two content fingerprints: keyed ones under the
// same key by value, anything else by presence only (blind). Keyed ones
// under two different keys cannot be compared: the key rotation is raised
// on its own, and the content counts as unchanged.
func contentChanged(before, after string) (changed, blind bool) {
	bk, ak := strings.HasPrefix(before, "k:"), strings.HasPrefix(after, "k:")
	if bk && ak {
		if keyIDOf(before) != keyIDOf(after) {
			return false, false
		}
		return before != after, false
	}
	return present(before) != present(after), true
}

func keyIDOf(fp string) string {
	rest := strings.TrimPrefix(fp, "k:")
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		return rest[:i]
	}
	return ""
}

func present(fp string) bool { return fp != "" && fp != contentAbsent }

// bootSignals builds the signals of a changed digest.
func bootSignals(res BootDigestResult, digest string, at time.Time) []Input {
	var out []Input
	if len(res.ControlKeys) > 0 {
		out = append(out, bootInput(Input{Type: TypeControlDisabled, AttributeValue: ChangeHelmValueChanged},
			ChangeHelmValueChanged, digest, at, res.ControlKeys, res.controlBlind))
	}
	if len(res.SinkKeys) > 0 {
		out = append(out, bootInput(Input{Type: TypeSinkChanged},
			ChangeHelmValueChanged, digest, at, res.SinkKeys, res.sinkBlind))
	}
	if res.StoreDisabled {
		out = append(out, bootInput(Input{Type: TypeControlDisabled, AttributeValue: ChangeStoreDisabled},
			ChangeStoreDisabled, digest, at, []string{EnabledEnv}, false))
	}
	if res.HMACKeyRotated {
		out = append(out, bootInput(Input{Type: TypeControlDisabled, AttributeValue: ChangeHMACKeyRotated},
			ChangeHMACKeyRotated, digest, at, nil, false))
	}
	return out
}

// bootInput completes one start-up signal: the change label, a label per
// changed variable (bounded, the rest counted) and the fingerprint label.
// The event id derives from the new digest, the type and the change, so a
// retried boot of the same change stores nothing twice.
func bootInput(in Input, change, digest string, at time.Time, keys []string, blind bool) Input {
	labels := []string{LabelChange + change}
	for n, k := range keys {
		if n == maxBootKeyLabels {
			labels = append(labels, LabelKeysMore+strconv.Itoa(len(keys)-maxBootKeyLabels))
			break
		}
		labels = append(labels, LabelKey+k)
	}
	if blind {
		labels = append(labels, LabelFingerprintUnavailable)
	}
	in.EventID = uuid.NewSHA1(bootDigestNamespace, []byte(digest+"\x00"+in.Type+"\x00"+change)).String()
	in.Time = at
	in.Actor = InputActor{Type: "system", ID: SignalProducerID, Role: "subject"}
	in.Disposition = DispositionObserved
	in.Labels = grammarLabels(labels)
	return in
}

// readBootSecret reads at most maxBootSecretBytes of a secret file.
func readBootSecret(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	// Read only: a Close error cannot lose data.
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxBootSecretBytes))
}

// listBootSecretDir lists the regular files of a secret directory (a
// Kubernetes Secret volume's ..data links resolve to files; hidden entries
// such as ..data itself are skipped).
func listBootSecretDir(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := os.Stat(filepath.Join(path, e.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, e.Name())
	}
	return out, nil
}
