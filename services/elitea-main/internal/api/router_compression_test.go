package api

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// The API served every JSON answer uncompressed.
//
// DEFECT: the router mounted no compression middleware, so `Accept-Encoding:
// gzip` was ignored on every /api/v2 route. `GET
// /api/v2/configurations/available/` is a 136 KB catalogue that gzips to about
// 17 KB, and the credential form waits for the whole of it on every load.
//
// The three cases below are the contract the fix must keep: JSON is
// compressed, an event stream is not, and a byte-range request is not.
func TestCompressJSONResponsesCompressesOnlyJSON(t *testing.T) {
	t.Parallel()

	// Above the 1 KiB floor: smaller answers are not compressed (see
	// TestCompressJSONResponsesSkipsSmallAnswers).
	payload := `{"items":["` + strings.Repeat("a", 5*1024) + `"]}`

	router := chi.NewRouter()
	router.Use(compressJSONResponses())
	router.Get("/json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, payload)
	})
	router.Get("/stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("the response writer of an event stream must stay a http.Flusher")
			return
		}
		_, _ = io.WriteString(w, "data: one\n\n")
		flusher.Flush()
	})
	router.Get("/object", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Range", "bytes 0-9/100")
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "0123456789")
	})

	t.Run("json_is_gzipped", func(t *testing.T) {
		rec := serveWithEncoding(router, "/json", "")

		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip", got)
		}
		raw := append([]byte(nil), rec.Body.Bytes()...)
		reader, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("reading the gzip body: %v", err)
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("decompressing the body: %v", err)
		}
		if string(body) != payload {
			t.Fatalf("decompressed body = %q, want %q", body, payload)
		}
		if got := strings.Join(rec.Header().Values("Vary"), ", "); !strings.Contains(got, "Accept-Encoding") {
			t.Fatalf("Vary = %q, want Accept-Encoding", got)
		}
		// The gzip header's extra-flags byte is 4 for the fastest level (1).
		if len(raw) < 10 || raw[8] != 4 {
			t.Fatalf("the answer is not compressed at level 1 (XFL byte %v)", raw[:min(len(raw), 10)])
		}
	})

	t.Run("a_caller_that_refuses_gzip_with_q_zero_gets_plain_json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/json", nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0, identity")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" || rec.Body.String() != payload {
			t.Fatalf("Content-Encoding = %q with a body of %d bytes, want the plain payload", got, rec.Body.Len())
		}
	})

	t.Run("a_caller_that_asks_for_no_encoding_still_gets_plain_json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/json", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want none", got)
		}
		if rec.Body.String() != payload {
			t.Fatalf("body = %q, want %q", rec.Body.String(), payload)
		}
	})

	t.Run("an_event_stream_is_never_compressed", func(t *testing.T) {
		rec := serveWithEncoding(router, "/stream", "")

		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want none — gzip buffers an SSE stream", got)
		}
		if !strings.Contains(rec.Body.String(), "data: one") {
			t.Fatalf("body = %q, want the raw event", rec.Body.String())
		}
	})

	t.Run("a_byte_range_answer_is_never_compressed", func(t *testing.T) {
		// A 206 carries Content-Range and Content-Length that describe the RAW
		// object. chi compresses by content type and ignores the status code,
		// so it would gzip the body and drop Content-Length.
		rec := serveWithEncoding(router, "/object", "bytes=0-9")

		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want none for a 206", got)
		}
		if got := rec.Header().Get("Content-Length"); got != "10" {
			t.Fatalf("Content-Length = %q, want 10", got)
		}
		if rec.Body.String() != "0123456789" {
			t.Fatalf("body = %q, want the raw range", rec.Body.String())
		}
	})
}

