package storage

import (
	"context"
	"errors"
	"fmt"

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
type ProjectContentPurger struct{ store ObjectStore }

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
	failures := []error{
		p.purge(ctx, root, "", func(name string) (ObjectRef, error) { return root.Named(name), nil }),
	}
	for _, scope := range []string{runevidence.ContentBucket, codePlatformPrivateBucket} {
		failures = append(failures, p.purgeScope(ctx, scope, project.String()+"/"))
	}
	failures = append(failures, p.purgeSandbox(ctx, project))
	return errors.Join(failures...)
}

// purgeScope deletes the objects of one platform scope under prefix.
func (p *ProjectContentPurger) purgeScope(ctx context.Context, scope, prefix string) error {
	bucket, err := NewPlatformBucketRef(scope)
	if err != nil {
		return err
	}
	return p.purge(ctx, bucket, prefix, func(name string) (ObjectRef, error) { return NewPlatformObjectRef(scope, name) })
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

// purge deletes what lists under bucket and prefix. It lists the first page
// each time: what was listed is gone, so no token is needed. A batch that
// deletes nothing ends the loop with an error and not a spin.
func (p *ProjectContentPurger) purge(ctx context.Context, bucket ObjectRef, prefix string, ref func(name string) (ObjectRef, error)) error {
	for {
		page, err := p.store.List(ctx, ListQuery{Bucket: bucket, KeyPrefix: prefix, MaxKeys: purgePageSize})
		if err != nil {
			return fmt.Errorf("list the content of a project: %w", err)
		}
		if len(page.Objects) == 0 {
			return nil
		}
		refs := make([]ObjectRef, 0, len(page.Objects))
		for _, object := range page.Objects {
			r, err := ref(object.Key)
			if err != nil {
				return fmt.Errorf("name an object of a project: %w", err)
			}
			refs = append(refs, r)
		}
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
}
