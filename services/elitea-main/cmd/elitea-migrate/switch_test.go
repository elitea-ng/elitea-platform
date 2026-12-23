package main

import (
	"bytes"
	"strings"
	"testing"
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
