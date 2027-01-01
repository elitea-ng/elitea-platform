package llmproxy

// gateway_client.go — the Gateway implementation: gRPC over mutual TLS to
// elitea.gateway.v1.GatewayService (#1359, D4).
//
// One call carries one /llm request as an HTTP envelope: the method, path,
// query and end-to-end headers in a head, and the body as bytes. The gateway
// runs its own /llm handler on it in process and answers with the status and
// headers in a head and the body as bytes, so the bytes the browser receives
// are the bytes the handler wrote. The signed identity tuple travels as gRPC
// metadata under the lower-cased X-Elitea-* names.
//
// A non-OK gRPC status is a failed HOP, never a product answer: the gateway
// answers a budget 402, a policy 403 or a provider error as a normal response.
//
// Load balancing: the client resolves the gateway name through DNS and uses
// round_robin over every address. Point LLM_GATEWAY_URL at the headless
// Service so each replica is an address; the gateway's MaxConnectionAge makes
// the client resolve again, so a new replica receives traffic.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/grpctrace"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
)

// ErrNoGatewayRoute is Do's answer for a request no GatewayService method
// serves. The gateway would answer it 404 or 405 (writeGatewayRouteMiss).
var ErrNoGatewayRoute = errors.New("llmproxy: no gateway route serves this request")

const (
	// maxGatewayRequestBody is the gateway's own JSON body ceiling (32 MiB)
	// plus one byte. A larger body is cut there, and the gateway's
	// MaxBytesReader then refuses it with the same 400 as before.
	maxGatewayRequestBody = 32<<20 + 1
	// maxGatewaySendMessage and maxGatewayRecvMessage match the gateway
	// listener (internal/grpcapi/listener.go).
	maxGatewaySendMessage = 40 << 20
	maxGatewayRecvMessage = 65 << 20
	// gatewayUploadChunk is the body bytes of one client-stream frame.
	gatewayUploadChunk = 256 << 10
)

// GatewayClientConfig configures a GatewayClient.
type GatewayClientConfig struct {
	// Target is LLM_GATEWAY_URL: "https://<host>:<port>" of the gateway's
	// gRPC listener. The port defaults to 443.
	Target string
	// IdentitySecret is GATEWAY_IDENTITY_SECRET, the HMAC key of the identity
	// tuple. An empty secret sends the tuple unsigned.
	IdentitySecret string

	// mTLS material (LLM_GATEWAY_CLIENT_CERT, LLM_GATEWAY_CLIENT_KEY,
	// LLM_GATEWAY_CA_FILE). Used when TLS is nil.
	ClientCertFile string
	ClientKeyFile  string
	CAFile         string
	// ServerName is the gateway certificate name to expect; the Target host
	// by default.
	ServerName string

	// TLS replaces the file material (tests). It must present a client
	// certificate.
	TLS *tls.Config

	// CredentialGrants mints the credential grant attached to every call
	// (x-elitea-credential-grant, issue #2973): the gateway forwards it to
	// Main's ProviderCredentialService to resolve the provider secret of
	// that call. Nil attaches no grant; a deployment without the vault key
	// ring has no secret to resolve either.
	CredentialGrants CredentialGrantMinter
	// Logger records why a call carries no grant (a bounded reason, never
	// the identity). Nil is slog.Default().
	Logger *slog.Logger
}

// CredentialGrantMinter mints a credential grant for one gateway call and its
// scope token (gatewaygrant.Minter). Mint returns the encoded grant and its
// call id.
type CredentialGrantMinter interface {
	Mint(projectID objectids.ProjectID, userID objectids.UserID, deadline time.Time) (grant, callID string, err error)
	MintScope(grant string, binding gatewaygrant.Binding) (string, error)
}

// GatewayClient is the gRPC Gateway. It is safe for concurrent use.
type GatewayClient struct {
	conn   *grpc.ClientConn
	client gatewayv1.GatewayServiceClient
	secret []byte
	grants CredentialGrantMinter
	logger *slog.Logger
}

