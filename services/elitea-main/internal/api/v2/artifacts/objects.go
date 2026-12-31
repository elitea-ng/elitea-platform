package artifacts

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
)

const (
	// defaultMaxObjectBytes matches the legacy vault-sourced
	// chat_max_file_upload_size_mb default (150 MiB), used when the
	// project's storage policy has no max_object_bytes and
	// ARTIFACT_MAX_OBJECT_BYTES is unset (S12).
	defaultMaxObjectBytes int64 = 150 * 1024 * 1024

	// artifactStreamDeadline bounds a single upload/download body once past
	// the header phase, replacing the global http.Server{ReadTimeout,
	// WriteTimeout} S12 removes (see cmd/elitea-main/http_server.go).
	// Generous enough to comfortably cover both stated targets (a 100 MiB
	// upload over 30s, a 300s download) without acting as a de facto
	// unlimited timeout.
	artifactStreamDeadline = 10 * time.Minute
)

// objectSummary is the JSON-facing shape of one listed object
// (components/schemas/ObjectSummary in api/openapi/v2.yaml).
type objectSummary struct {
	Key        string    `json:"key"`
	SizeBytes  int64     `json:"size_bytes"`
	MediaType  string    `json:"media_type"`
	ETag       string    `json:"etag"`
	ModifiedAt time.Time `json:"modified_at"`
}

