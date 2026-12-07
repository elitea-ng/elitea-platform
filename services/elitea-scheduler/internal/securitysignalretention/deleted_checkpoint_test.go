package securitysignalretention

import (
	"bytes"
	"strings"
	"testing"
)

// ADR-0058 E0.16b (issue 2642): a partition deleted without its final
// checkpoint is counted once per process, however many passes see it, and
// the counter is exposed from 0 so the first increase alerts.
func TestTheUnconfirmedCounterCountsEachPartitionOnce(t *testing.T) {
	c := &partitionCounter{seen: map[string]bool{}}
	if !c.add("7") || c.add("7") || !c.add("8") {
		t.Fatal("a partition was counted twice, or a new one not at all")
	}
	if c.value() != 2 {
		t.Fatalf("value %d, want 2", c.value())
	}
	var out bytes.Buffer
	WriteMetricsText(&out)
	text := out.String()
	for _, want := range []string{
		"# TYPE elitea_security_signal_partition_delete_unconfirmed_total counter\n",
		"\nelitea_security_signal_partition_delete_unconfirmed_total ",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("metrics text lacks %q:\n%s", want, text)
		}
	}
	if MetricFamilies["elitea_security_signal_partition_delete_unconfirmed_total"] != "counter" {
		t.Fatal("the family is not listed")
	}
}
