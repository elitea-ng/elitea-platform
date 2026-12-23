package nativeauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/clientversion"
)

// NativeClientsPathEnv names the file layer of the client registry: a JSON or
// YAML list of {client_id, display_name, redirect_uris, enabled}.
const NativeClientsPathEnv = "NATIVE_CLIENTS_PATH"

// The two layers a client can come from. A DB row overrides a file entry with
// the same client_id — the precedence ADR-0024 uses for branding.
const (
	SourceFile = "file"
	SourceDB   = "db"
)

// registryCacheTTL bounds how stale a replica's view of the DB layer can be.
// An admin save invalidates the local replica immediately.
const registryCacheTTL = 15 * time.Second

var clientIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)

// Client is one registered native public client.
type Client struct {
	ClientID     string   `json:"client_id"`
	DisplayName  string   `json:"display_name"`
	RedirectURIs []string `json:"redirect_uris"`
	Enabled      bool     `json:"enabled"`
	// MinClientVersion is this client's own minimum version (ADR-0025 WP4),
	// "" for none. It can only RAISE the deployment-wide minimum of the
	// native_client_policy section, never lower it: the effective minimum is
	// the higher of the two (internal/application/nativepolicy).
	MinClientVersion string `json:"min_client_version"`
	// Kind is KindApp or KindMCP, "" read as KindApp (EffectiveKind). It is
	// fixed when the client is created. The administration API does not
	// answer it yet: the field joins the contract with the registry editor
	// (ADR-0064 M0.4).
	Kind string `json:"-"`
	// MetadataDocumentURL is the client ID metadata document of an `mcp`
	// client, "" for none.
	MetadataDocumentURL string `json:"-"`
	// AllowLocalhostRedirect lets an `mcp` client register `http://localhost/...`
	// redirect URIs besides the loopback addresses (ADR-0064 A2.6). It is set
	// only by an entry of the file layer (an operator's choice, default off):
	// the admin API and the database carry no such field, so a row read from
	// the database never has it.
	AllowLocalhostRedirect bool `json:"-"`
	// Source is SourceFile or SourceDB.
	Source string `json:"source"`
	// OverriddenFile is true on a DB row that shadows a file entry.
	OverriddenFile bool `json:"overridden_file"`
}

// The kinds of a registered client (ADR-0064 Amendment 1).
const (
	// KindApp is a native application (desktop, mobile, Pi). Its sessions
	// open the application API and carry no audience.
	KindApp = "app"
	// KindMCP is an agent client of an MCP endpoint of this deployment. Its
	// sessions name one audience and open nothing else.
	KindMCP = "mcp"
)

// EffectiveKind is the client's kind: KindApp for a definition that names
// none, which is every definition older than the field.
func (c Client) EffectiveKind() string {
	if c.Kind == "" {
		return KindApp
	}
	return c.Kind
}

// ClientValidationError lists every reason a client definition was refused,
// keyed by field ("client_id", "display_name", "redirect_uris[0]", ...).
type ClientValidationError struct {
	Reasons map[string]string
}

func (e *ClientValidationError) Error() string {
	keys := make([]string, 0, len(e.Reasons))
	for key := range e.Reasons {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+": "+e.Reasons[key])
	}
	return "invalid native client: " + strings.Join(parts, "; ")
}

// ValidateClient checks a definition from either layer.
func ValidateClient(client Client) error {
	reasons := map[string]string{}
	if !clientIDPattern.MatchString(client.ClientID) {
		reasons["client_id"] = "3 to 64 characters: lower-case letters, digits, '.', '_' or '-', " +
			"starting with a letter or digit"
	}
	kind := client.EffectiveKind()
	if kind != KindApp && kind != KindMCP {
		reasons["kind"] = "app or mcp"
	}
	if client.MetadataDocumentURL != "" {
		if kind != KindMCP {
			reasons["metadata_document_url"] = "only an mcp client has a metadata document"
		} else if reason := metadataDocumentURLReason(client.MetadataDocumentURL); reason != "" {
			reasons["metadata_document_url"] = reason
		}
	}
	name := strings.TrimSpace(client.DisplayName)
	if name == "" || utf8.RuneCountInString(name) > 64 || len(name) > 256 ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		reasons["display_name"] = "1 to 64 characters without control characters"
	}
	if client.AllowLocalhostRedirect && kind != KindMCP {
		reasons["allow_localhost_redirect"] = "only an mcp client may allow localhost redirects"
	}
	switch {
	case len(client.RedirectURIs) == 0:
		reasons["redirect_uris"] = "at least one redirect URI is required"
	case len(client.RedirectURIs) > MaxRedirectURIs:
		reasons["redirect_uris"] = fmt.Sprintf("at most %d redirect URIs", MaxRedirectURIs)
	default:
		seen := map[string]bool{}
		for index, uri := range client.RedirectURIs {
			key := fmt.Sprintf("redirect_uris[%d]", index)
			if _, err := ValidateRedirectURIWith(kind, uri, client.AllowLocalhostRedirect); err != nil {
				reasons[key] = RedirectReason(err)
				continue
			}
			if seen[uri] {
				reasons[key] = "duplicate redirect URI"
			}
			seen[uri] = true
		}
	}
	if client.MinClientVersion != "" && !clientversion.Valid(client.MinClientVersion) {
		reasons["min_client_version"] = "empty, or a version MAJOR.MINOR.PATCH with an optional -prerelease"
	}
	if len(reasons) > 0 {
		return &ClientValidationError{Reasons: reasons}
	}
	return nil
}

