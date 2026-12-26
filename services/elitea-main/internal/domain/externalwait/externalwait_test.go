package externalwait

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseSpecAcceptsPRAndRef(t *testing.T) {
	spec, err := ParseSpec([]byte(`{"pr_number":12,"check_names":["go-test","go-test"," lint"]}`), "owner/name")
	if err != nil || spec.Repository != "owner/name" || spec.PRNumber != 12 || len(spec.CheckNames) != 2 {
		t.Fatalf("spec = %+v, %v", spec, err)
	}
	spec, err = ParseSpec([]byte(`{"ref":"feature/x","repository":"other/repo","required_only":true,"timeout_minutes":30}`), "")
	if err != nil || spec.Ref != "feature/x" || spec.Repository != "other/repo" || !spec.RequiredOnly || spec.TimeoutMinutes != 30 {
		t.Fatalf("spec = %+v, %v", spec, err)
	}
}

func TestParseSpecRefusals(t *testing.T) {
	names := make([]string, MaxCheckNames+1)
	for i := range names {
		names[i] = fmt.Sprintf("c%d", i)
	}
	tooMany, _ := json.Marshal(map[string]any{"pr_number": 1, "check_names": names})
	for name, raw := range map[string]string{
		"neither":          `{}`,
		"both":             `{"pr_number":1,"ref":"main"}`,
		"unknown key":      `{"pr_number":1,"url":"https://evil"}`,
		"zero pr":          `{"pr_number":0}`,
		"bad repository":   `{"pr_number":1,"repository":"https://github.com/a/b"}`,
		"dotdot ref":       `{"ref":"a/../b"}`,
		"too many names":   string(tooMany),
		"names and req":    `{"pr_number":1,"check_names":["a"],"required_only":true}`,
		"timeout too long": `{"pr_number":1,"timeout_minutes":2881}`,
		"trailing":         `{"pr_number":1} {}`,
	} {
		if _, err := ParseSpec([]byte(raw), "owner/name"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseSpec([]byte(`{"pr_number":1}`), ""); err == nil {
		t.Error("no repository: accepted")
	}
}

func TestTimeoutIsLoweredToTheMaximum(t *testing.T) {
	settings := DefaultSettings()
	if minutes, lowered := settings.Timeout(Spec{TimeoutMinutes: 600}); minutes != 360 || !lowered {
		t.Fatalf("600 -> %d %v; want 360 lowered", minutes, lowered)
	}
	if minutes, lowered := settings.Timeout(Spec{}); minutes != 180 || lowered {
		t.Fatalf("default -> %d %v", minutes, lowered)
	}
	settings.MaxMinutes = 60
	if minutes, _ := settings.Timeout(Spec{}); minutes != 60 {
		t.Fatalf("default above max -> %d", minutes)
	}
}

func TestWaitUntilNeverPassesTheChainDeadline(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	until, ok := WaitUntil(now, 180, now.Add(time.Hour))
	if !ok || !until.Equal(now.Add(time.Hour)) {
		t.Fatalf("until = %v %v", until, ok)
	}
	if _, ok := WaitUntil(now, 180, now.Add(-time.Second)); ok {
		t.Fatal("a passed chain deadline admitted a wait")
	}
	if until, _ := WaitUntil(now, 30, time.Time{}); !until.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("no chain: %v", until)
	}
}

// TestPollScheduleWithFakeClock: polls at 1, 2, 5, 10 and 15 minutes after
// admission, each interval within ±20%.
func TestPollScheduleWithFakeClock(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}
	for _, draw := range []float64{0, 0.5, 0.999} {
		at := time.Duration(0)
		var low, high time.Duration
		for poll := range want {
			interval := NextInterval(poll)
			jittered := Jittered(interval, draw)
			at += jittered
			low += time.Duration(float64(interval) * 0.8)
			high += time.Duration(float64(interval) * 1.2)
			if at < low-time.Second || at > high+time.Second {
				t.Fatalf("draw %v poll %d at %v outside [%v, %v]", draw, poll, at, low, high)
			}
			if draw == 0.5 && at != want[poll] {
				t.Fatalf("poll %d at %v; want %v", poll, at, want[poll])
			}
		}
	}
}

