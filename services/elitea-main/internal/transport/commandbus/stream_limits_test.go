package commandbus

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

const bootstrapScriptPath = "../../../../../deploy/helm/elitea/files/nats-bootstrap.sh"

// The bootstrap script and this package accept the same ranges for a command
// stream's MaxMsgs, MaxBytes, and for its consumers' MaxAckPending and
// MaxWaiting (ADR-0074 S4a). The script's `in_range` calls are read from its
// source, so a change to either side fails here.
func TestBootstrapRangesMatchTheContract(t *testing.T) {
	raw, err := os.ReadFile(bootstrapScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	for _, want := range []struct {
		label    string
		min, max int64
	}{
		{"max msgs", 1, MaxStreamMessages},
		{"max bytes", MinStreamBytes, MaxStreamBytes},
	} {
		pattern := regexp.MustCompile(`in_range "\$\{name\} ` + want.label + `" "\$[a-z_]+" (\d+) (\d+)`)
		match := pattern.FindStringSubmatch(script)
		if match == nil {
			t.Fatalf("the bootstrap script has no in_range check for %q", want.label)
		}
		min, _ := strconv.ParseInt(match[1], 10, 64)
		max, _ := strconv.ParseInt(match[2], 10, 64)
		if min != want.min || max != want.max {
			t.Errorf("%s: the script accepts %d..%d, the contract %d..%d", want.label, min, max, want.min, want.max)
		}
	}
	if DefaultStreamMessages != 1024 || DefaultStreamBytes != 64<<20 || DefaultAckPending != 1024 || DefaultWaiting != 512 {
		t.Errorf("the defaults moved: msgs %d bytes %d pending %d waiting %d", DefaultStreamMessages, DefaultStreamBytes, DefaultAckPending, DefaultWaiting)
	}
	for _, want := range []string{
		`RT_AGENT_MAX_MSGS="${NATS_RT_AGENT_MAX_MSGS:-1024}"`,
		`RT_AGENT_MAX_BYTES="${NATS_RT_AGENT_MAX_BYTES:-67108864}"`,
		`RT_AGENT_MAX_PENDING="${NATS_RT_AGENT_MAX_PENDING:-1024}"`,
		`RT_AGENT_MAX_WAITING="${NATS_RT_AGENT_MAX_WAITING:-512}"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the script's default is not %s", want)
		}
	}
}

// A stream with 8192 messages and 1 GiB, and one at the top of the message
// range, is bound without a problem: Main accepts what the script created.
// A value outside the range is refused by the script before a stream is
// touched.
func TestBindStreamAcceptsTheRaisedLimits(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, map[string]string{
		"NATS_RT_AGENT_MAX_MSGS":    "8192",
		"NATS_RT_AGENT_MAX_BYTES":   strconv.FormatInt(1<<30, 10),
		"NATS_RT_AGENT_MAX_PENDING": "2048",
		"NATS_RT_INDEX_MAX_MSGS":    strconv.Itoa(MaxStreamMessages),
		"NATS_RT_INDEX_MAX_BYTES":   strconv.FormatInt(MinStreamBytes, 10),
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	js := securedJetStream(t, s, natsconn.IdentityMainRuntime)

	agent, err := BindStream(ctx, js, StreamRequirement{Stream: StreamAgent, MinMaxAge: 24*time.Hour + MaxAgeMargin, MaxMessageBytes: MaxMessageBytes})
	if err != nil {
		t.Fatalf("a stream with 8192 messages and 1 GiB was refused: %v", err)
	}
	if c := agent.CachedInfo().Config; c.MaxMsgs != 8192 || c.MaxBytes != 1<<30 {
		t.Fatalf("the agent stream has %d messages and %d bytes", c.MaxMsgs, c.MaxBytes)
	}
	consumer, err := agent.Consumer(ctx, ConsumerAgent)
	if err != nil {
		t.Fatal(err)
	}
	if got := consumer.CachedInfo().Config.MaxAckPending; got != 2048 {
		t.Fatalf("the agent consumer's MaxAckPending is %d, want 2048", got)
	}
	if _, err := BindStream(ctx, js, StreamRequirement{Stream: StreamIndex, MinMaxAge: 24*time.Hour + MaxAgeMargin, MaxMessageBytes: MaxMessageBytes}); err != nil {
		t.Fatalf("a stream at the edges of the ranges was refused: %v", err)
	}
	// The defaults stay valid: the validate stream kept 1024 and 64 MiB.
	if _, err := BindStream(ctx, js, StreamRequirement{Stream: StreamValidate, MinMaxAge: time.Minute + MaxAgeMargin, MaxMessageBytes: MaxMessageBytes}); err != nil {
		t.Fatalf("a default stream was refused: %v", err)
	}
}

func TestBootstrapRefusesValuesOutsideTheRanges(t *testing.T) {
	s := natstest.Start(t)
	for name, env := range map[string]map[string]string{
		"max msgs 0":            {"NATS_RT_AGENT_MAX_MSGS": "0"},
		"max msgs one over":     {"NATS_RT_AGENT_MAX_MSGS": strconv.Itoa(MaxStreamMessages + 1)},
		"max bytes below 1 MiB": {"NATS_RT_AGENT_MAX_BYTES": strconv.FormatInt(MinStreamBytes-1, 10)},
		"max bytes above 1 TiB": {"NATS_RT_AGENT_MAX_BYTES": strconv.FormatInt(MaxStreamBytes+1, 10)},
		"max pending 0":         {"NATS_RT_AGENT_MAX_PENDING": "0"},
		"max waiting 100001":    {"NATS_RT_AGENT_MAX_WAITING": "100001"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := s.BootstrapAll(env)
			if err == nil || !strings.Contains(out, "FAILED:") {
				t.Fatalf("the bootstrap accepted %v (err=%v):\n%s", env, err, out)
			}
		})
	}
}