// maxMetadataDocumentURLBytes bounds a metadata document URL.
const maxMetadataDocumentURLBytes = 512

// metadataDocumentURLReason says why a URL cannot name a client ID metadata
// document, or "". The URL is matched byte for byte, so only one spelling is
// admitted: https, a lower-case host, a path, and no user, query or fragment.
func metadataDocumentURLReason(raw string) string {
	const want = "an https URL with a host and a path, at most 512 bytes, without a user, a query or a fragment"
	if len(raw) > maxMetadataDocumentURLBytes || strings.ContainsAny(raw, "?#\\") ||
		strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r >= 0x7f }) {
		return want
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || !strings.HasPrefix(raw, "https://") || parsed.User != nil ||
		parsed.Hostname() == "" || parsed.Host != strings.ToLower(parsed.Host) || !strings.HasPrefix(parsed.Path, "/") ||
		slices.Contains(strings.Split(parsed.Path, "/"), "..") {
		return want
	}
	return ""
}

type fileClient struct {
	ClientID     string   `yaml:"client_id"`
	DisplayName  string   `yaml:"display_name"`
	RedirectURIs []string `yaml:"redirect_uris"`
	Enabled      *bool    `yaml:"enabled"`
	// MinClientVersion is optional (ADR-0025 WP4).
	MinClientVersion string `yaml:"min_client_version"`
	// Kind is optional: app (the default) or mcp.
	Kind string `yaml:"kind"`
	// MetadataDocumentURL is optional, for an mcp client only.
	MetadataDocumentURL string `yaml:"metadata_document_url"`
	// AllowLocalhostRedirect is optional, for an mcp client only (ADR-0064
	// A2.6): default off.
	AllowLocalhostRedirect bool `yaml:"allow_localhost_redirect"`
}

// ParseClientsFile parses the file layer. JSON is valid YAML, so one decoder
// reads both. Unknown keys, a duplicate client_id and any invalid entry are
// errors: a file that does not parse refuses boot.
func ParseClientsFile(content []byte) ([]Client, error) {
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	decoder.KnownFields(true)
	var entries []fileClient
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("parse native clients file: %w", err)
	}
	clients := make([]Client, 0, len(entries))
	seen, documents := map[string]bool{}, map[string]bool{}
	for index, entry := range entries {
		client := Client{
			ClientID:         entry.ClientID,
			DisplayName:      strings.TrimSpace(entry.DisplayName),
			RedirectURIs:     entry.RedirectURIs,
			Enabled:          entry.Enabled == nil || *entry.Enabled,
			MinClientVersion: strings.TrimSpace(entry.MinClientVersion),
			Kind:             entry.Kind,

			MetadataDocumentURL:    entry.MetadataDocumentURL,
			AllowLocalhostRedirect: entry.AllowLocalhostRedirect,
			Source:                 SourceFile,
		}
		client.Kind = client.EffectiveKind()
		if err := ValidateClient(client); err != nil {
			return nil, fmt.Errorf("native clients file entry %d: %w", index, err)
		}
		if seen[client.ClientID] {
			return nil, fmt.Errorf("native clients file: client_id %q appears twice", client.ClientID)
		}
		seen[client.ClientID] = true
		if url := client.MetadataDocumentURL; url != "" {
			if documents[url] {
				return nil, fmt.Errorf("native clients file: metadata_document_url of %q appears twice", client.ClientID)
			}
			documents[url] = true
		}
		clients = append(clients, client)
	}
	return clients, nil
}

// LoadClientsFile reads NATIVE_CLIENTS_PATH. An empty path is no file layer.
func LoadClientsFile(path string) ([]Client, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	content, err := os.ReadFile(path) //nolint:gosec // operator-supplied deployment configuration path
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", NativeClientsPathEnv, err)
	}
	return ParseClientsFile(content)
}

// Registry is the effective client registry: the file layer overlaid by the DB
// layer, resolved per request through a short cache.
type Registry struct {
	file []Client
	pool *pgxpool.Pool
	now  func() time.Time

	mu       sync.Mutex
	cached   []Client
	cachedAt time.Time
	valid    bool
}

// NewRegistry builds the registry. pool may be nil (file layer only).
func NewRegistry(file []Client, pool *pgxpool.Pool) *Registry {
	return &Registry{file: append([]Client(nil), file...), pool: pool, now: time.Now}
}

// Invalidate drops the cached view; the next read goes to the database.
func (r *Registry) Invalidate() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.valid = false
	r.mu.Unlock()
}

