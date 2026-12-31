package storage

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// purgeFakeStore holds keys only. It answers List with the rules of the
// backends (names relative to the bucket prefix, a delimiter folds folders) and
// DeleteBatch, which is all the purger uses.
type purgeFakeStore struct {
	ObjectStore
	keys       map[string]bool
	failDelete string // a storage key that fails to delete
}

func newPurgeFakeStore(keys ...string) *purgeFakeStore {
	s := &purgeFakeStore{keys: map[string]bool{}}
	for _, k := range keys {
		s.keys[k] = true
	}
	return s
}

func (s *purgeFakeStore) List(_ context.Context, q ListQuery) (ListPage, error) {
	base := q.Bucket.BucketPrefix("")
	prefix := base + q.KeyPrefix
	var names []string
	for k := range s.keys {
		if strings.HasPrefix(k, prefix) {
			names = append(names, strings.TrimPrefix(k, base))
		}
	}
	sort.Strings(names)
	page := ListPage{}
	seen := map[string]bool{}
	for _, name := range names {
		if q.Delimiter != "" {
			rest := strings.TrimPrefix(name, q.KeyPrefix)
			if i := strings.Index(rest, q.Delimiter); i >= 0 {
				folder := q.KeyPrefix + rest[:i+1]
				if !seen[folder] {
					seen[folder] = true
					page.CommonPrefixes = append(page.CommonPrefixes, folder)
				}
				continue
			}
		}
		if q.MaxKeys > 0 && len(page.Objects) == int(q.MaxKeys) {
			page.IsTruncated = true
			break
		}
		page.Objects = append(page.Objects, ObjectInfo{Key: name})
	}
	return page, nil
}

