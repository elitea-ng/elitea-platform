package artifacts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

func newObjectTestRouter(h *artifacts.Handler) chi.Router {
	r := chi.NewRouter()
	r.Get("/objects/{projectID}/{bucket}", h.ListObjects)
	r.Post("/objects/{projectID}/{bucket}", h.UploadObject)
	r.Post("/objects/{projectID}/{bucket}:batchDelete", h.BatchDeleteObjects)
	r.Get("/objects/{projectID}/{bucket}/*", h.DownloadObject)
	r.Head("/objects/{projectID}/{bucket}/*", h.StatObject)
	r.Delete("/objects/{projectID}/{bucket}/*", h.DeleteObject)
	return r
}

func newObjectTestHandler(t *testing.T) (*artifacts.Handler, *fakeRepo, *fakeStore) {
	t.Helper()
	repo := newFakeRepo()
	if _, err := repo.CreateBucket(t.Context(), repos.NewBucketInput{
		ProjectID: objectids.ProjectIDFromTestNumber(1), Name: "reports", DisplayName: "reports", BucketType: "local",
	}); err != nil {
		t.Fatalf("seed CreateBucket: %v", err)
	}
	store := newFakeStore()
	return artifacts.NewHandler(repo, store), repo, store
}

func newUploadRequest(t *testing.T, path, filename string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestListObjects_Empty(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Objects        []map[string]any `json:"objects"`
		CommonPrefixes []string         `json:"common_prefixes"`
	}
	decodeJSON(t, rr.Body, &resp)
	if resp.Objects == nil || len(resp.Objects) != 0 {
		t.Errorf("expected empty objects array, got %v", resp.Objects)
	}
	if resp.CommonPrefixes == nil || len(resp.CommonPrefixes) != 0 {
		t.Errorf("expected empty common_prefixes array, got %v", resp.CommonPrefixes)
	}
}

func TestListObjects_BucketNotFound(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/missing", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestListObjects_ReturnsSeededObjects(t *testing.T) {
	h, _, store := newObjectTestHandler(t)
	store.seed("00000000-0000-0000-0000-000000000001", "reports", "a.png", 10)
	store.seed("00000000-0000-0000-0000-000000000001", "reports", "b.png", 20)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Objects []struct {
			Key       string `json:"key"`
			SizeBytes int64  `json:"size_bytes"`
		} `json:"objects"`
	}
	decodeJSON(t, rr.Body, &resp)
	if len(resp.Objects) != 2 {
		t.Fatalf("expected 2 objects, got %d", len(resp.Objects))
	}
}

func TestUploadObject_ReturnsFullShape(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "photo.png", []byte("hello world"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var raw map[string]any
	decodeJSON(t, bytes.NewBuffer(rr.Body.Bytes()), &raw)
	for _, key := range []string{"key", "size_bytes", "media_type", "etag", "created_at"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("response missing key %q: %v", key, raw)
		}
	}
	if raw["key"] != "photo.png" {
		t.Errorf("expected key %q, got %v", "photo.png", raw["key"])
	}
	if size, ok := raw["size_bytes"].(float64); !ok || int64(size) != int64(len("hello world")) {
		t.Errorf("expected size_bytes %d, got %v", len("hello world"), raw["size_bytes"])
	}
}

