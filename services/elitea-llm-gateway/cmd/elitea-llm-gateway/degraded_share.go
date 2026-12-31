package main

// degraded_share.go — a degraded-mode share below its reservation (ADR-0075,
// issue 4850).
//
// While NATS is down each replica admits floor(cap / LLM_BUDGET_EXPECTED_REPLICAS)
// of the fleet-wide degraded cap, and one admitted request reserves
// LLM_BUDGET_NATS_DEGRADED_RESERVATION_USD of that share until its real cost is
// billed. A share that is smaller than one reservation admits nothing, so with
// NATS down every call would be refused. That is fail closed and stays so: the
// reservation is never cut to the share. The condition is configuration the
// operator can fix, so the gateway says it once at start, and the chart refuses
// to render it.

import (
	"log/slog"
	"math"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
)

// degradedShare returns the share one replica admits of a configured absolute
// cap, the reservation of one request, and whether the share is below it. A cap
// of 0 is "10 % of the project's hard limit", which is not known at start, so
// it is never reported.
func degradedShare(cfg config.Config) (shareNano, reservationNano int64, below bool) {
	if cfg.NATSDegradedCapUSD <= 0 {
		return 0, 0, false
	}
	capNano := int64(math.Round(cfg.NATSDegradedCapUSD * float64(failmode.NanoUSD)))
	replicas := cfg.ExpectedReplicas
	if replicas < 1 {
		replicas = 1
	}
	shareNano = failmode.PerReplicaShare(capNano, replicas)
	reservationNano = failmode.DefaultDegradedReservationNano
	if cfg.NATSDegradedReservationUSD > 0 {
		reservationNano = int64(math.Round(cfg.NATSDegradedReservationUSD * float64(failmode.NanoUSD)))
	}
	return shareNano, reservationNano, shareNano < reservationNano
}

// warnDegradedShareBelowReservation logs the condition once, at start, and
// reports whether it logged. The gateway still starts: the budget gate is
// exact while NATS is up, and only the degraded window refuses.
func warnDegradedShareBelowReservation(cfg config.Config, logger *slog.Logger) bool {
	share, reservation, below := degradedShare(cfg)
	if !below {
		return false
	}
	logger.Warn("governance: the degraded-mode share per replica is below one reservation, so every call is refused while NATS is down",
		slog.Float64("degraded_cap_usd", cfg.NATSDegradedCapUSD),
		slog.Int("expected_replicas", cfg.ExpectedReplicas),
		slog.Float64("share_usd", float64(share)/float64(failmode.NanoUSD)),
		slog.Float64("reservation_usd", float64(reservation)/float64(failmode.NanoUSD)),
	)
	return true
}
