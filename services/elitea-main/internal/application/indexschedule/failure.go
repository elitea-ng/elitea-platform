package indexschedule

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"time"
)

const MaxScheduleFailureEffectIDBytes = 200

var ErrInvalidScheduleFailure = errors.New("invalid index schedule failure")

type FailureEffect struct {
	EffectID    string
	ProjectID   objectids.ProjectID
	UserID      objectids.UserID
	ToolkitID   objectids.ToolkitID
	IndexMetaID string
	SafeReason  string
	OccurredAt  time.Time
}

func (effect FailureEffect) Validate() error {
	if effect.EffectID == "" ||
		len(effect.EffectID) > MaxScheduleFailureEffectIDBytes ||
		strings.ContainsAny(effect.EffectID, "\x00\r\n") ||
		!effect.ProjectID.Valid() ||
		!effect.UserID.Valid() ||
		!effect.ToolkitID.Valid() ||
		!validIndexMetaID(effect.IndexMetaID) ||
		!validSafeReason(effect.SafeReason) ||
		effect.OccurredAt.IsZero() {
		return ErrInvalidScheduleFailure
	}
	return nil
}
