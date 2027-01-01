package egress

// Refusal observation (ADR-0058 section 3, story E3.5a, issue 2373).
//
// Each refusal this guard makes is also a security signal,
// egress.host_refused: a burst of them is the first sign that someone probes
// the platform's network through a destination they name. The guard cannot
// import the signal ledger (the ledger's packages import this one), so it
// describes the refusal as a Refusal and hands it to an observer:
//
//   - the observer of the guard (WithRefusalObserver), when one is set;
//   - otherwise the process observer, which cmd/elitea-main installs once at
//     start-up (InstallRefusalObserver) and which offers the signal to the
//     request-path buffer of internal/securitysignal.
//
// The observer never changes the refusal: it is called after the error is
// built, its panic is recovered, and the error, its text and its timing are
// the ones the guard returns without it. It must not block (the buffer's
// Offer never does) and must not write to a database or dial.
//
// What a Refusal holds: the surface (a closed set, Surface), the egress
// proxy's reason (the shared table libs/proto/contracts/
// egress-refusal-reasons-v1.json, through addrcheck.Verdict), the host the
// caller named and the port. Never the URL's path, query or userinfo, and
// never the addresses the name resolved to: resolver output would make the
// signal a DNS oracle for internal names, exactly as it would the error.
//
// Every production guard of elitea-main is built by NewForSurface (or by
// the HTTP and DB action constructors, which name their surface);
// guard_callsites_test.go fails on a production file that builds one
// another way or names no surface.

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/addrcheck"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Surface names the part of elitea-main that dialled: a closed set, so a
// signal label never carries caller text.
type Surface string

// The surfaces. Each production guard names one.
const (
	// SurfaceWebhook is a tenant webhook receiver (validation and delivery).
	SurfaceWebhook Surface = "webhook"
	// SurfaceMCPOAuth is the MCP authorization proxies, discovery and the
	// governed MCP OAuth calls (ELITEA_MCP_OAUTH_EGRESS_ALLOWLIST).
	SurfaceMCPOAuth Surface = "mcp_oauth"
	// SurfaceMCP is the MCP requests Main makes for a tenant: Load Tools and
	// metadata reads (ELITEA_MCP_EGRESS_ALLOWLIST).
	SurfaceMCP Surface = "mcp"
	// SurfaceToolkitCheck is the credential connection check.
	SurfaceToolkitCheck Surface = "toolkit_check"
	// SurfaceWebPush is a browser push service endpoint.
	SurfaceWebPush Surface = "web_push"
	// SurfaceAuditExport is the audit and signal export webhook.
	SurfaceAuditExport Surface = "audit_export"
	// SurfaceCodeWorkspace is a Git host base of a Code workspace.
	SurfaceCodeWorkspace Surface = "code_workspace"
	// SurfaceGovernedMCP is the governed MCP resource server's outbound
	// calls.
	SurfaceGovernedMCP Surface = "governed_mcp"
	// SurfaceAccessNotice is the administrator access notice webhook.
	SurfaceAccessNotice Surface = "access_notice"
	// SurfaceIdentityProvider is an OIDC identity provider.
	SurfaceIdentityProvider Surface = "identity_provider"
	// SurfaceHTTPAction is a pipeline HTTP action rule and its token call.
	SurfaceHTTPAction Surface = "http_action"
	// SurfaceDBAction is a pipeline DB action target, checked on write.
	SurfaceDBAction Surface = "db_action"
	// SurfaceExternalCondition is the external-condition poller's GitHub
	// reads (ADR-0045 Amendment 1, A1.4): the host must be on the allowlist
	// the Code workspace copy uses.
	SurfaceExternalCondition Surface = "external_condition"
	// SurfaceClientMetadata is the client ID metadata document of a
	// registered MCP client (ADR-0064): public https hosts only, with no
	// allowlist.
	SurfaceClientMetadata Surface = "client_metadata"
	// SurfaceObjectKeyRoot is the key service that wraps the project keys of
	// file encryption (ADR-0063): an OpenBao, or the key service of a cloud.
	SurfaceObjectKeyRoot Surface = "object_key_root"
)

// Surfaces lists every surface, in a fixed order.
func Surfaces() []Surface {
	return []Surface{SurfaceWebhook, SurfaceMCPOAuth, SurfaceMCP, SurfaceToolkitCheck, SurfaceWebPush,
		SurfaceAuditExport, SurfaceCodeWorkspace, SurfaceGovernedMCP, SurfaceAccessNotice,
		SurfaceIdentityProvider, SurfaceHTTPAction, SurfaceDBAction, SurfaceExternalCondition, SurfaceClientMetadata,
		SurfaceObjectKeyRoot}
}

// Valid reports a surface of the closed set.
func (s Surface) Valid() bool {
	for _, known := range Surfaces() {
		if s == known {
			return true
		}
	}
	return false
}

// Refusal is one refusal of the guard, bounded: no URL path, no query, no
// userinfo, no resolved address.
type Refusal struct {
	Surface Surface
	// Verdict is the refusal's verdict; Verdict.Reason() is the egress
	// proxy's reason (address-not-public, host-not-allowed, ...).
	Verdict addrcheck.Verdict
	// Host is the host the caller named (a name or an IP literal, without
	// brackets); empty when the destination had none.
	Host string
	// Port is the port that would have been dialled; empty when unknown.
	Port string
	// ProjectID is the project of the request the refusal was made in
	// (WithProject), 0 for none: the platform partition.
	ProjectID objectids.ProjectID
}

// Reason is the egress proxy's reason of the refusal.
func (r Refusal) Reason() string { return r.Verdict.Reason() }

// RefusalObserver sees one refusal. ctx is the context of the call that was
// refused. It must not block.
type RefusalObserver func(ctx context.Context, r Refusal)

