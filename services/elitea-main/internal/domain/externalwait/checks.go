package externalwait

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// CheckRun is one GitHub check run as the poller keeps it: name, state,
// conclusion and link. Never its output text (#3866).
type CheckRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	URL        string `json:"url,omitempty"`
}

// StatusContext is one commit status (the combined-status API).
type StatusContext struct {
	Context string `json:"context"`
	State   string `json:"state"`
	URL     string `json:"url,omitempty"`
}

// Snapshot is what one poll saw for one commit. The poller stores it on the
// target (last_state) so a 304 answer reuses it.
type Snapshot struct {
	SHA       string          `json:"sha"`
	CheckRuns []CheckRun      `json:"check_runs"`
	Statuses  []StatusContext `json:"statuses"`
	// Truncated is true when the check runs did not fit 5 pages of 100.
	Truncated bool `json:"truncated,omitempty"`
}

// Check is one watched check in the result.
type Check struct {
	Name string `json:"name"`
	// Conclusion is the bucket-level answer: success, failure, cancelled,
	// skipped, neutral, pending or missing.
	Conclusion string `json:"conclusion"`
	URL        string `json:"url,omitempty"`
}

// Counts are the watched checks by bucket. They are also the wait row's
// summary: counts only, no check text.
type Counts struct {
	Success   int `json:"success"`
	Failure   int `json:"failure"`
	Cancelled int `json:"cancelled"`
	Skipped   int `json:"skipped"`
	Pending   int `json:"pending"`
}

// Evaluation is the watched set of one snapshot and whether it is done.
type Evaluation struct {
	Done    bool
	Watched int
	Checks  []Check
	Counts  Counts
	Missing []string
}

// bucket maps a check run to the result vocabulary.
func runBucket(run CheckRun) string {
	if run.Status != "completed" {
		return "pending"
	}
	switch run.Conclusion {
	case "success":
		return "success"
	case "neutral":
		return "neutral"
	case "skipped":
		return "skipped"
	case "cancelled":
		return "cancelled"
	default:
		// failure, timed_out, action_required, startup_failure, stale.
		return "failure"
	}
}

func statusBucket(status StatusContext) string {
	switch status.State {
	case "success":
		return "success"
	case "pending":
		return "pending"
	default:
		// failure, error.
		return "failure"
	}
}

