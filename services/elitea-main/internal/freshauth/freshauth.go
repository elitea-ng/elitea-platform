// Package freshauth is the fresh sign-in primitive of the administration MCP
// endpoint (ADR-0064 §4, "Fresh sign-in support"; issue 3835).
//
// A caller that needs proof that a person is present NOW (the approval page of
// a critical plan) does three things:
//
//  1. Begin starts a flow for one person and one request of its own. It
//     answers the address of the sign-in route to send the browser to.
//  2. The browser signs in again through Main's own sign-in: OpenID Connect
//     with prompt=login and max_age=0, SAML with ForceAuthn, or the Form
//     password. The route checks the answer with the code of the ordinary
//     sign-in and hands the person and the authentication instant to Complete.
//  3. The caller reads the result once with Consume, which asks for the same
//     person and the same request.
//
// The result is a row (elitea_auth.fresh_authentications), never a browser
// session: nothing here creates, extends or replaces a session, and no route
// of the primitive sets a session cookie. Every transition is one UPDATE that
// names the state it expects, so a flow completes once and is consumed once,
// also across replicas.
//
// The rules that hold for all three methods are here, in one place:
//
//   - the person who signs in is the person the flow was started for;
//   - the authentication instant is not earlier than the start of the flow
//     less RequestSkew, and not later than now plus RequestSkew;
//   - a flow is open for FlowLifetime, and its result for ResultLifetime;
//   - a refused flow stays refused.
package freshauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Method is how the person signs in again.
type Method string

// The methods. They are the three sign-in planes of Main.
const (
	MethodOIDC Method = "oidc"
	MethodSAML Method = "saml"
	MethodForm Method = "form"
)

// Valid reports whether m is one of the three methods.
func (m Method) Valid() bool {
	return m == MethodOIDC || m == MethodSAML || m == MethodForm
}

// Path is the address of the sign-in route of the method, without the flow.
func (m Method) path() string {
	switch m {
	case MethodOIDC:
		return OIDCPath
	case MethodSAML:
		return SAMLPath
	default:
		return FormPath
	}
}

// The sign-in routes of the primitive, and the query parameter that names the
// flow. Browser navigations, like the ordinary /auth routes; not part of the
// API contract.
const (
	OIDCPath  = "/auth/oidc/fresh"
	SAMLPath  = "/auth/saml/fresh"
	FormPath  = "/auth/form/fresh"
	FlowParam = "flow"
	// ReturnParam is the query parameter the browser returns with, on the
	// return path of the flow: the flow, whatever its outcome. The caller asks
	// Consume what became of it.
	ReturnParam = "fresh_flow"
)

// The times of the primitive.
const (
	// FlowLifetime is how long a person has to sign in again.
	FlowLifetime = 10 * time.Minute
	// ResultLifetime is how long a completed sign-in can be consumed.
	ResultLifetime = 5 * time.Minute
	// RequestSkew is the allowance of ADR-0064 §5: an authentication instant
	// may be earlier than the start of the request by this much and no more,
	// and later than now by this much and no more.
	RequestSkew = 60 * time.Second

	maxRequestIDBytes = 128
	maxReturnToBytes  = 512
	// pruneAfter is how long a row stays after its end before the next Begin
	// removes it.
	pruneAfter = 24 * time.Hour
)

// Refusal is why a flow was refused. A closed set of short codes, never text
// that a provider or a browser supplied.
type Refusal string

// The refusals a flow is closed with.
const (
	// RefusedOtherPerson: someone else signed in.
	RefusedOtherPerson Refusal = "other_person"
	// RefusedNotRecent: the authentication instant is missing, too old, or
	// in the future.
	RefusedNotRecent Refusal = "not_recent"
	// RefusedUnbound: the SAML response answers another request than this
	// flow's.
	RefusedUnbound Refusal = "unbound_request"
	// RefusedProvider: the identity provider ended the sign-in with an error
	// or the answer failed its verification.
	RefusedProvider Refusal = "provider_refused"
)