var processObserver atomic.Pointer[RefusalObserver]

// InstallRefusalObserver makes o the process observer of every guard that
// has none of its own, and returns the function that puts the previous one
// back. nil removes it. cmd/elitea-main installs it once at start-up; tests
// use t.Cleanup.
func InstallRefusalObserver(o RefusalObserver) (uninstall func()) {
	var next *RefusalObserver
	if o != nil {
		next = &o
	}
	previous := processObserver.Swap(next)
	return func() { processObserver.Store(previous) }
}

// WithRefusalObserver makes o this guard's observer instead of the process
// observer. A nil observer is ignored.
func WithRefusalObserver(o RefusalObserver) Option {
	return func(g *Guard) {
		if o != nil {
			g.observer = o
		}
	}
}

// NewForSurface is the constructor of every production guard of
// elitea-main: New with the surface its refusals are reported under.
func NewForSurface(surface Surface, allowlist *egresslib.Allowlist, opts ...Option) *Guard {
	g := New(allowlist, opts...)
	g.surface = surface
	return g
}

// WithSurface is a copy of g that reports its refusals under surface: one
// operator allowlist shared by two parts of Main (the MCP authorization
// guard, used by the governed MCP calls too) keeps one policy and two
// labels.
func (g *Guard) WithSurface(surface Surface) *Guard {
	if g == nil {
		return nil
	}
	c := *g
	c.surface = surface
	return &c
}

// Surface is the surface the guard reports its refusals under; "" for a
// guard built by New.
func (g *Guard) Surface() Surface { return g.surface }

type projectKey struct{}

// WithProject marks ctx as a request of project projectID: a refusal made
// under it is attributed to that project. The project gates of the API
// layer set it once they authorised the caller for the project; a
// background job that dials for a project (a webhook delivery) sets it
// from its own record. A projectID <= 0 leaves ctx unchanged.
func WithProject(ctx context.Context, projectID objectids.ProjectID) context.Context {
	if !projectID.Valid() {
		return ctx
	}
	return context.WithValue(ctx, projectKey{}, projectID)
}

// ProjectFromContext is the project WithProject recorded, and false when
// there is none.
func ProjectFromContext(ctx context.Context) (objectids.ProjectID, bool) {
	id, ok := ctx.Value(projectKey{}).(objectids.ProjectID)
	return id, ok && id.Valid()
}

// observe hands one refusal to the observer. It never changes what the
// caller gets: a missing observer does nothing and a panic is recovered. A
// refusal of a call whose context already ended (the caller went away or
// its deadline passed) is not a refusal of the destination and is not
// reported.
func (g *Guard) observe(ctx context.Context, verdict addrcheck.Verdict, host, port string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	observer := g.observer
	if observer == nil {
		if installed := processObserver.Load(); installed != nil {
			observer = *installed
		}
	}
	if observer == nil {
		return
	}
	r := Refusal{Surface: g.surface, Verdict: verdict, Host: boundedHost(host), Port: port}
	projectID, _ := ProjectFromContext(ctx)
	r.ProjectID = projectID
	defer func() {
		if recovered := recover(); recovered != nil {
			// Never the host or the error: a count and the surface only.
			slog.Default().Error("egress refusal observer panicked; the refusal is unchanged", "surface", string(g.surface))
		}
	}()
	observer(ctx, r)
}

// maxObservedHostBytes bounds a host in a Refusal (the DNS bound).
const maxObservedHostBytes = 253

// boundedHost is host without IPv6 brackets, lower-cased, or "" when it
// cannot be a host (too long, or holding a byte no host holds). Ingest
// applies the full host grammar; this keeps an unbounded value out of the
// buffer.
func boundedHost(host string) string {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	if host == "" || len(host) > maxObservedHostBytes {
		return ""
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("/?#@\\\"'<>", c) >= 0 {
			return ""
		}
	}
	return strings.ToLower(host)
}

// addressVerdict is the verdict of a host whose every resolved address the
// guard refused: an address an allowlist entry names on another port is a
// port refusal; otherwise an address refusal (Forbidden when every address
// is, else Private).
func (g *Guard) addressVerdict(ips []net.IP) addrcheck.Verdict {
	private := false
	for _, ip := range ips {
		switch classify(ip) {
		case addrcheck.Private:
			if g.private.NamesAddress(ip) {
				return addrcheck.VerdictPortNotAllowed
			}
			private = true
		case addrcheck.Public:
			// Refused only through a port pin (Filter keeps a public address).
			return addrcheck.VerdictPortNotAllowed
		}
	}
	if private {
		return addrcheck.VerdictPrivate
	}
	return addrcheck.VerdictForbidden
}

// resolveVerdict is the verdict of a failed resolution.
func resolveVerdict(err error) addrcheck.Verdict {
	var tooMany *addrcheck.TooManyAddressesError
	if errors.As(err, &tooMany) {
		return addrcheck.VerdictTooManyAddresses
	}
	return addrcheck.VerdictResolveFailed
}

// HostNotAllowed reports a destination that the CALLER's host allowlist
// refused before the guard was asked (the connection check's outer bound,
// the Code workspace host list): the same signal as the guard's own
// refusals, under this guard's surface. It changes nothing for the caller.
// rawURL is read for its host and port only.
func (g *Guard) HostNotAllowed(ctx context.Context, rawURL string) {
	if g == nil {
		return
	}
	u, host, err := parseDestinationURL(rawURL)
	if err != nil {
		g.observe(ctx, addrcheck.VerdictBadTarget, "", "")
		return
	}
	verdict := addrcheck.VerdictHostNotAllowed
	if net.ParseIP(host) != nil {
		verdict = addrcheck.VerdictIPLiteralNotAllowed
	}
	g.observe(ctx, verdict, host, destinationPort(u))
}
