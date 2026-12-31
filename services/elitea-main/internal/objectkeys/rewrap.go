package objectkeys

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ActionRewrapped is the security audit action of one batch of a move to
// another root.
const ActionRewrapped = "object_encryption.root_rewrapped"

// RewrapDB is what Rewrap and StartCheck need from a pool.
type RewrapDB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

// RewrapOptions describe one move of the project keys to another root.
type RewrapOptions struct {
	// To is the provider that wraps the keys after the move.
	To string
	// Roots holds every root that the move needs: the target and every provider
	// that a row is still on. A row whose provider is missing refuses the move
	// before anything changes.
	Roots map[string]objcrypt.RootWrapper
	// BatchSize is the rows per transaction. 0 is 50.
	BatchSize int
	// MaxRows stops after this many rows were examined. 0 is no limit.
	MaxRows int
	// DryRun opens every row, wraps it under the target and opens that again,
	// and writes nothing.
	DryRun bool
	// Principal names who runs the move in the audit event.
	Principal string
	// Audit records each batch. Required unless DryRun.
	Audit securityaudit.Appender
	// ConfirmKeyID, when set, is the root key id that the operator was shown
	// (TargetKeyID) and agreed to. The pass refuses to start when the target
	// wraps under another key now.
	ConfirmKeyID string
}

// RewrapResult counts a pass.
type RewrapResult struct {
	Examined int `json:"examined"`
	// Moved rows are on the target now (with DryRun: would be).
	Moved int `json:"moved"`
	// Changed rows were changed by somebody else between the read and the write
	// (the vault key rotation): the next pass takes them.
	Changed int `json:"changed"`
	// Failed rows did not open, or did not open again under the target. They are
	// left as they were.
	Failed int `json:"failed"`
	// Remaining is the number of rows that are not on the target after the pass.
	Remaining int `json:"remaining"`
	// TargetKeyID is the root key id that the target wraps under now. A row
	// that is on the target's provider with another root key id is moved too:
	// that is a move between keys, key rings or key versions of one provider.
	TargetKeyID string `json:"target_key_id"`
}

// ErrOtherKeyOfProvider: stored keys are wrapped by the target's provider under a
// key that its configuration does not name (another key, key ring, vault, mount
// or region). One provider has one set of variables, so both ends can not be
// read together. Move them in two steps through another provider.
var ErrOtherKeyOfProvider = errors.New("objectkeys: stored keys are under another key of the target provider; move them through another provider first (for example the vault key ring), then to the new key")

// ErrTargetChanged: the target wraps under another key than the one that was
// confirmed.
var ErrTargetChanged = errors.New("objectkeys: the target root wraps under another key than the one that was confirmed")

// TargetKeyID asks the target which root key id it wraps under now, by wrapping
// a key that is thrown away (nothing is stored). It is what a pass moves the
// rows to, and what an operator is shown before the pass starts. The id is
// resolved by the root, so an alias that points at a key is seen as that key.
func TargetKeyID(ctx context.Context, target objcrypt.RootWrapper) (string, error) {
	project, err := objectids.ParseProjectID(uuid.NewString())
	if err != nil {
		return "", err
	}
	key := make([]byte, objcrypt.KeySize)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	defer clear(key)
	wrapped, err := target.Wrap(ctx, objcrypt.KeyRef{Project: project, Version: 1}, key)
	if err != nil {
		return "", fmt.Errorf("objectkeys: wrap a probe key under the target: %w", err)
	}
	return wrapped.RootKeyID, nil
}

// ProbeTarget is TargetKeyID and two more steps. It opens the probe key again
// and compares it, and it tries to open the probe under another project. The
// first finds a root that cannot open what it wraps, the second a root that
// does not bind the wrapping to the project (a Transit key that was not made
// with derived=true ignores the context, so any project's key would open any
// other's). The command shows the key id, and the start with encryption on
// goes on, only for a root that has just been seen to do both. A root that
// binds the project by a digest inside the wrapping (Azure Key Vault) passes
// the second step as well: it refuses the other project.
func ProbeTarget(ctx context.Context, target objcrypt.RootWrapper) (string, error) {
	project, err := objectids.ParseProjectID(uuid.NewString())
	if err != nil {
		return "", err
	}
	other, err := objectids.ParseProjectID(uuid.NewString())
	if err != nil {
		return "", err
	}
	key := make([]byte, objcrypt.KeySize)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	defer clear(key)
	ref := objcrypt.KeyRef{Project: project, Version: 1}
	wrapped, err := target.Wrap(ctx, ref, key)
	if err != nil {
		return "", fmt.Errorf("objectkeys: wrap a probe key under the target: %w", err)
	}
	opened, err := target.Unwrap(ctx, ref, wrapped)
	if err != nil {
		return "", fmt.Errorf("objectkeys: open the probe key under the target: %w", err)
	}
	defer clear(opened)
	if subtle.ConstantTimeCompare(opened, key) != 1 {
		return "", errors.New("objectkeys: the target opened the probe key as other bytes")
	}
	stray, err := target.Unwrap(ctx, objcrypt.KeyRef{Project: other, Version: 1}, wrapped)
	switch {
	case err == nil:
		clear(stray)
		return "", objectroots.NewError(objectroots.ErrMisconfigured, "root", "probe",
			"the root opened the probe key for another project, so the wrapping is not bound to the project (a Transit key must be created with derived=true)", 0, "")
	case errors.Is(err, objectroots.ErrUnreachable) && !errors.Is(err, objectroots.ErrRefused):
		return "", fmt.Errorf("objectkeys: check that the target binds the probe key to the project: %w", err)
	}
	return wrapped.RootKeyID, nil
}

