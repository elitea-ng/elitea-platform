package storage

import (
	"fmt"
	"mime"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

var (
	// A project is named by its lower-case GUID (ADR-0068): p/<guid>/b/... The
	// digits form is the pre-switch name; only the upgrade tools (guidnames,
	// which copy objects from the number to the GUID) read it, through the
	// NewPreSwitch... functions.
	projectGUIDPattern   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	projectNumberPattern = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	bucketPattern        = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
)

// ObjectRef identifies a single object within a project's bucket, or a
// bucket alone when Key() is empty. The zero value is invalid; construct one
// via NewObjectRef or NewBucketRef.
type ObjectRef struct {
	projectID, bucket, key string
}

// NewObjectRef validates projectID, bucket, and key and returns a ref
// identifying a single object. Every rejection wraps ErrInvalidKey.
func NewObjectRef(projectID, bucket, key string) (ObjectRef, error) {
	ref, err := NewBucketRef(projectID, bucket)
	if err != nil {
		return ObjectRef{}, err
	}
	if err := validateKey(key); err != nil {
		return ObjectRef{}, err
	}
	ref.key = key
	return ref, nil
}

// PlatformScopeID is the project-id segment of PLATFORM-scoped objects: the
// deployment's own assets (brand logos, fonts — ADR-0024 decision 3) that
// belong to no project. It can never collide with a real project because a
// project id is a GUID (or, for the upgrade tools, digits), never this word, and
// it keeps the `p/<id>/b/<bucket>/o/` key layout every backend already lists and
// audits by.
const PlatformScopeID = "platform"

// NewPlatformObjectRef returns a ref for one platform-scoped object. The
// bucket and key rules are the project ones; only the scope differs.
func NewPlatformObjectRef(bucket, key string) (ObjectRef, error) {
	ref, err := NewPlatformBucketRef(bucket)
	if err != nil {
		return ObjectRef{}, err
	}
	if err := validateKey(key); err != nil {
		return ObjectRef{}, err
	}
	ref.key = key
	return ref, nil
}

// NewPlatformBucketRef returns a platform-scoped bucket ref (empty key).
func NewPlatformBucketRef(bucket string) (ObjectRef, error) {
	if !bucketPattern.MatchString(bucket) {
		return ObjectRef{}, fmt.Errorf("%w: invalid bucket %q", ErrInvalidKey, bucket)
	}
	return ObjectRef{projectID: PlatformScopeID, bucket: bucket}, nil
}

// isProjectID reports whether s names a project: a canonical lower-case GUID
// that is not the nil GUID. The number a project had before the switch is not
// a name any more; only the upgrade tools build a ref with it (NewPreSwitchProjectRef).
func isProjectID(s string) bool {
	return projectGUIDPattern.MatchString(s) && s != uuid.Nil.String()
}

// isPreSwitchProjectNumber reports whether s is the number a project had before
// the switch to GUIDs.
func isPreSwitchProjectNumber(s string) bool {
	return projectNumberPattern.MatchString(s)
}

// NewPreSwitchProjectRef returns the ref of everything a project stored under
// its number, the name of before the switch to GUIDs. Only the upgrade tools
// (guidnames, upgrade and guidswitch) use it, to find the old names and copy
// them to the GUID names; no other code reads or writes a number.
func NewPreSwitchProjectRef(number string) (ObjectRef, error) {
	if !isPreSwitchProjectNumber(number) {
		return ObjectRef{}, fmt.Errorf("%w: invalid project number %q", ErrInvalidKey, number)
	}
	return ObjectRef{projectID: number}, nil
}

// NewPreSwitchObjectRef returns the ref of one object under the project number
// of before the switch to GUIDs. Only the upgrade tools use it (see
// NewPreSwitchProjectRef).
func NewPreSwitchObjectRef(number, bucket, key string) (ObjectRef, error) {
	if !isPreSwitchProjectNumber(number) {
		return ObjectRef{}, fmt.Errorf("%w: invalid project number %q", ErrInvalidKey, number)
	}
	if !bucketPattern.MatchString(bucket) {
		return ObjectRef{}, fmt.Errorf("%w: invalid bucket %q", ErrInvalidKey, bucket)
	}
	if err := validateKey(key); err != nil {
		return ObjectRef{}, err
	}
	return ObjectRef{projectID: number, bucket: bucket, key: key}, nil
}

// NewBucketRef validates projectID and bucket and returns a ref with an
// empty key, identifying the bucket itself.
func NewBucketRef(projectID, bucket string) (ObjectRef, error) {
	if !isProjectID(projectID) {
		return ObjectRef{}, fmt.Errorf("%w: invalid project id %q", ErrInvalidKey, projectID)
	}
	if !bucketPattern.MatchString(bucket) {
		return ObjectRef{}, fmt.Errorf("%w: invalid bucket %q", ErrInvalidKey, bucket)
	}
	return ObjectRef{projectID: projectID, bucket: bucket}, nil
}

// NewProjectRef returns a ref for everything a project stores. Its BucketPrefix
// covers all buckets, and the keys a List of it answers are the names inside
// the project, "b/<bucket>/o/<key>" (InProject).
func NewProjectRef(projectID string) (ObjectRef, error) {
	if !isProjectID(projectID) {
		return ObjectRef{}, fmt.Errorf("%w: invalid project id %q", ErrInvalidKey, projectID)
	}
	return ObjectRef{projectID: projectID}, nil
}

// InProject returns the same object named from its project: an empty bucket and
// the key "b/<bucket>/o/<key>". Its StorageKey does not change.
func (r ObjectRef) InProject() ObjectRef {
	if r.bucket == "" {
		return r
	}
	return ObjectRef{projectID: r.projectID, key: "b/" + r.bucket + "/o/" + r.key}
}

// Named returns the object of a project ref with a name a List of it answered.
func (r ObjectRef) Named(name string) ObjectRef {
	return ObjectRef{projectID: r.projectID, key: name}
}

// WithProjectGUID returns the same object under the name that holds the
// project's GUID in place of its number. Only the copy to these names uses it
// (guidnames): every reader still asks for the number.
func (r ObjectRef) WithProjectGUID(guid uuid.UUID) ObjectRef {
	r.projectID = guid.String()
	return r
}

func validateKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: key is empty", ErrInvalidKey)
	}
	if len(key) > 1024 {
		return fmt.Errorf("%w: key exceeds 1024 bytes", ErrInvalidKey)
	}
	if !utf8.ValidString(key) {
		return fmt.Errorf("%w: key is not valid UTF-8", ErrInvalidKey)
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: key contains a control character", ErrInvalidKey)
		}
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("%w: key has a leading slash", ErrInvalidKey)
	}
	if strings.HasSuffix(key, "/") {
		return fmt.Errorf("%w: key has a trailing slash", ErrInvalidKey)
	}
	if strings.Contains(key, "//") {
		return fmt.Errorf("%w: key contains an empty path segment", ErrInvalidKey)
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "." || segment == ".." {
			return fmt.Errorf("%w: key contains a %q path segment", ErrInvalidKey, segment)
		}
	}
	return nil
}

