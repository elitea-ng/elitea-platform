package runtimecomposition

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// Every fact of a settled chain run reaches the hook.
func TestSettleViewCarriesEveryFact(t *testing.T) {
	got := settleViewOf(repos.ChainSettleView{
		Latest: true, OutputLimitReached: true, OutputLimitSequence: 3, StepLimitReached: true, Paused: true,
		IsError: true, Cancelled: true, ConditionWait: true, ParticipantID: objectids.ParticipantIDFromTestNumber(9),
	})
	if !got.Latest || !got.OutputLimitReached || got.OutputLimitSequence != 3 || !got.StepLimitReached || !got.Paused ||
		!got.IsError || !got.Cancelled || !got.ConditionWait || got.ParticipantID != objectids.ParticipantIDFromTestNumber(9) {
		t.Fatalf("view = %+v", got)
	}
}
