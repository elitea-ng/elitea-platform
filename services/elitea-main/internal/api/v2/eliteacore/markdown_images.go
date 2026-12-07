package eliteacore

import (
	"context"
	"log/slog"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// WithArtifactImageHosts sets the object store's public hosts
// (storage.PublicImageHosts): the hosts a presigned artifact URL names. The
// platform settings route adds them to the markdown image host list in
// allowlist mode, so an image the platform itself stored still renders.
// Empty when artifacts are served through this deployment's own address.
func WithArtifactImageHosts(hosts []string) Option {
	return func(handler *Handler) { handler.artifactImageHosts = slices.Clone(hosts) }
}

// WithMarkdownImagesLoader replaces the read of the markdown_images section
// (tests).
func WithMarkdownImagesLoader(load func(context.Context) (platformconfig.MarkdownImageSettings, error)) Option {
	return func(handler *Handler) { handler.markdownImagesLoad = load }
}

// markdownImages is the mode and the effective host list the platform
// settings route publishes (ADR-0058 E3.13, issue 2658): the configured
// hosts plus the artifact hosts in allowlist mode, no host in open mode. A
// deployment that never saved the section is open. A store that cannot be
// read answers allowlist with the artifact hosts only: a database fault never
// opens the control, and the client still loads images from the deployment's
// own origin.
func (h *Handler) markdownImages(ctx context.Context) (string, []string) {
	load := h.markdownImagesLoad
	if load == nil {
		load = func(ctx context.Context) (platformconfig.MarkdownImageSettings, error) {
			return platformconfig.LoadMarkdownImageSettings(ctx, h.pool)
		}
	}
	settings, err := load(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "platform_settings: markdown image host list read failed; reporting allowlist", "err", err)
		settings = platformconfig.UnreadableMarkdownImageSettings()
	}
	return string(settings.Mode), platformconfig.EffectiveMarkdownImageHosts(settings, h.artifactImageHosts)
}
