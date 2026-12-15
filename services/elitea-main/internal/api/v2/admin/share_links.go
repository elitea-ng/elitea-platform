package admin

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// shareLinksSection is the longest lifetime a share link may be created with
// (issue 3749). LIVE: the share-link create route reads it on every call and
// refuses a longer expiry, and the platform settings route publishes it so the
// share dialog offers only what the server accepts. A platform section with no
// narrower permission, like markdown_images. Every save is one config.changed
// security audit event.
func shareLinksSection() map[string]any {
	const section = platformconfig.SectionShareLinks
	return map[string]any{
		"id":     section,
		"access": platformConfigAccess(adminaccess.AreaPlatform),
		"page":   configPageFeatures,
		"title":  "Share Links",
		"description": "How long a link that shares a conversation may live. Anyone who holds a link can read the " +
			"conversation until it expires or its owner revokes it, so the longest lifetime is set here. The share " +
			"dialog offers only expiries up to this value. Never lets a link have no expiry; choose it only if you " +
			"accept links that stay readable until someone revokes them. Changing this limits links created from " +
			"then on; links already issued keep their dates.",
		"order": 17,
		"icon":  "link",
		"fields": []map[string]any{
			{
				"key":         platformconfig.KeyShareLinkMaxLifetime,
				"type":        "string",
				"title":       "Longest share-link lifetime",
				"description": "1d, 7d, 30d, 90d, 1y or never. A deployment that never saved this is 30d.",
				"section":     section,
				"default":     string(platformconfig.DefaultShareLinkMaxLifetime),
				"enum":        []string{"1d", "7d", "30d", "90d", "1y", "never"},
			},
		},
	}
}

// readShareLinksPriorTx reads the section as stored before a save, under a
// transaction lock. nil for every other section.
func readShareLinksPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionShareLinks {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:share_links'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordShareLinksTx appends the save's config.changed event.
func recordShareLinksTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != platformconfig.SectionShareLinks {
		return nil
	}
	return signalconfig.RecordShareLinksConfigChangeTx(ctx, tx, prior, values, markdownImagesPrincipal(ctx, author))
}
