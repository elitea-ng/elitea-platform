package storage

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
)

// codePlatformPrivateBucket is the platform scope of the request and response
// frames of code execution. The project is the first part of every key.
const codePlatformPrivateBucket = "code-platform-private"

// purgePageSize is how many names one list and one delete handle.
const purgePageSize = 500

// ProjectContentPurger removes what a project has in the object store, also the
// content that no bucket row names. The delete of a project lists the bucket
// rows to find its files, so a file in a bucket without a row (icons, avatars,
// agent media, skill files) and a file in a platform scope that carries the
// project in its key (run evidence, code frames, sandbox packages) stayed.
//
// The purger does not use a row. It lists the whole project prefix, and then
// the platform scopes by the project in their keys, so a new bucket name is
// covered without a change here. It is safe to repeat: it finds only what is left.
type ProjectContentPurger struct {
	store ObjectStore
	// pictures says which pictures a row outside the project still names. Nil: no
	// picture is deleted (and the step says so), because it could not be known.
	pictures PictureReferences
	// runs names the runs whose content a legal hold or a waiting export keeps.
	// Nil: nothing is kept.
	runs RunEvidenceKeeper
}

// PictureReferences is the global set of the pictures that any row names, keyed
// `{bucket}/{project}/{file}` (repos.AgentMediaReferencesRepository).
type PictureReferences interface {
	ReferencedPictures(ctx context.Context) (map[string]struct{}, error)
}

// RunEvidenceKeeper names the runs of a project whose content must stay: under a
// legal hold, or not yet received by an enabled export sink (repos.RunSteps).
type RunEvidenceKeeper interface {
	KeptRunIDs(ctx context.Context, project objectids.ProjectID) ([]string, error)
}

// ErrContentKept reports that the purge left content that a legal hold or a
// waiting export keeps. It is a wait, not a failure: the project delete tries again
// later, and the content goes when the hold ends.
var ErrContentKept error = contentKeptError{}

// contentKeptError is ErrContentKept. The project delete reads KeptContent to
// tell a wait from a failure without importing this package.
type contentKeptError struct{}

func (contentKeptError) Error() string {
	return "storage: content of the project is kept by a legal hold or a waiting export"
}

// KeptContent is true: the purge is waiting, not failing.
func (contentKeptError) KeptContent() bool { return true }

// ErrRunEvidenceNotChecked reports that run content of the project was not
// deleted because the runs that a hold or an export keeps could not be known.
// The delete tries again.
var ErrRunEvidenceNotChecked = errors.New("storage: the run content of the project was not deleted: the runs that a legal hold or an export keeps could not be read")

// ErrPicturesNotChecked reports that a picture of the project was not deleted
// because the set of rows that name pictures could not be read. The delete tries
// again.
var ErrPicturesNotChecked = errors.New("storage: the pictures of the project were not deleted: the rows that name pictures could not be read")

// pictureBuckets are the buckets of pictures that a published, installed or
// mirrored agent of another project may still show.
var pictureBuckets = map[string]bool{"icons": true, "avatars": true, "agent-media": true}

// WithPictureReferences supplies the set of named pictures.
func (p *ProjectContentPurger) WithPictureReferences(references PictureReferences) *ProjectContentPurger {
	p.pictures = references
	return p
}

// WithRunEvidenceKeeper supplies the runs whose content stays.
func (p *ProjectContentPurger) WithRunEvidenceKeeper(keeper RunEvidenceKeeper) *ProjectContentPurger {
	p.runs = keeper
	return p
}

// NewProjectContentPurger builds the purger over the platform object store.
func NewProjectContentPurger(store ObjectStore) (*ProjectContentPurger, error) {
	if store == nil {
		return nil, errors.New("storage: a project content purger needs an object store")
	}
	return &ProjectContentPurger{store: store}, nil
}

// PurgeProjectContent deletes every object of project: everything under its
// prefix, and its objects in the platform scopes. It does not stop at the first
// failure of a scope, so one failing scope does not hide the others, and it
// answers the failures joined. After a nil answer a listing finds nothing.
func (p *ProjectContentPurger) PurgeProjectContent(ctx context.Context, project objectids.ProjectID) error {
	if !project.Valid() {
		return fmt.Errorf("%w: invalid project", ErrInvalidKey)
	}
	root, err := NewProjectRef(project.String())
	if err != nil {
		return err
	}
	var kept bool
	failures := []error{
		// A picture that a row names stays and does not make the delete wait: nil.
		p.purge(ctx, root, "", func(name string) (ObjectRef, error) { return root.Named(name), nil }, p.pictureKeeper(project), nil),
	}
	failures = append(failures, p.purgeEvidence(ctx, project, &kept))
	failures = append(failures, p.purgeScope(ctx, codePlatformPrivateBucket, project.String()+"/"))
	failures = append(failures, p.purgeSandbox(ctx, project))
	if err := errors.Join(failures...); err != nil {
		return err
	}
	if kept {
		return ErrContentKept
	}
	return nil
}

