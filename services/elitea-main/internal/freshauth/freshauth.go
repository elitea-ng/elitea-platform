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
//   - the flow belongs to the browser session that began it: its digest is
//     recorded at Begin, and the sign-in route, the completion and Consume
//     each name the session they come from;
//   - the person who signs in is the person the flow was started for, and is
//     still a person who can sign in when the flow begins and when it is
//     consumed;
//   - the authentication instant is not earlier than the start of the flow
//     less RequestSkew, and not later than now plus RequestSkew;
//   - a flow is open for FlowLifetime, and its result for ResultLifetime;
//   - a refused flow stays refused;
//   - a person has a bounded number of open flows, and a password flow a
//     bounded number of entries.
package freshauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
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
	// PruneAfter is how long a row stays after its end before the clean-up
	// routine removes it.
	PruneAfter = 24 * time.Hour
	// MaxOpenFlows is how many flows a person can have open at once.
	MaxOpenFlows = 5
	// MaxPasswordAttempts is how many password entries one Form flow takes,
	// on top of the limiter of the ordinary sign-in.
	MaxPasswordAttempts = 5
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
	// RefusedAttempts: the password was entered the allowed number of times.
	RefusedAttempts Refusal = "too_many_attempts"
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
	// ErrWrongSession: the request does not come from the browser session
	// that began the flow. The flow stays as it was.
	ErrWrongSession = errors.New("freshauth: the request is not from the session that began the flow")
	// ErrPersonUnavailable: the person is suspended, is the reserved
	// emergency account, or no longer exists.
	ErrPersonUnavailable = errors.New("freshauth: the person cannot sign in")
	// ErrTooManyFlows: the person has too many open flows.
	ErrTooManyFlows = errors.New("freshauth: too many open flows for this person")
	// ErrTooManyAttempts: the flow took all the password entries it allows;
	// it is closed.
	ErrTooManyAttempts = errors.New("freshauth: too many password entries for this flow")
)

// sessionDigestDomain separates the digest of a session from any other hash of
// the same value.
const sessionDigestDomain = "elitea fresh sign-in browser session v1\x00"

// SessionDigest is the identity of a browser session as the primitive keeps
// it: the SHA-256 digest of the session cookie value the browser sent, in
// lower-case hexadecimal. The cookie value itself is never stored. An empty
// value (no session) has no digest: the empty string.
func SessionDigest(cookieValue string) string {
	if cookieValue == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(sessionDigestDomain + cookieValue))
	return hex.EncodeToString(sum[:])
}

// PresentedSessions are the sessions a browser presents: the digest of each
// of the named cookies that the request carries exactly once with a value.
// The sign-in routes pass the result to Open.
func PresentedSessions(r *http.Request, cookieNames ...string) []string {
	var presented []string
	for _, name := range cookieNames {
		cookies := r.CookiesNamed(name)
		if len(cookies) != 1 {
			continue
		}
		if digest := SessionDigest(cookies[0].Value); digest != "" {
			presented = append(presented, digest)
		}
	}
	return presented
}

// validSessionDigest accepts what SessionDigest answers for a value.
func validSessionDigest(digest string) bool {
	if len(digest) != 2*sha256.Size {
		return false
	}
	for i := 0; i < len(digest); i++ {
		if (digest[i] < '0' || digest[i] > '9') && (digest[i] < 'a' || digest[i] > 'f') {
			return false
		}
	}
	return true
}

// sessionPresented reports whether the digest is one of those the browser
// presented, comparing in constant time.
func sessionPresented(digest string, presented []string) bool {
	found := 0
	for _, candidate := range presented {
		found |= subtle.ConstantTimeCompare([]byte(digest), []byte(candidate))
	}
	return found == 1
}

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
	SessionDigest   string
	Attempts        int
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
	// Insert writes a new pending flow, unless the person has maxOpen flows
	// open already (the answer is then false), in one statement.
	Insert(ctx context.Context, row Row, now time.Time, maxOpen int) (bool, error)
	Get(ctx context.Context, id objectids.ObjectID) (Row, error)
	// BindSAMLRequest records the ID of the SAML authentication request of a
	// pending SAML flow. A later request replaces an earlier one: the
	// response must answer the latest.
	BindSAMLRequest(ctx context.Context, id objectids.ObjectID, samlRequestID string, now time.Time) (bool, error)
	// CountAttempt takes one password entry of a pending Form flow, unless it
	// took max already (false), in one statement.
	CountAttempt(ctx context.Context, id objectids.ObjectID, now time.Time, max int) (bool, error)
	// Complete moves a pending flow to authenticated when ALL of the
	// conditions hold in the one statement: the method, the person, the
	// session, the request of SAML, the time to sign in, and the authentication instant
	// within the skew of the start and of now.
	Complete(ctx context.Context, params CompleteParams) (bool, error)
	// Refuse closes a pending flow.
	Refuse(ctx context.Context, id objectids.ObjectID, reason Refusal, now time.Time) (bool, error)
	// Consume moves an authenticated flow of this person and request to
	// consumed, inside the time of the result, and answers the row.
	Consume(ctx context.Context, params ConsumeParams) (Row, bool, error)
	// Prune removes up to limit flows that ended before the given time and
	// answers how many it removed.
	Prune(ctx context.Context, before time.Time, limit int) (int, error)
}