func serveWithEncoding(router chi.Router, path, byteRange string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// The middleware must be MOUNTED, not merely written. A helper nobody calls is
// the recurring shape here, and the compression defect looks identical whether
// the middleware is absent or unwired.
func TestProductionRouterCompressesTheJSONAPI(t *testing.T) {
	t.Parallel()

	pool, err := pgxpool.New(context.Background(), "postgres://nouser:nopass@127.0.0.1:1/nodb")
	if err != nil {
		t.Fatalf("pgxpool.New (lazy, must not dial): %v", err)
	}
	defer pool.Close()

	router := NewRouter(RouterConfig{
		AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
		PrincipalValidator: testPrincipalValidator{},
		AppsRepo:           struct{ applications.Repository }{},
		Pool:               pool,
	})

	// The call is authenticated, and the unreachable pool then answers a JSON
	// error from inside the group. The body shape does not matter here — the
	// encoding of a JSON answer does.
	req := testAuthHeader(httptest.NewRequest(http.MethodGet, "/api/v2/elitea_core/applications/prompt_lib/00000000-0000-0000-0000-000000000001", nil))
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json — this test needs a JSON answer", got)
	}
	// The error answer is small, so it is not compressed (the floor), but the
	// middleware has handled it: it names the encoding in Vary.
	if got := strings.Join(rec.Header().Values("Vary"), ", "); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding — the /api/v2 group does not mount the compression middleware (status %d, headers %v, body %.200q)", got, rec.Code, rec.Header(), rec.Body.String())
	}

	// The compressor sits above the authentication middleware, so an
	// anonymous error answer is compressed too.
	anonymous := httptest.NewRequest(http.MethodGet, "/api/v2/elitea_core/applications/prompt_lib/00000000-0000-0000-0000-000000000001", nil)
	anonymous.Header.Set("Accept-Encoding", "gzip")
	anonymousRec := httptest.NewRecorder()
	router.ServeHTTP(anonymousRec, anonymous)

	if got := strings.Join(anonymousRec.Header().Values("Vary"), ", "); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("anonymous Vary = %q, want Accept-Encoding", got)
	}
}

// Small answers go out as they are: compressing a few hundred bytes saves
// nothing and costs the compressor's setup. The floor is 1 KiB.
func TestCompressJSONResponsesSkipsSmallAnswers(t *testing.T) {
	t.Parallel()

	router := chi.NewRouter()
	router.Use(compressJSONResponses())
	sized := func(size int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, strings.Repeat("a", size))
		}
	}
	router.Get("/small", sized(500))
	router.Get("/just-under", sized(compressMinBytes-1))
	router.Get("/at-floor", sized(compressMinBytes))
	router.Get("/pieces", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		for range 20 {
			_, _ = io.WriteString(w, strings.Repeat("b", 100))
		}
	})
	router.Get("/created-small", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"x"}`)
	})
	router.Get("/empty", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNoContent)
	})
	router.Get("/already-encoded", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		_, _ = io.WriteString(w, strings.Repeat("c", 5000))
	})
	router.Get("/flushes", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"a":1}`+"\n")
		w.(http.Flusher).Flush()
	})

	for _, tc := range []struct {
		path       string
		wantGzip   bool
		wantStatus int
		wantLength int
	}{
		{"/small", false, 200, 500},
		{"/just-under", false, 200, compressMinBytes - 1},
		{"/at-floor", true, 200, compressMinBytes},
		{"/pieces", true, 200, 2000},
		{"/created-small", false, 201, 10},
		{"/empty", false, 204, 0},
		{"/already-encoded", false, 200, 5000},
		{"/flushes", true, 200, 8},
	} {
		rec := serveWithEncoding(router, tc.path, "")
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d", tc.path, rec.Code, tc.wantStatus)
		}
		gz := rec.Header().Get("Content-Encoding") == "gzip"
		if gz != tc.wantGzip {
			t.Errorf("%s: gzip = %v, want %v (Content-Encoding %q)", tc.path, gz, tc.wantGzip, rec.Header().Get("Content-Encoding"))
		}
		body := rec.Body.Bytes()
		if gz {
			reader, err := gzip.NewReader(strings.NewReader(string(body)))
			if err != nil {
				t.Errorf("%s: %v", tc.path, err)
				continue
			}
			if body, err = io.ReadAll(reader); err != nil {
				t.Errorf("%s: %v", tc.path, err)
				continue
			}
		}
		if len(body) != tc.wantLength {
			t.Errorf("%s: body of %d bytes (after decoding), want %d", tc.path, len(body), tc.wantLength)
		}
	}
}

// The compressor never takes a body from a handler that streams text, and it
// passes the real writer's Flusher and Unwrap on.
func TestCompressJSONResponsesLeavesAStreamUnbuffered(t *testing.T) {
	t.Parallel()

	released := make(chan struct{})
	router := chi.NewRouter()
	router.Use(compressJSONResponses())
	router.Get("/events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-released
		_, _ = io.WriteString(w, "data: two\n\n")
	})
	server := httptest.NewServer(router)
	defer server.Close()
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/events", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if got := response.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none", got)
	}
	buffer := make([]byte, len("data: one\n\n"))
	// The first event arrives while the handler is still running: nothing
	// held it back.
	if _, err := io.ReadFull(response.Body, buffer); err != nil || string(buffer) != "data: one\n\n" {
		t.Fatalf("first event = %q, %v", buffer, err)
	}
	close(released)
	rest, _ := io.ReadAll(response.Body)
	if string(rest) != "data: two\n\n" {
		t.Fatalf("second event = %q", rest)
	}
}
