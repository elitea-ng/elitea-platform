package budgetwriteback

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

// MetricFamilies is what render writes, family for family (ADR-0058 E8.8):
// the scheduler's golden test pins the list, this test ties it to the text.
func TestMetricFamiliesAreWhatRenderWrites(t *testing.T) {
	m := newWriteBackMetrics()
	m.setConsumerInfo(&jetstream.ConsumerInfo{NumAckPending: 1, NumRedelivered: 2})
	attached := NewStatus()
	attached.set(StateAttached, 1, nil)
	m.status.Store(attached)
	written := map[string]string{}
	for _, line := range strings.Split(m.render(), "\n") {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(rest, " ")
			written[name] = kind
		}
	}
	if len(written) != len(MetricFamilies) {
		t.Fatalf("render writes %v, MetricFamilies lists %v", written, MetricFamilies)
	}
	for name, kind := range MetricFamilies {
		if written[name] != kind {
			t.Errorf("%s: render writes %q, MetricFamilies says %q", name, written[name], kind)
		}
	}
}
