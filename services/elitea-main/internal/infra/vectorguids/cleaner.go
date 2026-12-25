package vectorguids

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

// ErrKept is returned when the clean-up left old points on purpose. The caller
// logs it and goes on: the old points hold space and nothing else.
var ErrKept = errors.New("vector guids: old points were left in place")

// cleanRounds bounds how often the clean-up lists again: a call that lists is
// cut at a bound, and the points it dropped are gone from the next listing.
const cleanRounds = 50

// Cleaner is the clean-up after the keep time (ADR-0068). It runs on the
// converted database, after the swap: the old points of the projects that moved
// are deleted (toolkit index points only lose their number keys), and so are
// those of the projects that were already gone at the upgrade.
type Cleaner struct {
	pool    *pgxpool.Pool
	vectors Vectors
	logger  *slog.Logger
}

// NewCleaner reads the project map from pool, the converted database.
func NewCleaner(pool *pgxpool.Pool, vectors Vectors, logger *slog.Logger) *Cleaner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Cleaner{pool: pool, vectors: vectors, logger: logger}
}

// RemoveNumberKeys deletes the old points that the move copied, and removes the
// number keys of the points that stayed. It deletes nothing it cannot tie to a
// project of the map: a project number that is in no row of the map is one that
// was gone at the upgrade, and only then are its points all dropped. The service
// refuses to delete the old points of a source in which the project has no copy;
// those groups are kept, and the call reports ErrKept.
func (c *Cleaner) RemoveNumberKeys(ctx context.Context) error {
	guids, err := c.projectMap(ctx)
	if err != nil {
		return err
	}
	if len(guids) == 0 {
		// Every live project is in the map. An empty map next to points is a
		// database that is not the converted one, and nothing is deleted.
		return fmt.Errorf("%w: the map of project numbers is empty", ErrKept)
	}
	kept := map[string]bool{}
	var dropped int
	for round := 0; round < cleanRounds; round++ {
		projects, err := c.listProjects(ctx)
		if err != nil {
			return err
		}
		progress := false
		for _, project := range projects {
			groups, err := c.listGroups(ctx, project.GetProjectNumber())
			if err != nil {
				return err
			}
			for _, group := range groups {
				id := groupID(project.GetProjectNumber(), group)
				if kept[id] {
					continue
				}
				switch err := c.drop(ctx, project.GetProjectNumber(), guids[project.GetProjectNumber()], group); {
				case err == nil:
					progress = true
					dropped++
				case status.Code(err) == codes.FailedPrecondition:
					kept[id] = true
					c.logger.WarnContext(ctx, "vector guids: old points stay: the project has no copy in this source",
						"project_number", project.GetProjectNumber(), "source", group.GetSource().String(), "points", group.GetPoints())
				default:
					return fmt.Errorf("vector guids: clean up the old points of project %s: %w", project.GetProjectNumber(), err)
				}
			}
		}
		if !progress {
			break
		}
	}
	c.logger.InfoContext(ctx, "vector guids: old points cleaned up", "groups", dropped, "kept", len(kept))
	if len(kept) > 0 {
		return fmt.Errorf("%w: %d groups have no copy and stay", ErrKept, len(kept))
	}
	return nil
}

func groupID(project string, group *vectorv1.OldKeyGroup) string {
	space := group.GetSpace()
	return fmt.Sprintf("%s/%s/%d/%d/%s/%s", project, space.GetModelSlug(), space.GetDimension(), int32(group.GetSource()), group.GetNamespaceId(), group.GetOwner())
}

// projectMap reads the GUID of every project number. The upgrade left the map in
// elitea_audit.guid_number_map, which only the owner role reads. If the role of
// the clean-up cannot read it, the record of the vector pass is the second
// source: it holds the number and the GUID of every project the pass moved.
// With neither, the points are kept.
func (c *Cleaner) projectMap(ctx context.Context) (map[string]string, error) {
	out, err := c.readMap(ctx, `SELECT old_number::text, guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project'`)
	if err == nil {
		return out, nil
	}
	if !isUnreadable(err) {
		return nil, fmt.Errorf("vector guids: read the map of project numbers: %w", err)
	}
	out, second := c.readMap(ctx, `SELECT project_id::text, guid::text FROM elitea_runtime.vector_guid_projects`)
	if second == nil {
		return out, nil
	}
	if !isUnreadable(second) {
		return nil, fmt.Errorf("vector guids: read the record of the vector pass: %w", second)
	}
	return nil, fmt.Errorf("%w: neither the map of project numbers nor the record of the vector pass can be read", ErrKept)
}

func (c *Cleaner) readMap(ctx context.Context, query string) (map[string]string, error) {
	rows, err := c.pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	type pair struct{ number, guid string }
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair, error) {
		var p pair
		return p, row.Scan(&p.number, &p.guid)
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		out[p.number] = p.guid
	}
	return out, nil
}

// isUnreadable reports a table that is missing or that the role may not read.
func isUnreadable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000" || pgErr.Code == "42501" || pgErr.Code == "42703" || pgErr.Code == "22P02")
}

func (c *Cleaner) listProjects(ctx context.Context) ([]*vectorv1.OldKeyProject, error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := c.vectors.ListOldKeyProjects(callCtx, &vectorv1.ListOldKeyProjectsRequest{})
	if err != nil {
		return nil, fmt.Errorf("vector guids: list the projects with old points: %w", err)
	}
	return response.GetProjects(), nil
}

func (c *Cleaner) listGroups(ctx context.Context, number string) ([]*vectorv1.OldKeyGroup, error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := c.vectors.ListOldKeyGroups(callCtx, &vectorv1.ListOldKeyGroupsRequest{ProjectNumber: number})
	if err != nil {
		return nil, fmt.Errorf("vector guids: list the old points of project %s: %w", number, err)
	}
	return response.GetGroups(), nil
}

// drop deletes the old points of one group. guid is empty for a project that is
// not in the map.
func (c *Cleaner) drop(ctx context.Context, number, guid string, group *vectorv1.OldKeyGroup) error {
	// The memory of an agent has no copy to wait for: its text is in the
	// database, and the server embeds every active entry again under its GUID.
	if group.GetSource() == vectorv1.Source_SOURCE_AGENT_MEMORY {
		guid = ""
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err := c.vectors.DropOldKeys(callCtx, &vectorv1.DropOldKeysRequest{ProjectNumber: number, Group: group, ProjectGuid: guid})
	return err
}
