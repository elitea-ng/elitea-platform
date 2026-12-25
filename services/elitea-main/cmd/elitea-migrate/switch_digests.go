package main

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// digestReaders builds the readers of the definition digests.
//
// Old reads a version of the database that is not converted, under the numbers,
// with the frozen copy of the query that the old digests were computed over
// (guidswitch.LegacyVersionReader): the server reads GUIDs only, so its own
// reader cannot read that database any more.
//
// New is the server's own reader of a version (the one admission uses). It runs
// after the conversion, when the project schemas carry their GUID names, so the
// digest that the step writes is the digest that admission computes. The read
// does not use the transaction of the unit: the rows it reads were converted by
// the steps before it, which are committed.
func digestReaders(pool *pgxpool.Pool) (guidswitch.DigestReaders, error) {
	versions, err := repos.NewCurrentNestedApplicationVersionRepository(pool)
	if err != nil {
		return guidswitch.DigestReaders{}, err
	}
	return guidswitch.DigestReaders{
		Old: guidswitch.LegacyVersionReader(pool),
		New: func(ctx context.Context, _ pgx.Tx, project, application, version uuid.UUID) ([]byte, bool, error) {
			record, err := versions.ReadCurrentApplicationVersion(ctx,
				objectids.ProjectID(project), objectids.ApplicationID(application), objectids.ApplicationVersionID(version))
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
