package eliteacore

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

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
// deployment that never saved the section is allowlist (issue 3938). A store that cannot be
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
		if h.markdownImagesLog == nil || h.markdownImagesLog.allow(time.Now()) {
			var suppressed int64
			if h.markdownImagesLog != nil {
				suppressed = h.markdownImagesLog.suppressed.Swap(0)
			}
			slog.WarnContext(ctx, "platform_settings: markdown image host list read failed; reporting allowlist",
				"err", err, "suppressed_since_last", suppressed)
		}
		settings = platformconfig.UnreadableMarkdownImageSettings()
	}
	return string(settings.Mode), platformconfig.EffectiveMarkdownImageHosts(settings, h.artifactImageHosts)
}

// readFailureLogInterval is the least time between two read-failure lines.
const readFailureLogInterval = time.Minute

// readFailureLog lets one read-failure line through per interval and counts
// the failures it holds back, which the next line reports.
type readFailureLog struct {
	last       atomic.Int64 // unix nanoseconds of the last line, 0 for none
	suppressed atomic.Int64
}

// allow reports whether a line may be written at now; a failure it refuses
// is counted.
func (l *readFailureLog) allow(now time.Time) bool {
	last := l.last.Load()
	if last != 0 && now.UnixNano()-last < int64(readFailureLogInterval) {
		l.suppressed.Add(1)
		return false
	}
	if !l.last.CompareAndSwap(last, now.UnixNano()) {
		l.suppressed.Add(1)
		return false
	}
	return true
}
