package main

// `elitea-main vault` (issue 2957): the online vault master key rotation.
//
// Usage:
//
//	elitea-main vault status [--json]
//	elitea-main vault rotate [--rekey-projects] [--batch N] [--json]
//
// Both read DATABASE_URL and the vault key ring (ELITEA_VAULT_KEYRING_FILE,
// or SECRETS_MASTER_KEY as the one-key ring {legacy}) as the service does, and
// run where it runs (kubectl exec into the main workload, or a one-off Job
// from the same image and Secret). Neither is reachable over HTTP or gRPC.
//
// STATUS prints, per store, how many live rows are still on each key id, and
// a summary per key id with whether the ring holds it. A key id that appears
// in no row can be removed from the ring, once the two stateless values (the
// governed MCP authorization references, one hour; the MCP response cursor,
// 24 hours) have had their lifetime since the active key id changed. Exit 0;
// 3 when a row names a key id the ring does not hold.
//
// ROTATE does one pass of internal/vaultrotation under the ring's active key
// id: it re-wraps every project key not on it (with --rekey-projects, gives
// each such project a new project key and re-encrypts its vault) and re-seals
// every live envelope not on it. It is resumable and idempotent: run it
// again until it reports nothing changed. Exit 0 when every row was moved; 2
// when some did not open (they are named by store in the output and left as
// they were); 1 on a failure.
//
// The service runs the same pass as the routine main.vault_rotation (every
// ten minutes by default, on one replica at a time), so the command is for an
// operator who wants to drive or watch it. Neither ever prints a key.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
)

const (
	vaultCommand            = "vault"
	vaultRotationRoutineID  = "main.vault_rotation"
	vaultRotationSchedule   = "10m"
	vaultRotationAuditSrc   = "elitea-main/vault-rotation"
	vaultRotationRunTimeout = 6 * time.Hour
)

// vaultDeps are the seams a test replaces.
type vaultDeps struct {
	connect func(ctx context.Context, dsn string) (*pgxpool.Pool, error)
}

func runVault(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	return runVaultWith(ctx, args, lookup, stdout, stderr, vaultDeps{connect: pgxpool.New})
}

func vaultUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage:
  elitea-main vault status [--json]
  elitea-main vault rotate [--rekey-projects] [--batch N] [--json]