// The errors of the primitive. Test them with errors.Is.
var (
	// ErrNotOffered: the method cannot be offered on this deployment.
	ErrNotOffered = errors.New("freshauth: this fresh sign-in method is not offered on this deployment")
	// ErrFormRefused: break_glass.refuse_form_admin applies, so a Form
	// password proves nothing about an administrator.
	ErrFormRefused = errors.New("freshauth: Form sign-in is refused for administration while single sign-on serves")
	// ErrInvalid: the input of the call is malformed.
	ErrInvalid = errors.New("freshauth: invalid request")
	// ErrFlowUnknown: no such flow for this person, request and method, or it
	// was ended.
	ErrFlowUnknown = errors.New("freshauth: unknown or ended flow")
	// ErrFlowExpired: the time to sign in, or the time to consume, has passed.
	ErrFlowExpired = errors.New("freshauth: the flow has expired")
	// ErrNotCompleted: the person has not signed in yet.
	ErrNotCompleted = errors.New("freshauth: the sign-in is not completed")
	// ErrConsumed: the result was read already.
	ErrConsumed = errors.New("freshauth: the result was consumed already")
	// ErrWrongPerson: another person signed in than the one the flow is for.
	ErrWrongPerson = errors.New("freshauth: another person signed in")
	// ErrNotRecent: the authentication instant is not within the rule.
	ErrNotRecent = errors.New("freshauth: the authentication instant is not recent enough")
	// ErrUnbound: the answer does not belong to this flow.
	ErrUnbound = errors.New("freshauth: the answer does not belong to this flow")
)

// RefusedError is the error of a flow that was refused. It carries the closed
// reason, for the audit of the caller.
type RefusedError struct{ Reason Refusal }

func (e *RefusedError) Error() string { return "freshauth: the flow was refused: " + string(e.Reason) }

// Is makes errors.Is(err, ErrRefused) true for every refusal.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

// ErrRefused matches every *RefusedError.
var ErrRefused = errors.New("freshauth: the flow was refused")

// Status is the state of a row.
type Status string

// The states of a row.
const (
	StatusPending       Status = "pending"
	StatusAuthenticated Status = "authenticated"
	StatusRefused       Status = "refused"
	StatusConsumed      Status = "consumed"
)

// Row is one flow as the store keeps it.
type Row struct {
	ID              objectids.ObjectID
	UserID          objectids.UserID
	RequestID       string
	Method          Method
	ReturnTo        string
	Status          Status
	Refusal         Refusal
	SAMLRequestID   string
	StartedAt       time.Time
	ExpiresAt       time.Time
	AuthenticatedAt time.Time
	CompletedAt     time.Time
}

// Store is the persistence of the flows. Every method that changes a row is
// one conditional statement and answers whether it changed one.
type Store interface {
	Insert(ctx context.Context, row Row, now time.Time) error
	Get(ctx context.Context, id objectids.ObjectID) (Row, error)
	// BindSAMLRequest records the ID of the SAML authentication request of a
	// pending SAML flow, once.
	BindSAMLRequest(ctx context.Context, id objectids.ObjectID, samlRequestID string, now time.Time) (bool, error)
	// Complete moves a pending flow to authenticated when ALL of the
	// conditions hold in the one statement: the method, the person, the
	// request of SAML, the time to sign in, and the authentication instant
	// within the skew of the start and of now.
	Complete(ctx context.Context, params CompleteParams) (bool, error)
	// Refuse closes a pending flow.
	Refuse(ctx context.Context, id objectids.ObjectID, reason Refusal, now time.Time) (bool, error)
	// Consume moves an authenticated flow of this person and request to
	// consumed, inside the time of the result, and answers the row.
	Consume(ctx context.Context, params ConsumeParams) (Row, bool, error)
	// Prune removes the flows that ended before the given time.
	Prune(ctx context.Context, before time.Time) error
}

// CompleteParams are the conditions of Store.Complete.
type CompleteParams struct {
	ID            objectids.ObjectID
	Method        Method
	UserID        objectids.UserID
	SAMLRequestID string
	At            time.Time
	Now           time.Time
}

// ConsumeParams are the conditions of Store.Consume.
type ConsumeParams struct {
	ID        objectids.ObjectID
	UserID    objectids.UserID
	RequestID string
	Now       time.Time
}

