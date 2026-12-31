package runtimecomposition

import (
	"context"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/extract"
)

// attachmentExtractorWarmTimeout bounds the start-up compilation of the PDF
// engine. A failure is logged and changes nothing else: the first PDF then
// compiles the module itself.
const attachmentExtractorWarmTimeout = 2 * time.Minute

// warmAttachmentExtractor compiles the PDF engine in the background.
func warmAttachmentExtractor(extractor *extract.Extractor, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithTimeout(context.Background(), attachmentExtractorWarmTimeout)
	defer cancel()
	started := time.Now()
	if err := extractor.Warm(ctx); err != nil {
		logger.Warn("attachment pdf engine warm-up failed; the first pdf compiles it", "error", err)
		return
	}
	logger.Info("attachment pdf engine compiled", "duration_ms", time.Since(started).Milliseconds())
}

// warmAfterReady runs warm once ready is closed, and never if ctx ends first.
// A nil ready means no readiness gate exists (a test, a tool), and warm runs at
// once. The PDF engine compiles for seconds of CPU; started with the process,
// it competes with the first readiness checks inside the pod's CPU limit and
// the pod takes traffic while it is still compiling. Started after the first
// readiness pass, the checks run first.
func warmAfterReady(ctx context.Context, ready <-chan struct{}, warm func()) {
	if ready != nil {
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
	}
	warm()
}
