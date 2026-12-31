package api

import (
	"bufio"
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// The compression of the JSON API (chi's Compress had no size floor).
//
// compressJSONResponses gzips a JSON API response when the caller asks for it
// and the answer is large enough to gain from it.
//
// DEFECT this fixed once: the router had no compression middleware at all, so
// every JSON answer went over the wire verbatim. `GET
// /api/v2/configurations/available/` alone is a 136 KB catalogue that
// compresses to about 17 KB, and the credential form waits for the whole of it.
// The rest of this comment is what holds for every later change.
//
//   - Level 1, not 5: the answer of a busy pod is compressed on its CPU, and level
//     1 gets most of the saving of JSON at a fraction of the cost.
//   - Floor: an answer under compressMinBytes goes out as it is. A 300-byte
//     answer saves nothing, and the compressor's setup costs more than the
//     bytes it removes. The writer holds the first bytes back until it has
//     seen the floor or the handler has ended.
//   - Only `application/json` is compressed. Two response kinds must never be
//     compressed, and both are left out by that rule:
//   - Server-sent events. `text/event-stream` is not JSON, so it is written
//     through at the first header, never held back. `Flush` and `Unwrap` reach
//     the real writer, which `pkg/ssewriter` and `http.NewResponseController`
//     need.
//   - A byte-range answer. A 206 would be compressed while `Content-Range`
//     still described the raw object, so a request that carries a `Range`
//     header is skipped. The artifact object routes, the only 206 in the
//     service (internal/api/v2/artifacts/objects.go), also sit outside this
//     group.
//   - A JSON handler that calls Flush wants its bytes out now: the writer then
//     decides at once (compressed) instead of waiting for the floor.
//   - The encoding never decides what a shared cache may keep: `Vary:
//     Accept-Encoding` is set on every JSON answer this middleware may have
//     compressed, small or large, and an answer that already names an encoding
//     is passed as it is.
const (
	compressLevel    = 1
	compressMinBytes = 1024
)

var gzipPool = sync.Pool{New: func() any {
	writer, _ := gzip.NewWriterLevel(io.Discard, compressLevel)
	return writer
}}

func compressJSONResponses() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
				next.ServeHTTP(w, r)
				return
			}
			gate := &compressingWriter{ResponseWriter: w}
			defer gate.finish()
			next.ServeHTTP(gate, r)
		})
	}
}

// acceptsGzip reads an Accept-Encoding value: gzip, or *, with a quality
// above zero.
func acceptsGzip(header string) bool {
	for part := range strings.SplitSeq(strings.ToLower(header), ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		coding = strings.TrimSpace(coding)
		if coding != "gzip" && coding != "*" {
			continue
		}
		quality := 1.0
		for param := range strings.SplitSeq(params, ";") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(param), "q="); ok {
				if parsed, err := strconv.ParseFloat(value, 64); err == nil {
					quality = parsed
				}
			}
		}
		if quality > 0 {
			return true
		}
	}
	return false
}

// compressingWriter holds a JSON answer back until it is known to be big
// enough to compress, then writes it through gzip; any other answer is written
// through at its first header.
type compressingWriter struct {
	http.ResponseWriter
	status   int
	held     []byte
	decided  bool
	gz       *gzip.Writer
	hijacked bool
}

// WriteHeader records the status for a JSON answer, which waits for the floor,
// and passes every other answer straight through.
func (c *compressingWriter) WriteHeader(code int) {
	if c.decided || c.status != 0 {
		if c.decided {
			c.ResponseWriter.WriteHeader(code)
		}
		return
	}
	// 1xx informational answers are not the final header.
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		c.ResponseWriter.WriteHeader(code)
		return
	}
	if !c.compressible(code) {
		c.decided = true
		c.ResponseWriter.WriteHeader(code)
		return
	}
	c.status = code
}

// compressible says whether an answer with this status and the headers set so
// far may be compressed: JSON, no encoding of its own, a body.
func (c *compressingWriter) compressible(code int) bool {
	switch code {
	case http.StatusNoContent, http.StatusNotModified, http.StatusPartialContent:
		return false
	}
	header := c.Header()
	if header.Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return false
	}
	header.Add("Vary", "Accept-Encoding")
	return true
}

func (c *compressingWriter) Write(p []byte) (int, error) {
	if !c.decided && c.status == 0 {
		c.WriteHeader(http.StatusOK)
	}
	if c.decided {
		return c.write(p)
	}
	c.held = append(c.held, p...)
	if len(c.held) >= compressMinBytes {
		if err := c.commit(true); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (c *compressingWriter) write(p []byte) (int, error) {
	if c.gz != nil {
		return c.gz.Write(p)
	}
	return c.ResponseWriter.Write(p)
}

// commit sends the header and the bytes held back, compressed or as they are.
func (c *compressingWriter) commit(compress bool) error {
	if c.decided {
		return nil
	}
	c.decided = true
	if compress {
		c.Header().Set("Content-Encoding", "gzip")
		c.Header().Del("Content-Length")
		c.gz = gzipPool.Get().(*gzip.Writer)
		c.gz.Reset(c.ResponseWriter)
	}
	c.ResponseWriter.WriteHeader(c.status)
	if len(c.held) == 0 {
		return nil
	}
	_, err := c.write(c.held)
	c.held = nil
	return err
}

// Flush sends what is held back at once: a handler that flushes wants its
// bytes out now, so a JSON answer that flushes is compressed (as before the
// floor) and streams through the compressor's own flush.
func (c *compressingWriter) Flush() {
	if !c.decided && c.status == 0 {
		// A flush before any header sends the 200 the standard library would
		// send: decide it here, so the headers set so far are judged.
		c.WriteHeader(http.StatusOK)
	}
	if !c.decided && c.status != 0 {
		_ = c.commit(true)
	}
	if c.gz != nil {
		_ = c.gz.Flush()
	}
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// finish ends the answer: an answer that never reached the floor goes out as
// it is, a compressed one is closed.
func (c *compressingWriter) finish() {
	if c.hijacked {
		return
	}
	if !c.decided && c.status != 0 {
		_ = c.commit(false)
	}
	if c.gz != nil {
		_ = c.gz.Close()
		gzipPool.Put(c.gz)
		c.gz = nil
	}
}

func (c *compressingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := c.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("the response writer cannot be hijacked")
	}
	c.hijacked = true
	return hijacker.Hijack()
}

// Unwrap lets http.ResponseController reach the real writer (write deadlines).
func (c *compressingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
