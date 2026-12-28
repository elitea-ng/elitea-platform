package artifacts_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// encodeKeyLikeTheUI escapes each segment as apps/elitea-web's
// shared/api/artifacts.ts does (encodeURIComponent per segment). Go has no
// encodeURIComponent; url.QueryEscape is the same set except that it writes a
// space as `+`, so that is put back to `%20`.
func encodeKeyLikeTheUI(key string) string {
	segments := strings.Split(key, "/")
	for i, segment := range segments {
		segments[i] = strings.ReplaceAll(url.QueryEscape(segment), "+", "%20")
	}
	return strings.Join(segments, "/")
}

// encodeKeyFully escapes every byte that is not unreserved, `(` and `)`
// included: the other form a client may send.
func encodeKeyFully(key string) string {
	var b strings.Builder
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~', c == '/':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// #3373: a name whose characters the UI escapes differently from Go's own
// path form reached the key routes still escaped, and every read, stat and
// delete answered 404. Each name is read, stat-ed and deleted through the
// real chi router in both the UI's form and the fully escaped form.
func TestObjectKeyRoutesDecodeEscapedNames(t *testing.T) {
	names := []string{
		"report (final).txt",
		"at@x.txt",
		"pl+us.txt",
		"am&p.txt",
		"eq=1.txt",
		"cm,a.txt",
		"ts uplo@ad @!.txt",
		"100%.txt",
		"100% (x).txt",
		"New Text 子.txt",
		"folder/sub (1)/a@b.txt",
	}
	encoders := map[string]func(string) string{"ui": encodeKeyLikeTheUI, "full": encodeKeyFully}
	for _, name := range names {
		for form, encode := range encoders {
			t.Run(form+"/"+name, func(t *testing.T) {
				h, _, store := newObjectTestHandler(t)
				r := newObjectTestRouter(h)
				store.seedContent("00000000-0000-0000-0000-000000000001", "reports", name, []byte("content of "+name), "text/plain")
				path := "/objects/00000000-0000-0000-0000-000000000001/reports/" + encode(name)

				get := httptest.NewRecorder()
				r.ServeHTTP(get, httptest.NewRequest(http.MethodGet, path, nil))
				if get.Code != http.StatusOK || get.Body.String() != "content of "+name {
					t.Fatalf("GET %s = %d %q, want 200 with the object", path, get.Code, get.Body.String())
				}

				head := httptest.NewRecorder()
				r.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))
				if head.Code != http.StatusOK {
					t.Fatalf("HEAD %s = %d, want 200", path, head.Code)
				}

				del := httptest.NewRecorder()
				r.ServeHTTP(del, httptest.NewRequest(http.MethodDelete, path, nil))
				if del.Code != http.StatusNoContent {
					t.Fatalf("DELETE %s = %d %s, want 204", path, del.Code, del.Body.String())
				}
			})
		}
	}
}

// An escaped `/` or `..` decodes into a key that still has to pass the key
// rules, so it never names anything outside the bucket.
func TestObjectKeyRoutesRefuseEscapedTraversal(t *testing.T) {
	for _, path := range []string{
		"/objects/00000000-0000-0000-0000-000000000001/reports/..%2Fescape.txt",
		"/objects/00000000-0000-0000-0000-000000000001/reports/%2E%2E/escape.txt",
		"/objects/00000000-0000-0000-0000-000000000001/reports/a%2F..%2F..%2Fescape.txt",
		"/objects/00000000-0000-0000-0000-000000000001/reports/%2Fescape.txt",
		"/objects/00000000-0000-0000-0000-000000000001/reports/a%2F%2Fb.txt",
		"/objects/00000000-0000-0000-0000-000000000001/reports/a%2F.%2Fb%40.txt",
	} {
		t.Run(path, func(t *testing.T) {
			h, _, _ := newObjectTestHandler(t)
			r := newObjectTestRouter(h)
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("GET %s = %d %s, want 400", path, rr.Code, rr.Body.String())
			}
		})
	}
}

// The S3-shaped surface reads its key through the same helper (#3373).
func TestDownloadObjectS3_DecodesEscapedNames(t *testing.T) {
	for _, name := range []string{"report (final).txt", "at@x.txt", "100%.txt"} {
		t.Run(name, func(t *testing.T) {
			h, _, store := newObjectTestHandler(t)
			store.seedContent("00000000-0000-0000-0000-000000000001", "reports", name, []byte("s3 "+name), "text/plain")
			rr := getS3Object(t, h, "/artifacts/s3/reports/"+encodeKeyLikeTheUI(name)+"?project_id=00000000-0000-0000-0000-000000000001")
			if rr.Code != http.StatusOK || rr.Body.String() != "s3 "+name {
				t.Fatalf("status = %d body = %q, want 200 with the object", rr.Code, rr.Body.String())
			}
		})
	}
}