// Clients is the effective list, sorted by client_id.
func (r *Registry) Clients(ctx context.Context) ([]Client, error) {
	if r == nil {
		return nil, nil
	}
	r.mu.Lock()
	if r.valid && r.now().Sub(r.cachedAt) < registryCacheTTL {
		out := cloneClients(r.cached)
		r.mu.Unlock()
		return out, nil
	}
	r.mu.Unlock()

	merged, err := r.load(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.cached, r.cachedAt, r.valid = merged, r.now(), true
	r.mu.Unlock()
	return cloneClients(merged), nil
}

func (r *Registry) load(ctx context.Context) ([]Client, error) {
	byID := map[string]Client{}
	for _, client := range r.file {
		byID[client.ClientID] = client
	}
	if r.pool != nil {
		rows, err := r.pool.Query(ctx, `
			SELECT client_id, display_name, redirect_uris, enabled, min_client_version,
			       kind, COALESCE(metadata_document_url, '')
			FROM elitea_auth.native_clients`)
		if err != nil {
			return nil, fmt.Errorf("nativeauth: read native clients: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var client Client
			if err := rows.Scan(&client.ClientID, &client.DisplayName, &client.RedirectURIs, &client.Enabled,
				&client.MinClientVersion, &client.Kind, &client.MetadataDocumentURL); err != nil {
				return nil, fmt.Errorf("nativeauth: scan native client: %w", err)
			}
			client.Source = SourceDB
			_, client.OverriddenFile = byID[client.ClientID]
			byID[client.ClientID] = client
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("nativeauth: read native clients: %w", err)
		}
	}
	merged := make([]Client, 0, len(byID))
	for _, client := range byID {
		merged = append(merged, client)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ClientID < merged[j].ClientID })
	return merged, nil
}

// Lookup returns the effective definition of one client, enabled or not.
func (r *Registry) Lookup(ctx context.Context, clientID string) (Client, bool, error) {
	clients, err := r.Clients(ctx)
	if err != nil {
		return Client{}, false, err
	}
	for _, client := range clients {
		if client.ClientID == clientID {
			return client, true, nil
		}
	}
	return Client{}, false, nil
}

// FileActive reports whether the FILE layer registers clientID as enabled.
// The file layer is fixed for the process; the code exchange uses it inside
// its transaction when the DB layer has no row for the client.
func (r *Registry) FileActive(clientID string) bool {
	client, ok := r.FileClient(clientID)
	return ok && client.Enabled
}

// FileClient is the FILE layer's entry of clientID.
func (r *Registry) FileClient(clientID string) (Client, bool) {
	if r == nil {
		return Client{}, false
	}
	for _, client := range r.file {
		if client.ClientID == clientID {
			return cloneClients([]Client{client})[0], true
		}
	}
	return Client{}, false
}

// Active reports whether clientID is registered and enabled.
func (r *Registry) Active(ctx context.Context, clientID string) (Client, bool, error) {
	client, ok, err := r.Lookup(ctx, clientID)
	if err != nil || !ok || !client.Enabled {
		return Client{}, false, err
	}
	return client, true, nil
}

// Resolve finds the client that a presented client_id names: a registered id,
// or, for an `mcp` client, the exact URL of its metadata document. It reads
// the registry only and never the network. A URL that two entries name is
// refused: it does not say which of them signs in. The answer can be a
// disabled client; the caller checks.
func (r *Registry) Resolve(ctx context.Context, presented string) (client Client, ok bool, err error) {
	if !strings.HasPrefix(presented, "https://") {
		return r.Lookup(ctx, presented)
	}
	clients, err := r.Clients(ctx)
	if err != nil {
		return Client{}, false, err
	}
	for _, candidate := range clients {
		if candidate.MetadataDocumentURL != presented || candidate.EffectiveKind() != KindMCP {
			continue
		}
		if ok {
			return Client{}, false, nil
		}
		client, ok = candidate, true
	}
	return client, ok, nil
}

// Registered reports whether ANY client exists in either layer, enabled or
// not. While none does, every /api/v2/auth/native/* route answers 404 (the
// ADR's "no client, no endpoints").
func (r *Registry) Registered(ctx context.Context) (bool, error) {
	clients, err := r.Clients(ctx)
	return len(clients) > 0, err
}

// AnyEnabled reports whether at least one APP client is enabled: what
// discovery's `native_auth` (null or the endpoints) turns on. An `mcp` client
// is not counted: registering one must not tell the apps that native sign-in
// exists (ADR-0064 decision 4).
func (r *Registry) AnyEnabled(ctx context.Context) (bool, error) {
	clients, err := r.Clients(ctx)
	if err != nil {
		return false, err
	}
	for _, client := range clients {
		if client.Enabled && client.EffectiveKind() == KindApp {
			return true, nil
		}
	}
	return false, nil
}

// FileClients is the file layer as loaded at boot.
func (r *Registry) FileClients() []Client {
	if r == nil {
		return nil
	}
	return cloneClients(r.file)
}

func cloneClients(in []Client) []Client {
	out := make([]Client, len(in))
	for i, client := range in {
		client.RedirectURIs = append([]string(nil), client.RedirectURIs...)
		out[i] = client
	}
	return out
}

// ErrClientNotFound is a DB-layer delete of a client_id with no row.
var ErrClientNotFound = errors.New("native client not found")