func TestUploadObject_BucketNotFound(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/missing", "photo.png", []byte("x"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestUploadObject_MissingFileFieldRejected(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("not_file", "x"); err != nil {
		t.Fatalf("WriteField: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/objects/00000000-0000-0000-0000-000000000001/reports", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestUploadObject_DuplicateWithoutOverwriteRejected(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "photo.png", []byte("first"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("first upload: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	req = newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "photo.png", []byte("second"))
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusConflict {
		t.Fatalf("duplicate upload: expected 409, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeJSON(t, rr.Body, &resp)
	if resp.Error.Code != "AlreadyExists" {
		t.Errorf("expected code AlreadyExists, got %q", resp.Error.Code)
	}
}

func TestUploadObject_OverwriteTrueReplaces(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "photo.png", []byte("first"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("first upload: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	req = newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports?overwrite=true", "photo.png", []byte("second-longer"))
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("overwrite upload: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestUploadObject_DoesNotSpillToTempDir(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	content := bytes.Repeat([]byte("A"), 40<<20) // 40 MiB
	req := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "big.bin", content)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("ReadDir(TMPDIR): %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("expected TMPDIR to stay empty after a 40 MiB upload, found %d entries: %v", len(entries), names)
	}
}

// TestUploadObject_StreamsWithoutBuffering drives the request body from an
// io.Pipe and proves the handler starts reading from it (via the fake
// store's Put) before the client finishes writing — i.e. it streams the
// multipart part straight through rather than buffering the whole body
// first. See docs/plans/storage-migration-plan.md S9.
func TestUploadObject_StreamsWithoutBuffering(t *testing.T) {
	h, _, store := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	finalWriteAt := make(chan time.Time, 1)

	go func() {
		part, err := mw.CreateFormFile("file", "big.bin")
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		chunk := bytes.Repeat([]byte("A"), 1<<20) // 1 MiB
		const chunks = 20
		for i := 0; i < chunks; i++ {
			if _, err := part.Write(chunk); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if i == chunks-1 {
				finalWriteAt <- time.Now()
			}
			time.Sleep(time.Millisecond)
		}
		_ = mw.Close()
		_ = pw.Close()
	}()

	req := httptest.NewRequest(http.MethodPost, "/objects/00000000-0000-0000-0000-000000000001/reports", pr)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	// The handler is done with the body. Closing the read side lets the writer
	// goroutine end when the handler stopped early (an error answer): without
	// it the writer blocks on the pipe and the wait below never ends.
	_ = pr.Close()

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var writeTime time.Time
	select {
	case writeTime = <-finalWriteAt:
	case <-time.After(30 * time.Second):
		t.Fatal("the client never wrote its final chunk: the handler stopped reading the body")
	}
	if store.firstPutReadAt.IsZero() {
		t.Fatal("expected the fake store's Put to have read from the body")
	}
	if !store.firstPutReadAt.Before(writeTime) {
		t.Errorf("expected the store's first read (%v) to precede the client's final write (%v) — "+
			"the body was buffered before streaming to the store", store.firstPutReadAt, writeTime)
	}
}

func TestBatchDeleteObjects_EmptyKeysRejected(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	body := bytes.NewBufferString(`{"keys":[]}`)
	req := httptest.NewRequest(http.MethodPost, "/objects/00000000-0000-0000-0000-000000000001/reports:batchDelete", body)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeJSON(t, rr.Body, &resp)
	if resp.Error.Code != "InvalidArgument" {
		t.Errorf("expected code InvalidArgument, got %q", resp.Error.Code)
	}
}

func TestBatchDeleteObjects_DeletesAndReportsInvalidKeys(t *testing.T) {
	h, _, store := newObjectTestHandler(t)
	store.seed("00000000-0000-0000-0000-000000000001", "reports", "a.png", 10)
	store.seed("00000000-0000-0000-0000-000000000001", "reports", "b.png", 20)
	r := newObjectTestRouter(h)

	body := bytes.NewBufferString(`{"keys":["a.png","b.png","../escape.png"]}`)
	req := httptest.NewRequest(http.MethodPost, "/objects/00000000-0000-0000-0000-000000000001/reports:batchDelete", body)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Deleted []string `json:"deleted"`
		Failed  []struct {
			Key  string `json:"key"`
			Code string `json:"code"`
		} `json:"failed"`
	}
	decodeJSON(t, rr.Body, &resp)
	if len(resp.Deleted) != 2 {
		t.Errorf("expected 2 deleted keys, got %v", resp.Deleted)
	}
	if len(resp.Failed) != 1 || resp.Failed[0].Code != "InvalidKey" {
		t.Errorf("expected 1 InvalidKey failure, got %v", resp.Failed)
	}
	if store.objectCount() != 0 {
		t.Errorf("expected both seeded objects deleted, %d remain", store.objectCount())
	}
}

func TestDownloadObject_FullAndRange(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	uploadReq := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "hello.txt", []byte("0123456789"))
	uploadRR := httptest.NewRecorder()
	r.ServeHTTP(uploadRR, uploadReq)
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("seed upload: expected 201, got %d: %s", uploadRR.Code, uploadRR.Body.String())
	}

	fullReq := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/hello.txt", nil)
	fullRR := httptest.NewRecorder()
	r.ServeHTTP(fullRR, fullReq)
	if fullRR.Code != http.StatusOK {
		t.Fatalf("full download: expected 200, got %d: %s", fullRR.Code, fullRR.Body.String())
	}
	if fullRR.Body.String() != "0123456789" {
		t.Errorf("expected full body %q, got %q", "0123456789", fullRR.Body.String())
	}

	if got := fullRR.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("full download Accept-Ranges = %q, want %q", got, "bytes")
	}
	// The version a pinning reader keeps, on the download itself.
	if fullRR.Header().Get("Last-Modified") == "" {
		t.Error("full download carries no Last-Modified")
	}

	// DEFECT: the 206 branch set Content-Length and nothing else. RFC 7233
	// makes Content-Range mandatory on a 206, and without it a browser media
	// element cannot map the bytes into the timeline and aborts playback;
	// `curl -C -` and every resumable downloader fail the same way. The old
	// fake store ignored the range argument and returned the whole object,
	// so this could not be seen: the body, the Content-Length and the status
	// all looked right.
	rangeReq := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/hello.txt", nil)
	rangeReq.Header.Set("Range", "bytes=2-4")
	rangeRR := httptest.NewRecorder()
	r.ServeHTTP(rangeRR, rangeReq)
	if rangeRR.Code != http.StatusPartialContent {
		t.Fatalf("range download: expected 206, got %d: %s", rangeRR.Code, rangeRR.Body.String())
	}
	if got := rangeRR.Header().Get("Content-Range"); got != "bytes 2-4/10" {
		t.Errorf("range download Content-Range = %q, want %q", got, "bytes 2-4/10")
	}
	if got := rangeRR.Body.String(); got != "234" {
		t.Errorf("range download body = %q, want %q", got, "234")
	}
	// The declared length must match the bytes actually written. On GCS the
	// backend reported the WHOLE object size for a ranged read, so net/http
	// saw a short write and killed the connection: every ranged download
	// ended in an unexpected EOF.
	if got := rangeRR.Header().Get("Content-Length"); got != "3" {
		t.Errorf("range download Content-Length = %q, want %q", got, "3")
	}

	// An open-ended range reaches the end of the object.
	openReq := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/hello.txt", nil)
	openReq.Header.Set("Range", "bytes=7-")
	openRR := httptest.NewRecorder()
	r.ServeHTTP(openRR, openReq)
	if openRR.Code != http.StatusPartialContent {
		t.Fatalf("open range download: expected 206, got %d: %s", openRR.Code, openRR.Body.String())
	}
	if got := openRR.Header().Get("Content-Range"); got != "bytes 7-9/10" {
		t.Errorf("open range Content-Range = %q, want %q", got, "bytes 7-9/10")
	}
	if got := openRR.Body.String(); got != "789" {
		t.Errorf("open range body = %q, want %q", got, "789")
	}

	// A range that starts past the end is unsatisfiable. RFC 7233 answers
	// 416 and states the current length.
	pastReq := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/hello.txt", nil)
	pastReq.Header.Set("Range", "bytes=99-")
	pastRR := httptest.NewRecorder()
	r.ServeHTTP(pastRR, pastReq)
	if pastRR.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("past-end range: expected 416, got %d: %s", pastRR.Code, pastRR.Body.String())
	}
	if got := pastRR.Header().Get("Content-Range"); got != "bytes */10" {
		t.Errorf("past-end range Content-Range = %q, want %q", got, "bytes */10")
	}
}

// TestDownloadObject_StatesItsOwnCacheControl: an object download is an
// authenticated, per-user answer, and the handler says so itself — on the
// full body and on a 206 alike. Before, streamObject set no Cache-Control at
// all and the artifact routes' NoStore middleware supplied it, while that
// mount's comment claimed downloads choose their own value. Stating it here
// keeps the contract on every mount of the handler (the S3-compatible plane
// streams through the same function) and makes the router comment true.
func TestDownloadObject_StatesItsOwnCacheControl(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	uploadRR := httptest.NewRecorder()
	r.ServeHTTP(uploadRR, newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "cache.txt", []byte("0123456789")))
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("seed upload: expected 201, got %d: %s", uploadRR.Code, uploadRR.Body.String())
	}

	for _, rangeHeader := range []string{"", "bytes=2-5"} {
		req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/cache.txt", nil)
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK && rr.Code != http.StatusPartialContent {
			t.Fatalf("download (Range %q): got %d: %s", rangeHeader, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("download (Range %q) Cache-Control = %q, want %q", rangeHeader, got, "private, no-store")
		}
	}
}

func TestDownloadObject_NotFound(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/missing.txt", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestDownloadObject_DotDotKeyRejected(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/../escape.txt", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeJSON(t, rr.Body, &resp)
	if resp.Error.Code != "InvalidKey" {
		t.Errorf("expected code InvalidKey, got %q", resp.Error.Code)
	}
}

func TestStatObject_HeadersNoBody(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	uploadReq := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "hello.txt", []byte("0123456789"))
	uploadRR := httptest.NewRecorder()
	r.ServeHTTP(uploadRR, uploadReq)
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("seed upload: expected 201, got %d: %s", uploadRR.Code, uploadRR.Body.String())
	}

	req := httptest.NewRequest(http.MethodHead, "/objects/00000000-0000-0000-0000-000000000001/reports/hello.txt", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if rr.Body.Len() != 0 {
		t.Errorf("expected empty body for HEAD, got %q", rr.Body.String())
	}
	if rr.Header().Get("Content-Length") != "10" {
		t.Errorf("expected Content-Length 10, got %q", rr.Header().Get("Content-Length"))
	}
}

