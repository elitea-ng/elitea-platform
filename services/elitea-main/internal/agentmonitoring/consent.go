package agentmonitoring

import (
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Refusal is the error of a read that did not happen, or that found too little.
// Code is the reason code of the registry (monitoring.*).
type Refusal struct{ Code faults.Code }

func (r *Refusal) Error() string { return "agent monitoring: " + string(r.Code) }

// Is makes two refusals with the same code equal for errors.Is.
func (r *Refusal) Is(target error) bool {
	other, ok := target.(*Refusal)
	return ok && other.Code == r.Code
}

// RefusalCode returns the code of a refusal in err's chain, and false when
// there is none.
func RefusalCode(err error) (faults.Code, bool) {
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return refusal.Code, true
	}
	return "", false
}

// Consent is the state of the consent of one project (ADR-0040 A1.2), as the
// caller read it from the platform setting and the consent record, at the time
// of the read. The zero value grants nothing: no consent means no read.
type Consent struct {
	// PlatformEnabled is the platform switch chat_history_enabled.
	PlatformEnabled bool
	// PlatformEnabledSince is when the switch was last turned on.
	PlatformEnabledSince time.Time
	// ID is the id of the newest consent row; zero for none.
	ID objectids.ObjectID
	// Granted is true when the newest row's state is granted.
	Granted bool
	// GrantedAt is when the newest row was written.
	GrantedAt time.Time
}

// check returns nil only when every condition holds. A consent counts only if
// it was granted after the platform switch was last turned on (A1.2): a switch
// that went off and on again revives nothing.
func (c Consent) check() error {
	if !c.PlatformEnabled {
		return &Refusal{Code: faults.MonitoringPlatformDisabled}
	}
	if !c.ID.Valid() || !c.Granted || c.GrantedAt.IsZero() ||
		c.PlatformEnabledSince.IsZero() || !c.GrantedAt.After(c.PlatformEnabledSince) {
		return &Refusal{Code: faults.MonitoringConsentMissing}
	}
	return nil
}