// Service is the primitive. Its zero value is not usable; build it with New.
type Service struct {
	store Store
	now   func() time.Time
	// offered says whether a method can be offered now. Nil: none.
	offered func(ctx context.Context, method Method) bool
	// formRefused answers whether break_glass.refuse_form_admin applies. Nil
	// is "does not apply".
	formRefused func(ctx context.Context) (bool, error)
}

// Option configures a Service.
type Option func(*Service)

// WithClock replaces the clock. For tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithOffered says which methods the deployment can offer: a method whose
// sign-in route is mounted and whose provider is usable. Without it no method
// is offered, so a deployment that did not compose a plane refuses clearly.
func WithOffered(offered func(ctx context.Context, method Method) bool) Option {
	return func(s *Service) { s.offered = offered }
}

// WithFormRefusal says whether break_glass.refuse_form_admin applies now
// (adminaccess.FormAdministrationRefused). It is asked when a Form flow
// begins and again when the password is verified.
func WithFormRefusal(refused func(ctx context.Context) (bool, error)) Option {
	return func(s *Service) { s.formRefused = refused }
}

// New builds the service over a store.
func New(store Store, options ...Option) (*Service, error) {
	if store == nil {
		return nil, errors.New("freshauth: a store is required")
	}
	service := &Service{store: store, now: time.Now}
	for _, option := range options {
		option(service)
	}
	return service, nil
}

// BeginInput is what a caller asks for.
type BeginInput struct {
	// UserID is the person who must sign in again.
	UserID objectids.UserID
	// RequestID binds the result to the caller's own request, for example the
	// plan; Consume must name the same text. 1 to 128 bytes of printable text.
	RequestID string
	Method    Method
	// ReturnTo is where the browser returns to: a path of Main's own origin
	// that starts with a single "/", of at most 512 bytes. The flow is added
	// to it as ReturnParam.
	ReturnTo string
}

// Flow is a started flow.
type Flow struct {
	ID        objectids.ObjectID
	Method    Method
	ExpiresAt time.Time
	// URL is the sign-in route to send the browser to. It holds only the
	// flow: the person signs in there, and nothing in it is a credential.
	URL string
}

// Begin starts a flow. It refuses a method that cannot be offered
// (ErrNotOffered) and a Form flow while break_glass.refuse_form_admin applies
// (ErrFormRefused).
func (s *Service) Begin(ctx context.Context, in BeginInput) (Flow, error) {
	if !in.UserID.Valid() || !in.Method.Valid() || !validRequestID(in.RequestID) || !ValidReturnTo(in.ReturnTo) {
		return Flow{}, ErrInvalid
	}
	if s.offered == nil || !s.offered(ctx, in.Method) {
		return Flow{}, ErrNotOffered
	}
	if in.Method == MethodForm {
		if err := s.checkFormAllowed(ctx); err != nil {
			return Flow{}, err
		}
	}
	now := s.now().UTC()
	// The rows that ended a day ago go with the next start. A failure here
	// is not a failure of the flow.
	_ = s.store.Prune(ctx, now.Add(-pruneAfter))
	row := Row{
		ID:        objectids.New[objectids.ObjectID](),
		UserID:    in.UserID,
		RequestID: in.RequestID,
		Method:    in.Method,
		ReturnTo:  in.ReturnTo,
		Status:    StatusPending,
		StartedAt: now,
		ExpiresAt: now.Add(FlowLifetime),
	}
	if err := s.store.Insert(ctx, row, now); err != nil {
		return Flow{}, fmt.Errorf("freshauth: start a flow: %w", err)
	}
	return Flow{ID: row.ID, Method: row.Method, ExpiresAt: row.ExpiresAt,
		URL: in.Method.path() + "?" + FlowParam + "=" + row.ID.String()}, nil
}

func (s *Service) checkFormAllowed(ctx context.Context) error {
	if s.formRefused == nil {
		return nil
	}
	refused, err := s.formRefused(ctx)
	if err != nil {
		// Not knowing is not permission.
		return fmt.Errorf("freshauth: read whether Form administration is refused: %w", err)
	}
	if refused {
		return ErrFormRefused
	}
	return nil
}

