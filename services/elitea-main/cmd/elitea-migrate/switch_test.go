package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

func TestSwitchRefusesWithoutAnyMode(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://nobody@127.0.0.1:1/none")
	var out, errOut bytes.Buffer
	if code := runSwitch(nil, &out, &errOut); code != switchExitUsage {
		t.Fatalf("exit %d, want %d", code, switchExitUsage)
	}
	if !strings.Contains(errOut.String(), "was not confirmed") {
		t.Fatalf("the refusal does not say why: %q", errOut.String())
	}
}

func TestSwitchNeedsADatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	var out, errOut bytes.Buffer
	if code := runSwitch([]string{"-check"}, &out, &errOut); code != switchExitUsage {
		t.Fatalf("exit %d, want %d", code, switchExitUsage)
	}
}

func TestSwitchNeedsAFileForTheOldNumbers(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://nobody@127.0.0.1:1/none")
	var out, errOut bytes.Buffer
	if code := runSwitch([]string{"-confirm-switch"}, &out, &errOut); code != switchExitUsage {
		t.Fatalf("exit %d, want %d", code, switchExitUsage)
	}
	if !strings.Contains(errOut.String(), "-mapping-file") {
		t.Fatalf("the refusal does not name the flag: %q", errOut.String())
	}
}

func TestThePublicProjectComesFromTheFlagThenTheVariableThenTheData(t *testing.T) {
	none := func(string) (string, bool) { return "", false }
	set := func(name, value string) func(string) (string, bool) {
		return func(n string) (string, bool) { return value, n == name }
	}
	for _, c := range []struct {
		name   string
		flag   int64
		lookup func(string) (string, bool)
		want   int64
	}{
		{"the flag wins", 5, set("ELITEA_AI_PROJECT_ID", "3"), 5},
		{"the variable of the servers", 0, set("ELITEA_AI_PROJECT_ID", "3"), 3},
		{"an older name of it", 0, set("PUBLIC_PROJECT_ID", "4"), 4},
		{"nothing is set: the data decides", 0, none, 0},
	} {
		got, err := publicProjectFor(c.flag, c.lookup)
		if err != nil || got != c.want {
			t.Fatalf("%s: got %d, %v; want %d", c.name, got, err, c.want)
		}
	}
	if _, err := publicProjectFor(-1, none); err == nil {
		t.Fatal("a negative number is refused")
	}
	if _, err := publicProjectFor(0, set("ELITEA_AI_PROJECT_ID", "abc")); err == nil {
		t.Fatal("a variable that is not a number is refused")
	}
}

func TestTheSummaryNamesWhyTheHelperTablesStay(t *testing.T) {
	var out bytes.Buffer
	printSummary(&out, guidswitch.Summary{HelpersKept: true, Columns: []guidswitch.Finding{
		{Column: "shared elitea_runtime.security_signal_counters.group_key", Problem: "story #4480: the counters"},
	}})
	text := out.String()
	for _, want := range []string{"NOT FINISHED", "helper tables", "security_signal_counters.group_key", "story #4480", "do not start the servers"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the summary lacks %q:\n%s", want, text)
		}
	}
	out.Reset()
	printSummary(&out, guidswitch.Summary{Finished: true, Notes: []string{"3 versions have no twin"}})
	if !strings.Contains(out.String(), "NOTE: 3 versions have no twin") {
		t.Fatalf("a note of the run is not printed:\n%s", out.String())
	}
	out.Reset()
	printSummary(&out, guidswitch.Summary{Finished: true, MappingFile: "/var/guid-mapping.csv"})
	text = out.String()
	if strings.Contains(text, "NOT FINISHED") || !strings.Contains(text, "The switch is finished") || !strings.Contains(text, "/var/guid-mapping.csv.sha256") {
		t.Fatalf("the summary of a finished run is wrong:\n%s", text)
	}
}