// batchDeleteFailure is one entry of BatchDeleteObjectsResponse.failed.
type batchDeleteFailure struct {
	Key     string `json:"key"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// storageErrorCode maps an ObjectStore sentinel error (internal/infra/storage
// errors.go) onto the artifact API's typed error code enum
// (components/schemas/Error in api/openapi/v2.yaml).
func storageErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return "NotFound"
	case errors.Is(err, storage.ErrAlreadyExists):
		return "AlreadyExists"
	case errors.Is(err, storage.ErrAccessDenied):
		return "AccessDenied"
	case errors.Is(err, storage.ErrInvalidKey):
		return "InvalidKey"
	case errors.Is(err, storage.ErrTooLarge):
		return "TooLarge"
	case errors.Is(err, storage.ErrPreconditionFailed):
		return "PreconditionFailed"
	case errors.Is(err, encstore.ErrMultipartNotAvailable):
		// Before ErrNotSupported, which it also is: a client reads this code and
		// starts again with a new grant, whose url is the upload route of Elitea.
		return "multipart_not_available"
	case errors.Is(err, encstore.ErrWritesRefused):
		// Object encryption is off while project keys exist: private files are read
		// and not written. The text names the setting; it carries no key or path.
		return "NotImplemented"
	case errors.Is(err, storage.ErrNotSupported):
		return "NotImplemented"
	default:
		return "Internal"
	}
}

func statusForCode(code string) int {
	switch code {
	case "NotFound":
		return http.StatusNotFound
	case "AlreadyExists", "multipart_not_available":
		return http.StatusConflict
	case "AccessDenied":
		return http.StatusForbidden
	case "InvalidKey", "InvalidArgument":
		return http.StatusBadRequest
	case "TooLarge":
		return http.StatusRequestEntityTooLarge
	case "PreconditionFailed":
		return http.StatusPreconditionFailed
	case "QuotaExceeded":
		return http.StatusForbidden
	case "NotImplemented":
		return http.StatusNotImplemented
	case "RangeNotSatisfiable":
		return http.StatusRequestedRangeNotSatisfiable
	case "DigestMismatch", "MediaTypeMismatch":
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

// writeStorageError maps a storage.ObjectStore error onto the typed error
// envelope, choosing both the HTTP status and the error code from the same
// sentinel classification. An unclassified cause never reaches the caller —
// see classifyStorageError.
func (h *Handler) writeStorageError(ctx context.Context, w http.ResponseWriter, op string, err error) {
	code, message := h.classifyStorageError(ctx, op, err)
	writeError(w, statusForCode(code), code, message)
}

// isMaxBytesError reports whether err (or something it wraps) is
// http.MaxBytesReader's limit-exceeded error. It can surface either from
// multipart.Reader.NextPart (scanning boundary/headers) or later from a
// part's own Read calls (inside ObjectStore.Put) — both mean the same
// thing, S12's per-object size limit, and both must map to 413/TooLarge
// rather than whatever generic error the caller would otherwise report.
func isMaxBytesError(err error) bool {
	var maxBytesErr *http.MaxBytesError
	return errors.As(err, &maxBytesErr)
}

// mimeFromExtension is the content-type-by-extension rule, shared with the
// claim-bound runtime artifact write (#906) so an agent-written file and a
// person-uploaded one of the same name are served identically.
func mimeFromExtension(key string) string {
	return storage.MediaTypeFromKey(key)
}

// requireBucket 404s (typed envelope) when the bucket doesn't exist and
// 500s on any other repository error, writing the response itself. Callers
// return immediately when ok is false. Returns the fetched row so callers
// that need the bucket's database ID (object metadata read/write, S12)
// don't have to look it up a second time.
//
// `need` is the per-bucket access list check (bucket_permissions.go): pass
// accessRead for a verb that only observes the bucket and accessWrite for one
// that changes it. THE ACCESS LIST IS CHECKED BEFORE THE BUCKET IS FETCHED,
// which is legacy's order — its decorator runs ahead of the handler
// (utils/utils.py:177-238) — and it keeps a refused caller from learning
// whether a bucket they may not touch exists.
func (h *Handler) requireBucket(w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID, bucket, need string) (repos.BucketRow, bool) {
	return h.requireBucketChecked(w, r, projectID, bucket, need, scopePathKey)
}

// requireBucketChecked is requireBucket judging the system-bucket rule on
// what `scope` says the route addresses; scopeCallerKeys leaves it to the
// caller (an upload's part, a batch's body keys).
func (h *Handler) requireBucketChecked(w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID, bucket, need string, scope bucketScope) (repos.BucketRow, bool) {
	// The hidden workspace bucket (ADR-0034 decision 3) is absent here, and
	// the refusal comes BEFORE the access list and the system-bucket rule,
	// so no answer differs from the one a missing bucket gets.
	hidden, allowed, err := h.gateBucket(r.Context(), projectID, bucket, need)
	if err != nil {
		h.writeInternal(w, r, "authorize bucket", err)
		return repos.BucketRow{}, false
	}
	if hidden {
		writeError(w, http.StatusNotFound, "NotFound", "bucket not found")
		return repos.BucketRow{}, false
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "Forbidden", denyMessage(need))
		return repos.BucketRow{}, false
	}
	row, err := h.repo.GetBucket(r.Context(), projectID, bucket)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "NotFound", "bucket not found")
		} else {
			h.writeInternal(w, r, "get bucket", err)
		}
		return repos.BucketRow{}, false
	}
	if scope == scopeCallerKeys {
		// The caller checks each key it names.
		return row, true
	}
	allowed, err = h.allowSystemBucket(r, projectID, row, scope)
	if err != nil {
		h.writeInternal(w, r, "authorize system bucket", err)
		return repos.BucketRow{}, false
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "Forbidden", systemBucketRefusal)
		return repos.BucketRow{}, false
	}
	return row, true
}

// requireBucketNoBody is requireBucket for HEAD responses, which must not
// carry a body.
func (h *Handler) requireBucketNoBody(w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID, bucket, need string) (repos.BucketRow, bool) {
	hidden, allowed, err := h.gateBucket(r.Context(), projectID, bucket, need)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return repos.BucketRow{}, false
	}
	if hidden {
		w.WriteHeader(http.StatusNotFound)
		return repos.BucketRow{}, false
	}
	if !allowed {
		w.WriteHeader(http.StatusForbidden)
		return repos.BucketRow{}, false
	}
	row, err := h.repo.GetBucket(r.Context(), projectID, bucket)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.WriteHeader(http.StatusInternalServerError)
		}
		return repos.BucketRow{}, false
	}
	allowed, err = h.allowSystemBucket(r, projectID, row, scopePathKey)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return repos.BucketRow{}, false
	}
	if !allowed {
		w.WriteHeader(http.StatusForbidden)
		return repos.BucketRow{}, false
	}
	return row, true
}

// objectKeyFromRequest is the object key a route addresses in its `*`
// wildcard, decoded once (#3373). chi matches on r.URL.RawPath whenever it is
// set, and net/http sets RawPath only when the client's escaping differs from
// Go's default form (`at%40x.txt`, `report%20(final).txt`), so in exactly that
// case the wildcard is still escaped and is unescaped here. When RawPath is
// empty chi matched the already-decoded Path, and the key is never unescaped a
// second time, so a literal `%` in a name survives. Every key route and the
// system-bucket scope check read the key through this one helper, so the key
// that is authorised is the key that is served. The decoded key still passes
// storage.NewObjectRef, which refuses `.`/`..` segments and empty segments,
// so an encoded `/` or `..` stays inside the bucket. A malformed escape (which
// net/http already refuses before routing) yields an empty key, which every
// key route answers with 400.
func objectKeyFromRequest(r *http.Request) string {
	// The route's own separator is trimmed before decoding, so an escaped
	// leading `/` survives into the key and is refused as a leading slash.
	key := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
	if r.URL.RawPath == "" {
		return key
	}
	decoded, err := url.PathUnescape(key)
	if err != nil {
		return ""
	}
	return decoded
}

// artifactMaxObjectBytesFromEnv reads ARTIFACT_MAX_OBJECT_BYTES — the
// fallback used when a project has no explicit max_object_bytes policy
// (S12). A missing, non-numeric, or non-positive value means "no override."
func artifactMaxObjectBytesFromEnv() (int64, bool) {
	raw := os.Getenv("ARTIFACT_MAX_OBJECT_BYTES")
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// listObjectsQuery is the parsed, validated form of a bucket listing
// request. It exists because elitea-main serves the same underlying listing
// through two representations — the native route (ListObjects) and the
// S3-shaped route the SDK's artifact toolkit speaks (ListObjectsS3, s3.go).
// Only the wire rendering differs between them, so everything up to and
// including the storage query is shared here rather than written twice:
// a divergence between the two would be invisible until an index run
// silently listed nothing.
type listObjectsQuery struct {
	prefix    string
	delimiter string
	maxKeys   int32
	cursor    string
}

// parseListObjectsQuery validates the listing parameters both
// representations accept. A non-empty code means the request is bad and the
// caller must render (code, message) in its own error vocabulary — the two
// representations use different code sets (artifact codes vs S3 codes), so
// classification is shared here while rendering stays with the caller.
func parseListObjectsQuery(q url.Values) (listObjectsQuery, string, string) {
	prefix := q.Get("prefix")
	if err := storage.ValidateKeyPrefix(prefix); err != nil {
		return listObjectsQuery{}, "InvalidKey", err.Error()
	}

	var maxKeys int32
	if limitStr := q.Get("limit"); limitStr != "" {
		limit, err := strconv.ParseInt(limitStr, 10, 32)
		if err != nil || limit < 0 {
			return listObjectsQuery{}, "InvalidArgument", "limit must be a non-negative integer"
		}
		maxKeys = int32(limit)
	}

	return listObjectsQuery{
		prefix:    prefix,
		delimiter: q.Get("delimiter"),
		maxKeys:   maxKeys,
		cursor:    q.Get("cursor"),
	}, "", ""
}

// errInvalidBucketRef marks a NewBucketRef failure inside listBucketObjects.
// Callers reach that point only after requireBucket has confirmed the bucket
// row exists, so a ref that will not build means the stored bucket name
// violates the storage ref pattern — an internal inconsistency, not caller
// error, and both representations must map it to "internal" rather than to
// the InvalidKey they'd infer from the wrapped storage.ErrInvalidKey.
var errInvalidBucketRef = errors.New("build bucket ref")

// listBucketObjects runs the storage query shared by both listing
// representations. The caller has already resolved and authorized the
// project and confirmed the bucket exists.
func (h *Handler) listBucketObjects(ctx context.Context, projectIDStr, bucket string, q listObjectsQuery) (storage.ListPage, error) {
	bucketRef, err := storage.NewBucketRef(projectIDStr, bucket)
	if err != nil {
		return storage.ListPage{}, fmt.Errorf("%w: %w", errInvalidBucketRef, err)
	}
	return h.store.List(ctx, storage.ListQuery{
		Bucket:            bucketRef,
		KeyPrefix:         q.prefix,
		Delimiter:         q.delimiter,
		MaxKeys:           q.maxKeys,
		ContinuationToken: q.cursor,
	})
}

func (h *Handler) ListObjects(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid project id")
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	if _, ok := h.requireBucketChecked(w, r, projectID, bucket, accessRead, scopeListing); !ok {
		return
	}

	q, code, message := parseListObjectsQuery(r.URL.Query())
	if code != "" {
		writeError(w, statusForCode(code), code, message)
		return
	}

	page, err := h.listBucketObjects(r.Context(), projectIDStr, bucket, q)
	if err != nil {
		if errors.Is(err, errInvalidBucketRef) {
			h.writeInternal(w, r, "list objects", err)
			return
		}
		h.writeStorageError(r.Context(), w, "list objects", err)
		return
	}

	objects := make([]objectSummary, 0, len(page.Objects))
	for _, o := range page.Objects {
		mediaType := o.ContentType
		if mediaType == "" {
			mediaType = mimeFromExtension(o.Key)
		}
		objects = append(objects, objectSummary{
			Key:        o.Key,
			SizeBytes:  o.Size,
			MediaType:  mediaType,
			ETag:       o.ETag,
			ModifiedAt: o.LastModified,
		})
	}
	commonPrefixes := page.CommonPrefixes
	if commonPrefixes == nil {
		commonPrefixes = []string{}
	}

	resp := map[string]any{"objects": objects, "common_prefixes": commonPrefixes}
	if page.IsTruncated {
		resp["next_cursor"] = page.NextContinuationToken
	}
	writeJSON(w, http.StatusOK, resp)
}

// resolveObjectSizeLimit reads the project's storage policy and derives the
// per-object byte cap from it, in the precedence S12 fixed: an explicit
// project policy first, then ARTIFACT_MAX_OBJECT_BYTES, then the legacy
// 150 MiB default. The policy itself is returned alongside because the
// caller needs its MaxTotalBytes for the post-write quota check, and reading
// it twice would let the two halves of the same decision disagree.
//
// Shared by both upload representations — the native multipart route
// (UploadObject) and the S3-shaped raw-body one (UploadObjectS3, s3.go) — so
// the S3 verb cannot become a way to write past a limit the native route
// enforces.
func (h *Handler) resolveObjectSizeLimit(ctx context.Context, projectID objectids.ProjectID) (repos.ProjectStoragePolicy, int64, error) {
	policy, err := h.repo.GetProjectStoragePolicy(ctx, projectID)
	if err != nil {
		return repos.ProjectStoragePolicy{}, 0, err
	}
	maxObjectBytes := defaultMaxObjectBytes
	if policy.MaxObjectBytes != nil {
		maxObjectBytes = *policy.MaxObjectBytes
	} else if envLimit, ok := artifactMaxObjectBytesFromEnv(); ok {
		maxObjectBytes = envLimit
	}
	return policy, maxObjectBytes, nil
}

// storeObjectInput is everything storeObject needs that the two upload
// representations resolve differently: only how the bytes and the key are
// carried on the wire differs between them (a multipart "file" part with a
// Content-Disposition filename versus a raw body with the key in the path).
type storeObjectInput struct {
	projectID   objectids.ProjectID
	bucketRow   repos.BucketRow
	ref         storage.ObjectRef
	body        io.Reader
	contentType string
	policy      repos.ProjectStoragePolicy
}

// storeObject performs the write half shared by both upload representations:
// the streaming Put, the object's metadata row, and the project-wide quota
// check with its two-part rollback. Everything that decides whether bytes
// survive a request lives here, so the S3 verb cannot silently skip the
// quota accounting the native route takes seriously.
//
// Like streamObject, it writes nothing itself: on failure it returns a code
// in THIS package's vocabulary and the caller renders it in its own (the
// native artifact codes, or the S3 codes the SDK can phrase). A non-empty
// code means nothing has been written to the response yet.
//
// The caller has already resolved and authorized the project, confirmed the
// bucket exists, validated the key, and wrapped the body in
// http.MaxBytesReader — the cap can only be enforced where the raw
// http.Request is in scope, which is the caller.
//
// The quota check runs after the write, not before, because the object's
// exact byte length isn't known until the stream has been fully read.
func (h *Handler) storeObject(ctx context.Context, in storeObjectInput) (storage.ObjectInfo, repos.ObjectRow, string, string) {
	// Quota BEFORE the bytes replace anything. The stream's length is unknown
	// until it is read, so the projected total (current - old + new) is
	// enforced as a running cap on the body: once the stream passes the room
	// left for this key, the read fails, the backend's Put aborts without
	// publishing, and the previous version (if any) is untouched. The old
	// post-write rollback deleted the previous version too — overwrite data loss.
	body := in.body
	var capR *quotaCapReader
	existed := false
	if in.policy.MaxTotalBytes != nil {
		total, err := h.repo.SumProjectBytes(ctx, in.projectID)
		if err != nil {
			h.logInternal(ctx, "sum project bytes", err)
			return storage.ObjectInfo{}, repos.ObjectRow{}, "Internal", "sum project bytes"
		}
		var oldSize int64
		old, statErr := h.store.Stat(ctx, in.ref)
		switch {
		case statErr == nil:
			existed, oldSize = true, old.Size
		case !errors.Is(statErr, storage.ErrNotFound):
			code, message := h.classifyStorageError(ctx, "stat object", statErr)
			return storage.ObjectInfo{}, repos.ObjectRow{}, code, message
		}
		room := *in.policy.MaxTotalBytes - (total - oldSize)
		if room < 0 {
			room = 0
		}
		capR = &quotaCapReader{r: in.body, room: room}
		body = capR
	}

	info, err := h.store.Put(ctx, in.ref, body, storage.PutOptions{
		ContentType:   in.contentType,
		ContentLength: -1,
	})
	if err != nil {
		if capR != nil && capR.exceeded {
			return storage.ObjectInfo{}, repos.ObjectRow{}, "TooLarge", "upload would exceed the project's storage quota"
		}
		if isMaxBytesError(err) {
			return storage.ObjectInfo{}, repos.ObjectRow{}, "TooLarge", "object exceeds the project's max_object_bytes limit"
		}
		code, message := h.classifyStorageError(ctx, "put object", err)
		return storage.ObjectInfo{}, repos.ObjectRow{}, code, message
	}

	// The object's own retention window starts now. It does not inherit the
	// bucket's frozen expires_at — see computeExpiresAt. An overwrite
	// restarts the window, because UpsertArtifactObject's ON CONFLICT branch
	// refreshes expires_at; that matches an S3 lifecycle rule, which also
	// measures age from the newest version.
	row, err := h.repo.UpsertObject(ctx, repos.NewObjectInput{
		BucketID:   in.bucketRow.ID,
		Key:        info.Key,
		ByteLength: info.Size,
		MediaType:  in.contentType,
		ExpiresAt:  computeExpiresAt(in.bucketRow.RetentionDays),
	})
	if err != nil {
		h.logInternal(ctx, "record object metadata", err)
		return storage.ObjectInfo{}, repos.ObjectRow{}, "Internal", "record object metadata"
	}

	// Second check, for the race the pre-check cannot see (a concurrent upload
	// consumed the room meanwhile). Only a key that did not exist before is
	// rolled back; an overwrite is never deleted, because that would destroy
	// the version the caller still believes is there. Rollback failures are
	// logged, not swallowed.
	if in.policy.MaxTotalBytes != nil {
		total, err := h.repo.SumProjectBytes(ctx, in.projectID)
		if err != nil {
			h.logInternal(ctx, "sum project bytes", err)
			return storage.ObjectInfo{}, repos.ObjectRow{}, "Internal", "sum project bytes"
		}
		if total > *in.policy.MaxTotalBytes {
			if existed {
				h.logInternal(ctx, "overwrite pushed the project past max_total_bytes by a concurrent write; previous version already replaced", errors.New("quota overshoot"))
				return info, row, "", ""
			}
			if derr := h.repo.DeleteObjects(ctx, in.bucketRow.ID, []string{info.Key}); derr != nil {
				h.logInternal(ctx, "quota rollback: delete object metadata", derr)
			}
			if derr := h.store.Delete(ctx, in.ref); derr != nil {
				h.logInternal(ctx, "quota rollback: delete object bytes", derr)
			}
			return storage.ObjectInfo{}, repos.ObjectRow{}, "TooLarge", "upload would exceed the project's storage quota"
		}
	}

	return info, row, "", ""
}

// quotaCapReader fails the read once more than room bytes have passed, so a
// streaming Put aborts before it can replace an existing object with bytes that
// would take the project past max_total_bytes.
type quotaCapReader struct {
	r        io.Reader
	room     int64
	read     int64
	exceeded bool
}

var errQuotaExceeded = errors.New("upload would exceed the project's storage quota")

func (q *quotaCapReader) Read(p []byte) (int, error) {
	n, err := q.r.Read(p)
	q.read += int64(n)
	if q.read > q.room {
		q.exceeded = true
		return 0, errQuotaExceeded
	}
	return n, err
}

// UploadObject streams the multipart "file" part straight into
// ObjectStore.Put. It deliberately avoids every net/http form-parsing helper
// that buffers the body to memory or spills it to os.TempDir (ADR-0016) —
// MultipartReader is the one API here that does neither.
//
// S12 wraps the body in http.MaxBytesReader (per-object cap) and sets a
// per-request read deadline, then — after a successful write — records the
// object's metadata row (UpsertObject) and enforces the project-wide quota
// against the resulting SumProjectBytes, rolling back both the physical
// object and its metadata row on violation. That post-decode half lives in
// storeObject above, shared with the S3-shaped PUT.
func (h *Handler) UploadObject(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid project id")
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	bucketRow, needsCreateBucket, ok := h.requireBucketForMultipartUpload(w, r, projectID, bucket)
	if !ok {
		return
	}

	policy, maxObjectBytes, err := h.resolveObjectSizeLimit(r.Context(), projectID)
	if err != nil {
		h.writeInternal(w, r, "get project storage policy", err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxObjectBytes)

	// Best-effort: httptest.ResponseRecorder and similar test writers don't
	// support this (http.ErrNotSupported), which is expected and harmless —
	// the deadline is a defense-in-depth ceiling, not a correctness
	// requirement checked here.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(artifactStreamDeadline))

	overwrite := r.URL.Query().Get("overwrite") == "true"

	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "request is not multipart/form-data")
		return
	}

	var part *multipart.Part
	for {
		p, err := mr.NextPart()
		if err != nil {
			if isMaxBytesError(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "TooLarge", "object exceeds the project's max_object_bytes limit")
				return
			}
			writeError(w, http.StatusBadRequest, "InvalidArgument", "file field is required")
			return
		}
		if p.FormName() == "file" {
			part = p
			break
		}
		_ = p.Close()
	}
	defer func() { _ = part.Close() }()

	// Not part.FileName(): per RFC 7578 it runs the client-declared filename
	// through filepath.Base, silently truncating a multi-segment key like
	// "a/b/c.png" to "c.png". Parsing Content-Disposition directly recovers
	// the raw value; storage.NewObjectRef's own validateKey (S1) is the
	// actual traversal guard — it rejects ".." segments, leading/trailing
	// slashes, and empty segments, which is what FileName's stripping
	// exists to prevent, so bypassing it here does not reopen that gap.
	_, dispositionParams, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid Content-Disposition on file field")
		return
	}
	filename := dispositionParams["filename"]
	if filename == "" {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "file field must include a filename")
		return
	}

	ref, err := storage.NewObjectRef(projectIDStr, bucket, filename)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	// The system-bucket rule, on the key the part names (system_buckets.go).
	if !h.allowUploadKey(w, r, projectID, bucketRow, filename) {
		return
	}

	if needsCreateBucket {
		bucketRow, ok = h.ensureSystemAttachmentBucket(w, r, projectID, bucket, policy)
		if !ok {
			return
		}
	}

	if !overwrite {
		if _, statErr := h.store.Stat(r.Context(), ref); statErr == nil {
			writeError(w, http.StatusConflict, "AlreadyExists", "key already exists; pass overwrite=true to replace it")
			return
		} else if !errors.Is(statErr, storage.ErrNotFound) {
			h.writeStorageError(r.Context(), w, "stat object", statErr)
			return
		}
	}

	contentType := part.Header.Get("Content-Type")
	if contentType == "" {
		contentType = mimeFromExtension(filename)
	}

	info, row, code, message := h.storeObject(r.Context(), storeObjectInput{
		projectID:   projectID,
		bucketRow:   bucketRow,
		ref:         ref,
		body:        part,
		contentType: contentType,
		policy:      policy,
	})
	if code != "" {
		writeError(w, statusForCode(code), code, message)
		return
	}

	if h.events != nil {
		h.events.Emit(r.Context(), projectIDStr, "artifact.uploaded", map[string]any{
			"bucket":     bucket,
			"key":        info.Key,
			"size_bytes": info.Size,
			"media_type": contentType,
		})
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"key":        info.Key,
		"size_bytes": info.Size,
		"media_type": contentType,
		"etag":       info.ETag,
		"created_at": row.CreatedAt,
		"updated_at": row.UpdatedAt, // this write's time (the overwrite case)
	})
}

func (h *Handler) BatchDeleteObjects(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid project id")
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	bucketRow, ok := h.requireBucketChecked(w, r, projectID, bucket, accessWrite, scopeCallerKeys)
	if !ok {
		return
	}

	var req struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid request body")
		return
	}
	if len(req.Keys) == 0 {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "keys must not be empty")
		return
	}
	// The system-bucket rule, on every key the body names.
	if !h.allowKeys(w, r, projectID, bucketRow, req.Keys) {
		return
	}

	refs := make([]storage.ObjectRef, 0, len(req.Keys))
	failed := make([]batchDeleteFailure, 0)
	for _, key := range req.Keys {
		ref, err := storage.NewObjectRef(projectIDStr, bucket, key)
		if err != nil {
			failed = append(failed, batchDeleteFailure{Key: key, Code: "InvalidKey", Message: err.Error()})
			continue
		}
		refs = append(refs, ref)
	}

	deleted := []string{}
	if len(refs) > 0 {
		result, err := h.store.DeleteBatch(r.Context(), refs)
		if err != nil {
			h.writeStorageError(r.Context(), w, "delete objects", err)
			return
		}
		deleted = result.Deleted
		if deleted == nil {
			deleted = []string{}
		}
		for _, f := range result.Failed {
			code, message := h.classifyStorageError(r.Context(), "delete object "+f.Key, f.Err)
			failed = append(failed, batchDeleteFailure{Key: f.Key, Code: code, Message: message})
		}
		if len(deleted) > 0 {
			if err := h.repo.DeleteObjects(r.Context(), bucketRow.ID, deleted); err != nil {
				h.writeInternal(w, r, "delete object metadata", err)
				return
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "failed": failed})
}

// moveObjectRequest is the body of MoveObject
// (components/schemas/MoveObjectRequest in api/openapi/v2.yaml).
type moveObjectRequest struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Overwrite bool   `json:"overwrite"`
}

// capReader refuses to hand out more than limit bytes (storage.ErrTooLarge)
// and stops as soon as ctx is done, so a streamed copy is bounded and
// cancellable.
type capReader struct {
	ctx   context.Context
	r     io.Reader
	limit int64
	n     int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.limit {
		return 0, storage.ErrTooLarge
	}
	return n, err
}

// copyObjectBytes copies src to dst inside the store when the backend can
// (S3 CopyObject, Azure Copy Blob), else streams the bytes through Put,
// capped at maxBytes (the upload limit) and cancelled with ctx.
func (h *Handler) copyObjectBytes(ctx context.Context, src, dst storage.ObjectRef, contentType string, maxBytes int64) (storage.ObjectInfo, error) {
	info, err := storage.CopyObject(ctx, h.store, src, dst)
	if !errors.Is(err, storage.ErrNotSupported) {
		return info, err
	}
	body, _, err := h.store.Get(ctx, src, nil)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	defer func() { _ = body.Close() }()
	return h.store.Put(ctx, dst, &capReader{ctx: ctx, r: body, limit: maxBytes}, storage.PutOptions{ContentType: contentType, ContentLength: -1})
}

// keyExtension is the extension of a key's file name, with its dot, or "" for
// a name with none (a leading dot alone, ".env", is a name, not an extension).
// The web client's rename dialog applies the same rule.
func keyExtension(key string) string {
	name := key[strings.LastIndex(key, "/")+1:]
	dot := strings.LastIndex(name, ".")
	if dot <= 0 {
		return ""
	}
	return name[dot:]
}

// MoveObject renames or moves one object inside its bucket (#2015). The
// order is what keeps it safe:
//
//  1. the target name is claimed in the metadata table (insert-if-absent; the
//     unique (bucket, key) index decides between racing callers) unless
//     overwrite is true, so a refused move is a 409, never a silent
//     replacement;
//  2. the bytes are copied;
//  3. the target row is finalised with the source's metadata (created_at,
//     expires_at, digest, classification), so a rename does not restart the
//     retention window;
//  4. the source row goes, then the source bytes.
//
// A failure rolls back only what this call created: a claim it took and the
// bytes it wrote under that claim. With overwrite=true nothing at the target
// is ever deleted on failure (it may be the file the caller asked to replace,
// or one a concurrent writer made). A source blob that cannot be deleted after
// its row is gone is logged, not failed: the move happened. It needs the same
// bucket access an upload needs (the route additionally requires the delete
// permission, because the old key goes away). The new key follows the same key
// rules and system-bucket rule as an upload.
func (h *Handler) MoveObject(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid project id")
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	bucketRow, ok := h.requireBucketForUpload(w, r, projectID, bucket)
	if !ok {
		return
	}

	var req moveObjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid request body")
		return
	}
	if req.From == "" || req.To == "" {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "from and to are required")
		return
	}
	if req.From == req.To {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "from and to are the same key")
		return
	}
	// A rename keeps the file's type: the extension is what the preview, the
	// indexer and the media type read, so changing it silently changes how
	// the file is treated (#2119). Moving a file never changes it either.
	if !strings.EqualFold(keyExtension(req.From), keyExtension(req.To)) {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "the file extension cannot be changed")
		return
	}
	srcRef, err := storage.NewObjectRef(projectIDStr, bucket, req.From)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	dstRef, err := storage.NewObjectRef(projectIDStr, bucket, req.To)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	// The system-bucket rule, on both keys the body names.
	if !h.allowKeys(w, r, projectID, bucketRow, []string{req.From, req.To}) {
		return
	}
	ctx := r.Context()

	srcInfo, err := h.store.Stat(ctx, srcRef)
	if err != nil {
		h.writeStorageError(ctx, w, "stat object", err)
		return
	}
	_, maxBytes, err := h.resolveObjectSizeLimit(ctx, projectID)
	if err != nil {
		h.writeInternal(w, r, "resolve object size limit", err)
		return
	}
	contentType := srcInfo.ContentType
	if contentType == "" {
		contentType = mimeFromExtension(req.To)
	}

	// The source's own row carries what must survive a rename. An object
	// with no row (written before metadata was tracked) gets a fresh one.
	var srcRow *repos.ObjectRow
	rows, err := h.repo.ListObjects(ctx, bucketRow.ID, req.From)
	if err != nil {
		h.writeInternal(w, r, "read object metadata", err)
		return
	}
	for i := range rows {
		if rows[i].Key == req.From {
			srcRow = &rows[i]
		}
	}
	input := repos.NewObjectInput{
		BucketID:  bucketRow.ID,
		Key:       req.To,
		MediaType: contentType,
		ExpiresAt: computeExpiresAt(bucketRow.RetentionDays),
	}
	if srcRow != nil {
		input.DigestAlg, input.Digest = srcRow.DigestAlg, srcRow.Digest
		input.Classification, input.ScanState = srcRow.Classification, srcRow.ScanState
		input.ExpiresAt = srcRow.ExpiresAt
		created := srcRow.CreatedAt
		input.CreatedAt = &created
	}

	// Claim the target name. Only a claim this call took is ever rolled back.
	claimed := false
	releaseRow := func() {
		if derr := h.repo.DeleteObjects(ctx, bucketRow.ID, []string{req.To}); derr != nil {
			h.logInternal(ctx, "move rollback: release target claim", derr)
		}
	}
	rollback := func() {
		if !claimed {
			return
		}
		releaseRow()
		if derr := h.store.Delete(ctx, dstRef); derr != nil {
			h.logInternal(ctx, "move rollback: delete copied bytes", derr)
		}
	}
	if !req.Overwrite {
		got, err := h.repo.ReserveObjectKey(ctx, bucketRow.ID, req.To, contentType, input.ExpiresAt)
		if err != nil {
			h.writeInternal(w, r, "claim target key", err)
			return
		}
		if !got {
			writeError(w, http.StatusConflict, "AlreadyExists", "key already exists; pass overwrite=true to replace it")
			return
		}
		claimed = true
		// Bytes with no row (untracked) also mean the name is taken.
		_, statErr := h.store.Stat(ctx, dstRef)
		if statErr == nil {
			releaseRow()
			writeError(w, http.StatusConflict, "AlreadyExists", "key already exists; pass overwrite=true to replace it")
			return
		}
		if !errors.Is(statErr, storage.ErrNotFound) {
			releaseRow()
			h.writeStorageError(ctx, w, "stat object", statErr)
			return
		}
	}

	info, err := h.copyObjectBytes(ctx, srcRef, dstRef, contentType, maxBytes)
	if err != nil {
		rollback()
		if errors.Is(err, storage.ErrTooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "TooLarge", "object exceeds the project's max_object_bytes limit")
			return
		}
		h.writeStorageError(ctx, w, "copy object", err)
		return
	}
	input.ByteLength = info.Size
	row, err := h.repo.UpsertObject(ctx, input)
	if err != nil {
		rollback()
		h.writeInternal(w, r, "record object metadata", err)
		return
	}
	// The source row first: if it fails the source is still whole and the
	// move can be retried; the copy is taken back only when this call made it.
	if err := h.repo.DeleteObjects(ctx, bucketRow.ID, []string{req.From}); err != nil {
		rollback()
		h.writeInternal(w, r, "delete object metadata", err)
		return
	}
	if err := h.store.Delete(ctx, srcRef); err != nil {
		// The row is gone, so the move happened; the leftover blob is an
		// orphan under the old name. Log it for cleanup rather than fail.
		h.logInternal(ctx, "move: source bytes not deleted (orphan blob "+req.From+")", err)
	}

	storage.LogAudit(r.Context(), "object_moved", bucket, req.From+" -> "+req.To, projectIDStr, "success")
	if h.events != nil {
		h.events.Emit(r.Context(), projectIDStr, "artifact.moved", map[string]any{
			"bucket": bucket,
			"from":   req.From,
			"key":    req.To,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"key":        info.Key,
		"size_bytes": info.Size,
		"media_type": contentType,
		"etag":       info.ETag,
		"created_at": row.CreatedAt,
		"updated_at": row.UpdatedAt,
	})
}

// streamObject performs the object read shared by both download
// representations — the native route (DownloadObject) and the S3-shaped one
// the SDK's artifact toolkit speaks (DownloadObjectS3, s3.go). Everything
// that decides what bytes go on the wire lives here: the Range parse, the
// storage Get, the write deadline, the entity headers and the copy. Only the
// error vocabulary differs between the two, so on failure this writes
// nothing and returns a code in THIS package's vocabulary for the caller to
// render in its own — the same split parseListObjectsQuery/listBucketObjects
// already use for the two listings, and for the same reason: a divergence
// between the representations would be invisible until an index run silently
// downloaded nothing.
//
// A non-empty code means nothing has been written yet and the caller must
// render the error. An empty code means the response is complete.
//
// The caller has already resolved and authorized the project and confirmed
// the bucket exists.
func (h *Handler) streamObject(w http.ResponseWriter, r *http.Request, ref storage.ObjectRef, key string) (code, message string) {
	status := http.StatusOK
	var rng *storage.ByteRange
	if rangeHeader := r.Header.Get("Range"); rangeHeader != "" {
		parsed, ok := parseRangeHeader(rangeHeader)
		if !ok {
			return "InvalidArgument", "invalid Range header"
		}
		rng = &parsed
		status = http.StatusPartialContent
	}

	body, info, err := h.store.Get(r.Context(), ref, rng)
	if err != nil {
		return h.classifyStorageError(r.Context(), "get object", err)
	}
	defer func() { _ = body.Close() }()

	// S12: replaces the global http.Server WriteTimeout (120s), which
	// otherwise caps every download at 120 seconds regardless of size —
	// see cmd/elitea-main/http_server.go. Best-effort for the same reason
	// as the read deadline above.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(artifactStreamDeadline))

	const sniffBytes = 512
	var reader io.Reader = body
	var prefix []byte
	if rng == nil || rng.Start == 0 {
		bufReader := bufio.NewReaderSize(body, sniffBytes)
		var peekErr error
		prefix, peekErr = bufReader.Peek(sniffBytes)
		// A short object ends with io.EOF and is served. Any other error is the
		// storage's (a file that does not authenticate, a lost connection): it is
		// answered here, before one byte of the answer is written, and never as a
		// 200 with a short body.
		if peekErr != nil && !errors.Is(peekErr, io.EOF) {
			return h.classifyStorageError(r.Context(), "read object", peekErr)
		}
		reader = bufReader
	} else {
		prefix = h.objectSniffPrefix(r.Context(), ref, sniffBytes)
	}

	contentType := info.ContentType
	if contentType == "" {
		contentType = mimeFromExtension(key)
	}
	if isActiveObjectDownload(contentType, key, prefix) {
		contentType = "application/octet-stream"
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("Content-Disposition", safeObjectAttachmentDisposition(path.Base(key)))
	}
	w.Header().Set("Content-Type", contentType)
	// An object is an authenticated, per-user answer: no shared cache may keep
	// it, and the browser may not either. Stated here rather than left to the
	// mount's NoStore middleware, so every mount of this function (the REST
	// download and the S3-compatible GET) carries it. no-cache would buy
	// nothing: this handler does not answer If-None-Match with a 304.
	w.Header().Set("Cache-Control", "private, no-store")
	// Advertise range support on every download, not only on a 206. A client
	// that probes with a HEAD or a first full GET decides from this header
	// whether it may resume.
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	if info.ETag != "" {
		w.Header().Set("ETag", info.ETag)
	}
	// As the HEAD answer carries it: a reader that pins an object's version
	// (the worker's indexing source, over ArtifactObjectService.GetObject)
	// reads etag and modified_at from the download itself.
	if !info.LastModified.IsZero() {
		w.Header().Set("Last-Modified", info.LastModified.UTC().Format(http.TimeFormat))
	}
	if rng != nil {
		// RFC 7233 makes Content-Range mandatory on a 206. Without it a
		// browser media element cannot place the bytes in the timeline and
		// aborts, and a resuming downloader fails.
		total := info.TotalSize
		if total <= 0 {
			total = rng.Start + info.Size
		}
		if info.Size <= 0 || rng.Start >= total {
			// An unsatisfiable range answers 416 and states the current
			// length. The caller renders the body; this header survives,
			// because writeError has not written the head yet.
			w.Header().Del("Content-Length")
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(total, 10))
			return "RangeNotSatisfiable", "requested range is not satisfiable"
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.Start+info.Size-1, total))
	}
	w.WriteHeader(status)
	_, _ = io.Copy(w, reader)
	return "", ""
}

func (h *Handler) objectSniffPrefix(ctx context.Context, ref storage.ObjectRef, limit int) []byte {
	body, _, err := h.store.Get(ctx, ref, &storage.ByteRange{Start: 0, End: int64(limit - 1)})
	if err != nil {
		return nil
	}
	defer func() { _ = body.Close() }()
	prefix, _ := io.ReadAll(io.LimitReader(body, int64(limit)))
	return prefix
}

var activeObjectTypes = []string{
	"text/html", "application/xhtml", "image/svg", "text/xml", "application/xml",
	"text/javascript", "application/javascript", "application/ecmascript", "text/ecmascript",
	"application/x-javascript", "text/css", "multipart/",
}

func isActiveMediaType(raw string) bool {
	if raw == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(raw, ";")[0])
	}
	lowered := strings.ToLower(mediaType)
	for _, prefix := range activeObjectTypes {
		if strings.HasPrefix(lowered, prefix) {
			return true
		}
	}
	return strings.HasSuffix(lowered, "+xml")
}

func isActiveObjectDownload(declared, key string, prefix []byte) bool {
	if isActiveMediaType(declared) {
		return true
	}
	if extType := mime.TypeByExtension(strings.ToLower(path.Ext(key))); isActiveMediaType(extType) {
		return true
	}
	if len(prefix) > 0 {
		sniffed := http.DetectContentType(prefix)
		if isActiveMediaType(sniffed) {
			return true
		}
		trimmed := strings.ToLower(strings.TrimSpace(string(prefix)))
		if strings.Contains(trimmed, "<svg") || strings.Contains(trimmed, "<html") || strings.Contains(trimmed, "<!doctype html") || strings.Contains(trimmed, "<script") {
			return true
		}
	}
	return false
}

func safeObjectAttachmentDisposition(name string) string {
	if name == "" || name == "." || name == "/" {
		name = "download"
	}
	var fallback strings.Builder
	for _, r := range name {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == '%' || r == ';' {
			fallback.WriteByte('_')
			continue
		}
		fallback.WriteRune(r)
	}
	var encoded strings.Builder
	for _, b := range []byte(name) {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			strings.IndexByte("!#$&+-.^_`|~", b) >= 0 {
			encoded.WriteByte(b)
			continue
		}
		fmt.Fprintf(&encoded, "%%%02X", b)
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback.String(), encoded.String())
}

