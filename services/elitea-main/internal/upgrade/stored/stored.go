// Package stored is step B6.5 of the upgrade: the stored files and the vector
// points get their GUID names and keys, inside the window, on the copy.
//
// Two passes run side by side. The object pass copies each file under the name
// that holds the project's GUID, on the storage side, many at a time. The vector
// pass writes the GUID keys onto the points. The object pass must start after the
// last old server stopped; the pass that does so, and finds the two names equal,
// is the proof.
//
// The step does not wait for the upload addresses that old servers gave out
// (valid for 15 minutes). Bytes that a client sends to such an address after the
// servers stopped land under the old name, and they count only if the client
// then tells the platform that the upload is done. The old servers are gone by
// then, and the new platform does not accept the old project number that the
// client holds (objectids.ParseProjectID refuses it), so the file is not
// registered whatever the objects look like. A file that was registered had its
// bytes in the store before the server wrote its row, so before the servers
// stopped, and the pass sees it. If the platform goes back, the old names are the
// ones in use and every such upload lands where it should.
//
// The package knows the passes only through two small interfaces, so its order
// and its proofs are tested without a database or a store.
package stored

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorguids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// Names in the ledger of the upgrade.
const (
	// PrefixKind is upgrade.StoredPrefixKind: the ledger kind of the project GUIDs
	// that a pass has put objects under.
	PrefixKind = upgrade.StoredPrefixKind
	// SurveyKind (scope run) holds the counts that the survey (A2) read, under
	// the keys SurveyObjects and SurveyPoints, as decimal text. They only serve
	// the estimate in the log.
	SurveyKind    = "survey"
	SurveyObjects = "objects"
	SurveyPoints  = "points"
)

// Workers of the window. The design fixes them: they are not settings.
const (
	// ObjectWorkers is how many objects are settled at the same time.
	ObjectWorkers = 32
	// ProjectWorkers is how many projects are compared at the same time.
	ProjectWorkers = 4
	// ProgressEvery is how often a pass logs its speed.
	ProgressEvery = time.Minute
)

// Objects is the object pass on the copy.
type Objects interface {
	// Projects lists the projects of the copy with the GUID each has now.
	Projects(ctx context.Context) ([]guidnames.Project, error)
	// DBTime is the clock of the database. The proof compares times that the
	// database wrote with a moment of this process.
	DBTime(ctx context.Context) (time.Time, error)
	Pass(ctx context.Context, o guidnames.PassOptions) error
	Status(ctx context.Context) (guidnames.Status, error)
}

// Vectors is the vector pass on the copy.
type Vectors interface {
	Pass(ctx context.Context, o vectorguids.Options) error
	Status(ctx context.Context) (vectorguids.Status, error)
}

// Runner is upgrade.StoredObjects.
type Runner struct {
	Objects Objects
	// Vectors is nil for a deployment that has no vector store.
	Vectors Vectors
	// NoObjectStore is for a deployment with no object store (the artifacts are
	// switched off). It has no stored object to copy, so no object pass runs and
	// no proof of equal names is asked. The vector pass is not affected.
	NoObjectStore bool
	// Every is how often a pass logs its speed. Zero is ProgressEvery.
	Every time.Duration
}

var _ upgrade.StoredObjects = (*Runner)(nil)