var _ Gateway = (*GatewayClient)(nil)

// NewGatewayClient builds the client. The connection is lazy: an unreachable
// gateway fails the first call, not the start.
func NewGatewayClient(cfg GatewayClientConfig) (*GatewayClient, error) {
	addr, host, err := gatewayAddress(cfg.Target)
	if err != nil {
		return nil, err
	}
	tlsConfig := cfg.TLS
	if tlsConfig == nil {
		serverName := cfg.ServerName
		if serverName == "" {
			serverName = host
		}
		tlsConfig, err = gatewayClientTLS(cfg.ClientCertFile, cfg.ClientKeyFile, cfg.CAFile, serverName)
		if err != nil {
			return nil, fmt.Errorf("llmproxy: gateway client TLS: %w", err)
		}
	} else {
		tlsConfig = tlsConfig.Clone()
		if tlsConfig.ServerName == "" {
			tlsConfig.ServerName = host
		}
	}
	conn, err := grpc.NewClient("dns:///"+addr,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(maxGatewaySendMessage),
			grpc.MaxCallRecvMsgSize(maxGatewayRecvMessage),
		),
		// A chat stream can be silent for minutes while a model thinks; the
		// pings keep the connection, and every proxy on the path, from
		// dropping it. The gateway admits a ping every 10s or slower.
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
		grpctrace.ClientOption(),
		grpc.WithChainUnaryInterceptor(callerContextUnary),
		grpc.WithChainStreamInterceptor(callerContextStream),
	)
	if err != nil {
		return nil, fmt.Errorf("llmproxy: gateway client: %w", err)
	}
	return &GatewayClient{
		conn:   conn,
		client: gatewayv1.NewGatewayServiceClient(conn),
		secret: []byte(cfg.IdentitySecret),
		grants: cfg.CredentialGrants,
		logger: grantLogger(cfg.Logger),
	}, nil
}

// Close releases the connection.
func (c *GatewayClient) Close() error { return c.conn.Close() }

// callerContextError keeps the caller's own context error visible through
// the hop. gRPC reports a passed deadline or a cancelled context as a status
// (codes.DeadlineExceeded, codes.Canceled) that does not wrap the context's
// error, so `errors.Is(err, context.DeadlineExceeded)` — what every caller
// of the old HTTP hop tested — would turn false. When the caller's context
// has ended, the returned error wraps both: ctx.Err() for errors.Is and the
// status for status.FromError. A failure while the context is still live,
// including a deadline the gateway itself enforced, is returned unchanged.
func callerContextError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	ctxErr := ctx.Err()
	if ctxErr == nil || errors.Is(err, ctxErr) {
		return err
	}
	return fmt.Errorf("%w: %w", ctxErr, err)
}

func callerContextUnary(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return callerContextError(ctx, invoker(ctx, method, req, reply, cc, opts...))
}

func callerContextStream(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	stream, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		return nil, callerContextError(ctx, err)
	}
	return &callerContextClientStream{ClientStream: stream, ctx: ctx}, nil
}

// callerContextClientStream applies callerContextError to every stream
// operation. ctx is the context the stream was opened with: the stream ends
// when it does.
type callerContextClientStream struct {
	grpc.ClientStream
	ctx context.Context
}

func (s *callerContextClientStream) SendMsg(m any) error {
	return callerContextError(s.ctx, s.ClientStream.SendMsg(m))
}

func (s *callerContextClientStream) RecvMsg(m any) error {
	return callerContextError(s.ctx, s.ClientStream.RecvMsg(m))
}

func (s *callerContextClientStream) CloseSend() error {
	return callerContextError(s.ctx, s.ClientStream.CloseSend())
}

func (s *callerContextClientStream) Header() (metadata.MD, error) {
	md, err := s.ClientStream.Header()
	return md, callerContextError(s.ctx, err)
}

