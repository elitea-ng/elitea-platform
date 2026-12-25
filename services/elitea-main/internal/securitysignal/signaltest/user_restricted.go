package signaltest

// The security signal response producer in the no-content journey
// (ADR-0058 E5.14a #2416, E5.14b #2676): the resource.user_restricted
// signal of a throttle start, an approval escalation start and their ends.
// The free strings a change could carry (an operator's note, a rule's
// title) never reach the signal; the cause event id is the one free-form
// field, and a marker there is dropped (it is not a uuid). A change with a
// marker as its cause or end derives nothing.

import (
	"context"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "security-signal-responses", Trigger: triggerUserRestricted})
}

func triggerUserRestricted(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	changes := []securitysignal.UserRestriction{
		{ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](9101), Phase: securitysignal.RestrictionStarted, Kind: securitysignal.RestrictionThrottleUser,
			Cause: "rule", UserID: objectids.UserIDFromTestNumber(1), ProjectID: Project, CauseEventID: m.SecretText(), At: at},
		{ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](9101), Phase: securitysignal.RestrictionEnded, Kind: securitysignal.RestrictionThrottleUser,
			Cause: "rule", EndedBy: "expiry", UserID: objectids.UserIDFromTestNumber(1), ProjectID: Project, CauseEventID: m.PromptText(), At: at.Add(time.Hour)},
		{ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](9102), Phase: securitysignal.RestrictionStarted, Kind: securitysignal.RestrictionRequireApproval,
			Cause: "manual", UserID: objectids.UserIDFromTestNumber(1), ProjectID: objectids.ProjectID{}, CauseEventID: "6f1e0a2b-3c4d-4e5f-8a9b-0c1d2e3f4a5b", At: at},
	}
	var inputs []securitysignal.Input
	for _, c := range changes {
		in, ok := securitysignal.DeriveUserRestrictedSignal(c)
		if !ok {
			return nil, fmt.Errorf("the response %s %s derived no signal", c.ResponseID, c.Phase)
		}
		inputs = append(inputs, in)
	}
	for _, c := range []securitysignal.UserRestriction{
		{ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](9103), Phase: securitysignal.RestrictionStarted, Kind: securitysignal.RestrictionThrottleUser,
			Cause: m.PromptText(), UserID: objectids.UserIDFromTestNumber(1)},
		{ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](9103), Phase: securitysignal.RestrictionEnded, Kind: securitysignal.RestrictionThrottleUser,
			Cause: "manual", EndedBy: m.SecretText(), UserID: objectids.UserIDFromTestNumber(1)},
	} {
		if _, ok := securitysignal.DeriveUserRestrictedSignal(c); ok {
			return nil, fmt.Errorf("a change with a free-text cause or end derived a signal")
		}
	}
	return ingest(ctx, env, inputs)
}