func TestTransientBackoffIsCappedAt15Minutes(t *testing.T) {
	for streak := 1; streak < 10; streak++ {
		if got := CapTransient(Jittered(TransientInterval(streak), 0.999)); got > MaxTransientBackoff {
			t.Fatalf("streak %d -> %v", streak, got)
		}
	}
	if TransientInterval(1) != 2*time.Minute || TransientInterval(4) != 15*time.Minute {
		t.Fatalf("backoff = %v %v", TransientInterval(1), TransientInterval(4))
	}
}

func TestBudgetUsesTenPercentAndKeepsTwentyPercentReserve(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	budget := Budget{}.Observe(100, 100, now.Add(time.Hour))
	for i := 0; i < 10; i++ {
		ok, _ := budget.Admit(now)
		if !ok {
			t.Fatalf("poll %d refused", i)
		}
		budget = budget.Charge(now)
	}
	if ok, retry := budget.Admit(now); ok || !retry.Equal(now.Add(time.Hour)) {
		t.Fatalf("11th poll of 100/h admitted (%v)", retry)
	}
	// Under 20% remaining: wait for the reset.
	low := Budget{}.Observe(5000, 999, now.Add(30*time.Minute))
	if ok, retry := low.Admit(now); ok || !retry.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("under reserve admitted (%v)", retry)
	}
	// A 403/429 block holds until its time; after it the poll runs.
	blocked := Budget{}.Block(now.Add(2 * time.Minute))
	if ok, _ := blocked.Admit(now); ok {
		t.Fatal("blocked credential polled")
	}
	if ok, _ := blocked.Admit(now.Add(3 * time.Minute)); !ok {
		t.Fatal("block outlived its time")
	}
}

func TestEvaluateWatchesNamedChecksAndStatuses(t *testing.T) {
	snapshot := Snapshot{
		CheckRuns: []CheckRun{
			{ID: 1, Name: "go-test", Status: "completed", Conclusion: "failure"},
			{ID: 2, Name: "go-test", Status: "completed", Conclusion: "success"}, // latest wins
			{ID: 3, Name: "lint", Status: "in_progress"},
			{ID: 4, Name: "unwatched", Status: "completed", Conclusion: "failure"},
		},
		Statuses: []StatusContext{{Context: "ci/legacy", State: "success"}},
	}
	eval := Evaluate(snapshot, []string{"go-test", "lint", "ci/legacy", "never-seen"})
	if eval.Done || eval.Counts.Success != 2 || eval.Counts.Pending != 1 || len(eval.Missing) != 1 {
		t.Fatalf("eval = %+v", eval)
	}
	all := Evaluate(snapshot, nil)
	if all.Done || all.Watched != 4 {
		t.Fatalf("all = %+v", all)
	}
	snapshot.CheckRuns[2].Status, snapshot.CheckRuns[2].Conclusion = "completed", "skipped"
	done := Evaluate(snapshot, []string{"go-test", "lint"})
	if !done.Done || done.Outcome() != "success" {
		t.Fatalf("done = %+v %s", done, done.Outcome())
	}
	if empty := Evaluate(Snapshot{}, nil); empty.Done {
		t.Fatal("no checks counted as done")
	}
}