func (h *Handler) DownloadObject(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid project id")
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	key := objectKeyFromRequest(r)

	// Deliberately before the bucket lookup, as it always has been: a
	// malformed key is caller error and must 400 regardless of whether the
	// bucket happens to exist.
	ref, err := storage.NewObjectRef(projectIDStr, bucket, key)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}

	if _, ok := h.requireBucket(w, r, projectID, bucket, accessRead); !ok {
		return
	}

	if code, message := h.streamObject(w, r, ref, key); code != "" {
		writeError(w, statusForCode(code), code, message)
	}
}

func (h *Handler) StatObject(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	key := objectKeyFromRequest(r)

	ref, err := storage.NewObjectRef(projectIDStr, bucket, key)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if _, ok := h.requireBucketNoBody(w, r, projectID, bucket, accessRead); !ok {
		return
	}

	info, err := h.store.Stat(r.Context(), ref)
	if err != nil {
		w.WriteHeader(statusForCode(storageErrorCode(err)))
		return
	}

	contentType := info.ContentType
	if contentType == "" {
		contentType = mimeFromExtension(key)
	}
	w.Header().Set("Content-Type", contentType)
	// A client that HEADs first to decide whether it may resume never sees
	// the download response's headers, so this one belongs here too.
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	if info.ETag != "" {
		w.Header().Set("ETag", info.ETag)
	}
	if !info.LastModified.IsZero() {
		w.Header().Set("Last-Modified", info.LastModified.UTC().Format(http.TimeFormat))
	}
	w.WriteHeader(http.StatusOK)
}

