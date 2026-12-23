package nativeauth

// # Client ID metadata documents (ADR-0064 decision 4, story M0.3, issue 3812)
//
// An MCP client can present an https URL as its client_id: the address of a
// JSON document that describes it. This server never learns a client that way.
// The URL is an alias of ONE registered `mcp` client, matched byte for byte
// against the client's metadata_document_url, and only then is it fetched. So
// an anonymous caller cannot choose where this server connects.
//
// The document can only narrow the registration: the redirect URI of a sign-in
// must be in the document AND in the registered list.
//
// The transport is the egress guard's (the composition root supplies it):
// https only, no private, loopback, link-local, carrier-grade NAT or metadata
// address, checked at every dial. This file adds the rest: no redirect, a time
// limit for the whole answer and a size limit.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	metadataDocumentTimeout  = 5 * time.Second
	maxMetadataDocumentBytes = 64 << 10
	// A read, good or bad, is kept for a short time: the sign-in page is
	// public, and each request must not become a request to the client's host.
	metadataDocumentTTL        = 5 * time.Minute
	metadataDocumentFailureTTL = 30 * time.Second
)

// ErrMetadataDocument is wrapped by every refusal of a metadata document. Its
// text is for the server log: it names the rule and never quotes the answer.
var ErrMetadataDocument = errors.New("nativeauth: client ID metadata document refused")

// MetadataDocument is the part of a document that this server reads.
type MetadataDocument struct {
	ClientID     string   `json:"client_id"`
	RedirectURIs []string `json:"redirect_uris"`
}

// AdmitsRedirect reports whether the document lists the presented URI. A
// loopback URI matches on any port, as in the registry.
func (d MetadataDocument) AdmitsRedirect(presented string, allowLocalhost bool) bool {
	return slices.ContainsFunc(d.RedirectURIs, func(listed string) bool {
		return listed == presented || RedirectMatches(listed, presented, allowLocalhost)
	})
}

type cachedDocument struct {
	document MetadataDocument
	err      error
	until    time.Time
}

// MetadataDocuments reads the documents of registered clients.
type MetadataDocuments struct {
	client *http.Client
	now    func() time.Time
	flight singleflight.Group

	mu     sync.Mutex
	cached map[string]cachedDocument
}

// NewMetadataDocuments builds the reader over a guarded transport.
func NewMetadataDocuments(transport http.RoundTripper) *MetadataDocuments {
	return &MetadataDocuments{
		client: &http.Client{
			Transport: transport,
			Timeout:   metadataDocumentTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now:    time.Now,
		cached: map[string]cachedDocument{},
	}
}

// Read answers the document at a registered URL. The caller must have matched
// the URL against the registry. No reader is a refusal.
func (m *MetadataDocuments) Read(ctx context.Context, documentURL string) (MetadataDocument, error) {
	if m == nil {
		return MetadataDocument{}, fmt.Errorf("%w: no reader is composed", ErrMetadataDocument)
	}
	m.mu.Lock()
	entry, ok := m.cached[documentURL]
	m.mu.Unlock()
	if ok && m.now().Before(entry.until) {
		return entry.document, entry.err
	}
	answer, _, _ := m.flight.Do(documentURL, func() (any, error) {
		// One read serves every waiting sign-in, so it does not end with
		// the browser that started it. The client's timeout bounds it.
		document, err := m.fetch(context.WithoutCancel(ctx), documentURL)
		ttl := metadataDocumentTTL
		if err != nil {
			ttl = metadataDocumentFailureTTL
		}
		read := cachedDocument{document: document, err: err, until: m.now().Add(ttl)}
		m.mu.Lock()
		// The keys are registered URLs, so the map is as small as the registry.
		m.cached[documentURL] = read
		m.mu.Unlock()
		return read, nil
	})
	read, _ := answer.(cachedDocument)
	return read.document, read.err
}

func (m *MetadataDocuments) fetch(ctx context.Context, documentURL string) (MetadataDocument, error) {
	refuse := func(rule string) (MetadataDocument, error) {
		return MetadataDocument{}, fmt.Errorf("%w: %s", ErrMetadataDocument, rule)
	}
	if metadataDocumentURLReason(documentURL) != "" {
		return refuse("the URL is not an admitted https URL")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, documentURL, nil)
	if err != nil {
		return refuse("the URL cannot be requested")
	}
	request.Header.Set("Accept", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return MetadataDocument{}, fmt.Errorf("%w: %w", ErrMetadataDocument, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return refuse(fmt.Sprintf("the answer has the status %d", response.StatusCode))
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
		return refuse("the answer is not JSON")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadataDocumentBytes+1))
	if err != nil {
		return MetadataDocument{}, fmt.Errorf("%w: read: %w", ErrMetadataDocument, err)
	}
	if len(body) > maxMetadataDocumentBytes {
		return refuse("the document is too large")
	}
	var document MetadataDocument
	if json.Unmarshal(body, &document) != nil {
		return refuse("the document does not parse")
	}
	if document.ClientID != documentURL {
		return refuse("the client_id of the document is not its URL")
	}
	return document, nil
}
