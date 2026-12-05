// Package runtimesignal carries the authentication refusals of the runtime
// control plane (ADR-0058 section 3, story E2.4b, issue #2361) to the
// security signal ledger. The code that refuses does not import the ledger.
//
// The control, output and workspace servers
// (internal/transport/runtimegrpc/...) describe each refusal that answers
// gRPC Unauthenticated or the in-band AUTHENTICATION_FAILED as a Refusal and
// hand it to their Sink. The composition root (cmd/elitea-main, through
// internal/runtimecomposition) sets a sink that offers the signal to the
// request-path buffer of internal/securitysignal. This package imports
// neither, so a package reachable from an internal listener can refuse a
// workload without importing internal/securitysignal (the internal listener
// surface gate).
//
// A sink never blocks and never fails. The refusal's answer, its status and
// its timing do not depend on it (ADR-0058 decision 4: "Every publish is
// asynchronous, also for a block"). A server with no sink sends nothing.
//
// A Refusal holds identifiers and enumerations only: the plane, the RPC,
// a closed reason, the verified peer identity or the peer address, and the
// execution id the request named. It never holds the workload session id,
// the producer id, the signed command or any certificate bytes.
package runtimesignal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"google.golang.org/grpc/peer"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
)

// Plane is the runtime server that refused.
type Plane string

// The planes (the label plane:<plane>).
const (
	PlaneControl   Plane = "control"
	PlaneOutput    Plane = "output"
	PlaneWorkspace Plane = "workspace"
)

// Reason is why the workload was refused: a closed set (the label
// reason:<reason>).
type Reason string

const (
	// ReasonWorkloadSessionNotAccepted: the workload session (with its
	// producer) is unknown, expired, revoked or bound to another identity,
	// or the peer has no verified identity to bind it to.
	ReasonWorkloadSessionNotAccepted Reason = "workload_session_not_accepted"
	// ReasonCommandAuthentication: the signed worker command did not verify.
	ReasonCommandAuthentication Reason = "command_authentication"
	// ReasonPeerUnverified: the call carries no verified client certificate.
	ReasonPeerUnverified Reason = "peer_unverified"
)

// Reasons is the closed reason set.
var Reasons = []Reason{ReasonWorkloadSessionNotAccepted, ReasonCommandAuthentication, ReasonPeerUnverified}

// MaxClientKeyBytes bounds ClientKey (the ledger's client key bound).
const MaxClientKeyBytes = 64

// Refusal is one refused runtime call.
type Refusal struct {
	Plane Plane
	// Service is the gRPC service ("elitea.runtime.v1.RuntimeControlService").
	Service string
	// RPC is the method name ("ClaimCommand").
	RPC    string
	Reason Reason
	// PeerIdentity is the verified mTLS identity of the caller (a DNS name
	// or a SPIFFE id, workloadidentity's rule); empty when the call has no
	// verified certificate.
	PeerIdentity string
	// PeerAddress is the transport address of the caller, without its port;
	// invalid when the transport names none.
	PeerAddress netip.Addr
	// ExecutionID is the execution the request named, only when it has the
	// form Main mints (ExecutionIDForm). It is the refused caller's claim:
	// never verified, never used to place the signal.
	ExecutionID string
	Time        time.Time
}

// Sink receives refusals. Implementations never block.
type Sink interface {
	WorkloadRefused(Refusal)
}

// Emit describes one refusal from ctx and hands it to sink. A nil sink
// sends nothing and reads nothing.
func Emit(ctx context.Context, sink Sink, plane Plane, service, rpc string, reason Reason, executionID string) {
	if sink == nil {
		return
	}
	sink.WorkloadRefused(Describe(ctx, plane, service, rpc, reason, executionID))
}

// Describe builds the Refusal of a call: the verified peer identity and the
// peer address come from ctx; an execution id that is not a UUID is left
// out unless it has the form of an execution id (caller-supplied text
// never reaches a signal).
func Describe(ctx context.Context, plane Plane, service, rpc string, reason Reason, executionID string) Refusal {
	r := Refusal{Plane: plane, Service: service, RPC: rpc, Reason: reason, Time: time.Now().UTC()}
	if identity, err := workloadauth.VerifiedPeerIdentity(ctx); err == nil {
		r.PeerIdentity = identity
	}
	r.PeerAddress = peerAddress(ctx)
	if ExecutionIDForm(executionID) {
		r.ExecutionID = executionID
	}
	return r
}

// ExecutionIDForm reports an execution id in a form Main mints: 32 lower-case
// hex digits (the admission ids), or a canonical lower-case UUID. Anything
// else is caller-supplied text and is left out.
func ExecutionIDForm(id string) bool {
	switch len(id) {
	case 32:
		for i := range len(id) {
			if !lowerHex(id[i]) {
				return false
			}
		}
		return true
	case 36:
		parsed, err := uuid.Parse(id)
		return err == nil && parsed != uuid.Nil && parsed.String() == id
	}
	return false
}

func lowerHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' }

func peerAddress(ctx context.Context) netip.Addr {
	info, ok := peer.FromContext(ctx)
	if !ok || info == nil || info.Addr == nil {
		return netip.Addr{}
	}
	if tcp, ok := info.Addr.(*net.TCPAddr); ok {
		if a, ok := netip.AddrFromSlice(tcp.IP); ok {
			return a.Unmap().WithZone("")
		}
		return netip.Addr{}
	}
	if ap, err := netip.ParseAddrPort(info.Addr.String()); err == nil {
		return ap.Addr().Unmap().WithZone("")
	}
	return netip.Addr{}
}

// ClientKey is the refused peer as a client key: the verified workload
// identity when there is one, else the peer address keyed as the browser
// limiter keys it (the IPv4 address, the IPv6 /64), else empty. An identity
// longer than MaxClientKeyBytes keeps its first 47 bytes and a 16-hex digest
// of the whole, so two long identities never share a key by their prefix.
// An identity with a control character is not used.
func (r Refusal) ClientKey() string {
	if id := r.PeerIdentity; id != "" && !strings.ContainsFunc(id, unicode.IsControl) {
		if len(id) <= MaxClientKeyBytes {
			return id
		}
		sum := sha256.Sum256([]byte(id))
		return id[:47] + "~" + hex.EncodeToString(sum[:8])
	}
	a := r.PeerAddress
	if !a.IsValid() {
		return ""
	}
	if a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ""
	}
	return p.String()
}

// API is the full gRPC method ("elitea.runtime.v1.RuntimeControlService/ClaimCommand").
func (r Refusal) API() string {
	if r.Service == "" || r.RPC == "" {
		return ""
	}
	return r.Service + "/" + r.RPC
}
