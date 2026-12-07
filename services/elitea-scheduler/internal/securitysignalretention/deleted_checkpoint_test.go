package securitysignalretention

import (
	"bytes"
	"strings"
	"testing"
)

// ADR-0058 E0.16b (issue 2642): the unconfirmed counter is exposed from 0,
// so the first increase alerts, and is listed among the package's families.
func TestTheUnconfirmedCounterIsExposed(t *testing.T) {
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