// latestRuns keeps one run per name, the newest (the highest id), as
// filter=latest does; a run repeated across pages cannot count twice.
func latestRuns(runs []CheckRun) []CheckRun {
	byName := make(map[string]CheckRun, len(runs))
	for _, run := range runs {
		if existing, ok := byName[run.Name]; !ok || run.ID > existing.ID {
			byName[run.Name] = run
		}
	}
	out := make([]CheckRun, 0, len(byName))
	for _, run := range byName {
		out = append(out, run)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Evaluate selects the watched checks of a snapshot (A1.3): the named ones
// when names is non-empty (check_names, or the required checks of the
// rulesets), else every check run (the latest per name) and every commit
// status. Done: every watched check run is completed, no watched status is
// pending, at least one check is watched and no named check is missing.
func Evaluate(snapshot Snapshot, names []string) Evaluation {
	runs := latestRuns(snapshot.CheckRuns)
	var eval Evaluation
	want := make(map[string]bool, len(names))
	for _, name := range names {
		want[name] = false
	}
	add := func(name, bucket, link string) {
		eval.Checks = append(eval.Checks, Check{Name: name, Conclusion: bucket, URL: link})
		switch bucket {
		case "success", "neutral":
			eval.Counts.Success++
		case "skipped":
			eval.Counts.Skipped++
		case "cancelled":
			eval.Counts.Cancelled++
		case "pending":
			eval.Counts.Pending++
		default:
			eval.Counts.Failure++
		}
	}
	for _, run := range runs {
		if len(names) > 0 {
			if _, ok := want[run.Name]; !ok {
				continue
			}
			want[run.Name] = true
		}
		add(run.Name, runBucket(run), run.URL)
	}
	for _, status := range snapshot.Statuses {
		if len(names) > 0 {
			seen, ok := want[status.Context]
			if !ok || seen {
				continue
			}
			want[status.Context] = true
		}
		add(status.Context, statusBucket(status), status.URL)
	}
	for _, name := range names {
		if !want[name] {
			eval.Missing = append(eval.Missing, name)
		}
	}
	eval.Watched = len(eval.Checks)
	eval.Done = eval.Watched > 0 && eval.Counts.Pending == 0 && len(eval.Missing) == 0
	return eval
}

// Outcome is success only when every watched check succeeded (or was
// neutral) or was skipped, failure when any failed or was cancelled, and
// pending otherwise.
func (e Evaluation) Outcome() string {
	switch {
	case e.Counts.Failure > 0 || e.Counts.Cancelled > 0:
		return "failure"
	case e.Counts.Pending > 0 || len(e.Missing) > 0 || e.Watched == 0:
		return "pending"
	default:
		return "success"
	}
}

// ResultInput is everything one tool result is built from.
type ResultInput struct {
	Status     string
	Reason     string
	Repository string
	PRNumber   int64
	Ref        string
	SHA        string
	// NewSHA is the pull request's new head (superseded).
	NewSHA string
	// Evaluation is nil when no snapshot was ever read.
	Evaluation *Evaluation
	// LinkHost is the toolkit's web host: links elsewhere are dropped.
	LinkHost string
	// TimeoutLoweredTo is the administrator's maximum when the tool's
	// timeout_minutes was lowered to it.
	TimeoutLoweredTo int
	ResumedByPerson  bool
	AdmittedAt       time.Time
	LastCheckedAt    time.Time
	Now              time.Time
}

type resultCheck struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"url,omitempty"`
}

type resultFailure struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

type result struct {
	Status           string         `json:"status"`
	Outcome          string         `json:"outcome,omitempty"`
	Reason           string         `json:"reason,omitempty"`
	ResumedBy        string         `json:"resumed_by,omitempty"`
	Repository       string         `json:"repository"`
	PRNumber         int64          `json:"pr_number,omitempty"`
	Ref              string         `json:"ref,omitempty"`
	SHA              string         `json:"sha,omitempty"`
	NewSHA           string         `json:"new_sha,omitempty"`
	Counts           *Counts        `json:"counts,omitempty"`
	FirstFailure     *resultFailure `json:"first_failure,omitempty"`
	Checks           []resultCheck  `json:"checks,omitempty"`
	Missing          []string       `json:"missing,omitempty"`
	ChecksOmitted    int            `json:"checks_omitted,omitempty"`
	TimeoutLoweredTo int            `json:"timeout_lowered_to_minutes,omitempty"`
	WaitedMinutes    int            `json:"waited_minutes"`
	LastCheckedAt    string         `json:"last_checked_at,omitempty"`
}

// conclusionRank orders the result's list: failures first.
func conclusionRank(conclusion string) int {
	switch conclusion {
	case "failure":
		return 0
	case "cancelled":
		return 1
	case "pending":
		return 2
	case "missing":
		return 3
	default:
		return 4
	}
}

// cutName bounds a check name to MaxCheckNameRunes runes.
func cutName(name string) string {
	if !utf8.ValidString(name) {
		name = strings.ToValidUTF8(name, "")
	}
	if utf8.RuneCountInString(name) <= MaxCheckNameRunes {
		return name
	}
	return string([]rune(name)[:MaxCheckNameRunes])
}

// keepLink keeps a link only when it is https on the toolkit's web host.
func keepLink(link, host string) string {
	if link == "" || host == "" {
		return ""
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Host, host) || parsed.User != nil ||
		len(link) > 512 {
		return ""
	}
	return link
}

// WebHost is the host check links point at for an API host: github.com for
// api.github.com, the same host for GitHub Enterprise Server.
func WebHost(apiHost string) string {
	if strings.EqualFold(apiHost, "api.github.com") {
		return "github.com"
	}
	return apiHost
}

// BuildResult is the tool result the model reads (A1.3): names, states,
// counts and links only; at most MaxResultChecks checks, failures first; cut
// to stay within MaxResultBytes.
func BuildResult(in ResultInput) []byte {
	out := result{
		Status: in.Status, Reason: in.Reason, Repository: in.Repository, PRNumber: in.PRNumber, Ref: in.Ref,
		SHA: in.SHA, NewSHA: in.NewSHA, TimeoutLoweredTo: in.TimeoutLoweredTo,
	}
	if in.ResumedByPerson {
		out.ResumedBy = string(ResumedByPerson)
	}
	if !in.AdmittedAt.IsZero() && in.Now.After(in.AdmittedAt) {
		out.WaitedMinutes = int(in.Now.Sub(in.AdmittedAt) / time.Minute)
	}
	if !in.LastCheckedAt.IsZero() {
		out.LastCheckedAt = in.LastCheckedAt.UTC().Format(time.RFC3339)
	}
	var checks []resultCheck
	if eval := in.Evaluation; eval != nil {
		counts := eval.Counts
		out.Counts = &counts
		if in.Status != StatusUnavailable && in.Status != StatusRefused {
			out.Outcome = eval.Outcome()
		}
		for _, check := range eval.Checks {
			checks = append(checks, resultCheck{Name: cutName(check.Name), Conclusion: check.Conclusion,
				URL: keepLink(check.URL, in.LinkHost)})
		}
		for _, name := range eval.Missing {
			checks = append(checks, resultCheck{Name: cutName(name), Conclusion: "missing"})
		}
		sort.SliceStable(checks, func(i, j int) bool {
			ri, rj := conclusionRank(checks[i].Conclusion), conclusionRank(checks[j].Conclusion)
			if ri != rj {
				return ri < rj
			}
			return checks[i].Name < checks[j].Name
		})
		if len(checks) > 0 && checks[0].Conclusion == "failure" {
			out.FirstFailure = &resultFailure{Name: checks[0].Name, URL: checks[0].URL}
		}
		for _, name := range eval.Missing {
			if len(out.Missing) >= MaxCheckNames {
				break
			}
			out.Missing = append(out.Missing, cutName(name))
		}
	}
	total := len(checks)
	if len(checks) > MaxResultChecks {
		checks = checks[:MaxResultChecks]
	}
	for {
		out.Checks = checks
		out.ChecksOmitted = total - len(checks)
		encoded, err := json.Marshal(out)
		if err == nil && len(encoded) <= MaxResultBytes {
			return encoded
		}
		if len(checks) == 0 {
			// Only the first failure and the missing list are left to cut.
			out.Missing = nil
			if out.FirstFailure != nil {
				out.FirstFailure.URL = ""
			}
			encoded, err = json.Marshal(out)
			if err == nil && len(encoded) <= MaxResultBytes {
				return encoded
			}
			out.FirstFailure = nil
			encoded, _ = json.Marshal(out)
			return encoded
		}
		checks = checks[:len(checks)-1]
	}
}

// Summary is the wait row's counts-only summary.
func Summary(eval Evaluation) []byte {
	encoded, _ := json.Marshal(struct {
		Counts  Counts `json:"counts"`
		Watched int    `json:"watched"`
		Missing int    `json:"missing"`
	}{eval.Counts, eval.Watched, len(eval.Missing)})
	return encoded
}

// Progress is what the waiting card shows (A1.8): the watched checks by
// what a person reads, from the counts-only summary. Running includes a
// watched check not yet seen.
type Progress struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
}

// ProgressOf is the card's counts for one evaluation's parts.
func ProgressOf(counts Counts, watched, missing int) Progress {
	return Progress{
		Total: watched + missing, Running: counts.Pending + missing,
		Passed: counts.Success + counts.Skipped, Failed: counts.Failure + counts.Cancelled,
	}
}

// ProgressFromSummary reads a wait row's summary (see Summary). It answers
// false for no summary or one it cannot read, so the card shows no counts
// rather than invented ones.
func ProgressFromSummary(raw []byte) (Progress, bool) {
	if len(raw) == 0 {
		return Progress{}, false
	}
	var summary struct {
		Counts  Counts `json:"counts"`
		Watched int    `json:"watched"`
		Missing int    `json:"missing"`
	}
	if json.Unmarshal(raw, &summary) != nil || summary.Watched < 0 || summary.Missing < 0 {
		return Progress{}, false
	}
	return ProgressOf(summary.Counts, summary.Watched, summary.Missing), true
}

// RefusalResult is the tool result of a refused admission: the run goes on
// with the reason as the tool's answer.
func RefusalResult(reason string) []byte {
	encoded, _ := json.Marshal(struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Code   string `json:"code"`
	}{StatusRefused, reason, FaultCode(reason)})
	return encoded
}
