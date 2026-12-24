package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
)

func noWait(int) time.Duration { return time.Millisecond }

// elitea-main comes up late: the gateway keeps asking, serves the not-ready
// listener meanwhile (started once, stopped before it goes on) and takes the answer.
func TestTheGatewayWaitsForEliteaMainAndTakesItsAnswer(t *testing.T) {
	want := objectids.ProjectIDFromTestNumber(3)
	calls, held, stopped := 0, 0, 0
	ask := func(context.Context) (config.PublicProjectResolution, error) {
		calls++
		if calls < 4 {
			return config.PublicProjectResolution{}, status.Error(codes.Unavailable, "not up")
		}
		return config.PublicProjectResolution{ID: want}, nil
	}
	cfg := config.Config{}
	err := settlePublicProjectWith(context.Background(), &cfg, quietLogger(), ask, noWait,
		func() func() { held++; return func() { stopped++ } })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicProjectID != want || calls != 4 || held != 1 || stopped != 1 {
		t.Fatalf("id=%v calls=%d held=%d stopped=%d", cfg.PublicProjectID, calls, held, stopped)
	}
}

// An elitea-main of the release before does not know the question: that is
// "not reachable yet" (the upgrade replaces both), not an answer.
func TestAnUnimplementedAnswerIsOnlyNotReachableYet(t *testing.T) {
	calls := 0
	ask := func(context.Context) (config.PublicProjectResolution, error) {
		calls++
		if calls < 3 {
			return config.PublicProjectResolution{}, status.Error(codes.Unimplemented, "unknown method")
		}
		return config.PublicProjectResolution{ID: objectids.ProjectIDFromTestNumber(1)}, nil
	}
	cfg := config.Config{}
	if err := settlePublicProjectWith(context.Background(), &cfg, quietLogger(), ask, noWait, func() func() { return func() {} }); err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

// elitea-main ANSWERS that nothing translates the number: the gateway stops
// with the text, and does not ask again.
func TestAnAnswerThatNothingTranslatesStopsTheGateway(t *testing.T) {
	calls := 0
	ask := func(context.Context) (config.PublicProjectResolution, error) {
		calls++
		return config.PublicProjectResolution{}, status.Error(codes.FailedPrecondition, "ELITEA_AI_PROJECT_ID holds the number 99")
	}
	cfg := config.Config{}
	err := settlePublicProjectWith(context.Background(), &cfg, quietLogger(), ask, noWait, func() func() { return func() {} })
	if err == nil || calls != 1 || status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if got := err.Error(); !contains(got, "Set ELITEA_AI_PROJECT_ID") {
		t.Fatalf("the text does not say what to do: %q", got)
	}
}

// A stop while it waits ends the wait at once, without an answer and without a
// refusal, and the not-ready listener is closed.
func TestAStopWhileWaitingEndsTheWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := 0
	ask := func(context.Context) (config.PublicProjectResolution, error) {
		return config.PublicProjectResolution{}, status.Error(codes.Unavailable, "not up")
	}
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	cfg := config.Config{}
	err := settlePublicProjectWith(ctx, &cfg, quietLogger(), ask, func(int) time.Duration { return time.Minute },
		func() func() { return func() { stopped++ } })
	if !errors.Is(err, context.Canceled) || stopped != 1 || cfg.PublicProjectID.Valid() {
		t.Fatalf("err=%v stopped=%d id=%v", err, stopped, cfg.PublicProjectID)
	}
}

func TestTheWaitGrowsToFifteenSecondsAndNoFurther(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second}
	for i, w := range want {
		if got := publicProjectBackoff(i + 1); got != w {
			t.Errorf("attempt %d: %v, want %v", i+1, got, w)
		}
	}
}

// While it waits, the gateway is live and not ready.
func TestTheWaitingGatewayIsLiveAndNotReady(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no local port")
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	stop := holdNotReady(addr, quietLogger())
	defer stop()
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusServiceUnavailable} {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
