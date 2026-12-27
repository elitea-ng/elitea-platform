// Package assistantguard keeps the admin assistant's grant credential
// (ADR-0064 section 4) out of every place it is not made for.
//
// The grant is the credential of one assistant turn: 15 minutes at most,
// revoked by the event that should end it. It is accepted by two RPCs of
// InternalToolService, ListAdminTools and CallAdminTool, in the
// `x-elitea-admin-grant` metadata beside the run's bearer. Everywhere else it
// is refused, even when it is valid: on every other method of every gRPC
// service of every listener Main serves, and on every HTTP route of the public
// router, in any header, cookie or query value. A credential that is refused
// everywhere it is not made for cannot be replayed from a log, a trace or a
// compromised worker against any other surface.
package assistantguard

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
)

// MetadataKey is the gRPC metadata key (and, in any case, the HTTP header name)
// of the grant credential.
const MetadataKey = "x-elitea-admin-grant"

// AdminToolMethods are the two RPCs that accept the grant credential, by full
// method name: the only methods of the platform that do.
func AdminToolMethods() []string {
	return []string{
		runtimev1.InternalToolService_ListAdminTools_FullMethodName,
		runtimev1.InternalToolService_CallAdminTool_FullMethodName,
	}
}

// refusal is the sentence a gRPC caller reads.
const refusal = "This credential is not accepted here."

// Carries reports whether a value holds a grant credential: the credential
// prefix at the start of a token, so a `Bearer` scheme, a cookie pair, a quoted
// value and a value in a query string are all found, and an ordinary value that
// holds the same letters inside a longer word or number is not.
func Carries(value string) bool {
	offset := 0
	for {
		found := strings.Index(value[offset:], assistantgrant.CredentialPrefix)
		if found < 0 {
			return false
		}
		at := offset + found
		if at == 0 || !tokenByte(value[at-1]) {
			return true
		}
		offset = at + len(assistantgrant.CredentialPrefix)
	}
}

// tokenByte is a byte that continues a token: a letter, a digit, '-', '_' or
// '.'. The prefix is a credential only where no token runs into it.
func tokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_' || b == '.'
}

// RequestCarries reports whether an HTTP request carries a grant credential, or
// the header that is made to carry one, in any header, cookie or query value.
func RequestCarries(r *http.Request) bool {
	for name, values := range r.Header {
		if strings.EqualFold(name, MetadataKey) {
			return true
		}
		if slices.ContainsFunc(values, Carries) {
			return true
		}
	}
	raw := r.URL.RawQuery
	if Carries(raw) {
		return true
	}
	unescaped, err := url.QueryUnescape(raw)
	return err == nil && Carries(unescaped)
}

// Middleware refuses every HTTP request that carries a grant credential,
// before anything else of the request runs.
func Middleware(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if RequestCarries(r) {
				httperr.Write(w, r, logger, http.StatusForbidden, faults.New(faults.AdminAssistantGrantNotAccepted, nil))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// check is the refusal of a call, nil when its metadata carries no grant
// credential or the method is one of allowed and carries it in its own key only.
func check(ctx context.Context, fullMethod string, allowed []string) error {
	md, _ := metadata.FromIncomingContext(ctx)
	for key, values := range md {
		if key == MetadataKey {
			if !slices.Contains(allowed, fullMethod) {
				return status.Error(codes.PermissionDenied, refusal)
			}
			continue
		}
		if slices.ContainsFunc(values, Carries) {
			return status.Error(codes.PermissionDenied, refusal)
		}
	}
	return nil
}

// UnaryInterceptor refuses a unary call that carries a grant credential,
// unless its method is one of allowed and the credential is in the grant's own
// metadata key. Put it before the authorization interceptor, so the refusal is
// the first answer.
func UnaryInterceptor(allowed ...string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := check(ctx, info.FullMethod, allowed); err != nil {
			return nil, err
		}
		return handler(ctx, request)
	}
}

// StreamInterceptor is UnaryInterceptor for a stream.
func StreamInterceptor(allowed ...string) grpc.StreamServerInterceptor {
	return func(server any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := check(stream.Context(), info.FullMethod, allowed); err != nil {
			return err
		}
		return handler(server, stream)
	}
}