// Pending is an open flow, as a sign-in route reads it.
type Pending struct {
	ID        objectids.ObjectID
	UserID    objectids.UserID
	Method    Method
	ReturnTo  string
	StartedAt time.Time
	// SAMLRequestID is the request a SAML response must answer; empty until
	// the sign-in route bound it.
	SAMLRequestID string
}

// Open reads a flow that a sign-in route is about to serve: still pending,
// within its time, of this method, and (for Form) allowed. A flow that is
// anything else is ErrFlowUnknown or ErrFlowExpired.
func (s *Service) Open(ctx context.Context, id objectids.ObjectID, method Method) (Pending, error) {
	row, err := s.store.Get(ctx, id)
	if err != nil {
		return Pending{}, err
	}
	if row.Method != method || row.Status != StatusPending {
		return Pending{}, ErrFlowUnknown
	}
	if !s.now().Before(row.ExpiresAt) {
		return Pending{}, ErrFlowExpired
	}
	if method == MethodForm {
		if err := s.checkFormAllowed(ctx); err != nil {
			return Pending{}, err
		}
	}
	return Pending{ID: row.ID, UserID: row.UserID, Method: row.Method, ReturnTo: row.ReturnTo,
		StartedAt: row.StartedAt, SAMLRequestID: row.SAMLRequestID}, nil
}

// BindSAMLRequest records the ID of the SAML authentication request that the
// browser is sent with. The response is accepted only if it answers it.
func (s *Service) BindSAMLRequest(ctx context.Context, id objectids.ObjectID, samlRequestID string) error {
	if samlRequestID == "" || len(samlRequestID) > 256 || strings.ContainsAny(samlRequestID, ":| ") {
		return ErrInvalid
	}
	bound, err := s.store.BindSAMLRequest(ctx, id, samlRequestID, s.now().UTC())
	if err != nil {
		return fmt.Errorf("freshauth: bind the SAML request: %w", err)
	}
	if !bound {
		return ErrFlowUnknown
	}
	return nil
}

// CompleteInput is what a sign-in route knows after it verified the answer.
type CompleteInput struct {
	ID     objectids.ObjectID
	Method Method
	// UserID is the person the VERIFIED answer names.
	UserID objectids.UserID
	// SAMLRequestID is the request a SAML response answers (InResponseTo).
	SAMLRequestID string
	// At is the authentication instant the provider stated, as verified. The
	// zero time is a missing one. For a password it is the time of the entry.
	At time.Time
}

// Complete records the sign-in. A refusal closes the flow: another person
// (ErrWrongPerson), an instant outside the rule (ErrNotRecent), a response of
// another request (ErrUnbound). A flow that is not open is ErrFlowUnknown or
// ErrFlowExpired.
func (s *Service) Complete(ctx context.Context, in CompleteInput) error {
	if !in.UserID.Valid() || !in.Method.Valid() {
		return ErrInvalid
	}
	now := s.now().UTC()
	done, err := s.store.Complete(ctx, CompleteParams{
		ID: in.ID, Method: in.Method, UserID: in.UserID, SAMLRequestID: in.SAMLRequestID, At: in.At.UTC(), Now: now,
	})
	if err != nil {
		return fmt.Errorf("freshauth: record the sign-in: %w", err)
	}
	if done {
		return nil
	}
	// Not recorded: say why, and close a flow that is still open. The
	// decision above was the store's; this only names it.
	row, err := s.store.Get(ctx, in.ID)
	if err != nil {
		return err
	}
	if row.Status != StatusPending || row.Method != in.Method {
		return ErrFlowUnknown
	}
	if !now.Before(row.ExpiresAt) {
		return ErrFlowExpired
	}
	reason, failure := refusalOf(row, in)
	if _, err := s.store.Refuse(ctx, in.ID, reason, now); err != nil {
		return fmt.Errorf("freshauth: close a refused flow: %w", err)
	}
	return failure
}