func TestStatObject_NotFound(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodHead, "/objects/00000000-0000-0000-0000-000000000001/reports/missing.txt", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
	if rr.Body.Len() != 0 {
		t.Errorf("expected empty body for HEAD, got %q", rr.Body.String())
	}
}

func TestDeleteObject_NoContent(t *testing.T) {
	h, _, store := newObjectTestHandler(t)
	store.seed("00000000-0000-0000-0000-000000000001", "reports", "a.png", 10)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodDelete, "/objects/00000000-0000-0000-0000-000000000001/reports/a.png", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Body.Len() != 0 {
		t.Errorf("expected empty body, got %q", rr.Body.String())
	}
	if store.objectCount() != 0 {
		t.Errorf("expected object deleted, %d remain", store.objectCount())
	}
}

func TestDeleteObject_NotFound(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	req := httptest.NewRequest(http.MethodDelete, "/objects/00000000-0000-0000-0000-000000000001/reports/missing.png", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestObjectKeyWithSlash_RoundTripsThroughRealRouter proves a multi-segment
// key resolves through the mounted chi wildcard route, not just against the
// fake store directly — the case the "/*" pattern (S7/S9) exists to cover.
// chi v5.1.0 has no {name...} syntax; a literal {key} would 404 the instant
// the key contains an internal "/".
func TestObjectKeyWithSlash_RoundTripsThroughRealRouter(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	uploadReq := newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "a/b/c.png", []byte("nested"))
	uploadRR := httptest.NewRecorder()
	r.ServeHTTP(uploadRR, uploadReq)
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("upload: expected 201, got %d: %s", uploadRR.Code, uploadRR.Body.String())
	}
	var uploadResp struct {
		Key string `json:"key"`
	}
	decodeJSON(t, bytes.NewBuffer(uploadRR.Body.Bytes()), &uploadResp)
	if uploadResp.Key != "a/b/c.png" {
		t.Fatalf("expected uploaded key %q, got %q", "a/b/c.png", uploadResp.Key)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/a/b/c.png", nil)
	getRR := httptest.NewRecorder()
	r.ServeHTTP(getRR, getReq)
	if getRR.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d: %s", getRR.Code, getRR.Body.String())
	}
	if getRR.Body.String() != "nested" {
		t.Errorf("expected body %q, got %q", "nested", getRR.Body.String())
	}

	headReq := httptest.NewRequest(http.MethodHead, "/objects/00000000-0000-0000-0000-000000000001/reports/a/b/c.png", nil)
	headRR := httptest.NewRecorder()
	r.ServeHTTP(headRR, headReq)
	if headRR.Code != http.StatusOK {
		t.Fatalf("HEAD: expected 200, got %d", headRR.Code)
	}

	deleteReq := httptest.NewRequest(http.MethodDelete, "/objects/00000000-0000-0000-0000-000000000001/reports/a/b/c.png", nil)
	deleteRR := httptest.NewRecorder()
	r.ServeHTTP(deleteRR, deleteReq)
	if deleteRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE: expected 204, got %d: %s", deleteRR.Code, deleteRR.Body.String())
	}

	confirmReq := httptest.NewRequest(http.MethodHead, "/objects/00000000-0000-0000-0000-000000000001/reports/a/b/c.png", nil)
	confirmRR := httptest.NewRecorder()
	r.ServeHTTP(confirmRR, confirmReq)
	if confirmRR.Code != http.StatusNotFound {
		t.Fatalf("expected the deleted key to 404, got %d", confirmRR.Code)
	}
}