func TestBuildResultFailuresFirstAndBounded(t *testing.T) {
	var runs []CheckRun
	for i := 0; i < 80; i++ {
		conclusion := "success"
		if i == 70 {
			conclusion = "failure"
		}
		runs = append(runs, CheckRun{ID: int64(i), Name: strings.Repeat("n", 250) + fmt.Sprint(i),
			Status: "completed", Conclusion: conclusion, URL: "https://github.com/o/r/actions/runs/1/job/" + fmt.Sprint(i)})
	}
	runs = append(runs, CheckRun{ID: 999, Name: "evil", Status: "completed", Conclusion: "success",
		URL: "https://evil.example/steal"})
	eval := Evaluate(Snapshot{CheckRuns: runs}, nil)
	raw := BuildResult(ResultInput{Status: StatusCompleted, Repository: "o/r", PRNumber: 3, SHA: strings.Repeat("a", 40),
		Evaluation: &eval, LinkHost: "github.com"})
	if len(raw) > MaxResultBytes {
		t.Fatalf("result is %d bytes", len(raw))
	}
	var decoded struct {
		Outcome      string `json:"outcome"`
		FirstFailure struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"first_failure"`
		Checks []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
			URL        string `json:"url"`
		} `json:"checks"`
		Omitted int `json:"checks_omitted"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Outcome != "failure" || decoded.Checks[0].Conclusion != "failure" ||
		!strings.HasSuffix(decoded.FirstFailure.Name, "") || len([]rune(decoded.Checks[0].Name)) != MaxCheckNameRunes {
		t.Fatalf("first = %+v", decoded.Checks[0])
	}
	if len(decoded.Checks) > MaxResultChecks || decoded.Omitted == 0 {
		t.Fatalf("checks %d omitted %d", len(decoded.Checks), decoded.Omitted)
	}
	if strings.Contains(string(raw), "evil.example") {
		t.Fatal("a link off the toolkit's host survived")
	}
}

func TestBuildResultNeverCarriesOutputText(t *testing.T) {
	// The snapshot type has no field for check output: the only way text
	// reaches the result is a name. Pin the result's keys.
	eval := Evaluate(Snapshot{CheckRuns: []CheckRun{{ID: 1, Name: "x", Status: "completed", Conclusion: "success"}}}, nil)
	raw := BuildResult(ResultInput{Status: StatusCompleted, Repository: "o/r", Ref: "main", Evaluation: &eval})
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for key := range keys {
		switch key {
		case "status", "outcome", "repository", "ref", "counts", "checks", "waited_minutes":
		default:
			t.Fatalf("unexpected key %q", key)
		}
	}
}

// TestEveryReasonIsARegisteredCode: each short reason a wait answers maps to
// its own registered dotted code.
func TestEveryReasonIsARegisteredCode(t *testing.T) {
	for _, reason := range []string{RefusalDisabled, RefusalInvalidSpec, RefusalNoRequiredChecks,
		RefusalCredentialUnsupported, RefusalTooManyWaits, RefusalOneWaitPerResponse, RefusalRepositoryNotAllowed,
		RefusalSuspended, RefusalToolkitUnsupported, RefusalChainDeadline, RefusalSurfaceUnsupported, RefusalPollerUnavailable, RefusalEgressNotAllowed, ReasonNotInstalled,
		ReasonLacksPermission, ReasonNotFound, ReasonEgressRefused, ReasonCredentialUseRefused, ReasonRateLimited,
		ReasonGitHubUnavailable, EndStopped, EndSuperseded, EndSuspended, EndChainDeadline, EndNotParked,
		EndActorNotAllowed, EndAdmissionRefused} {
		if FaultCode(reason) != "run.external_wait."+reason {
			t.Errorf("%s -> %s", reason, FaultCode(reason))
		}
	}
}

func TestBudgetKeyIsTheCredentialsWithoutTheRun(t *testing.T) {
	for key, want := range map[string]string{
		"toolkit:3:7":                                 "toolkit:3:7",
		"app:api.github.com:42:owner/name":            "app:api.github.com:42:owner/name",
		"reference:3:ref-1:run:aaaaaaaaaaaaaaaaaaaa":  "reference:3:ref-1",
		"reference:3:ref-1:run:bbbbbbbbbbbbbbbbbbbbb": "reference:3:ref-1",
	} {
		if got := BudgetKey(key); got != want {
			t.Errorf("BudgetKey(%q) = %q, want %q", key, got, want)
		}
	}
}