// ValidateKeyPrefix validates a list-query prefix. Prefixes are deliberately
// laxer than object keys: an empty prefix means "list everything" and the
// SDK always sends prefixes ending in "/", so a trailing slash is allowed
// here where it is rejected for an object key.
func ValidateKeyPrefix(p string) error {
	if p == "" {
		return nil
	}
	if len(p) > 1024 {
		return fmt.Errorf("%w: prefix exceeds 1024 bytes", ErrInvalidKey)
	}
	if !utf8.ValidString(p) {
		return fmt.Errorf("%w: prefix is not valid UTF-8", ErrInvalidKey)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: prefix contains a control character", ErrInvalidKey)
		}
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("%w: prefix has a leading slash", ErrInvalidKey)
	}
	if strings.Contains(p, "//") {
		return fmt.Errorf("%w: prefix contains an empty path segment", ErrInvalidKey)
	}
	trimmed := strings.TrimSuffix(p, "/")
	for _, segment := range strings.Split(trimmed, "/") {
		if segment == "." || segment == ".." {
			return fmt.Errorf("%w: prefix contains a %q path segment", ErrInvalidKey, segment)
		}
	}
	return nil
}

func (r ObjectRef) ProjectID() string { return r.projectID }
func (r ObjectRef) Bucket() string    { return r.bucket }
func (r ObjectRef) Key() string       { return r.key }

// StorageKey returns the backend storage key for this ref. keyPrefix is
// omitted entirely from the result when empty.
func (r ObjectRef) StorageKey(keyPrefix string) string {
	return r.BucketPrefix(keyPrefix) + r.key
}

// BucketPrefix returns r's StorageKey truncated after "/o/", for use as a
// list prefix covering every object in the bucket, or every object of the
// project for a project ref.
func (r ObjectRef) BucketPrefix(keyPrefix string) string {
	prefix := "p/" + r.projectID + "/"
	if keyPrefix != "" {
		prefix = keyPrefix + "/" + prefix
	}
	if r.bucket == "" {
		return prefix
	}
	return prefix + "b/" + r.bucket + "/o/"
}

// MediaTypeFromKey derives an object's media type from its key's extension,
// falling back to application/octet-stream.
//
// It is the one rule this platform applies to a stored object's content type,
// and it lives here — beside the key validation — because there are now two
// writers that must agree: the artifacts HTTP upload routes
// (internal/api/v2/artifacts, which delegates here) and the claim-bound
// runtime artifact write the native worker reaches (#906). The difference is
// not cosmetic: a manifest written with application/octet-stream is invisible
// in a browser though every API read of it passes, which is exactly how the
// upload path's own content-type defect stayed hidden.
func MediaTypeFromKey(key string) string {
	if extension := path.Ext(key); extension != "" {
		if mediaType := mime.TypeByExtension(extension); mediaType != "" {
			return mediaType
		}
	}
	return "application/octet-stream"
}
