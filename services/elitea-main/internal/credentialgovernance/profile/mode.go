package profile

// The runtime mode of credential governance (ADR-0039 Amendment 2).
//
// The flag (config.go) is the ceiling: it decides whether the deployment is
// governed at all. Under it, a stored mode decides how NEW admissions are
// decided: Off (the legacy credential path), Audit only (the legacy path plus
// recorded would-deny events) or Enforce (today's governed profile, byte for
// byte). The mode is read from the database only while the flag is on, and it
// can never turn governance on.
//
// Fail closed: a missing row, an unreadable row, an unknown value and a
// failed read are Enforce, with the revision this process booted with.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Mode is how new admissions of a governed deployment are decided.
type Mode string

const (
	// ModeOff runs new admissions on the legacy credential path. The governed
	// machinery stays composed.
	ModeOff Mode = "off"
	// ModeAudit runs new admissions on the legacy path and records what
	// Enforce would refuse.
	ModeAudit Mode = "audit"
	// ModeEnforce is today's governed profile.
	ModeEnforce Mode = "enforce"
)

// ParseMode reads a stored or configured mode. An unknown value is an error:
// the caller reads it as Enforce.
func ParseMode(value string) (Mode, error) {
	switch mode := Mode(value); mode {
	case ModeOff, ModeAudit, ModeEnforce:
		return mode, nil
	}
	return "", fmt.Errorf("unknown credential governance mode %q", value)
}

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool {
	_, err := ParseMode(string(m))
	return err == nil
}

// Strictness orders the modes: a higher value refuses more.
func (m Mode) strictness() int {
	switch m {
	case ModeOff:
		return 0
	case ModeAudit:
		return 1
	}
	return 2
}

// Weaker reports whether moving from m to target lowers enforcement.
func (m Mode) Weaker(target Mode) bool { return target.strictness() < m.strictness() }

// ModeState is the stored row of elitea_runtime.credential_governance_state.
type ModeState struct {
	Mode             Mode
	PolicyRevisionID string
	// Version is the epoch of the row: it rises by one with every change.
	Version        int64
	LastChangeID   string
	BootGeneration int64
}

// ModeSource reads the stored state. ErrNoModeState is the answer for a
// database with no row.
type ModeSource interface {
	ReadModeState(ctx context.Context) (ModeState, error)
}

// ErrNoModeState is a state read that found no row.
var ErrNoModeState = errors.New("credential governance mode state is not stored")

// ModeReader answers the effective mode of a new admission. An
// implementation never fails: what it cannot read is Enforce.
type ModeReader interface {
	// Mode is the effective mode.
	Mode(ctx context.Context) Mode
}

// Resolution is the mode and revision ONE admission runs under. It is
// resolved once, at the start of the admission, and carried through the
// freeze, the pin and the security context, so a change of the stored mode
// between two of those steps cannot produce a mixed admission.
type Resolution struct {
	// Mode is the effective mode of this admission.
	Mode Mode
	// RevisionID is this replica's boot revision, never the stored row's: a
	// revision change applies at restart only (A2.6).
	RevisionID string
	// GovernedContinuation is true when a governed predecessor of the same
	// continuation scope forced Enforce, in every mode.
	GovernedContinuation bool
}

// Enforcing reports whether the admission is decided as the governed profile.
func (r Resolution) Enforcing() bool { return r.Mode == ModeEnforce }

type resolutionKey struct{}

// WithResolution carries the admission's resolution down to the repository
// that writes the pin.
func WithResolution(ctx context.Context, resolution Resolution) context.Context {
	return context.WithValue(ctx, resolutionKey{}, resolution)
}

// ResolutionFrom reads the resolution an admission carries.
func ResolutionFrom(ctx context.Context) (Resolution, bool) {
	resolution, ok := ctx.Value(resolutionKey{}).(Resolution)
	return resolution, ok && resolution.Mode.Valid()
}

// WithModeReader returns the admission with its mode reader. The flag stays
// the ceiling: a reader on a flag-off admission is never called.
func (a Admission) WithModeReader(reader ModeReader) Admission {
	a.modes = reader
	return a
}

// Mode is the effective mode of a new admission. With the flag off no mode
// exists and nothing is read: the answer is ModeOff, and Resolve reports the
// flag. With the flag on and no reader, or a reader that cannot answer, it is
// Enforce.
func (a Admission) Mode(ctx context.Context) Mode {
	if !a.Governed() {
		return ModeOff
	}
	if a.modes == nil {
		return ModeEnforce
	}
	mode := a.modes.Mode(ctx)
	if !mode.Valid() {
		return ModeEnforce
	}
	return mode
}

