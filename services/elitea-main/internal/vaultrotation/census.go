package vaultrotation

import (
	"context"
	"fmt"
	"sort"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// Count is the live rows of one store under one key id.
type Count struct {
	Store string `json:"store"`
	KeyID string `json:"key_id"`
	Rows  int64  `json:"rows"`
}

// Census counts the live rows of the project keys and every table per key
// id. A store whose table does not exist counts nothing. A kid absent from
// the answer holds no row: once the retired kid is absent, and the
// stateless values have had their lifetime, it can leave the ring.
func Census(ctx context.Context, db vaultseal.DB) ([]Count, error) {
	var out []Count
	rows, err := db.Query(ctx, `SELECT COALESCE(NULLIF(key_id, ''), 'legacy'), count(*) FROM centry.secrets_key GROUP BY 1 ORDER BY 1`)
	switch {
	case missingRelation(err):
	case err != nil:
		return nil, fmt.Errorf("vaultrotation: census of project keys: %w", err)
	default:
		for rows.Next() {
			c := Count{Store: ProjectKeysStore}
			if err := rows.Scan(&c.KeyID, &c.Rows); err != nil {
				rows.Close()
				return nil, fmt.Errorf("vaultrotation: census of project keys: %w", err)
			}
			out = append(out, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil && !missingRelation(err) {
			return nil, fmt.Errorf("vaultrotation: census of project keys: %w", err)
		}
	}
	for _, table := range Tables() {
		counts, err := vaultseal.CensusTable(ctx, db, table)
		if err != nil {
			return nil, err
		}
		byKid := map[string]int64{}
		for _, c := range counts {
			byKid[c.KeyID] += c.Rows
		}
		kids := make([]string, 0, len(byKid))
		for kid := range byKid {
			kids = append(kids, kid)
		}
		sort.Strings(kids)
		for _, kid := range kids {
			out = append(out, Count{Store: table.Name, KeyID: kid, Rows: byKid[kid]})
		}
	}
	return out, nil
}

// ByKeyID sums a census per key id.
func ByKeyID(counts []Count) map[string]int64 {
	out := map[string]int64{}
	for _, c := range counts {
		out[c.KeyID] += c.Rows
	}
	return out
}