// refusalOf names why a pending, open flow did not take the sign-in.
func refusalOf(row Row, in CompleteInput) (Refusal, error) {
	switch {
	case row.UserID != in.UserID:
		return RefusedOtherPerson, ErrWrongPerson
	case row.Method == MethodSAML && (in.SAMLRequestID == "" || row.SAMLRequestID != in.SAMLRequestID):
		return RefusedUnbound, ErrUnbound
	default:
		return RefusedNotRecent, ErrNotRecent
	}
}

// Refuse closes a pending flow whose sign-in failed at the provider. The
// browser is sent back; the caller sees the refusal at Consume.
func (s *Service) Refuse(ctx context.Context, id objectids.ObjectID, reason Refusal) error {
	if _, err := s.store.Refuse(ctx, id, reason, s.now().UTC()); err != nil {
		return fmt.Errorf("freshauth: close a refused flow: %w", err)
	}
	return nil
}

// ConsumeInput names the flow and what it is bound to.
type ConsumeInput struct {
	ID        objectids.ObjectID
	UserID    objectids.UserID
	RequestID string
}

// Result is the proof that the person signed in again.
type Result struct {
	ID     objectids.ObjectID
	UserID objectids.UserID
	// RequestID is the request the result is bound to.
	RequestID string
	Method    Method
	// AuthenticatedAt is the authentication instant: when the person last
	// authenticated, as the provider stated it, never later than the time it
	// was recorded.
	AuthenticatedAt time.Time
}

// Consume reads the result once. It answers only for the person and the
// request the flow was started for, within ResultLifetime of the sign-in.
// A second call, another person, another request, a flow that is not
// completed, one that was refused (*RefusedError) or one that ran out are
// errors; none of them reveals more than that.
func (s *Service) Consume(ctx context.Context, in ConsumeInput) (Result, error) {
	if !in.ID.Valid() || !in.UserID.Valid() || !validRequestID(in.RequestID) {
		return Result{}, ErrInvalid
	}
	now := s.now().UTC()
	row, taken, err := s.store.Consume(ctx, ConsumeParams{ID: in.ID, UserID: in.UserID, RequestID: in.RequestID, Now: now})
	if err != nil {
		return Result{}, fmt.Errorf("freshauth: consume the result: %w", err)
	}
	if taken {
		return Result{ID: row.ID, UserID: row.UserID, RequestID: row.RequestID, Method: row.Method,
			AuthenticatedAt: row.AuthenticatedAt}, nil
	}
	current, err := s.store.Get(ctx, in.ID)
	if err != nil {
		return Result{}, err
	}
	// Another person or another request learns nothing of the flow.
	if current.UserID != in.UserID || current.RequestID != in.RequestID {
		return Result{}, ErrFlowUnknown
	}
	switch current.Status {
	case StatusConsumed:
		return Result{}, ErrConsumed
	case StatusRefused:
		return Result{}, &RefusedError{Reason: current.Refusal}
	case StatusAuthenticated:
		return Result{}, ErrFlowExpired
	default:
		if !now.Before(current.ExpiresAt) {
			return Result{}, ErrFlowExpired
		}
		return Result{}, ErrNotCompleted
	}
}

// validRequestID accepts 1 to 128 bytes of printable ASCII.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidReturnTo accepts a path on Main's own origin: it starts with one "/",
// is not protocol-relative or a backslash form, holds no control character,
// no fragment, and is at most 512 bytes.
func ValidReturnTo(path string) bool {
	if path == "" || len(path) > maxReturnToBytes || path[0] != '/' {
		return false
	}
	if len(path) > 1 && (path[1] == '/' || path[1] == '\\') {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x21 || path[i] == 0x7f || path[i] == '\\' || path[i] == '#' {
			return false
		}
	}
	return true
}

// ReturnURL is the address the browser returns to: the return path with the
// flow added as ReturnParam.
func ReturnURL(returnTo string, id objectids.ObjectID) string {
	separator := "?"
	if strings.Contains(returnTo, "?") {
		separator = "&"
	}
	return returnTo + separator + ReturnParam + "=" + id.String()
}

// Now is the time of the service's clock, for a route that states the
// authentication instant itself (a password entry).
func (s *Service) Now() time.Time { return s.now().UTC() }
