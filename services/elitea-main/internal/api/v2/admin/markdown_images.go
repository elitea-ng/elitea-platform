package admin

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// markdownImagesSection is the clients' image host list (ADR-0058 section 3,
// story E3.13, issue 2658). It is LIVE: the platform settings route reads it
// on every call, and the web client applies it to rendered markdown. It is a
// platform section with no narrower permission, like client_telemetry:
// platform.config.view reads it and platform.config.manage (or
// runtime.plugins) saves it. It names no legacy permission (ADR-0059
// decision 2) and is not one of the agent governance sections of R0.15, so
// no migration seeds a permission. Every save is one config.changed security audit event; a save
// that switches the list to open or adds a host raises
// platform.control_disabled (change markdown_images_widened).
func markdownImagesSection() map[string]any {
	const section = platformconfig.SectionMarkdownImages
	defaults := platformconfig.DefaultMarkdownImageSettings()
	return map[string]any{
		"id":     section,
		"access": platformConfigAccess(adminaccess.AreaPlatform),
		"title":  "Markdown Image Hosts",
		"description": "Which hosts the web and desktop clients load an image from when an answer or a message " +
			"shows one in markdown. An image address in model output can carry data out: the browser fetches it " +
			"with no click. Allowlist loads images only from this deployment's own address, the hosts below and the " +
			"object store's public host; any other image shows as a link. Open loads images from any host. A " +
			"deployment that never saved this section uses Allowlist with no hosts, on a new install and an upgrade alike. " +
			"The mobile app never loads a remote image from an answer, whatever this says.",
		"order":          10,
		"icon":           "image",
		"always_visible": true,
		"fields": []map[string]any{
			{
				"key":         platformconfig.KeyMarkdownImagesMode,
				"type":        "string",
				"title":       "Mode",
				"description": "allowlist or open. A deployment that never saved this section is allowlist.",
				"section":     section,
				"default":     string(defaults.Mode),
				"enum": []string{
					string(platformconfig.MarkdownImagesAllowlist), string(platformconfig.MarkdownImagesOpen),
				},
			},
			{
				"key":   platformconfig.KeyMarkdownImagesHosts,
				"type":  "array",
				"items": map[string]any{"type": "string"},
				"title": "Allowed Hosts",
				"description": fmt.Sprintf("Hosts images may load from in allowlist mode: images.example.com, "+
					"images.example.com:8443, or *.example.com (names under example.com only, never example.com "+
					"itself and never an IP address). No scheme, path or CIDR block. This deployment's own address "+
					"needs no entry. At most %d.", platformconfig.MaxMarkdownImageHosts),
				"section":  section,
				"default":  []any{},
				"maxItems": platformconfig.MaxMarkdownImageHosts,
			},
		},
	}
}

// validateMarkdownImagesValues applies the mode vocabulary and the host
// grammar the schema cannot express.
func validateMarkdownImagesValues(section string, values map[string]any) string {
	if section != platformconfig.SectionMarkdownImages {
		return ""
	}
	return platformconfig.ValidateMarkdownImageValues(values)
}

// readMarkdownImagesPriorTx reads the section as stored before a save, under
// a transaction lock, so each event measures the change against the values
// the save actually replaces. nil for every other section.
func readMarkdownImagesPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionMarkdownImages {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:markdown_images'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordMarkdownImagesTx appends the save's config.changed event.
func recordMarkdownImagesTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != platformconfig.SectionMarkdownImages {
		return nil
	}
	return signalconfig.RecordMarkdownImagesConfigChangeTx(ctx, tx, prior, values, markdownImagesPrincipal(ctx, author))
}

// markdownImagesPrincipal names the author as "user:<id>", so the
// platform.control_disabled signal names the administrator as its actor; the
// author string when the principal has no user id.
func markdownImagesPrincipal(ctx context.Context, author string) string {
	if principal, ok := auth.UserFromContext(ctx); ok {
		for _, id := range []string{principal.UserID, principal.ID} {
			if n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64); err == nil && n > 0 {
				return "user:" + strconv.FormatInt(n, 10)
			}
		}
	}
	return strings.TrimSpace(author)
}
