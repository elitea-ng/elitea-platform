package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
)

func TestDegradedShareBelowReservationIsLoggedOnce(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&out, nil))

	// A 1 USD cap shared by 20 replicas is 0.05 USD each, below the 0.10 reserved.
	cfg := config.Config{NATSDegradedCapUSD: 1, ExpectedReplicas: 20, NATSDegradedReservationUSD: 0.10}
	if !warnDegradedShareBelowReservation(cfg, logger) {
		t.Fatal("a share of 0.05 against a reservation of 0.10 was not reported")
	}
	if got := strings.Count(out.String(), "below one reservation"); got != 1 {
		t.Fatalf("logged %d times, want once:\n%s", got, out.String())
	}
	for _, want := range []string{"degraded_cap_usd=1", "expected_replicas=20", "share_usd=0.05", "reservation_usd=0.1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the line does not name %s:\n%s", want, out.String())
		}
	}
}

func TestDegradedShareAtOrAboveReservationIsQuiet(t *testing.T) {
	for name, cfg := range map[string]config.Config{
		"share equals reservation": {NATSDegradedCapUSD: 2, ExpectedReplicas: 20, NATSDegradedReservationUSD: 0.10},
		"large cap":                {NATSDegradedCapUSD: 100, ExpectedReplicas: 4, NATSDegradedReservationUSD: 0.10},
		"no absolute cap":          {NATSDegradedCapUSD: 0, ExpectedReplicas: 50},
		"default reservation":      {NATSDegradedCapUSD: 10, ExpectedReplicas: 4},
	} {
		var out bytes.Buffer
		if warnDegradedShareBelowReservation(cfg, slog.New(slog.NewTextHandler(&out, nil))) || out.Len() != 0 {
			t.Errorf("%s: reported a share that covers its reservation: %s", name, out.String())
		}
	}
}

// The default reservation (0.10 USD) applies when the setting is 0.
func TestDegradedShareUsesTheDefaultReservation(t *testing.T) {
	_, reservation, below := degradedShare(config.Config{NATSDegradedCapUSD: 1, ExpectedReplicas: 20})
	if !below || reservation != 100_000_000 {
		t.Fatalf("reservation %d, below %v: want 100000000 nano-USD and a refusal of the share", reservation, below)
	}
}
