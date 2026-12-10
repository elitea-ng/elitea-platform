package spi_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/echo"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// awareRunner is a runner that reports refusals of its own.
type awareRunner struct {
	spi.EchoRunner
	got spi.RefusalReporter
}

func (r *awareRunner) AttachRefusalReporter(reporter spi.RefusalReporter) { r.got = reporter }

// A RefusalAware runner is handed the server's reporter (ADR-0058 E3.5c);
// without one it is handed nothing, so it reports nothing.
func TestARefusalAwareRunnerGetsTheServersReporter(t *testing.T) {
	s, err := spi.SettingsFromEnv("ELITEA_ECHO_", env(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	reporter := &recordingReporter{}
	with := &awareRunner{}
	app := echo.App(0)
	app.Runner = with
	if _, err := spi.NewServer(s, app, nil, spi.WithRefusalReporter(reporter)); err != nil {
		t.Fatal(err)
	}
	if with.got != reporter {
		t.Fatalf("the runner was handed %v, want the server's reporter", with.got)
	}
	without := &awareRunner{}
	app.Runner = without
	if _, err := spi.NewServer(s, app, nil); err != nil {
		t.Fatal(err)
	}
	if without.got != nil {
		t.Fatal("a runner was handed a reporter the server does not have")
	}
}