// CompleteParams are the conditions of Store.Complete.
type CompleteParams struct {
	ID            objectids.ObjectID
	Method        Method
	UserID        objectids.UserID
	SessionDigest string
	SAMLRequestID string
	At            time.Time
	Now           time.Time
}

// ConsumeParams are the conditions of Store.Consume.
type ConsumeParams struct {
	ID            objectids.ObjectID
	UserID        objectids.UserID
	RequestID     string
	SessionDigest string
	Now           time.Time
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
	// person answers whether a person can sign in now. Nil: every person.
	person func(ctx context.Context, user objectids.UserID) (bool, error)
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

// WithPerson says whether a person can sign in now: the account exists, is
// not suspended and is not the reserved emergency account. It is asked when a
// flow begins and again when its result is consumed.
func WithPerson(person func(ctx context.Context, user objectids.UserID) (bool, error)) Option {
	return func(s *Service) { s.person = person }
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
	// SessionDigest is SessionDigest(value) of the session cookie of the
	// browser that asks, which must be signed in as UserID. The flow is
	// served only to that session.
	SessionDigest string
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
// (ErrNotOffered), a Form flow while break_glass.refuse_form_admin applies
// (ErrFormRefused), a person who cannot sign in (ErrPersonUnavailable) and a
// person with MaxOpenFlows open flows (ErrTooManyFlows).
func (s *Service) Begin(ctx context.Context, in BeginInput) (Flow, error) {
	if !in.UserID.Valid() || !in.Method.Valid() || !validRequestID(in.RequestID) || !ValidReturnTo(in.ReturnTo) ||
		!validSessionDigest(in.SessionDigest) {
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
	if err := s.checkPerson(ctx, in.UserID); err != nil {
		return Flow{}, err
	}
	now := s.now().UTC()
	row := Row{
		ID:            objectids.New[objectids.ObjectID](),
		UserID:        in.UserID,
		RequestID:     in.RequestID,
		SessionDigest: in.SessionDigest,
		Method:        in.Method,
		ReturnTo:      in.ReturnTo,
		Status:        StatusPending,
		StartedAt:     now,
		ExpiresAt:     now.Add(FlowLifetime),
	}
	inserted, err := s.store.Insert(ctx, row, now, MaxOpenFlows)
	if err != nil {
		return Flow{}, fmt.Errorf("freshauth: start a flow: %w", err)
	}
	if !inserted {
		return Flow{}, ErrTooManyFlows
	}
	return Flow{ID: row.ID, Method: row.Method, ExpiresAt: row.ExpiresAt,
		URL: in.Method.path() + "?" + FlowParam + "=" + row.ID.String()}, nil
}

// checkPerson refuses a person who cannot sign in now. Not knowing is not
// permission.
func (s *Service) checkPerson(ctx context.Context, user objectids.UserID) error {
	if s.person == nil {
		return nil
	}
	ok, err := s.person(ctx, user)
	if err != nil {
		return fmt.Errorf("freshauth: read whether the person can sign in: %w", err)
	}
	if !ok {
		return ErrPersonUnavailable
	}
	return nil
}

// Housekeep removes the flows that ended PruneAfter ago, in batches, and
// answers how many it removed. It is the clean-up routine's whole work.
func (s *Service) Housekeep(ctx context.Context) (int, error) {
	const batch = 200
	total := 0
	for range 50 {
		removed, err := s.store.Prune(ctx, s.now().UTC().Add(-PruneAfter), batch)
		total += removed
		if err != nil {
			return total, fmt.Errorf("freshauth: remove old flows: %w", err)
		}
		if removed < batch {
			break
		}
	}
	return total, nil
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
	// SessionDigest is the digest of the session that was presented and
	// matched the flow's: what the route hands back to Complete.
	SessionDigest string
	// SAMLRequestID is the request a SAML response must answer; empty until
	// the sign-in route bound it.
	SAMLRequestID string
}

// Open reads a flow that a sign-in route is about to serve: still pending,
// within its time, of this method, from one of the sessions the browser
// presented (digests of its session cookies; none is ErrWrongSession), and
// (for Form) allowed. A flow that is anything else is ErrFlowUnknown or
// ErrFlowExpired.
func (s *Service) Open(ctx context.Context, id objectids.ObjectID, method Method, presented []string) (Pending, error) {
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
	if !sessionPresented(row.SessionDigest, presented) {
		return Pending{}, ErrWrongSession
	}
	if method == MethodForm {
		if err := s.checkFormAllowed(ctx); err != nil {
			return Pending{}, err
		}
	}
	return Pending{ID: row.ID, UserID: row.UserID, Method: row.Method, ReturnTo: row.ReturnTo,
		StartedAt: row.StartedAt, SessionDigest: row.SessionDigest, SAMLRequestID: row.SAMLRequestID}, nil
}

// CountAttempt takes one password entry of a Form flow, before the password
// is verified. The entry after the last allowed one closes the flow
// (RefusedAttempts) and is ErrTooManyAttempts.
func (s *Service) CountAttempt(ctx context.Context, id objectids.ObjectID) error {
	now := s.now().UTC()
	taken, err := s.store.CountAttempt(ctx, id, now, MaxPasswordAttempts)
	if err != nil {
		return fmt.Errorf("freshauth: count a password entry: %w", err)
	}
	if taken {
		return nil
	}
	row, err := s.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.Status != StatusPending || row.Method != MethodForm {
		return ErrFlowUnknown
	}
	if !now.Before(row.ExpiresAt) {
		return ErrFlowExpired
	}
	if _, err := s.store.Refuse(ctx, id, RefusedAttempts, now); err != nil {
		return fmt.Errorf("freshauth: close a flow of too many entries: %w", err)
	}
	return ErrTooManyAttempts
}

// BindSAMLRequest records the ID of the SAML authentication request that the
// browser is sent with. The response is accepted only if it answers it. A
// flow that is still pending takes a later request in place of an earlier one
// (a reload of the sign-in route): the latest wins.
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
	// SessionDigest is Pending.SessionDigest of the flow, read by Open in this
	// request.
	SessionDigest string
	// SAMLRequestID is the request a SAML response answers (InResponseTo).
	SAMLRequestID string
	// At is the authentication instant the provider stated, as verified. The
	// zero time is a missing one. For a password it is the time of the entry.
	At time.Time
}

// Complete records the sign-in. A refusal closes the flow: another person
// (ErrWrongPerson), an instant outside the rule (ErrNotRecent), a response of
// another request (ErrUnbound). A request from another session than the one
// that began the flow is ErrWrongSession and changes nothing. A flow that is
// not open is ErrFlowUnknown or ErrFlowExpired.
func (s *Service) Complete(ctx context.Context, in CompleteInput) error {
	if !in.UserID.Valid() || !in.Method.Valid() || !validSessionDigest(in.SessionDigest) {
		return ErrInvalid
	}
	now := s.now().UTC()
	// An instant a provider could not have meant (zero, years away from now)
	// goes to the store as no instant: refused as not recent, and never as a
	// value the database cannot hold.
	at := in.At.UTC()
	if at.Before(now.Add(-maxInstantAge)) || at.After(now.Add(maxInstantAhead)) {
		at = time.Time{}
	}
	done, err := s.store.Complete(ctx, CompleteParams{
		ID: in.ID, Method: in.Method, UserID: in.UserID, SessionDigest: in.SessionDigest,
		SAMLRequestID: in.SAMLRequestID, At: at, Now: now,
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
	// Another session changes nothing: a request that is not the person's
	// browser must not be able to end the flow.
	if row.SessionDigest != in.SessionDigest {
		return ErrWrongSession
	}
	reason, failure := refusalOf(row, in)
	if _, err := s.store.Refuse(ctx, in.ID, reason, now); err != nil {
		return fmt.Errorf("freshauth: close a refused flow: %w", err)
	}
	return failure
}

// The window of an authentication instant the primitive passes to the store:
// older than a year or more than a day ahead is not an instant a sign-in
// produces.
const (
	maxInstantAge   = 366 * 24 * time.Hour
	maxInstantAhead = 24 * time.Hour
)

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
	// SessionDigest is SessionDigest of the session cookie of the browser
	// that asks. Only the session that began the flow can consume it.
	SessionDigest string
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
// request the flow was started for, from the session that began it, within
// ResultLifetime of the sign-in, and while the person can still sign in
// (ErrPersonUnavailable). A second call, another person, another request,
// another session, a flow that is not completed, one that was refused (*RefusedError) or one that ran out are
// errors; none of them reveals more than that.
func (s *Service) Consume(ctx context.Context, in ConsumeInput) (Result, error) {
	if !in.ID.Valid() || !in.UserID.Valid() || !validRequestID(in.RequestID) || !validSessionDigest(in.SessionDigest) {
		return Result{}, ErrInvalid
	}
	if err := s.checkPerson(ctx, in.UserID); err != nil {
		return Result{}, err
	}
	now := s.now().UTC()
	row, taken, err := s.store.Consume(ctx, ConsumeParams{
		ID: in.ID, UserID: in.UserID, RequestID: in.RequestID, SessionDigest: in.SessionDigest, Now: now})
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
	// Another person, another request or another session learns nothing of
	// the flow.
	if current.UserID != in.UserID || current.RequestID != in.RequestID || current.SessionDigest != in.SessionDigest {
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
// is not protocol-relative or a backslash form (also encoded), holds no
// control character, no fragment, and is at most 512 bytes.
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
	// An encoded backslash is a backslash to a browser that decodes it.
	return !strings.Contains(strings.ToLower(path), "%5c")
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
