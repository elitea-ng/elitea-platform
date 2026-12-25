package guidswitch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
)

// The digests of Marketplace versions (review of the first round).
//
// The digest of a listing version covers its definition and its requirements
// (marketplace.DigestOf). The switch rewrites one path of the definition,
// model_project_id, so a digest taken before the switch no longer equals the
// digest of the stored definition, and the check that a hired agent still matches
// its listing would fail for every such version. The same digest is pinned by
// installs.digest and by change_requests.marketplace_digest.
//
// Decision 9 of the ADR: the digest is computed again where the old one was
// valid at the moment of the switch, and a digest that did not match before still
// does not match. So two steps: the first reads the versions whose definition
// holds the path, while the numbers are still there, and keeps the old digest of
// each valid one; the second computes the digest again over the converted
// definition and moves the old digest to the new one in the three tables.
// Only versions that hold the path are touched; the others did not change.

const digestHelperTable = StateSchema + ".marketplace_digest"

type marketplaceDigestsBefore struct{}

func (marketplaceDigestsBefore) Name() string { return "marketplace_digests_before" }

func (marketplaceDigestsBefore) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "versions", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		detail := map[string]any{}
		if err := ensureDigestMoves(ctx, tx); err != nil {
			return nil, err
		}
		if exists, err := tableExists(ctx, tx, listingVersionsTable); err != nil || !exists {
			return detail, err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+digestHelperTable+` (
    listing_id bigint NOT NULL,
    old_digest bytea  NOT NULL,
    PRIMARY KEY (listing_id, old_digest)
)`); err != nil {
			return nil, err
		}
		versions, err := readDigestVersions(ctx, tx)
		if err != nil {
			return nil, err
		}
		var valid, invalid int64
		for _, v := range versions {
			ok, err := v.matches()
			if err != nil {
				return nil, err
			}
			if !ok {
				invalid++
				continue
			}
			valid++
			if _, err := tx.Exec(ctx, `INSERT INTO `+digestHelperTable+` (listing_id, old_digest) VALUES ($1, $2) ON CONFLICT DO NOTHING`, v.listing, v.digest); err != nil {
				return nil, err
			}
		}
		detail["valid"], detail["did not match before"] = valid, invalid
		return detail, nil
	}}}, nil
}

type marketplaceDigestsAfter struct{}

func (marketplaceDigestsAfter) Name() string { return "marketplace_digests" }

func (marketplaceDigestsAfter) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "versions", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		detail := map[string]any{}
		if exists, err := tableExists(ctx, tx, digestHelperTable); err != nil || !exists {
			return detail, err
		}
		versions, err := readKeptDigestVersions(ctx, tx)
		if err != nil {
			return nil, err
		}
		var moved, installs, changes int64
		for _, v := range versions {
			var kept bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+digestHelperTable+` WHERE listing_id = $1 AND old_digest = $2)`, v.listing, v.digest).Scan(&kept); err != nil {
				return nil, err
			}
			if !kept {
				continue
			}
			fresh, err := v.compute()
			if err != nil {
				return nil, err
			}
			if bytes.Equal(fresh[:], v.digest) {
				continue
			}
			tag, err := tx.Exec(ctx, `UPDATE `+listingVersionsTable+` SET digest = $3 WHERE listing_id = $1 AND version_id::text = $2 AND digest = $4`, v.listing, v.version, fresh[:], v.digest)
			if err != nil {
				return nil, fmt.Errorf("compute the digest of a listing version again: %w", err)
			}
			moved += tag.RowsAffected()
			if err := recordDigestMove(ctx, tx, listingVersionsTable, fmt.Sprintf("%d/%s", v.listing, v.version), KindListingVersion, v.version, v.digest, fresh[:]); err != nil {
				return nil, err
			}
			// The installs and the requests that pinned the old digest of this
			// listing pin the new one. The old digest is the same for every
			// version with the same definition, and so is the new one.
			tag, err = tx.Exec(ctx, `UPDATE elitea_marketplace.installs SET digest = $2 WHERE listing_id = $1 AND digest = $3`, v.listing, fresh[:], v.digest)
			if err != nil {
				return nil, err
			}
			installs += tag.RowsAffected()
			tag, err = tx.Exec(ctx, `UPDATE elitea_lifecycle.change_requests SET marketplace_digest = $2 WHERE marketplace_listing_id = $1 AND marketplace_digest = $3`, v.listing, fresh[:], v.digest)
			if err != nil {
				return nil, err
			}
			changes += tag.RowsAffected()
		}
		detail["versions"], detail["installs"], detail["change requests"] = moved, installs, changes
		return detail, nil
	}}}, nil
}

type digestVersion struct {
	listing      int64
	version      string
	digest       []byte
	definition   json.RawMessage
	requirements []byte
}

// readDigestVersions reads the versions that the switch can change: the
// definition holds the rewritten path (model_project_id) or a stored URL that
// the step media-urls rewrites (it runs between the two reads).
func readDigestVersions(ctx context.Context, tx pgx.Tx) ([]digestVersion, error) {
	return queryDigestVersions(ctx, tx, `
 WHERE definition::text LIKE '%model_project_id%' OR definition::text ~ $1`, mediaURLFilter)
}

// readKeptDigestVersions reads, after the rewrite, the versions whose old digest
// was valid at the start: the helper table names them by listing and digest, and
// the digest is still the old one until it is computed again.
func readKeptDigestVersions(ctx context.Context, tx pgx.Tx) ([]digestVersion, error) {
	return queryDigestVersions(ctx, tx, `
 WHERE (listing_id, digest) IN (SELECT listing_id, old_digest FROM `+digestHelperTable+`)`)
}

func queryDigestVersions(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]digestVersion, error) {
	rows, err := tx.Query(ctx, `
SELECT listing_id, version_id::text, digest, definition, requirements
  FROM `+listingVersionsTable+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the digests of the listing versions: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (digestVersion, error) {
		var v digestVersion
		err := r.Scan(&v.listing, &v.version, &v.digest, &v.definition, &v.requirements)
		return v, err
	})
}

// compute is marketplace.DigestOf over the stored definition and requirements.
func (v digestVersion) compute() ([32]byte, error) {
	var reqs marketplace.Requirements
	if err := json.Unmarshal(v.requirements, &reqs); err != nil {
		return [32]byte{}, fmt.Errorf("read the requirements of a listing version: %w", err)
	}
	return marketplace.DigestOf(v.definition, reqs)
}

func (v digestVersion) matches() (bool, error) {
	fresh, err := v.compute()
	// A definition that cannot be read has no valid digest.
	return err == nil && bytes.Equal(fresh[:], v.digest), nil
}
