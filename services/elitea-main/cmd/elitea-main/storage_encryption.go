package main

// `elitea-main storage-encryption` (ADR-0063, issue 4519): the operator command
// of the file encryption.
//
// Usage:
//
//	elitea-main storage-encryption rewrap --to <provider> [--confirm <key id>] [--batch N] [--max-rows N] [--dry-run] [--json]
//
// REWRAP moves the project keys to another root: from the vault key ring to
// OpenBao Transit, to a cloud KMS or back, or from one cloud to another. It
// rewraps keys only and touches no file. It reads DATABASE_URL, the vault key
// ring and the provider variables (ELITEA_OBJECT_ENCRYPTION_*) as the service
// does, so it runs where the service runs (kubectl exec into the main workload,
// or a one-off Job from the same image and Secret). Every provider that a stored
// key is on, and the target, must be configured: that is how both roots are
// readable while the move runs. Keep the old provider configured until `rewrap`
// has reported nothing remaining, and set ELITEA_OBJECT_ENCRYPTION_ROOT to the
// target before the service wraps new keys there.
//
// A key moves only after it opened under its old root, was wrapped under the
// new one and opened again with the same bytes. The command is resumable and
// idempotent: run it again until it reports nothing remaining. After the pass it
// opens one key of every provider and root key id that is stored.
//
// The command prints the key that the target wraps under (its root key id)
// before it starts. Without --dry-run it moves nothing until you give that id
// back with --confirm: a move to the wrong key (an alias that points at another
// key, the wrong key ring, a new key version) is the one mistake that nothing
// else catches. A key in the same provider is moved too: running it with --to
// the provider that is already the root moves the keys that are under another
// key of it. The id is recorded in the audit event of each batch.
//
// Exit codes: 0 done (nothing remaining), 2 some keys did not move or are left
// (they are counted and left as they were: a key that does not open stays
// unchanged and the pass goes on), 3 a root was not reachable (run it again
// later), 4 a root refused (find the cause first), 1 another failure, 64 usage
// (also: --confirm is missing or is not the id that the target wraps under).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/rootset"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
)

const (
	storageEncryptionCommand  = "storage-encryption"
	storageEncryptionAuditSrc = "elitea-main/object-key-root"
)

type storageEncryptionDeps struct {
	connect func(ctx context.Context, dsn string) (*pgxpool.Pool, error)
}

func runStorageEncryption(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	return runStorageEncryptionWith(ctx, args, lookup, stdout, stderr, storageEncryptionDeps{connect: pgxpool.New})
}

func storageEncryptionUsage(w io.Writer) {
	_, _ = fmt.Fprintf(w, `usage:
  elitea-main storage-encryption rewrap --to <provider> [--confirm <key id>] [--batch N] [--max-rows N] [--dry-run] [--json]

providers: %s
Reads DATABASE_URL, the vault key ring and the ELITEA_OBJECT_ENCRYPTION_* variables.
Exit codes: 0 done, 2 keys left or not opened, 3 a root was not reachable, 4 a root refused, 1 failed, 64 usage.
`, strings.Join(rootset.Providers, ", "))
}

type rewrapRequest struct {
	to      string
	confirm string
	batch   int
	maxRows int
	dryRun  bool
	json    bool
}

func parseStorageEncryptionArgs(args []string, stderr io.Writer) (rewrapRequest, bool) {
	if len(args) == 0 || args[0] != "rewrap" {
		storageEncryptionUsage(stderr)
		return rewrapRequest{}, false
	}
	var req rewrapRequest
	flags := flag.NewFlagSet("storage-encryption rewrap", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&req.to, "to", "", "the provider that wraps the keys after the move")
	flags.StringVar(&req.confirm, "confirm", "", "the key id that the target wraps under, as printed by a dry run")
	flags.IntVar(&req.batch, "batch", 50, "keys per transaction (1 to 500)")
	flags.IntVar(&req.maxRows, "max-rows", 0, "stop after this many keys (0: all)")
	flags.BoolVar(&req.dryRun, "dry-run", false, "open and wrap every key, and write nothing")
	flags.BoolVar(&req.json, "json", false, "print JSON")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 || !slices.Contains(rootset.Providers, req.to) {
		storageEncryptionUsage(stderr)
		return rewrapRequest{}, false
	}
	if req.batch < 1 || req.batch > 500 || req.maxRows < 0 {
		_, _ = fmt.Fprintln(stderr, "--batch must be 1 to 500 and --max-rows 0 or more")
		return rewrapRequest{}, false
	}
	return req, true
}

func runStorageEncryptionWith(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer, deps storageEncryptionDeps) int {
	req, ok := parseStorageEncryptionArgs(args, stderr)
	if !ok {
		return 64
	}
	loaded, err := vaultring.FromEnv(ctx, lookup)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "vault key ring: "+err.Error())
		return 1
	}
	if loaded.Ring != nil {
		defer loaded.Ring.Destroy()
	}
	roots, err := rootset.Build(ctx, lookup, loaded.Ring, nil)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "roots: "+err.Error())
		return 1
	}
	if _, ok := roots.Root(req.to); !ok {
		_, _ = fmt.Fprintf(stderr, "the target provider %s is not configured\n", req.to)
		return 1
	}
	dsn, _ := lookup("DATABASE_URL")
	if dsn == "" {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is required")
		return 1
	}
	pool, err := deps.connect(ctx, dsn)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "connect to the platform database (DATABASE_URL) failed")
		return 1
	}
	defer pool.Close()
	return storageEncryptionRewrap(ctx, pool, roots, req, stdout, stderr)
}

