package main

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// newDigestReader reads a version of the converted database, under GUIDs, the way
// the server's reader does after the story that moves its version queries to
// GUIDs (#4476). That story sets it. Until then it is nil on purpose: a reader
// written here would be a second copy of a 150-line projection (the server's
// ResolveCurrentApplicationVersionDetails and its Go reader), and a copy that
// differs by one byte breaks the binding of every governed agent without a sign.
// The test that such a reader must pass is the one that compares its bytes with
// the server's own digest after conversion.
var newDigestReader func(ctx context.Context, tx pgx.Tx, project, application, version uuid.UUID) ([]byte, bool, error)

// digestReaders builds the readers of the definition digests. Before the switch
// it is the server's own reader of a version (the one admission uses), so the
// audit decides "valid" exactly as admission does. No reader of the converted
// database exists yet (the queries of the server still read numbers), so New is
// nil: a database with a valid digest is refused before the first change,
// instead of finishing with digests that no longer match.
func digestReaders(pool *pgxpool.Pool) (guidswitch.DigestReaders, error) {
	versions, err := repos.NewCurrentNestedApplicationVersionRepository(pool)
	if err != nil {
		return guidswitch.DigestReaders{}, err
	}
	return guidswitch.DigestReaders{
		New: newDigestReader,
		Old: func(ctx context.Context, project, application, version int64) ([]byte, bool, error) {
			record, err := versions.ReadCurrentApplicationVersion(ctx, project, application, version)
			if errors.Is(err, storage.ErrContentNotFound) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			return record.VersionDetails, true, nil
		},
	}, nil
}
