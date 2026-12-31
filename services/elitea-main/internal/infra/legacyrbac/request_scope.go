package legacyrbac

import (
	"context"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/reqscope"
)

// What one request has already resolved (internal/reqscope).
//
// A project route runs the project gate, the route's permission gate and
// sometimes a second gate for the same caller, project and mode, and each
// resolved the permissions from the database. With a request scope in the
// context, the first answer of a read-only request is kept for reqscope.MaxAge
// and the later gates of the same request reuse it:
//
//   - only the default and developer modes. The administration mode records
//     the acting roles in the audit row and depends on elevations and on the
//     credential, so every call of it reads;
//   - only the pool-backed resolver. A resolver over a transaction reads that
//     transaction's view and is never cached;
//   - only a success. A refusal or a database error is asked again;
//   - the key names everything the answer is made of: the principal's
//     identity fields and credential kind, the mode and the project as the
//     caller wrote it, so two different callers, projects or modes never
//     share an answer;
//   - the answer is copied on the way in and on the way out, so a gate that
//     changes the slice it was given changes nobody else's.
type permissionKey struct {
	principal string
	mode      string
	project   string
}

// principalFingerprint is every field of the principal that the resolution
// of the default and developer modes reads (resolveUserID and the sealed
// check).
func principalFingerprint(p auth.User) string {
	return strings.Join([]string{p.UserID, p.ID, p.TokenID, p.AuthType, string(p.CredentialKind), p.AssistantGrantID}, "\x00")
}

func (r *PostgresResolver) requestScope(ctx context.Context) *reqscope.Scope {
	if r == nil || !r.requestScoped {
		return nil
	}
	return reqscope.From(ctx)
}

func clonePermissions(in auth.PermissionResolution) auth.PermissionResolution {
	if in.Permissions != nil {
		in.Permissions = append([]string{}, in.Permissions...)
	}
	return in
}