// gatewayAddress turns LLM_GATEWAY_URL into "host:port".
func gatewayAddress(raw string) (addr, host string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("llmproxy: LLM_GATEWAY_URL could not be parsed: %w", err)
	}
	if u.Scheme != "https" || u.Hostname() == "" {
		return "", "", fmt.Errorf("llmproxy: LLM_GATEWAY_URL must be https://<host>:<port> of the gateway gRPC listener, got %q", raw)
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.User != nil {
		return "", "", fmt.Errorf("llmproxy: LLM_GATEWAY_URL must carry no path, query or userinfo, got %q", raw)
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port), u.Hostname(), nil
}

// gatewayClientTLS is the client side of the gateway's mTLS listener.
func gatewayClientTLS(certFile, keyFile, caFile, serverName string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" || caFile == "" {
		return nil, errors.New("LLM_GATEWAY_CLIENT_CERT, LLM_GATEWAY_CLIENT_KEY and LLM_GATEWAY_CA_FILE are required")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load client cert: %w", err)
	}
	caPEM, err := os.ReadFile(caFile) //nolint:gosec // operator-configured path
	if err != nil {
		return nil, fmt.Errorf("read ca bundle: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("no certificates parsed from ca bundle %q", caFile)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		ServerName:   serverName,
		MinVersion:   tls.VersionTLS13,
	}, nil
}

// ---- request building ----

// hopByHopHeaders describe the caller's connection, not the request.
var hopByHopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// requestHeaders are the end-to-end headers of h as the gateway may see
// them: no caller credentials or identity (stripIdentityHeaders), and no
// hop-by-hop headers unless keepUpgrade (the realtime handshake).
func requestHeaders(h http.Header, keepUpgrade bool) []*gatewayv1.HttpHeader {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	stripIdentityHeaders(out)
	keepValidClientSession(out)
	if !keepUpgrade {
		for _, v := range out.Values("Connection") {
			for _, name := range strings.Split(v, ",") {
				if name = strings.TrimSpace(name); name != "" {
					out.Del(name)
				}
			}
		}
		for _, name := range hopByHopHeaders {
			out.Del(name)
		}
	}
	out.Del("Host")
	out.Del("Content-Length")
	return toWireHeaders(out)
}

func toWireHeaders(h http.Header) []*gatewayv1.HttpHeader {
	headers := make([]*gatewayv1.HttpHeader, 0, len(h))
	for name, values := range h {
		headers = append(headers, &gatewayv1.HttpHeader{Name: name, Values: values})
	}
	return headers
}

func fromWireHeaders(headers []*gatewayv1.HttpHeader) http.Header {
	h := make(http.Header, len(headers))
	for _, hdr := range headers {
		name := http.CanonicalHeaderKey(hdr.GetName())
		h[name] = append(h[name], hdr.GetValues()...)
	}
	return h
}

// MetadataSupportRef is the gRPC metadata key carrying Main's server-generated
// support reference (or execution_id) to elitea-llm-gateway for cross-service
// log correlation.
const MetadataSupportRef = "x-elitea-support-ref"

func safeSupportRefMetadata(ref string) string {
	if ref == "" || len(ref) > maxExecutionIDLen || strings.ContainsAny(ref, "\r\n\x00") {
		return ""
	}
	return ref
}

