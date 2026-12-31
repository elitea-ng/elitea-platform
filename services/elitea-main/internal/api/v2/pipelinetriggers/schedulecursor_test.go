package pipelinetriggers

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func names(tenants []scheduleTenant) []string {
	out := make([]string, len(tenants))
	for i, tenant := range tenants {
		out[i] = tenant.Name
	}
	return out
}

func tenantsNamed(list ...string) []scheduleTenant {
	out := make([]scheduleTenant, len(list))
	for i, name := range list {
		out[i] = scheduleTenant{Name: name}
	}
	return out
}

// The pass starts after the cursor and wraps; a cursor at or past the end, a
// cursor that names a tenant that is gone, and no cursor are all a sane order.
func TestRotateAfterStartsAfterTheCursorAndWraps(t *testing.T) {
	all := tenantsNamed("p_1", "p_2", "p_3", "p_4")
	for cursor, want := range map[string][]string{
		"":     {"p_1", "p_2", "p_3", "p_4"},
		"p_1":  {"p_2", "p_3", "p_4", "p_1"},
		"p_2":  {"p_3", "p_4", "p_1", "p_2"},
		"p_25": {"p_3", "p_4", "p_1", "p_2"}, // a tenant that is gone
		"p_4":  {"p_1", "p_2", "p_3", "p_4"},
		"p_9":  {"p_1", "p_2", "p_3", "p_4"},
		"p_0":  {"p_1", "p_2", "p_3", "p_4"},
	} {
		got := names(rotateAfter(all, cursor))
		if len(got) != len(want) {
			t.Fatalf("cursor %q: %v", cursor, got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("cursor %q: order %v, want %v", cursor, got, want)
				break
			}
		}
	}
	if got := rotateAfter(nil, "p_1"); len(got) != 0 {
		t.Fatalf("no tenants: %v", got)
	}
}

func TestNextScheduleCursor(t *testing.T) {
	for name, tc := range map[string]struct {
		finished, stoppedIn string
		fullVisits          int
		result              TickResult
		want                string
	}{
		"every tenant visited":                 {finished: "p_9", fullVisits: 9, want: ""},
		"budget ran out between tenants":       {finished: "p_3", fullVisits: 3, result: TickResult{Truncated: true}, want: "p_3"},
		"budget ran out inside a later tenant": {finished: "p_3", stoppedIn: "p_4", fullVisits: 3, result: TickResult{Truncated: true}, want: "p_3"},
		"the first tenant alone has too many":  {finished: "p_0", stoppedIn: "p_1", fullVisits: 0, result: TickResult{Truncated: true}, want: "p_1"},
		"capacity refused in a later tenant":   {finished: "p_2", stoppedIn: "p_3", fullVisits: 2, result: TickResult{CapacityRefused: true, resumeAfter: "p_2"}, want: "p_2"},
		"capacity refused, budget ran out":     {finished: "p_5", stoppedIn: "p_6", fullVisits: 0, result: TickResult{CapacityRefused: true, Truncated: true, resumeAfter: "p_5"}, want: "p_6"},
	} {
		if got := nextScheduleCursor(tc.finished, tc.stoppedIn, tc.fullVisits, &tc.result); got != tc.want {
			t.Errorf("%s: cursor %q, want %q", name, got, tc.want)
		}
	}
}

// The retry of a stopped pass is the base spread by plus or minus 20%, and the
// error carries it for the platform scheduler's runner.
func TestRetryJitterStaysInItsRangeAndTheErrorNamesIt(t *testing.T) {
	base := 5 * time.Second
	if got := jitterRetry(base, 0); got != 4*time.Second {
		t.Errorf("lowest jitter = %s, want 4s", got)
	}
	if got := jitterRetry(base, 1); got != 6*time.Second {
		t.Errorf("highest jitter = %s, want 6s", got)
	}
	if got := jitterRetry(base, 0.5); got != 5*time.Second {
		t.Errorf("middle jitter = %s, want 5s", got)
	}
	distinct := map[time.Duration]bool{}
	for i := 0; i <= 100; i++ {
		got := jitterRetry(base, float64(i)/100)
		if got < 4*time.Second || got > 6*time.Second {
			t.Fatalf("jitter %s is outside 4s..6s", got)
		}
		distinct[got] = true
	}
	if len(distinct) < 50 {
		t.Fatalf("only %d distinct retry delays over 101 draws: no jitter", len(distinct))
	}
	if jitterRetry(base, -3) != 4*time.Second || jitterRetry(base, 9) != 6*time.Second {
		t.Fatal("a draw outside [0, 1] left the range")
	}
	err := error(&scheduleRetry{err: ErrScheduleCapacity, after: 4700 * time.Millisecond})
	var named interface{ RetryAfter() time.Duration }
	if !errors.As(err, &named) || named.RetryAfter() != 4700*time.Millisecond {
		t.Fatal("the retry error does not name its delay")
	}
	if !errors.Is(err, ErrScheduleCapacity) {
		t.Fatal("the retry error hides its cause")
	}
}

// The three checks of issue 4877 name the source as a literal, and the literal
// is the value of TriggerConversationSource: the partial indexes of tenant
// 0286 have that predicate, and a bound parameter would hide it from the
// planner in a reused plan.
func TestTheTriggerChecksNameTheSourceAsTheIndexedLiteral(t *testing.T) {
	if TriggerConversationSource != "pipeline_trigger" {
		t.Fatalf("TriggerConversationSource = %q: tenant 0286 indexes the literal 'pipeline_trigger'", TriggerConversationSource)
	}
	for name, sql := range map[string]string{
		"previousRunActive":      previousRunActiveSQL,
		"agentTriggerAdmissible": agentTriggerAdmissibleSQL,
		"webhookRunCounts":       webhookRunCountsSQL,
	} {
		if !strings.Contains(sql, "conversation.source = 'pipeline_trigger'") {
			t.Errorf("%s does not name the source as the literal of the index predicate", name)
		}
	}
}