Reads DATABASE_URL and the vault key ring (ELITEA_VAULT_KEYRING_FILE or
SECRETS_MASTER_KEY). Exit codes: 0 done, 1 failed, 2 rows did not open
(rotate), 3 a row names a key id the ring does not hold (status), 64 usage.
`)
}

type vaultRequest struct {
	sub   string
	rekey bool
	batch int
	json  bool
}

func parseVaultArgs(args []string, stderr io.Writer) (vaultRequest, bool) {
	if len(args) == 0 || (args[0] != "status" && args[0] != "rotate") {
		vaultUsage(stderr)
		return vaultRequest{}, false
	}
	req := vaultRequest{sub: args[0]}
	flags := flag.NewFlagSet("vault "+req.sub, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.BoolVar(&req.json, "json", false, "print JSON")
	if req.sub == "rotate" {
		flags.BoolVar(&req.rekey, "rekey-projects", false, "give every project not on the active key id a new project key")
		flags.IntVar(&req.batch, "batch", 100, "rows per transaction (1 to 1000)")
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 {
		vaultUsage(stderr)
		return vaultRequest{}, false
	}
	if req.sub == "rotate" && (req.batch < 1 || req.batch > 1000) {
		_, _ = fmt.Fprintln(stderr, "--batch must be 1 to 1000")
		return vaultRequest{}, false
	}
	return req, true
}

func runVaultWith(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer, deps vaultDeps) int {
	req, ok := parseVaultArgs(args, stderr)
	if !ok {
		return 64
	}
	loaded, err := vaultring.FromEnv(ctx, lookup)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "vault key ring: "+err.Error())
		return 1
	}
	if loaded.Ring == nil {
		_, _ = fmt.Fprintln(stderr, "no vault key ring is configured (ELITEA_VAULT_KEYRING_FILE or SECRETS_MASTER_KEY)")
		return 1
	}
	defer loaded.Ring.Destroy()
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
	if req.sub == "status" {
		return vaultStatus(ctx, pool, loaded.Ring, req, stdout, stderr)
	}
	return vaultRotate(ctx, pool, loaded.Ring, req, stdout, stderr)
}

func vaultStatus(ctx context.Context, pool *pgxpool.Pool, ring *vaultkey.Ring, req vaultRequest, stdout, stderr io.Writer) int {
	counts, err := vaultrotation.Census(ctx, pool)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "vault status: "+err.Error())
		return 1
	}
	summary := vaultKeyIDSummary(ring, counts)
	unknown := false
	for _, s := range summary {
		unknown = unknown || !s.InRing
	}
	if req.json {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"active_key_id": ring.Active(), "stores": counts, "key_ids": summary})
	} else {
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintf(w, "active key id\t%s\n\nSTORE\tKEY ID\tROWS\n", ring.Active())
		for _, c := range counts {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%d\n", c.Store, c.KeyID, c.Rows)
		}
		_, _ = fmt.Fprint(w, "\nKEY ID\tIN RING\tACTIVE\tROWS\tREMOVABLE\n")
		for _, s := range summary {
			_, _ = fmt.Fprintf(w, "%s\t%t\t%t\t%d\t%t\n", s.KeyID, s.InRing, s.Active, s.Rows, s.Removable)
		}
		_ = w.Flush()
	}
	if unknown {
		return 3
	}
	return 0
}

// vaultKeyID is one line of the status summary.
type vaultKeyID struct {
	KeyID  string `json:"key_id"`
	InRing bool   `json:"in_ring"`
	Active bool   `json:"active"`
	Rows   int64  `json:"rows"`
	// Removable: in the ring, not active, and no stored row names it. The
	// stateless values still need their lifetime (see the command comment).
	Removable bool `json:"removable"`
}

func vaultKeyIDSummary(ring *vaultkey.Ring, counts []vaultrotation.Count) []vaultKeyID {
	rows := vaultrotation.ByKeyID(counts)
	seen := map[string]bool{}
	var out []vaultKeyID
	for _, kid := range ring.KeyIDs() {
		seen[kid] = true
		out = append(out, vaultKeyID{KeyID: kid, InRing: true, Active: kid == ring.Active(), Rows: rows[kid],
			Removable: kid != ring.Active() && rows[kid] == 0})
	}
	// Key ids no ring key holds, in a stable order.
	var unknown []string
	for kid := range rows {
		if !seen[kid] {
			unknown = append(unknown, kid)
		}
	}
	slices.Sort(unknown)
	for _, kid := range unknown {
		out = append(out, vaultKeyID{KeyID: kid, Rows: rows[kid]})
	}
	return out
}

func vaultRotate(ctx context.Context, pool *pgxpool.Pool, ring *vaultkey.Ring, req vaultRequest, stdout, stderr io.Writer) int {
	appender, err := securityaudit.NewPostgresAppender(vaultRotationAuditSrc)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "vault rotate: "+err.Error())
		return 1
	}
	rotator, err := vaultrotation.New(pool, ring, appender, vaultrotation.NewMetrics(nil))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "vault rotate: "+err.Error())
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, vaultRotationRunTimeout)
	defer cancel()
	result, err := rotator.Run(ctx, vaultrotation.Options{BatchSize: req.batch, RekeyProjects: req.rekey, Principal: "operator"})
	if req.json {
		_ = json.NewEncoder(stdout).Encode(result)
	} else {
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintf(w, "active key id\t%s\n\nSTORE\tEXAMINED\tCHANGED\tFAILED\n", result.ActiveKeyID)
		for _, s := range result.Stores {
			_, _ = fmt.Fprintf(w, "%s\t%d\t%d\t%d\n", s.Store, s.Examined, s.Changed, s.Failed)
		}
		_ = w.Flush()
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "vault rotate: "+err.Error())
		return 1
	}
	if result.Failed() > 0 {
		_, _ = fmt.Fprintln(stderr, "vault rotate: some rows did not open and were left as they were; "+
			"check that the ring holds every key id `elitea-main vault status` lists")
		return 2
	}
	return 0
}

// startVaultRotation runs the rotation on a routines.Loop: one replica at a
// time, every ten minutes by default, editable on the Schedules page. A pass
// on a database already on the active key id selects nothing and writes
// nothing. It re-wraps; it never re-keys (that is the operator's
// --rekey-projects).
func startVaultRotation(ctx context.Context, pool *pgxpool.Pool, ring *vaultkey.Ring, logger *slog.Logger) error {
	if pool == nil || ring == nil {
		return nil
	}
	appender, err := securityaudit.NewPostgresAppender(vaultRotationAuditSrc)
	if err != nil {
		return fmt.Errorf("compose the vault rotation appender: %w", err)
	}
	rotator, err := vaultrotation.New(pool, ring, appender, vaultrotation.NewMetrics(nil))
	if err != nil {
		return fmt.Errorf("compose the vault rotation: %w", err)
	}
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              vaultRotationRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Moves project keys and sealed credentials that are not on the vault key ring's active key id onto it.",
			DefaultSchedule: vaultRotationSchedule,
			MinInterval:     time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		result, err := rotator.Run(ctx, vaultrotation.Options{Principal: "routine:" + vaultRotationRoutineID})
		// Log what moved. Rows that do not open are in the metric and in
		// `vault status`; logging them would repeat the line every pass.
		if result.Changed() > 0 {
			var stores []string
			for _, s := range result.Stores {
				if s.Changed > 0 || s.Failed > 0 {
					stores = append(stores, fmt.Sprintf("%s:%d/%d", s.Store, s.Changed, s.Failed))
				}
			}
			logger.Info("vault rotation pass", "active_key_id", result.ActiveKeyID,
				"changed", result.Changed(), "failed", result.Failed(), "stores", strings.Join(stores, ","))
		}
		if err != nil {
			return routines.OutcomeError, err
		}
		return routines.OutcomeOK, nil
	})
	return nil
}