// callContext adds the signed identity tuple, the credential grant and the
// server support_ref to ctx as outgoing gRPC metadata. The trace context is
// the client option's (grpctrace.ClientOption): traceparent and tracestate
// of the client span, never baggage. binding is the grant's scope (issue
// #3501): the model of the call, or no credential at all.
func (c *GatewayClient) callContext(ctx context.Context, id Identity, binding gatewaygrant.Binding) context.Context {
	var md metadata.MD
	if existing, ok := metadata.FromOutgoingContext(ctx); ok {
		md = existing.Copy()
	} else {
		md = metadata.MD{}
	}
	delete(md, MetadataSupportRef)
	// Only this client sets the grant and its scope token: a value already
	// on the context is never forwarded.
	delete(md, gatewaygrant.MetadataKey)
	delete(md, gatewaygrant.ScopeMetadataKey)
	if grant, scope := c.credentialGrant(ctx, id, binding); grant != "" {
		md.Set(gatewaygrant.MetadataKey, grant)
		if scope != "" {
			md.Set(gatewaygrant.ScopeMetadataKey, scope)
		}
	}
	for _, name := range []string{HeaderPartKinds, HeaderAssemblerSignature, HeaderAssemblerDevice, HeaderAssemblerKey} {
		delete(md, strings.ToLower(name))
	}
	if ref := safeSupportRefMetadata(faults.SupportRef(ctx)); ref != "" {
		md.Set(MetadataSupportRef, ref)
	}
	h := http.Header{}
	SignIdentityHeadersWithAssembler(h, c.secret, id.ProjectID, id.UserID, id.TenantID, id.ExecutionID, id.Assembler)
	if d := id.Desktop; d != nil && strings.HasPrefix(h.Get(HeaderAssembler), AssemblerDesktopPrefix) &&
		h.Get(HeaderAssembler) == AssemblerDesktopPrefix+d.DeviceID {
		// Only under the signed `desktop:<device id>` tuple (ADR-0058
		// E9.11a): the gateway reads the key only beside it.
		h.Set(HeaderAssemblerDevice, d.DeviceID)
		h.Set(HeaderAssemblerKey, d.PublicKey)
		h.Set(HeaderAssemblerSignature, d.Signature)
		h.Set(HeaderPartKinds, d.PartKinds)
	}
	for name, values := range h {
		md.Set(strings.ToLower(name), values...)
	}
	if len(md) == 0 {
		return ctx
	}
	return metadata.NewOutgoingContext(ctx, md)
}

// credentialGrant mints the grant of one call and its scope token: the
// identity's project and user, the call's deadline, and the binding (issue
// #3501). A call for no project (the governance status) or an identity whose
// ids are not numbers gets none; the gateway resolves no credential for it.
// A mint failure is logged by kind and the call goes without a grant, so the
// gateway's resolution of that call is refused rather than the hop failing
// here. A scope token that cannot be minted likewise leaves the call without
// a grant: a grant without its scope token is refused (issue #3558).
func (c *GatewayClient) credentialGrant(ctx context.Context, id Identity, binding gatewaygrant.Binding) (string, string) {
	// A call with no project (the governance status) resolves no
	// credential, so it needs no grant and nothing is logged.
	if c.grants == nil || id.ProjectID == "" {
		return "", ""
	}
	noGrant := func(reason string) (string, string) {
		c.logger.WarnContext(ctx, "credential grant not minted; the gateway call carries none", "reason", reason)
		return "", ""
	}
	projectID, ok := objectids.Param[objectids.ProjectID](id.ProjectID)
	if !ok {
		return noGrant("bad_project")
	}
	// No user text is a call with no user. Text that is not the GUID of a user
	// mints no grant: the call is never turned into one that has no user.
	var userID objectids.UserID
	if id.UserID != "" {
		var ok bool
		if userID, ok = objectids.Param[objectids.UserID](id.UserID); !ok {
			return noGrant("bad_user")
		}
	}
	deadline, _ := ctx.Deadline()
	grant, _, err := c.grants.Mint(projectID, userID, deadline)
	if err != nil {
		return noGrant("mint_failed")
	}
	scope, err := c.grants.MintScope(grant, binding)
	if err != nil {
		return noGrant("scope_mint_failed")
	}
	return grant, scope
}

func grantLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

func requestHead(req *Request, method, path string, keepUpgrade bool) *gatewayv1.HttpRequestHead {
	if req.Method != "" {
		method = req.Method
	}
	if req.Path != "" {
		path = req.Path
	}
	return &gatewayv1.HttpRequestHead{
		Method:   method,
		Path:     path,
		RawQuery: req.RawQuery,
		Headers:  requestHeaders(req.Header, keepUpgrade),
	}
}

// readBody reads the request body up to the gateway's ceiling plus one byte.
// A read error (an edge ceiling, a cancelled caller) is returned as is.
func readBody(body io.Reader) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(body, maxGatewayRequestBody))
}