type storedKey struct {
	id       string
	ref      objcrypt.KeyRef
	provider string
	rootKey  string
	wrapped  []byte
}

const (
	rewrapRows = `
SELECT id::text, project_guid::text, version, provider, root_key_id, wrapped_kek
  FROM elitea_storage.project_keys
 WHERE (provider <> $1 OR root_key_id <> $4) AND id > $2::uuid
 ORDER BY id
 LIMIT $3`

	rewrapUpdate = `
UPDATE elitea_storage.project_keys
   SET provider = $2, root_key_id = $3, wrapped_kek = $4::bytea
 WHERE id = $1::uuid AND provider = $5 AND root_key_id = $6 AND wrapped_kek = $7::bytea
   AND octet_length($4::bytea) > 0`

	censusProviders = `SELECT provider, count(*) FROM elitea_storage.project_keys GROUP BY provider ORDER BY provider`
	countOff        = `SELECT count(*) FROM elitea_storage.project_keys WHERE provider <> $1 OR root_key_id <> $2`
)

const nilUUID = "00000000-0000-0000-0000-000000000000"

// Rewrap moves the project keys to the root of opts.To. It rewraps the keys and
// touches no file: a file holds a data key that the project key wraps, and the
// project key does not change.
//
// Rules:
//
//   - A row moves only after the key opened under its old root, was wrapped under
//     the new root and opened again, with the same bytes. The old wrapping is
//     replaced by one that was seen to work; the last working wrapping is never
//     dropped for one that was not tried.
//   - The write names the old wrapping (provider, root key id, bytes) in its WHERE
//     clause. A row that changed meanwhile is left for the next pass.
//   - It is resumable and idempotent: a row that is on the target (its provider
//     and the root key id that the target wraps under now) is not selected, so a
//     pass that stopped anywhere is simply run again. A row on the target's
//     provider under another key (a move to another key, key ring or key
//     version of one provider) is selected.
//   - Both roots are readable all the time (Options.Readable of the Store): every
//     row is on exactly one of them and opens with it.
//   - A root that is not reachable ends the pass with an error that is
//     objectroots.ErrUnreachable (run it again later). A root that refuses ends
//     it with an error that is objectroots.ErrRefused (do not run it again before
//     the cause is found). A row that the root says does not open
//     (objectroots.ErrRowRefused, or a ring row that does not open) is counted
//     as failed and the pass goes on; the caller reports it (exit code 2).
func Rewrap(ctx context.Context, db RewrapDB, opts RewrapOptions) (RewrapResult, error) {
	target := opts.Roots[opts.To]
	if db == nil || target == nil || opts.To == "" {
		return RewrapResult{}, errors.New("objectkeys: a database and the root of the target provider are required")
	}
	if opts.Audit == nil && !opts.DryRun {
		return RewrapResult{}, errors.New("objectkeys: a security audit appender is required")
	}
	batch := opts.BatchSize
	if batch <= 0 {
		batch = 50
	}
	if err := requireRoots(ctx, db, opts.Roots); err != nil {
		return RewrapResult{}, err
	}
	targetKeyID, err := TargetKeyID(ctx, target)
	if err != nil {
		return RewrapResult{}, err
	}
	if opts.ConfirmKeyID != "" && opts.ConfirmKeyID != targetKeyID {
		return RewrapResult{TargetKeyID: targetKeyID}, ErrTargetChanged
	}
	result := RewrapResult{TargetKeyID: targetKeyID}
	tally := &sameProviderTally{}
	cursor := nilUUID
	for opts.MaxRows == 0 || result.Examined < opts.MaxRows {
		limit := batch
		if opts.MaxRows > 0 && opts.MaxRows-result.Examined < limit {
			limit = opts.MaxRows - result.Examined
		}
		rows, err := readRows(ctx, db, opts.To, targetKeyID, cursor, limit)
		if err != nil {
			return result, err
		}
		if len(rows) == 0 {
			break
		}
		cursor = rows[len(rows)-1].id
		result.Examined += len(rows)
		moves, failed, err := prepare(ctx, rows, opts, target, targetKeyID, tally)
		result.Failed += failed
		if err != nil {
			return result, err
		}
		if opts.DryRun {
			result.Moved += len(moves)
			continue
		}
		moved, err := commit(ctx, db, opts, targetKeyID, moves)
		result.Moved += moved
		result.Changed += len(moves) - moved
		if err != nil {
			return result, err
		}
	}
	remaining, err := countOffTarget(ctx, db, opts.To, targetKeyID)
	if err != nil {
		return result, err
	}
	result.Remaining = remaining
	return result, tally.verdict(opts.To)
}