// purgeEvidence deletes the run evidence content of the project, except the runs
// that a legal hold or a waiting export keeps.
func (p *ProjectContentPurger) purgeEvidence(ctx context.Context, project objectids.ProjectID, kept *bool) error {
	bucket, err := NewPlatformBucketRef(runevidence.ContentBucket)
	if err != nil {
		return err
	}
	var keep func(ctx context.Context, name string) (bool, error)
	if p.runs == nil {
		// No keeper: nothing is deleted, as with the pictures. Held content must
		// never go because a source was not composed.
		keep = func(context.Context, string) (bool, error) { return true, ErrRunEvidenceNotChecked }
	} else {
		held, err := p.runs.KeptRunIDs(ctx, project)
		if err != nil {
			return fmt.Errorf("read the runs that keep their content: %w", err)
		}
		set := make(map[string]bool, len(held))
		for _, id := range held {
			set[id] = true
		}
		prefix := project.String() + "/runs/"
		keep = func(_ context.Context, name string) (bool, error) {
			rest, ok := strings.CutPrefix(name, prefix)
			if !ok {
				return false, nil
			}
			run, _, _ := strings.Cut(rest, "/")
			id, err := url.PathUnescape(run)
			if err != nil {
				id = run
			}
			return set[id], nil
		}
	}
	return p.purge(ctx, bucket, project.String()+"/", func(name string) (ObjectRef, error) {
		return NewPlatformObjectRef(runevidence.ContentBucket, name)
	}, keep, kept)
}

// pictureKeeper keeps a picture that a row names. It reads the set of references
// once, when the first picture is met, and a failed read keeps every picture and
// fails the purge: no picture is deleted unchecked.
func (p *ProjectContentPurger) pictureKeeper(project objectids.ProjectID) func(ctx context.Context, name string) (bool, error) {
	var set map[string]struct{}
	return func(ctx context.Context, name string) (bool, error) {
		bucket, file, ok := projectObjectName(name)
		if !ok || !pictureBuckets[bucket] {
			return false, nil
		}
		if p.pictures == nil {
			return true, ErrPicturesNotChecked
		}
		if set == nil {
			references, err := p.pictures.ReferencedPictures(ctx)
			if err != nil {
				return true, fmt.Errorf("%w: %w", ErrPicturesNotChecked, err)
			}
			set = references
		}
		_, named := set[bucket+"/"+project.String()+"/"+file]
		return named, nil
	}
}

// projectObjectName splits the name of an object listed under a project ("b/<bucket>/o/<key>").
func projectObjectName(name string) (bucket, key string, ok bool) {
	rest, found := strings.CutPrefix(name, "b/")
	if !found {
		return "", "", false
	}
	bucket, key, found = strings.Cut(rest, "/o/")
	return bucket, key, found && bucket != "" && key != ""
}

// purgeScope deletes the objects of one platform scope under prefix.
func (p *ProjectContentPurger) purgeScope(ctx context.Context, scope, prefix string) error {
	bucket, err := NewPlatformBucketRef(scope)
	if err != nil {
		return err
	}
	return p.purge(ctx, bucket, prefix, func(name string) (ObjectRef, error) { return NewPlatformObjectRef(scope, name) }, nil, nil)
}

// purgeSandbox deletes the sandbox packages of the project. The bucket groups
// them by a hash of the tenant first, so every tenant folder is asked for the
// project.
func (p *ProjectContentPurger) purgeSandbox(ctx context.Context, project objectids.ProjectID) error {
	bucket, err := NewPlatformBucketRef(sandboxBundleBucket)
	if err != nil {
		return err
	}
	tenants, err := sandboxPrefixes(ctx, p.store, bucket, "")
	if err != nil {
		return err
	}
	var failures []error
	for _, tenant := range tenants {
		failures = append(failures, p.purgeScope(ctx, sandboxBundleBucket, tenant+project.String()+"/"))
	}
	return errors.Join(failures...)
}

// purge deletes what lists under bucket and prefix, except what keep names. An
// object that is kept sets *kept (when kept is not nil) and stays; the listing then goes on from the
// token of its page, so a kept object does not hold the loop. With nothing kept it
// lists the first page each time: what was listed is gone, so no token is needed.
// A batch that deletes nothing ends the loop with an error and not a spin.
func (p *ProjectContentPurger) purge(ctx context.Context, bucket ObjectRef, prefix string, ref func(name string) (ObjectRef, error), keep func(ctx context.Context, name string) (bool, error), kept *bool) error {
	token := ""
	var failures []error
	for {
		page, err := p.store.List(ctx, ListQuery{Bucket: bucket, KeyPrefix: prefix, MaxKeys: purgePageSize, ContinuationToken: token})
		if err != nil {
			return fmt.Errorf("list the content of a project: %w", err)
		}
		if len(page.Objects) == 0 {
			return errors.Join(failures...)
		}
		refs := make([]ObjectRef, 0, len(page.Objects))
		keptHere := false
		for _, object := range page.Objects {
			if keep != nil {
				stays, err := keep(ctx, object.Key)
				if err != nil && len(failures) == 0 {
					failures = append(failures, err)
				}
				if stays {
					keptHere = true
					continue
				}
			}
			r, err := ref(object.Key)
			if err != nil {
				return fmt.Errorf("name an object of a project: %w", err)
			}
			refs = append(refs, r)
		}
		if keptHere && kept != nil {
			*kept = true
		}
		if len(refs) > 0 {
			result, err := p.store.DeleteBatch(ctx, refs)
			if err != nil {
				return fmt.Errorf("delete the content of a project: %w", err)
			}
			if len(result.Failed) > 0 {
				return fmt.Errorf("delete the content of a project: %d object(s) failed: %w", len(result.Failed), result.Failed[0].Err)
			}
			if len(result.Deleted) == 0 {
				return errors.New("delete the content of a project: a batch deleted nothing")
			}
		}
		if keptHere {
			if !page.IsTruncated || page.NextContinuationToken == "" {
				return errors.Join(failures...)
			}
			token = page.NextContinuationToken
		}
	}
}