func (s *purgeFakeStore) DeleteBatch(_ context.Context, refs []ObjectRef) (BatchResult, error) {
	var result BatchResult
	for _, ref := range refs {
		key := ref.StorageKey("")
		if key == s.failDelete {
			result.Failed = append(result.Failed, BatchError{Key: ref.Key(), Err: ErrAccessDenied})
			continue
		}
		delete(s.keys, key)
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

func (s *purgeFakeStore) left(project string) []string {
	var out []string
	for k := range s.keys {
		if strings.Contains(k, project) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// everyKeyOf is what one project has in the object store: buckets with and
// without a bucket row, and each platform scope that names the project in a key.
func everyKeyOf(project, tenant string) []string {
	return []string{
		"p/" + project + "/b/artifacts/o/report.pdf",
		"p/" + project + "/b/icons/o/a.png",
		"p/" + project + "/b/avatars/o/u.png",
		"p/" + project + "/b/agent-media/o/" + strings.Repeat("a", 64) + ".png",
		"p/" + project + "/b/skill-files/o/" + strings.Repeat("b", 64),
		"p/platform/b/run-evidence/o/" + project + "/runs/r1/s1/in",
		"p/platform/b/code-platform-private/o/" + project + "/" + strings.Repeat("c", 64) + ".cp1",
		"p/platform/b/sandbox-dependencies/o/" + tenant + "/" + project + "/bundle/wheel",
	}
}

func TestPurgeProjectContentRemovesWhatNoBucketRowNames(t *testing.T) {
	a, b := objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2)
	tenants := []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}
	var keys []string
	keys = append(keys, everyKeyOf(a.String(), tenants[0])...)
	keys = append(keys, everyKeyOf(a.String(), tenants[1])...) // the same project under a second tenant hash
	keys = append(keys, everyKeyOf(b.String(), tenants[0])...)
	store := newPurgeFakeStore(keys...)
	purger, err := NewProjectContentPurger(store)
	if err != nil {
		t.Fatal(err)
	}
	purger.WithPictureReferences(namedPictures{}).WithRunEvidenceKeeper(keptRuns{})
	if err := purger.PurgeProjectContent(context.Background(), a); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if left := store.left(a.String()); len(left) != 0 {
		t.Fatalf("objects of the deleted project are left: %v", left)
	}
	if left := store.left(b.String()); len(left) != len(everyKeyOf(b.String(), tenants[0])) {
		t.Fatalf("another project lost objects: %v", left)
	}
	// A repeat finds nothing and is not an error.
	if err := purger.PurgeProjectContent(context.Background(), a); err != nil {
		t.Fatalf("repeat: %v", err)
	}
}

func TestPurgeProjectContentFailureIsReportedAndOtherScopesStillRun(t *testing.T) {
	a := objectids.ProjectIDFromTestNumber(1)
	keys := everyKeyOf(a.String(), strings.Repeat("1", 64))
	store := newPurgeFakeStore(keys...)
	store.failDelete = "p/" + a.String() + "/b/icons/o/a.png"
	purger, _ := NewProjectContentPurger(store)
	purger.WithPictureReferences(namedPictures{}).WithRunEvidenceKeeper(keptRuns{})
	err := purger.PurgeProjectContent(context.Background(), a)
	if err == nil || !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("a failed delete must be reported, got %v", err)
	}
	left := store.left(a.String())
	if len(left) != 1 || left[0] != store.failDelete {
		t.Fatalf("only the failing object may be left, got %v", left)
	}
	store.failDelete = ""
	if err := purger.PurgeProjectContent(context.Background(), a); err != nil {
		t.Fatalf("the retry must finish: %v", err)
	}
	if left := store.left(a.String()); len(left) != 0 {
		t.Fatalf("left after the retry: %v", left)
	}
}

func TestPurgeProjectContentRefusesWithoutAStoreOrProject(t *testing.T) {
	if _, err := NewProjectContentPurger(nil); err == nil {
		t.Fatal("a purger without a store must be refused")
	}
	purger, _ := NewProjectContentPurger(newPurgeFakeStore())
	if err := purger.PurgeProjectContent(context.Background(), objectids.ProjectID{}); err == nil {
		t.Fatal("the zero project must be refused")
	}
}

// namedPictures is the set of pictures that a row names, keyed bucket/project/file.
type namedPictures map[string]struct{}

func (n namedPictures) ReferencedPictures(context.Context) (map[string]struct{}, error) {
	return n, nil
}

type failingPictures struct{}

func (failingPictures) ReferencedPictures(context.Context) (map[string]struct{}, error) {
	return nil, errors.New("the database is down")
}

type keptRuns []string

func (k keptRuns) KeptRunIDs(context.Context, objectids.ProjectID) ([]string, error) { return k, nil }

// A published agent of another project still shows the icon and the agent media of
// its source project. The delete of the source project must not take them.
func TestPurgeKeepsAPictureThatARowOutsideTheProjectNames(t *testing.T) {
	a := objectids.ProjectIDFromTestNumber(1)
	icon := "p/" + a.String() + "/b/icons/o/named.png"
	loose := "p/" + a.String() + "/b/icons/o/nobody.png"
	media := "p/" + a.String() + "/b/agent-media/o/" + strings.Repeat("a", 64) + ".png"
	avatar := "p/" + a.String() + "/b/avatars/o/me.png"
	report := "p/" + a.String() + "/b/artifacts/o/report.pdf"
	store := newPurgeFakeStore(icon, loose, media, avatar, report)
	purger, _ := NewProjectContentPurger(store)
	purger.WithPictureReferences(namedPictures{
		"icons/" + a.String() + "/named.png":                                 {},
		"agent-media/" + a.String() + "/" + strings.Repeat("a", 64) + ".png": {},
	}).WithRunEvidenceKeeper(keptRuns{})
	if err := purger.PurgeProjectContent(context.Background(), a); err != nil {
		t.Fatalf("a kept picture is not a failure: %v", err)
	}
	left := store.left(a.String())
	want := []string{icon, media}
	sort.Strings(want)
	if strings.Join(left, ",") != strings.Join(want, ",") {
		t.Fatalf("left %v, want only the named pictures %v", left, want)
	}
	// Repeatable.
	if err := purger.PurgeProjectContent(context.Background(), a); err != nil {
		t.Fatalf("repeat: %v", err)
	}
}

// When the references cannot be read no picture is deleted, and the purge says so
// and is retried.
func TestPurgeDeletesNoPictureWhenTheReferencesCannotBeRead(t *testing.T) {
	a := objectids.ProjectIDFromTestNumber(1)
	icon := "p/" + a.String() + "/b/icons/o/x.png"
	report := "p/" + a.String() + "/b/artifacts/o/report.pdf"
	for name, pictures := range map[string]PictureReferences{"unreadable": failingPictures{}, "not wired": nil} {
		store := newPurgeFakeStore(icon, report)
		purger, _ := NewProjectContentPurger(store)
		if pictures != nil {
			purger.WithPictureReferences(pictures)
		}
		err := purger.PurgeProjectContent(context.Background(), a)
		if !errors.Is(err, ErrPicturesNotChecked) {
			t.Fatalf("%s: err = %v, want ErrPicturesNotChecked", name, err)
		}
		if left := store.left(a.String()); len(left) != 1 || left[0] != icon {
			t.Fatalf("%s: left %v, want only the picture", name, left)
		}
	}
}

// The content of a run that a legal hold covers, or that an export waits for, stays;
// the purge answers a wait and the rest of the project goes.
func TestPurgeKeepsTheContentOfHeldRuns(t *testing.T) {
	a := objectids.ProjectIDFromTestNumber(1)
	held := "p/platform/b/run-evidence/o/" + a.String() + "/runs/held/s1/in"
	free := "p/platform/b/run-evidence/o/" + a.String() + "/runs/free/s1/in"
	report := "p/" + a.String() + "/b/artifacts/o/report.pdf"
	store := newPurgeFakeStore(held, free, report)
	purger, _ := NewProjectContentPurger(store)
	purger.WithPictureReferences(namedPictures{}).WithRunEvidenceKeeper(keptRuns{"held"})
	err := purger.PurgeProjectContent(context.Background(), a)
	var wait interface{ KeptContent() bool }
	if !errors.As(err, &wait) || !wait.KeptContent() {
		t.Fatalf("err = %v, want the wait for held content", err)
	}
	if left := store.left(a.String()); len(left) != 1 || left[0] != held {
		t.Fatalf("left %v, want only the held run", left)
	}
	// The hold ends: the next pass removes the rest and finishes.
	purger.WithRunEvidenceKeeper(keptRuns{})
	if err := purger.PurgeProjectContent(context.Background(), a); err != nil {
		t.Fatalf("after the hold: %v", err)
	}
	if left := store.left(a.String()); len(left) != 0 {
		t.Fatalf("left after the hold: %v", left)
	}
}

// A purge that does not know which runs a hold or an export keeps deletes no run
// content: the step fails and is tried again, as it does for the pictures.
func TestPurgeDeletesNoRunContentWhenTheKeeperIsMissing(t *testing.T) {
	a := objectids.ProjectIDFromTestNumber(1)
	held := "p/platform/b/run-evidence/o/" + a.String() + "/runs/held/s1/in"
	report := "p/" + a.String() + "/b/artifacts/o/report.pdf"
	store := newPurgeFakeStore(held, report)
	purger, _ := NewProjectContentPurger(store)
	purger.WithPictureReferences(namedPictures{})
	err := purger.PurgeProjectContent(context.Background(), a)
	if !errors.Is(err, ErrRunEvidenceNotChecked) {
		t.Fatalf("err = %v, want ErrRunEvidenceNotChecked", err)
	}
	if left := store.left(a.String()); len(left) != 1 || left[0] != held {
		t.Fatalf("left %v, want only the run content", left)
	}
}
