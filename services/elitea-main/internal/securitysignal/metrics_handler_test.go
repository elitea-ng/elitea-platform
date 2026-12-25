package securitysignal

// E0.11a (#2338): the metrics listener serves the signal series, and none
// carries an identity.

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestSignalMetricsHandlerServesTheSeries(t *testing.T) {
	r := metricsRegistry(t)
	ing := NewIngester(IngesterConfig{Registry: r, Keys: testKeys(), Logger: slog.New(slog.DiscardHandler)})
	in := metricInput("high", "high-det")
	in.ProjectID, in.Actor = objectids.ProjectIDFromTestNumber(uint64(4242)), InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(777), Role: "subject"}
	in.Target = &Target{Type: "application", ID: "31337"}
	countAccepted(t, ing, in, Outcome{})
	ing.Metrics().AddDropped(DropBufferFullAuthed, 1)

	srv := httptest.NewServer(ing.Metrics().Handler())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("status %d content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{
		"# TYPE " + MetricSignalsTotal + " counter",
		MetricSignalsTotal + `{category="test",type="test.metric",severity="high",confidence="high",disposition="flagged",component="main"} 1`,
		"# TYPE " + MetricSignalsDropped + " counter",
		MetricSignalsDropped + `{reason="buffer_full_authed"} 1`,
		"# TYPE " + MetricIngestLag + " gauge",
		MetricIngestLag + `{source="buffer"} 0`,
		"# TYPE " + MetricSignalsReconciled + " counter",
		MetricSignalsReconciled + " 0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the scrape lacks %q", want)
		}
	}
	// No series carries a user, project or agent label, or their values.
	identity := regexp.MustCompile(`[{,](user|user_id|project|project_id|agent|agent_id|application|tenant|execution|actor|subject|target)[a-z_]*="`)
	if m := identity.FindString(body); m != "" {
		t.Fatalf("a series carries an identity label (%s):\n%s", m, body)
	}
	for _, id := range []string{"4242", "777", "31337"} {
		if strings.Contains(body, id) {
			t.Fatalf("the scrape carries the id %s", id)
		}
	}
}