// A store whose Put reports no LastModified (the real S3 backend) must not
// leak the zero time: created_at comes from the persisted row.
type timelessObjectStore struct{ *fakeStore }

func (s timelessObjectStore) Put(ctx context.Context, ref storage.ObjectRef, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	info, err := s.fakeStore.Put(ctx, ref, body, opts)
	info.LastModified = time.Time{}
	return info, err
}

func uploadCreatedAt(t *testing.T, h *artifacts.Handler, query string) time.Time {
	t.Helper()
	rr := httptest.NewRecorder()
	newObjectTestRouter(h).ServeHTTP(rr, newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports"+query, "a.txt", []byte("x")))
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d; body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.CreatedAt.IsZero() || body.CreatedAt.Year() < 2000 {
		t.Fatalf("created_at = %v; body=%s", body.CreatedAt, rr.Body.String())
	}
	return body.CreatedAt
}

func TestUploadObject_CreatedAtIsThePersistedRow(t *testing.T) {
	_, repo, _ := newObjectTestHandler(t)
	h := artifacts.NewHandler(repo, timelessObjectStore{newFakeStore()})
	first := uploadCreatedAt(t, h, "")
	row := repo.lastUpserted
	if !first.Equal(row.CreatedAt) {
		t.Fatalf("created_at = %v, row holds %v", first, row.CreatedAt)
	}
}

// With overwrite the response reports what the row holds: the original
// created_at, not a fresh clock reading.
func TestUploadObject_OverwriteKeepsRowCreatedAt(t *testing.T) {
	_, repo, _ := newObjectTestHandler(t)
	h := artifacts.NewHandler(repo, timelessObjectStore{newFakeStore()})
	first := uploadCreatedAt(t, h, "")
	time.Sleep(5 * time.Millisecond)
	second := uploadCreatedAt(t, h, "?overwrite=true")
	if !second.Equal(first) {
		t.Fatalf("overwrite created_at = %v, want the row's original %v", second, first)
	}
}

func postUpload(t *testing.T, h *artifacts.Handler, query string, content []byte) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	newObjectTestRouter(h).ServeHTTP(rr, newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports"+query, "a.txt", content))
	return rr
}

// DATA LOSS regression: an overwrite that would exceed the project quota must
// be refused WITHOUT destroying the previous version (bytes and row).
func TestUploadObject_OverQuotaOverwriteKeepsOriginal(t *testing.T) {
	h, repo, store := newObjectTestHandler(t)
	limit := int64(10)
	repo.setPolicy(repos.ProjectStoragePolicy{ProjectID: objectids.ProjectIDFromTestNumber(1), MaxTotalBytes: &limit})

	if rr := postUpload(t, h, "", []byte("origin")); rr.Code != http.StatusCreated {
		t.Fatalf("seed upload = %d %s", rr.Code, rr.Body.String())
	}
	rr := postUpload(t, h, "?overwrite=true", []byte("0123456789ABCDEF")) // 16 > 10
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-quota overwrite = %d %s, want 413", rr.Code, rr.Body.String())
	}
	ref, _ := storage.NewObjectRef("00000000-0000-0000-0000-000000000001", "reports", "a.txt")
	rc, info, err := store.Get(t.Context(), ref, nil)
	if err != nil {
		t.Fatalf("original object destroyed: %v", err)
	}
	got, _ := io.ReadAll(rc)
	if string(got) != "origin" || info.Size != 6 {
		t.Fatalf("original bytes = %q (size %d), want origin", got, info.Size)
	}
	if total, _ := repo.SumProjectBytes(t.Context(), objectids.ProjectIDFromTestNumber(1)); total != 6 {
		t.Fatalf("metadata row total = %d, want the original 6", total)
	}
}