func storageEncryptionRewrap(ctx context.Context, pool *pgxpool.Pool, roots rootset.Set, req rewrapRequest, stdout, stderr io.Writer) int {
	target, _ := roots.Root(req.to)
	keyID, err := objectkeys.ProbeTarget(ctx, target)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "storage-encryption rewrap: "+err.Error())
		return rewrapExit(err)
	}
	if !req.json {
		_, _ = fmt.Fprintf(stdout, "target %s wraps under key id %s\n", req.to, keyID)
	}
	if !req.dryRun && req.confirm != keyID {
		_, _ = fmt.Fprintf(stderr, "nothing was moved. Check that this is the key you mean, then run again with --confirm %s\n", keyID)
		return 64
	}
	var appender securityaudit.Appender
	if !req.dryRun {
		if appender, err = securityaudit.NewPostgresAppender(storageEncryptionAuditSrc); err != nil {
			_, _ = fmt.Fprintln(stderr, "storage-encryption rewrap: "+err.Error())
			return 1
		}
	}
	options := objectkeys.RewrapOptions{
		To: req.to, Roots: roots.Roots, BatchSize: req.batch, MaxRows: req.maxRows, DryRun: req.dryRun,
		Principal: "operator", Audit: appender,
	}
	if !req.dryRun {
		options.ConfirmKeyID = req.confirm
	}
	result, err := objectkeys.Rewrap(ctx, pool, options)
	if err != nil {
		printRewrap(stdout, req, roots.Active, result, false)
		_, _ = fmt.Fprintln(stderr, "storage-encryption rewrap: "+err.Error())
		if errors.Is(err, objectkeys.ErrTargetChanged) {
			return 64
		}
		return rewrapExit(err)
	}
	verified := false
	if !req.dryRun {
		check, err := objectkeys.StartCheck(ctx, pool, roots.Roots)
		if err != nil {
			printRewrap(stdout, req, roots.Active, result, false)
			_, _ = fmt.Fprintln(stderr, "storage-encryption rewrap: the check after the move failed: "+err.Error())
			return 1
		}
		verified = rewrapVerified(check)
		for _, row := range check.Damaged {
			_, _ = fmt.Fprintf(stderr, "storage-encryption rewrap: the key of project %s (version %d, %s) does not open; reads of that project fail closed\n", row.Project, row.Version, row.Provider)
		}
		if check.Degraded() {
			_, _ = fmt.Fprintf(stderr, "storage-encryption rewrap: the final check could not reach %s; run it again later\n", strings.Join(check.Unreachable, ", "))
		}
	}
	printRewrap(stdout, req, roots.Active, result, verified)
	if result.Failed > 0 || (!req.dryRun && result.Remaining > 0) || (!req.dryRun && !verified) {
		return 2
	}
	return 0
}

// rewrapExit maps a failure to the exit code of the command.
func rewrapExit(err error) int {
	switch {
	case errors.Is(err, objectkeys.ErrOtherKeyOfProvider):
		return 4 // the keys are under a key that the configuration does not name
	case errors.Is(err, objectroots.ErrRowRefused):
		return 2
	case errors.Is(err, objectroots.ErrUnreachable):
		return 3
	case errors.Is(err, objectroots.ErrRefused):
		return 4
	}
	return 1
}

func printRewrap(w io.Writer, req rewrapRequest, active string, r objectkeys.RewrapResult, verified bool) {
	if req.json {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"to": req.to, "dry_run": req.dryRun, "examined": r.Examined, "moved": r.Moved, "changed": r.Changed,
			"failed": r.Failed, "remaining": r.Remaining, "verified": verified, "target_key_id": r.TargetKeyID,
		})
		return
	}
	verb := "moved"
	if req.dryRun {
		verb = "would move"
	}
	_, _ = fmt.Fprintf(w, "to %s: examined %d, %s %d, changed meanwhile %d, did not open %d, remaining %d, verified %t\n",
		req.to, r.Examined, verb, r.Moved, r.Changed, r.Failed, r.Remaining, verified)
	if !req.dryRun && r.Remaining == 0 && r.Failed == 0 {
		_, _ = fmt.Fprint(w, rewrapNextStep(req.to, active))
	}
}

// rewrapNextStep says what comes after a pass that left nothing on another
// root. While the replicas still have another root as the active one they create
// new keys under it, so the old provider's settings stay until a pass that runs
// with the target as the active root has left nothing.
func rewrapNextStep(to, active string) string {
	if active != to {
		return fmt.Sprintf("every project key is on %[1]s. Servers whose %[2]s is not %[1]s still create new keys under another root: set %[2]s=%[1]s, roll it out to every replica, and run this command again. Keep the old provider's settings until that run leaves nothing.\n",
			to, rootset.EnvRoot)
	}
	return fmt.Sprintf("every project key is on %s. The old provider's settings can be removed now. Do not disable or delete the old root key before every database backup that holds keys under it has expired.\n", to)
}

// rewrapVerified: the final check opened a key of every stored root key, reached
// every root, and found no stored key that does not open. Any of those makes the
// pass end with exit code 2.
func rewrapVerified(check objectkeys.StartCheckResult) bool {
	return !check.Degraded() && len(check.Damaged) == 0
}
