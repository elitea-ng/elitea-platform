package api

import (
	"os"

	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

// Deployments without a valid master key retain the JSON-only MCP transport.
// No process-local key can provide response recovery after Main replacement.
func mcpResponseCursorCodec() *v2mcp.ResumeCursorCodec {
	ring, err := v2secrets.RingFromEnv(os.LookupEnv)
	if err != nil || ring == nil {
		return nil
	}
	codec, err := v2mcp.NewResumeCursorCodec(ring)
	if err != nil {
		return nil
	}
	return codec
}