// Run does both passes and returns when each project is equal, proven by a pass
// that started after the last old server stopped.
func (r *Runner) Run(ctx context.Context, env upgrade.Env, in upgrade.StoredObjectsInput) error {
	if in.LastWriterStopped.IsZero() {
		return errors.New("stored objects: the moment the last writer stopped is not known, so the proof of equal names cannot be asked")
	}
	every := r.Every
	if every <= 0 {
		every = ProgressEvery
	}
	log := env.Log

	if err := r.recordPrefixes(ctx, env); err != nil {
		return err
	}
	provenFrom, err := r.provenFrom(ctx, env, in.LastWriterStopped)
	if err != nil {
		return err
	}
	expectedObjects, expectedPoints := surveyed(ctx, env)

	// The object pass and the vector pass run side by side.
	group, gctx := errgroup.WithContext(ctx)
	if !r.NoObjectStore {
		group.Go(func() error {
			err := r.Objects.Pass(gctx, guidnames.PassOptions{
				ObjectWorkers: ObjectWorkers, ProjectWorkers: ProjectWorkers, ProgressEvery: every, ExpectedObjects: expectedObjects,
				// The writers are fenced and proven stopped (LastWriterStopped is set): a mark that
				// is pending was left by an instance of this pass that was killed, so it is settled
				// now and not after the grace of a live platform.
				WritersStopped: true,
			})
			if err != nil {
				return objectsError(err)
			}
			return nil
		})
	}
	if r.Vectors != nil {
		group.Go(func() error {
			err := r.Vectors.Pass(gctx, vectorguids.Options{
				Since: in.LastWriterStopped, Fast: true, ProgressEvery: every, ExpectedPoints: expectedPoints,
			})
			if err != nil {
				return vectorsError(err)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}

	if r.NoObjectStore {
		log.InfoContext(ctx, "stored objects: the deployment has no object store; there are no objects to copy")
	} else {
		// The pass started after the last writer stopped, so it saw every file that the
		// platform had registered. The fence is proven once more before the proof is read.
		if err := env.ProveFence(ctx); err != nil {
			return fmt.Errorf("stored objects: the fence is not proven before the proof of equal names: %w", err)
		}
		if err := r.proveObjects(ctx, env, provenFrom); err != nil {
			return err
		}
	}
	if err := r.proveVectors(ctx, env, in.LastWriterStopped); err != nil {
		return err
	}
	log.InfoContext(ctx, "stored objects: every object has its name with the project GUID, and every point its keys")
	return nil
}

// provenFrom is the moment that the pass which proves the names equal must start
// after: the moment the last writer stopped, seen with the clock of the database.
// The proof compares it with times that the database wrote, so a database clock
// that is ahead pushes it back. A clock that differs by more than the margin is
// not trusted.
func (r *Runner) provenFrom(ctx context.Context, env upgrade.Env, lastWriterStopped time.Time) (time.Time, error) {
	margin := env.Bounds.ClockMargin
	at := lastWriterStopped
	dbNow, err := r.Objects.DBTime(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("stored objects: read the clock of the database: %w", err)
	}
	skew := dbNow.Sub(env.Clock.Now())
	if skew > margin || -skew > margin {
		return time.Time{}, fmt.Errorf("stored objects: the clock of the database differs from the clock of the job by %s, more than the %s margin; the proof of equal names would not be safe", skew.Round(time.Second), margin)
	}
	if skew > 0 {
		at = at.Add(skew)
	}
	return at, nil
}

// recordPrefixes saves every project GUID before a pass puts an object under it.
// A GUID that differs from one an earlier attempt used for the same number is
// said in the log: the objects of the earlier one stay until the clean-up.
func (r *Runner) recordPrefixes(ctx context.Context, env upgrade.Env) error {
	projects, err := r.Objects.Projects(ctx)
	if err != nil {
		return fmt.Errorf("stored objects: list the projects: %w", err)
	}
	known, err := env.Ledger.Saved(ctx, upgrade.ScopeStable, PrefixKind)
	if err != nil {
		return fmt.Errorf("stored objects: read the saved prefixes: %w", err)
	}
	earlier := map[string][]string{}
	for key := range known {
		number, guid, ok := strings.Cut(key, "|")
		if ok {
			earlier[number] = append(earlier[number], guid)
		}
	}
	changed := 0
	for _, p := range projects {
		number := strconv.FormatInt(p.ID, 10)
		if _, err := env.Ledger.SaveOnce(ctx, upgrade.ScopeStable, PrefixKind, number+"|"+p.GUID.String(), []byte("1")); err != nil {
			return fmt.Errorf("stored objects: save a prefix: %w", err)
		}
		if guids := earlier[number]; len(guids) > 0 && !contains(guids, p.GUID.String()) {
			changed++
		}
	}
	if changed > 0 {
		env.Log.WarnContext(ctx, "stored objects: projects have another GUID than in an earlier attempt; the objects of the earlier GUIDs stay until the clean-up", "projects", changed)
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// proveObjects asks for the equality proof: both lists compared and found equal
// by a pass that started after the last writer stopped.
func (r *Runner) proveObjects(ctx context.Context, env upgrade.Env, since time.Time) error {
	st, err := r.Objects.Status(ctx)
	if err != nil {
		return fmt.Errorf("stored objects: read the state of the copies: %w", err)
	}
	if st.EqualSince(since) {
		return nil
	}
	var why []string
	for _, s := range st.Stores {
		line := fmt.Sprintf("store %s: %d of %d projects equal, %d objects pending, %d failed", s.Store, s.EqualProjects, s.Projects, s.Pending, s.Failed)
		for i, e := range s.Errors {
			if i == 3 {
				break
			}
			line += fmt.Sprintf("; project %d: %s", e.ProjectID, e.Error)
		}
		why = append(why, line)
	}
	if len(st.Stores) == 0 {
		why = append(why, "no object store is registered")
	}
	err = fmt.Errorf("stored objects: the two names of the objects are not proven equal by a pass that started after %s (%s)", since.UTC().Format(time.RFC3339), strings.Join(why, " | "))
	env.Log.ErrorContext(ctx, "stored objects: no proof of equal names", "err", err)
	return err
}

// proveVectors asks that every project was compared after the last writer
// stopped and found complete.
func (r *Runner) proveVectors(ctx context.Context, env upgrade.Env, since time.Time) error {
	if r.Vectors == nil {
		env.Log.InfoContext(ctx, "stored objects: the deployment has no vector store; no points to stamp")
		return nil
	}
	st, err := r.Vectors.Status(ctx)
	if err != nil {
		return fmt.Errorf("stored objects: read the state of the vector keys: %w", err)
	}
	if st.Ask(since) {
		return nil
	}
	line := st.Proves
	for i, e := range st.Errors {
		if i == 3 {
			break
		}
		line += fmt.Sprintf("; project %d: %s", e.ProjectID, e.Error)
	}
	return fmt.Errorf("stored objects: the GUID keys of the vector points are not complete: %s", line)
}

// objectsError marks the cases that no rule can settle.
func objectsError(err error) error {
	if errors.Is(err, guidnames.ErrNameTooLong) {
		return upgrade.Refuse(fmt.Errorf("stored objects: %w", err))
	}
	return fmt.Errorf("stored objects: the object pass failed: %w", err)
}

func vectorsError(err error) error {
	if errors.Is(err, vectorguids.ErrConflict) {
		return upgrade.Refuse(fmt.Errorf("stored objects: %w", err))
	}
	return fmt.Errorf("stored objects: the vector pass failed: %w", err)
}

// surveyed reads the counts that A2 saved. A missing or odd value is zero: the
// estimate is left out, nothing else depends on it.
func surveyed(ctx context.Context, env upgrade.Env) (objects, points int64) {
	saved, err := env.Ledger.Saved(ctx, upgrade.ScopeRun, SurveyKind)
	if err != nil {
		return 0, 0
	}
	objects, _ = strconv.ParseInt(string(saved[SurveyObjects]), 10, 64)
	points, _ = strconv.ParseInt(string(saved[SurveyPoints]), 10, 64)
	return max(objects, 0), max(points, 0)
}