// DeleteObject stats before deleting so a missing key 404s — Delete itself
// is documented idempotent (S1 errors.go), so it would not otherwise error
// on an already-absent object.
func (h *Handler) DeleteObject(w http.ResponseWriter, r *http.Request) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "InvalidArgument", "invalid project id")
		return
	}
	projectIDStr := chi.URLParam(r, "projectID")
	bucket := chi.URLParam(r, "bucket")
	key := objectKeyFromRequest(r)

	ref, err := storage.NewObjectRef(projectIDStr, bucket, key)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}

	bucketRow, ok := h.requireBucket(w, r, projectID, bucket, accessWrite)
	if !ok {
		return
	}

	if _, err := h.store.Stat(r.Context(), ref); err != nil {
		h.writeStorageError(r.Context(), w, "stat object", err)
		return
	}

	if err := h.store.Delete(r.Context(), ref); err != nil {
		h.writeStorageError(r.Context(), w, "delete object", err)
		return
	}

	if err := h.repo.DeleteObjects(r.Context(), bucketRow.ID, []string{key}); err != nil {
		h.writeInternal(w, r, "delete object metadata", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// parseRangeHeader supports a single "bytes=start-end" or "bytes=start-"
// range, matching what storage.ByteRange can express. Multi-range and
// suffix ("bytes=-N") requests are rejected rather than guessed at.
func parseRangeHeader(h string) (storage.ByteRange, bool) {
	const prefix = "bytes="
	if !strings.HasPrefix(h, prefix) {
		return storage.ByteRange{}, false
	}
	spec := strings.TrimPrefix(h, prefix)
	if strings.Contains(spec, ",") {
		return storage.ByteRange{}, false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 || parts[0] == "" {
		return storage.ByteRange{}, false
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 {
		return storage.ByteRange{}, false
	}
	end := int64(-1)
	if parts[1] != "" {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || end < start {
			return storage.ByteRange{}, false
		}
	}
	return storage.ByteRange{Start: start, End: end}, true
}