// Resolve answers the resolution of a new admission with no governed
// predecessor. With the flag off it reads nothing.
func (a Admission) Resolve(ctx context.Context) Resolution {
	return Resolution{Mode: a.Mode(ctx), RevisionID: a.revisionID}
}

// ResolveContinuation is the resolution of an admission that continues a
// governed run: Enforce in every mode, under the boot revision (the pin
// copies the predecessor's own revision).
func (a Admission) ResolveContinuation() Resolution {
	return Resolution{Mode: ModeEnforce, RevisionID: a.revisionID, GovernedContinuation: true}
}

// Effective is the admission a pin is written under. With the flag off, or
// in Enforce, it is a unchanged. In Off and Audit only it is the legacy
// admission with the continuation guard set: a fresh run gets no pin, and a
// continuation of a governed run still copies its predecessor's pin and
// never downgrades.
//
// The resolution the admission carried in ctx wins over a fresh read, so one
// admission is judged by one mode.
func (a Admission) Effective(ctx context.Context) Admission {
	if !a.Governed() {
		return a
	}
	resolution, ok := ResolutionFrom(ctx)
	if !ok {
		resolution = a.Resolve(ctx)
	}
	if resolution.Enforcing() {
		return a
	}
	return LegacyAdmission(true)
}

// DefaultModeTTL is how long a replica keeps the stored mode before it reads
// it again. The invalidation message refreshes it at once.
const DefaultModeTTL = 5 * time.Second

// CachedModeReader reads the stored mode through a per-replica cache with a
// short TTL. A change applies on every replica within about the TTL, and at
// once on a replica that receives the invalidation message.
type CachedModeReader struct {
	source ModeSource
	ttl    time.Duration
	now    func() time.Time
	// onFault is told of a read that failed (never of a missing row).
	onFault func(error)

	mu      sync.Mutex
	mode    Mode
	readAt  time.Time
	hasRead bool
	// generation counts invalidations: a read that started before one is not
	// stored.
	generation uint64
}

// NewCachedModeReader builds the reader. ttl <= 0 is DefaultModeTTL.
func NewCachedModeReader(source ModeSource, ttl time.Duration, now func() time.Time, onFault func(error)) (*CachedModeReader, error) {
	if source == nil {
		return nil, errors.New("credential governance mode source is required")
	}
	if ttl <= 0 {
		ttl = DefaultModeTTL
	}
	if now == nil {
		now = time.Now
	}
	return &CachedModeReader{source: source, ttl: ttl, now: now, onFault: onFault}, nil
}

// Mode implements ModeReader. It is Enforce for a missing row, an unreadable
// row, an unknown value and a failed read.
func (r *CachedModeReader) Mode(ctx context.Context) Mode {
	if r == nil {
		return ModeEnforce
	}
	r.mu.Lock()
	if r.hasRead && r.now().Sub(r.readAt) < r.ttl {
		mode := r.mode
		r.mu.Unlock()
		return mode
	}
	generation := r.generation
	r.mu.Unlock()

	mode, cacheable := r.read(ctx)

	r.mu.Lock()
	defer r.mu.Unlock()
	// A failed read is not kept: the next admission reads again, and until it
	// succeeds every admission is Enforce.
	if cacheable && generation == r.generation {
		r.mode, r.readAt, r.hasRead = mode, r.now(), true
	}
	return mode
}

// modeReadTimeout bounds one read. The read does not follow the caller's
// cancellation: a client that aborts its request must not make the read fail
// and raise a false "unreadable" warning.
const modeReadTimeout = 3 * time.Second

func (r *CachedModeReader) read(ctx context.Context) (Mode, bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modeReadTimeout)
	defer cancel()
	state, err := r.source.ReadModeState(ctx)
	switch {
	case errors.Is(err, ErrNoModeState):
		return ModeEnforce, true
	case err != nil:
		if r.onFault != nil {
			r.onFault(err)
		}
		return ModeEnforce, false
	}
	mode, err := ParseMode(string(state.Mode))
	if err != nil {
		if r.onFault != nil {
			r.onFault(err)
		}
		return ModeEnforce, false
	}
	return mode, true
}

// Invalidate drops the cached mode: the next admission reads it again.
func (r *CachedModeReader) Invalidate() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.hasRead = false
	r.generation++
	r.mu.Unlock()
}

var _ ModeReader = (*CachedModeReader)(nil)
