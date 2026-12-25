// Package migrations owns the immutable SQL migration corpus embedded in the
// migration binary. Application servers may inspect this corpus, but they do
// not apply it during normal startup.
package migrations

import "embed"

// Files contains the independently versioned shared, tenant and agent-state
// histories.
//
//go:embed shared/*.sql tenant/*.sql agentstate/*.sql
var Files embed.FS

// IDColumns is the list of id columns and JSON id paths (id_columns.json): for
// each one, whether it becomes a GUID at the switch and what to do with a number
// whose object is gone. "elitea-migrate switch" reads it; the CI gate keeps it
// complete.
//
//go:embed id_columns.json
var IDColumns []byte