func (c *GatewayClient) httpRequest(req *Request, method, path string) (*gatewayv1.HttpRequest, error) {
	body, err := readBody(req.Body)
	if err != nil {
		return nil, err
	}
	return &gatewayv1.HttpRequest{Head: requestHead(req, method, path, false), Body: body}, nil
}

// modelBinding binds the grant of a JSON model call to the model its body
// names (issue #3501). The gateway reads the same top-level "model" field. A
// body that does not decode, or names no model, resolves nothing: the
// gateway refuses such a call before it reads a credential.
//
// It reads only the top-level keys: the values of the other keys (a long
// history, base64 images) are skipped as raw bytes, not decoded into Go
// values. A repeated "model" key keeps the last one, as encoding/json does
// on the gateway side.
func modelBinding(in *gatewayv1.HttpRequest) gatewaygrant.Binding {
	model, ok := topLevelModel(in.GetBody())
	if !ok {
		return gatewaygrant.BindNone
	}
	return gatewaygrant.BindingFor(model)
}

// topLevelModel returns the top-level "model" string of a JSON object. ok
// is false for a body that is not one JSON object, or that has no string
// model.
func topLevelModel(body []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return "", false
	}
	model, found := "", false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return "", false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", false
		}
		if key != "model" {
			continue
		}
		if err := json.Unmarshal(value, &model); err != nil {
			return "", false
		}
		found = true
	}
	if closing, err := dec.Token(); err != nil || closing != json.Delim('}') {
		return "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	return model, found
}

// ---- response reading ----

// errGatewayNoHead is a call that ended without a response head.
var errGatewayNoHead = errors.New("llmproxy: the gateway answered without a response head")

func unaryResponse(resp *gatewayv1.HttpResponse, err error) (*Response, error) {
	if err != nil {
		return nil, err
	}
	head := resp.GetHead()
	if head == nil {
		return nil, errGatewayNoHead
	}
	return &Response{
		StatusCode:    int(head.GetStatusCode()),
		Header:        fromWireHeaders(head.GetHeaders()),
		Body:          io.NopCloser(bytes.NewReader(resp.GetBody())),
		ContentLength: int64(len(resp.GetBody())),
	}, nil
}

// streamResponse reads the head of a response stream and returns the body
// reader over the data frames. cancel ends the call; Body.Close calls it.
func streamResponse(recv func() (*gatewayv1.ResponseFrame, error), cancel context.CancelFunc) (*Response, error) {
	first, err := recv()
	if err != nil {
		cancel()
		if errors.Is(err, io.EOF) {
			err = errGatewayNoHead
		}
		return nil, err
	}
	head := first.GetHead()
	if head == nil {
		cancel()
		return nil, errGatewayNoHead
	}
	return &Response{
		StatusCode:    int(head.GetStatusCode()),
		Header:        fromWireHeaders(head.GetHeaders()),
		Body:          &frameBody{recv: recv, cancel: cancel},
		ContentLength: -1,
	}, nil
}

// frameBody is a response body over data frames.
type frameBody struct {
	recv   func() (*gatewayv1.ResponseFrame, error)
	cancel context.CancelFunc
	buf    []byte
	err    error
	once   sync.Once
}

func (b *frameBody) Read(p []byte) (int, error) {
	for len(b.buf) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		frame, err := b.recv()
		if err != nil {
			b.err = err
			continue
		}
		if frame.GetHead() != nil {
			b.err = errors.New("llmproxy: the gateway sent a second response head")
			continue
		}
		b.buf = frame.GetData()
	}
	n := copy(p, b.buf)
	b.buf = b.buf[n:]
	return n, nil
}

func (b *frameBody) Close() error {
	b.once.Do(b.cancel)
	return nil
}

