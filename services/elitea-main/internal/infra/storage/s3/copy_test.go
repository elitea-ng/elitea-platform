package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// Copy is one CopyObject inside the bucket, asking for a SHA-256 checksum,
// and reports the copy's full-object digest. The bytes never pass through
// Main.
func TestCopyIsOneServerSideCopyObject(t *testing.T) {
	digest := sha256.Sum256([]byte("segment"))
	var mu sync.Mutex
	var method, path, source, algorithm string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		method, path = r.Method, r.URL.Path
		source, algorithm = r.Header.Get("x-amz-copy-source"), r.Header.Get("x-amz-checksum-algorithm")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"e"</ETag>` +
			`<ChecksumSHA256>` + base64.StdEncoding.EncodeToString(digest[:]) + `</ChecksumSHA256>` +
			`<ChecksumType>FULL_OBJECT</ChecksumType></CopyObjectResult>`))
	}))
	defer server.Close()
	backend := checksumBackend(t, server.URL, "physical")
	src, _ := storage.NewObjectRef("00000000-0000-0000-0000-000000000007", "elitea-workspaces", "t/seg/a.seg.upload-1")
	dst, _ := storage.NewObjectRef("00000000-0000-0000-0000-000000000007", "elitea-workspaces", "t/seg/a.seg")
	info, err := storage.CopyObject(context.Background(), storage.Instrument(backend, "s3"), src, dst)
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if method != http.MethodPut || !strings.HasSuffix(path, dst.StorageKey("")) ||
		!strings.HasPrefix(source, "physical/") || !strings.HasSuffix(source, src.StorageKey("")) {
		t.Fatalf("request = %s %s, copy source %q", method, path, source)
	}
	if !strings.EqualFold(algorithm, "SHA256") {
		t.Fatalf("x-amz-checksum-algorithm = %q, want SHA256", algorithm)
	}
	if !bytes.Equal(info.DigestSHA256, digest[:]) {
		t.Fatalf("copy digest = %x", info.DigestSHA256)
	}
}

// An object over 5 GiB is copied in parts of its one version, and a part that
// fails aborts the upload.
func TestCopyOfALargeObjectGoesInParts(t *testing.T) {
	const size = 11<<30 + 5
	for name, replaced := range map[string]bool{"complete": false, "replaced during the copy": true} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var ranges []string
			var completed, aborted bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				query := r.URL.Query()
				switch {
				case r.Method == http.MethodHead:
					w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
					w.Header().Set("Content-Type", "video/mp4")
					w.Header().Set("ETag", `"v1"`)
				case r.Method == http.MethodPost && query.Has("uploads"):
					if got := r.Header.Get("Content-Type"); got != "video/mp4" {
						t.Errorf("content type of the copy = %q", got)
					}
					_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>u</UploadId></InitiateMultipartUploadResult>`))
				case r.Method == http.MethodPut && query.Has("partNumber"):
					if r.Header.Get("x-amz-copy-source-if-match") != `"v1"` {
						t.Errorf("a part is not bound to the version of the source")
					}
					ranges = append(ranges, r.Header.Get("x-amz-copy-source-range"))
					if replaced && len(ranges) == 2 {
						w.WriteHeader(http.StatusPreconditionFailed)
						_, _ = w.Write([]byte(`<Error><Code>PreconditionFailed</Code></Error>`))
						return
					}
					_, _ = w.Write([]byte(`<CopyPartResult><ETag>"p"</ETag></CopyPartResult>`))
				case r.Method == http.MethodPut:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`<Error><Code>InvalidRequest</Code><Message>too large</Message></Error>`))
				case r.Method == http.MethodPost:
					completed = true
					_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"whole-11"</ETag></CompleteMultipartUploadResult>`))
				case r.Method == http.MethodDelete:
					aborted = true
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer server.Close()
			src, _ := storage.NewObjectRef("00000000-0000-0000-0000-000000000007", "docs", "film")
			dst, _ := storage.NewObjectRef("00000000-0000-0000-0000-000000000007", "docs", "copy")
			info, err := checksumBackend(t, server.URL, "physical").Copy(context.Background(), src, dst)
			mu.Lock()
			defer mu.Unlock()
			if replaced {
				if err == nil || !aborted || completed {
					t.Fatalf("err = %v, aborted = %v, completed = %v", err, aborted, completed)
				}
				return
			}
			if err != nil || info.ETag != "whole-11" || info.Size != size || aborted {
				t.Fatalf("Copy = %+v, %v (aborted %v)", info, err, aborted)
			}
			if len(ranges) != 12 || ranges[0] != "bytes=0-1073741823" || ranges[11] != "bytes=11811160064-11811160068" {
				t.Fatalf("ranges = %v", ranges)
			}
		})
	}
}
