package upgrade

import (
	"fmt"
	"strings"
	"time"
)

// stepLabels name the steps in the window table, with the letters of the
// design.
var stepLabels = map[string]string{
	"probe":               "A1 probes",
	"survey":              "A2 survey",
	"maintenance":         "B1 maintenance and open runs",
	"fence-1":             "B2 fence, wave one",
	"settle":              "B3 audit and counters",
	"fence-2":             "B4 fence, wave two, guard",
	"copy":                "B5 copy of the databases",
	"work:migrate":        "B6 migrations",
	"work:prepare":        "B6 preflight and runs",
	"work:stored-objects": "B6 stored files and vectors",
	"work:convert":        "B6 conversion",
	"work:settings":       "B6 settings",
	"work:verify":         "B6 verify and compare",
	"work:selfcheck":      "B6 self-check",
	"swap":                "B7 swap of the names",
	"swapped":             "B8 command streams",
	"open":                "B10 open",
	"return:allow":        "return: connections back",
	"return:unfence":      "return: old servers back",
	"return:maintenance":  "return: maintenance value",
	"return:counters":     "return: counters",
	"return:drop-copies":  "return: copies dropped",
}

// WindowTable is the table that the job prints at the end of a run, from the
// timings in the record: what each step took and how much of the window it was.
// The real figures of a deployment come from here, and the A2 estimate is
// checked against them.
func WindowTable(run Run) string {
	var b strings.Builder
	var total time.Duration
	for _, s := range run.Steps {
		if strings.HasPrefix(s.Step, "return:") || s.Step == "probe" || s.Step == "survey" {
			continue
		}
		total += s.Duration()
	}
	fmt.Fprintf(&b, "Window table of run %s\n", run.ID)
	fmt.Fprintf(&b, "%-34s %12s %7s %s\n", "step", "time", "share", "outcome")
	for _, s := range run.Steps {
		label := stepLabels[s.Step]
		if label == "" {
			label = s.Step
		}
		share := ""
		inWindow := !strings.HasPrefix(s.Step, "return:") && s.Step != "probe" && s.Step != "survey"
		if inWindow && total > 0 && !s.Finished.IsZero() {
			share = fmt.Sprintf("%d%%", int(float64(s.Duration())*100/float64(total)+0.5))
		}
		outcome := s.Outcome
		if outcome == "" {
			outcome = "not finished"
		}
		fmt.Fprintf(&b, "%-34s %12s %7s %s\n", label, formatDuration(s.Duration()), share, outcome)
	}
	fmt.Fprintf(&b, "%-34s %12s\n", "steps of the window together", formatDuration(total))
	if !run.WindowStart.IsZero() {
		end := run.Finished
		if end.IsZero() {
			end = run.Swapped
		}
		if !end.IsZero() {
			fmt.Fprintf(&b, "%-34s %12s\n", "from the first stop to the end", formatDuration(end.Sub(run.WindowStart)))
		}
	}
	return b.String()
}

func formatDuration(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	return d.Round(time.Second).String()
}

func (r *runner) printWindow() {
	_, _ = fmt.Fprint(r.o.d.Out, WindowTable(r.sess.Run()))
}