// An overwrite that fits (projected = current - old + new) still succeeds.
func TestUploadObject_OverwriteWithinQuotaSucceeds(t *testing.T) {
	h, repo, _ := newObjectTestHandler(t)
	limit := int64(10)
	repo.setPolicy(repos.ProjectStoragePolicy{ProjectID: objectids.ProjectIDFromTestNumber(1), MaxTotalBytes: &limit})
	postUpload(t, h, "", []byte("origin"))
	if rr := postUpload(t, h, "?overwrite=true", []byte("0123456789")); rr.Code != http.StatusCreated {
		t.Fatalf("fitting overwrite = %d %s", rr.Code, rr.Body.String())
	}
	if total, _ := repo.SumProjectBytes(t.Context(), objectids.ProjectIDFromTestNumber(1)); total != 10 {
		t.Fatalf("total = %d, want 10", total)
	}
}

// The response carries created_at (first appearance) AND updated_at (this write).
func TestUploadObject_ResponseHasUpdatedAt(t *testing.T) {
	h, _, _ := newObjectTestHandler(t)
	read := func(rr *httptest.ResponseRecorder) (c, u time.Time) {
		var b struct {
			C time.Time `json:"created_at"`
			U time.Time `json:"updated_at"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		return b.C, b.U
	}
	c1, u1 := read(postUpload(t, h, "", []byte("a")))
	if u1.IsZero() || !u1.Equal(c1) {
		t.Fatalf("first write: created %v updated %v", c1, u1)
	}
	time.Sleep(5 * time.Millisecond)
	c2, u2 := read(postUpload(t, h, "?overwrite=true", []byte("b")))
	if !c2.Equal(c1) || !u2.After(u1) {
		t.Fatalf("overwrite: created %v (want %v) updated %v (want after %v)", c2, c1, u2, u1)
	}
}

func TestDownloadObject_HardensActiveXSSContentTypesWithoutBreakingSafeObjects(t *testing.T) {
	h, _, store := newObjectTestHandler(t)
	r := newObjectTestRouter(h)

	seedWithType := func(key, mediaType string, body []byte) {
		t.Helper()
		store.seedContent("00000000-0000-0000-0000-000000000001", "reports", key, body, mediaType)
	}

	seedWithType("evil.html", "text/html", []byte("<html><script>alert(1)</script></html>"))
	seedWithType("polyglot.bin", "application/octet-stream", []byte("<!doctype html><script>alert(1)</script>"))
	seedWithType("badge.svg", "image/svg+xml", []byte("<svg xmlns='http://www.w3.org/2000/svg' onload='alert(1)'/>"))
	seedWithType("feed.xml", "application/xml", []byte("<?xml version='1.0'?><root/>"))
	seedWithType("app.js", "text/javascript", []byte("alert(1)"))
	seedWithType("chart.png", "image/png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	seedWithType("data.json", "application/json", []byte(`{"ok":true}`))

	for _, activeKey := range []string{"evil.html", "polyglot.bin", "badge.svg", "feed.xml", "app.js"} {
		req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/"+activeKey, nil)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s status = %d: %s", activeKey, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("%s Content-Type = %q, want application/octet-stream", activeKey, got)
		}
		if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s X-Content-Type-Options = %q, want nosniff", activeKey, got)
		}
		if got := rr.Header().Get("Content-Security-Policy"); got != "sandbox" {
			t.Fatalf("%s CSP = %q, want sandbox", activeKey, got)
		}
		if got := rr.Header().Get("Content-Disposition"); !bytes.Contains([]byte(got), []byte("attachment;")) {
			t.Fatalf("%s Content-Disposition = %q, want attachment", activeKey, got)
		}
	}

	for key, wantCT := range map[string]string{
		"chart.png": "image/png",
		"data.json": "application/json",
	} {
		req := httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/"+key, nil)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s status = %d: %s", key, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Content-Type"); got != wantCT {
			t.Fatalf("%s Content-Type = %q, want %q", key, got, wantCT)
		}
	}
}

// A file whose first read fails (it does not authenticate, or the connection was
// lost) is answered with a 5xx before any byte of the answer is written. It is
// never a 200 with a short or an empty body.
func TestDownloadObject_AFailingFirstReadIsA5xxNotAShortBody(t *testing.T) {
	h, _, store := newObjectTestHandler(t)
	r := newObjectTestRouter(h)
	uploadRR := httptest.NewRecorder()
	r.ServeHTTP(uploadRR, newUploadRequest(t, "/objects/00000000-0000-0000-0000-000000000001/reports", "a.txt", []byte("0123456789")))
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("seed upload: expected 201, got %d", uploadRR.Code)
	}
	store.readFailure = errors.New("the file does not authenticate")

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/objects/00000000-0000-0000-0000-000000000001/reports/a.txt", nil))
	if rr.Code < 500 || rr.Code > 599 {
		t.Fatalf("status = %d, want a 5xx; body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "0123456789") || rr.Header().Get("Content-Disposition") != "" {
		t.Fatalf("the answer started as a download: %v %s", rr.Header(), rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "does not authenticate") {
		t.Fatalf("the answer carries the storage's text: %s", rr.Body.String())
	}
}
