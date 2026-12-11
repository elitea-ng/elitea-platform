package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Event is one dispatched server-sent event.
type Event struct {
	ID    string
	Event string
	Data  string
}

// EventReader parses a text/event-stream (WHATWG HTML §9.2.6): fields up to a
// blank line make one event, `data` lines join with "\n", comment lines start
// with ':', and one space after the colon is dropped.
type EventReader struct {
	scanner *bufio.Scanner
}

// NewEventReader reads events from r.
func NewEventReader(r io.Reader) *EventReader {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	return &EventReader{scanner: scanner}
}

// Next returns the next event that carries data. io.EOF ends the stream.
func (r *EventReader) Next() (Event, error) {
	var event Event
	var data []string
	hasData := false
	for r.scanner.Scan() {
		line := strings.TrimSuffix(r.scanner.Text(), "\r")
		if line == "" {
			if hasData {
				event.Data = strings.Join(data, "\n")
				return event, nil
			}
			event, data = Event{}, nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "id":
			if !strings.ContainsRune(value, 0) {
				event.ID = value
			}
		case "event":
			event.Event = value
		case "data":
			data = append(data, value)
			hasData = true
		}
	}
	if err := r.scanner.Err(); err != nil {
		return Event{}, err
	}
	return Event{}, io.EOF
}

// Stream is an open event stream.
type Stream struct {
	*EventReader
	body io.ReadCloser
}

// Close drops the connection.
func (s *Stream) Close() error { return s.body.Close() }

// StreamError is a refused stream request.
type StreamError struct{ Response *Response }

func (e *StreamError) Error() string { return "event stream refused: " + e.Response.String() }

const (
	// streamOpenAttempts bounds how often a refused stream open is retried.
	streamOpenAttempts = 3
	// maxRetryAfter caps one wait, whatever the server asks for.
	maxRetryAfter = 5 * time.Second
)

// OpenStream opens an SSE stream; a non-empty lastEventID resumes after it.
// The server admits one event authorization per principal at a time and never
// waits, so a stream opened while the previous one is still re-authorizing is
// answered 429 with Retry-After. That answer, and only that one, is honoured
// here (waiting the header's seconds, capped, bounded by ctx, at most
// streamOpenAttempts tries); any other refusal, and a 429 without Retry-After,
// is returned at once.
func (c *Client) OpenStream(ctx context.Context, pathOrURL, lastEventID string) (*Stream, error) {
	for attempt := 1; ; attempt++ {
		stream, err := c.openStreamOnce(ctx, pathOrURL, lastEventID)
		var refused *StreamError
		if err == nil || attempt >= streamOpenAttempts || !errors.As(err, &refused) {
			return stream, err
		}
		wait, ok := retryAfter(refused.Response)
		if !ok {
			return nil, err
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("open stream %s: %w (after %w)", pathOrURL, ctx.Err(), err)
		case <-timer.C:
		}
	}
}

// retryAfter reads the delay of a 429 that carries a Retry-After in seconds.
func retryAfter(response *Response) (time.Duration, bool) {
	if response.Status != http.StatusTooManyRequests {
		return 0, false
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(response.Header.Get("Retry-After")))
	if err != nil || seconds < 0 {
		return 0, false
	}
	return min(time.Duration(seconds)*time.Second, maxRetryAfter), true
}

func (c *Client) openStreamOnce(ctx context.Context, pathOrURL, lastEventID string) (*Stream, error) {
	request, err := c.NewRequest(ctx, http.MethodGet, pathOrURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	// No client timeout on a stream: the context bounds it.
	streaming := *c.HTTP
	streaming.Timeout = 0
	response, err := streaming.Do(request)
	if err != nil {
		return nil, fmt.Errorf("open stream %s: %w", pathOrURL, err)
	}
	if response.StatusCode != http.StatusOK {
		defer func() { _ = response.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		return nil, &StreamError{Response: &Response{Status: response.StatusCode, Header: response.Header, Body: raw}}
	}
	if mediaType := response.Header.Get("Content-Type"); !strings.HasPrefix(mediaType, "text/event-stream") {
		_ = response.Body.Close()
		return nil, fmt.Errorf("open stream %s: Content-Type %q is not text/event-stream", pathOrURL, mediaType)
	}
	return &Stream{EventReader: NewEventReader(response.Body), body: response.Body}, nil
}

// ErrStreamEnded is returned when the server closed a stream before the
// caller saw what it was waiting for.
var ErrStreamEnded = errors.New("event stream ended")
