package secrets

import (
	"context"
	"fmt"
	"sort"
)

// VaultOpenReport says how many vaults were read and how many did not open. It
// holds counts and classes only: no vault id and no content.
type VaultOpenReport struct {
	Vaults int
	// Failed counts the vaults that the keys cannot open (key, ciphertext, decode).
	Failed  int
	ByClass map[string]int
	// HalfWritten counts the vaults with a key row and no data row. It is an old
	// condition that the server only warns about: it is reported, not refused.
	HalfWritten int
}

// OK reports that every vault opened.
func (r VaultOpenReport) OK() bool { return r.Failed == 0 }

// String names what failed, for a refusal.
func (r VaultOpenReport) String() string {
	note := ""
	if r.HalfWritten > 0 {
		note = fmt.Sprintf("; %d have a key row and no data row (reported, not refused)", r.HalfWritten)
	}
	if r.OK() {
		return fmt.Sprintf("%d vaults checked, none fails to open%s", r.Vaults, note)
	}
	classes := make([]string, 0, len(r.ByClass))
	for class, n := range r.ByClass {
		classes = append(classes, fmt.Sprintf("%s: %d", class, n))
	}
	sort.Strings(classes)
	return fmt.Sprintf("%d of %d vaults do not open with the keys that are set (%s)", r.Failed, r.Vaults, joinClasses(classes)) + note
}

func joinClasses(classes []string) string {
	out := ""
	for i, c := range classes {
		if i > 0 {
			out += ", "
		}
		out += c
	}
	return out
}

// CheckVaultsOpen opens every vault of the database (each project's and the
// administration vault) with the keys the handler holds, and reads nothing else.
// It changes nothing and takes no lock. A key row without its data row is
// counted apart and is not a failure; a row that the keys cannot open (the key,
// the ciphertext or the document) is one.
// The upgrade runs it before the platform stops, and the self-check runs it on
// the converted copy: a key that is missing or wrong is then known before it can
// cost a window.
func (h *Handler) CheckVaultsOpen(ctx context.Context) (VaultOpenReport, error) {
	report := VaultOpenReport{ByClass: map[string]int{}}
	var present bool
	if err := h.pool.QueryRow(ctx, `SELECT to_regclass('centry.secrets_key') IS NOT NULL AND to_regclass('centry.secrets_data') IS NOT NULL`).Scan(&present); err != nil {
		return report, fmt.Errorf("read the vault tables: %w", err)
	}
	if !present {
		return report, nil
	}
	rows, err := h.pool.Query(ctx, `SELECT id FROM centry.secrets_key ORDER BY id`)
	if err != nil {
		return report, fmt.Errorf("list the vaults: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return report, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return report, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		report.Vaults++
		if _, _, err := h.openVault(ctx, h.pool, id, false); err != nil {
			if pingErr := h.pool.Ping(ctx); pingErr != nil {
				return report, fmt.Errorf("the database stopped answering: %w", pingErr)
			}
			class := vaultErrorClass(err)
			switch class {
			case "half_written", "absent":
				report.HalfWritten++
			case "key", "ciphertext", "decode":
				report.Failed++
				report.ByClass[class]++
			default:
				return report, fmt.Errorf("a vault could not be read (%s): the check is not proven", class)
			}
		}
	}
	return report, nil
}