// sameProviderTally counts, per root key id, the rows of the target's own
// provider that did and did not open in one pass.
type sameProviderTally struct {
	opened map[string]int
	failed map[string]int
	last   map[string]error
}

func (t *sameProviderTally) openedUnder(rootKey string) {
	if t.opened == nil {
		t.opened = map[string]int{}
	}
	t.opened[rootKey]++
}

func (t *sameProviderTally) failedUnder(rootKey string, err error) {
	if t.failed == nil {
		t.failed, t.last = map[string]int{}, map[string]error{}
	}
	t.failed[rootKey]++
	t.last[rootKey] = err
}

// verdict is the end of a pass. A root key id under which rows of the target's
// provider failed and none opened is not named by the configuration: the move
// goes through another provider. With a single row that is one possibility of
// two (the key is damaged); the error then is a row refusal, and the exit code
// is the one of a row that did not open. A damaged row between rows that open
// is only counted.
func (t *sameProviderTally) verdict(to string) error {
	keys := make([]string, 0, len(t.failed))
	for rootKey := range t.failed {
		if t.opened[rootKey] == 0 {
			keys = append(keys, rootKey)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	rootKey := keys[0]
	if t.failed[rootKey] > 1 {
		return fmt.Errorf("%w: %d keys wrapped by %s under key id %s do not open with the configuration of %s: %w",
			ErrOtherKeyOfProvider, t.failed[rootKey], to, rootKey, to, t.last[rootKey])
	}
	return fmt.Errorf("%w: one key wrapped by %s under key id %s does not open with the configuration of %s; either that key is damaged or the key id is another key of the provider: %w",
		ErrOtherKeyOfProvider, to, rootKey, to, t.last[rootKey])
}

// requireRoots refuses a move when a row is on a provider that has no root here.
func requireRoots(ctx context.Context, db RewrapDB, roots map[string]objcrypt.RootWrapper) error {
	rows, err := db.Query(ctx, censusProviders)
	if err != nil {
		return fmt.Errorf("objectkeys: count the project keys: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var provider string
		var count int
		if err := rows.Scan(&provider, &count); err != nil {
			return fmt.Errorf("objectkeys: count the project keys: %w", err)
		}
		if roots[provider] == nil {
			return fmt.Errorf("%w: %d project keys are wrapped by %s, which is not configured", ErrProvider, count, provider)
		}
	}
	return rows.Err()
}

func readRows(ctx context.Context, db RewrapDB, to, targetKeyID, cursor string, limit int) ([]storedKey, error) {
	rows, err := db.Query(ctx, rewrapRows, to, cursor, limit, targetKeyID)
	if err != nil {
		return nil, fmt.Errorf("objectkeys: read project keys: %w", err)
	}
	defer rows.Close()
	var out []storedKey
	for rows.Next() {
		var k storedKey
		var guid string
		var version int32
		if err := rows.Scan(&k.id, &guid, &version, &k.provider, &k.rootKey, &k.wrapped); err != nil {
			return nil, fmt.Errorf("objectkeys: read project keys: %w", err)
		}
		project, err := objectids.ParseProjectID(guid)
		if err != nil || version < 1 {
			return nil, errors.New("objectkeys: a project key row has a project or version that is not valid")
		}
		k.ref = objcrypt.KeyRef{Project: project, Version: uint32(version)}
		out = append(out, k)
	}
	return out, rows.Err()
}

type move struct {
	storedKey
	newRootKey string
	newWrapped []byte
}

// prepare opens each row under its root, wraps it under the target and opens
// the new wrapping. It writes nothing.
func prepare(ctx context.Context, rows []storedKey, opts RewrapOptions, target objcrypt.RootWrapper, targetKeyID string, tally *sameProviderTally) (moves []move, failed int, err error) {
	for _, row := range rows {
		from := opts.Roots[row.provider]
		key, openErr := from.Unwrap(ctx, row.ref, objcrypt.WrappedKey{RootKeyID: row.rootKey, Ciphertext: row.wrapped})
		if openErr != nil {
			if row.provider == opts.To && errors.Is(openErr, objectroots.ErrMisconfigured) {
				// The stored root key id names another vault than the configured
				// one: the configuration of one provider names one vault, so it
				// can not open any of these rows, and the pass ends here.
				clear(key)
				return moves, failed, fmt.Errorf("%w: the key of project %s version %d is wrapped by %s under key id %s, which the configuration of %s does not open: %w",
					ErrOtherKeyOfProvider, row.ref.Project, row.ref.Version, row.provider, row.rootKey, opts.To, openErr)
			}
			if row.provider == opts.To && (errors.Is(openErr, objectroots.ErrRowRefused) || errors.Is(openErr, ErrUnwrap)) {
				// One damaged row, or every row of a key that the configuration does
				// not name (another mount, key or Region): told apart at the end of
				// the pass, by whether any row under the same root key id opened.
				tally.failedUnder(row.rootKey, openErr)
				failed++
				continue
			}
			if rootFailure(openErr) {
				return moves, failed, fmt.Errorf("objectkeys: open the key of project %s version %d under %s: %w",
					row.ref.Project, row.ref.Version, row.provider, openErr)
			}
			failed++
			continue
		}
		if row.provider == opts.To {
			tally.openedUnder(row.rootKey)
		}
		wrapped, wrapErr := target.Wrap(ctx, row.ref, key)
		if wrapErr == nil && wrapped.RootKeyID != targetKeyID {
			// The target wraps under another key than the one that was shown and
			// confirmed (an alias that was moved, a new key version): nothing more
			// is written, and the next pass asks for the new id.
			clear(key)
			return moves, failed, fmt.Errorf("%w: the target now wraps under key id %s, not %s", ErrTargetChanged, wrapped.RootKeyID, targetKeyID)
		}
		if wrapErr != nil {
			clear(key)
			return moves, failed, fmt.Errorf("objectkeys: wrap the key of project %s version %d under %s: %w",
				row.ref.Project, row.ref.Version, opts.To, wrapErr)
		}
		back, verifyErr := target.Unwrap(ctx, row.ref, wrapped)
		same := verifyErr == nil && subtle.ConstantTimeCompare(back, key) == 1
		clear(key)
		clear(back)
		if verifyErr != nil && rootFailure(verifyErr) {
			return moves, failed, fmt.Errorf("objectkeys: open the new wrapping of project %s version %d under %s: %w",
				row.ref.Project, row.ref.Version, opts.To, verifyErr)
		}
		if !same {
			failed++
			continue
		}
		moves = append(moves, move{storedKey: row, newRootKey: wrapped.RootKeyID, newWrapped: wrapped.Ciphertext})
	}
	return moves, failed, nil
}

// rootFailure: the root, and not the one row, is the problem. A refusal that is
// about the one wrapped key (objectroots.ErrRowRefused) is the row's.
func rootFailure(err error) bool {
	if errors.Is(err, objectroots.ErrRowRefused) {
		return false
	}
	return errors.Is(err, objectroots.ErrUnreachable) || errors.Is(err, objectroots.ErrRefused)
}

func commit(ctx context.Context, db RewrapDB, opts RewrapOptions, targetKeyID string, moves []move) (int, error) {
	if len(moves) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("objectkeys: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	moved := 0
	sources := map[string]bool{}
	for _, m := range moves {
		tag, err := tx.Exec(ctx, rewrapUpdate, m.id, opts.To, m.newRootKey, m.newWrapped, m.provider, m.rootKey, m.wrapped)
		if err != nil {
			return 0, fmt.Errorf("objectkeys: write a project key: %w", err)
		}
		if tag.RowsAffected() == 1 {
			moved++
			sources[m.provider] = true
		}
	}
	if moved > 0 {
		from := make([]string, 0, len(sources))
		for provider := range sources {
			from = append(from, provider)
		}
		slices.Sort(from)
		event := securityaudit.SecurityEvent{
			Type: securityaudit.TypeConfigChanged, Action: ActionRewrapped, PrincipalRef: opts.Principal,
			ResourceType: "object_key_root", ResourceID: opts.To,
			Reasons: []string{"to:" + opts.To, "target_key:" + targetKeyID, "from:" + fmt.Sprint(from), "moved:" + strconv.Itoa(moved)},
		}
		if err := opts.Audit.Append(ctx, tx, event); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("objectkeys: commit: %w", err)
	}
	return moved, nil
}

func countOffTarget(ctx context.Context, db RewrapDB, to, targetKeyID string) (int, error) {
	rows, err := db.Query(ctx, countOff, to, targetKeyID)
	if err != nil {
		return 0, fmt.Errorf("objectkeys: count the project keys: %w", err)
	}
	defer rows.Close()
	var count int
	if rows.Next() {
		if err := rows.Scan(&count); err != nil {
			return 0, fmt.Errorf("objectkeys: count the project keys: %w", err)
		}
	}
	return count, rows.Err()
}