// serverStream runs a server-streaming RPC.
func serverStream[Resp any, PResp interface {
	*Resp
	GetFrame() *gatewayv1.ResponseFrame
}](
	ctx context.Context,
	open func(ctx context.Context) (grpc.ServerStreamingClient[Resp], error),
) (*Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := open(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	return streamResponse(func() (*gatewayv1.ResponseFrame, error) {
		msg, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		return PResp(msg).GetFrame(), nil
	}, cancel)
}

// clientStream runs a client-streaming RPC: the head frame, then the body in
// chunks. A body read error ends the call and is returned as is.
func clientStream[Req any, Resp any, PResp interface {
	*Resp
	GetResponse() *gatewayv1.HttpResponse
}](
	ctx context.Context,
	open func(ctx context.Context, opts ...grpc.CallOption) (grpc.ClientStreamingClient[Req, Resp], error),
	wrap func(*gatewayv1.RequestFrame) *Req,
	head *gatewayv1.HttpRequestHead,
	body io.Reader,
) (*Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := open(ctx)
	if err != nil {
		return nil, err
	}
	finish := func() (*Response, error) {
		resp, err := stream.CloseAndRecv()
		if err != nil {
			return nil, err
		}
		return unaryResponse(PResp(resp).GetResponse(), nil)
	}
	if err := stream.Send(wrap(&gatewayv1.RequestFrame{Frame: &gatewayv1.RequestFrame_Head{Head: head}})); err != nil {
		// io.EOF: the gateway ended the call; CloseAndRecv has its status.
		return finish()
	}
	if body != nil {
		buf := make([]byte, gatewayUploadChunk)
		for {
			n, rerr := body.Read(buf)
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				if err := stream.Send(wrap(&gatewayv1.RequestFrame{Frame: &gatewayv1.RequestFrame_Data{Data: chunk}})); err != nil {
					// The gateway answered before it read the whole body
					// (a refusal); its answer is the response.
					return finish()
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				return nil, rerr
			}
		}
	}
	return finish()
}

// ---- the Gateway methods ----

func (c *GatewayClient) ChatCompletions(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/chat/completions")
	if err != nil {
		return nil, err
	}
	return serverStream(c.callContext(ctx, req.Identity, modelBinding(in)), func(ctx context.Context) (grpc.ServerStreamingClient[gatewayv1.ChatCompletionsResponse], error) {
		return c.client.ChatCompletions(ctx, &gatewayv1.ChatCompletionsRequest{Request: in})
	})
}

func (c *GatewayClient) Completions(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/completions")
	if err != nil {
		return nil, err
	}
	return serverStream(c.callContext(ctx, req.Identity, modelBinding(in)), func(ctx context.Context) (grpc.ServerStreamingClient[gatewayv1.CompletionsResponse], error) {
		return c.client.Completions(ctx, &gatewayv1.CompletionsRequest{Request: in})
	})
}

func (c *GatewayClient) Messages(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/messages")
	if err != nil {
		return nil, err
	}
	return serverStream(c.callContext(ctx, req.Identity, modelBinding(in)), func(ctx context.Context) (grpc.ServerStreamingClient[gatewayv1.MessagesResponse], error) {
		return c.client.Messages(ctx, &gatewayv1.MessagesRequest{Request: in})
	})
}

func (c *GatewayClient) Responses(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/responses")
	if err != nil {
		return nil, err
	}
	return serverStream(c.callContext(ctx, req.Identity, modelBinding(in)), func(ctx context.Context) (grpc.ServerStreamingClient[gatewayv1.ResponsesResponse], error) {
		return c.client.Responses(ctx, &gatewayv1.ResponsesRequest{Request: in})
	})
}

func (c *GatewayClient) Speech(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/audio/speech")
	if err != nil {
		return nil, err
	}
	return serverStream(c.callContext(ctx, req.Identity, modelBinding(in)), func(ctx context.Context) (grpc.ServerStreamingClient[gatewayv1.SpeechResponse], error) {
		return c.client.Speech(ctx, &gatewayv1.SpeechRequest{Request: in})
	})
}

func (c *GatewayClient) CountTokens(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/messages/count_tokens")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.CountTokens(c.callContext(ctx, req.Identity, modelBinding(in)), &gatewayv1.CountTokensRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) Embeddings(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/embeddings")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Embeddings(c.callContext(ctx, req.Identity, modelBinding(in)), &gatewayv1.EmbeddingsRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) ImageGenerate(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/images/generations")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.ImageGenerate(c.callContext(ctx, req.Identity, modelBinding(in)), &gatewayv1.ImageGenerateRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) ListModels(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodGet, "/llm/v1/models")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.ListModels(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.ListModelsRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) GetModel(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodGet, "")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.GetModel(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.GetModelRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) CheckConnection(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/check_connection")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.CheckConnection(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.CheckConnectionRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) ListProviderModels(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/list_provider_models")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.ListProviderModels(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.ListProviderModelsRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) MeteredAdmit(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, meteredAdmitPath)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.MeteredAdmit(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.MeteredAdmitRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) MeteredSettle(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, meteredSettlePath)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.MeteredSettle(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.MeteredSettleRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) ListProviderVoices(ctx context.Context, req *Request) (*Response, error) {
	in, err := c.httpRequest(req, http.MethodPost, "/llm/v1/list_provider_voices")
	if err != nil {
		return nil, err
	}
	resp, err := c.client.ListProviderVoices(c.callContext(ctx, req.Identity, gatewaygrant.BindNone), &gatewayv1.ListProviderVoicesRequest{Request: in})
	return unaryResponse(resp.GetResponse(), err)
}

func (c *GatewayClient) GovernanceStatus(ctx context.Context) (*Response, error) {
	resp, err := c.client.GovernanceStatus(c.callContext(ctx, Identity{}, gatewaygrant.BindNone), &gatewayv1.GovernanceStatusRequest{})
	return unaryResponse(resp.GetResponse(), err)
}

// ResolveModelRows asks the gateway which of the named model rows of a project
// it never uses, because another row carries the same model name and wins it
// (#4905). The rule is the gateway's: the order is read there and never worked
// out here. The answer maps each losing row's id to the winner's id.
//
// A gateway that does not serve the method (an earlier release, while a
// rolling update runs) and a gateway that could not read the rows both answer
// a nil map and no error: the caller then says nothing about any row. Any other
// failure is an error.
func (c *GatewayClient) ResolveModelRows(ctx context.Context, projectID string, rowIDs []string) (map[string]string, error) {
	resp, err := c.client.ResolveModelRows(c.callContext(ctx, Identity{}, gatewaygrant.BindNone),
		&gatewayv1.ResolveModelRowsRequest{ProjectId: projectID, RowIds: rowIDs})
	if status.Code(err) == codes.Unimplemented {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !resp.GetKnown() {
		return nil, nil
	}
	shadowed := make(map[string]string, len(resp.GetShadowed()))
	for _, row := range resp.GetShadowed() {
		shadowed[row.GetRowId()] = row.GetResolvesTo()
	}
	return shadowed, nil
}

// ImageEdit and Transcribe stream a multipart body, so the edge does not
// read the model before the call starts: their grant has project scope
// (gatewaygrant.ScopeProject, issue #3501).
func (c *GatewayClient) ImageEdit(ctx context.Context, req *Request) (*Response, error) {
	return clientStream(c.callContext(ctx, req.Identity, gatewaygrant.BindProject), c.client.ImageEdit,
		func(f *gatewayv1.RequestFrame) *gatewayv1.ImageEditRequest {
			return &gatewayv1.ImageEditRequest{Frame: f}
		},
		requestHead(req, http.MethodPost, "/llm/v1/images/edits", false), req.Body)
}

func (c *GatewayClient) Transcribe(ctx context.Context, req *Request) (*Response, error) {
	return clientStream(c.callContext(ctx, req.Identity, gatewaygrant.BindProject), c.client.Transcribe,
		func(f *gatewayv1.RequestFrame) *gatewayv1.TranscribeRequest {
			return &gatewayv1.TranscribeRequest{Frame: f}
		},
		requestHead(req, http.MethodPost, "/llm/v1/audio/transcriptions", false), req.Body)
}
