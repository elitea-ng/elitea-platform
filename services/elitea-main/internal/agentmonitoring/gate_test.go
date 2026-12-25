package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

type stubSettings struct {
	settings PlatformSettings
	err      error
}

func (s *stubSettings) PlatformSettings(context.Context) (PlatformSettings, error) {
	return s.settings, s.err
}

type stubConsents struct {
	record ConsentRecord
	found  bool
	err    error
}

func (s *stubConsents) LatestConsent(context.Context, objectids.ProjectID) (ConsentRecord, bool, error) {
	return s.record, s.found, s.err
}

func onSettings() *stubSettings {
	return &stubSettings{settings: PlatformSettings{Enabled: true, EnabledSince: testNow.Add(-48 * time.Hour), Caps: DefaultCaps(), ReevaluateDays: 1}}
}

func TestGateConsentMatrix(t *testing.T) {
	grantAt := func(d time.Duration) *stubConsents {
		return &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), State: "granted", DecidedBy: objectids.UserIDFromTestNumber(7), DecidedAt: testNow.Add(d)}}
	}
	cases := []struct {
		name     string
		settings *stubSettings
		consents *stubConsents
		want     faults.Code // "" = allowed
	}{
		{"never decided", onSettings(), &stubConsents{}, faults.MonitoringConsentMissing},
		{"granted after the switch was turned on", onSettings(), grantAt(-time.Hour), ""},
		{"granted before the switch was last turned on", onSettings(), grantAt(-72 * time.Hour), faults.MonitoringConsentMissing},
		{"revoked", onSettings(), &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](4), State: "revoked", DecidedAt: testNow.Add(-time.Hour)}}, faults.MonitoringConsentMissing},
		{"switch off", &stubSettings{settings: PlatformSettings{EnabledSince: testNow.Add(-48 * time.Hour), Caps: DefaultCaps()}}, grantAt(-time.Hour), faults.MonitoringPlatformDisabled},
		{"switch never saved", &stubSettings{}, grantAt(-time.Hour), faults.MonitoringPlatformDisabled},
		{"no time for the switch", &stubSettings{settings: PlatformSettings{Enabled: true, Caps: DefaultCaps()}}, grantAt(-time.Hour), faults.MonitoringConsentMissing},
	}
	for _, c := range cases {
		gate, err := NewGate(c.settings, c.consents)
		if err != nil {
			t.Fatal(err)
		}
		consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := consent.Allows()
		if c.want == "" && got != nil {
			t.Errorf("%s: refused: %v", c.name, got)
		}
		if c.want != "" {
			if code, ok := RefusalCode(got); !ok || code != c.want {
				t.Errorf("%s: got %v, want %s", c.name, got, c.want)
			}
		}
	}
}

// A source that cannot be read leaves the zero Consent, which reads nothing.
func TestGateFailsClosedWhenASourceCannotBeRead(t *testing.T) {
	boom := errors.New("down")
	for name, gate := range map[string]*Gate{
		"setting": {settings: &stubSettings{err: boom}, consents: &stubConsents{}},
		"consent": {settings: onSettings(), consents: &stubConsents{err: boom}},
	} {
		consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
		if !errors.Is(err, ErrUnavailable) || consent.Allows() == nil {
			t.Errorf("%s: err = %v, allowed = %v", name, err, consent.Allows() == nil)
		}
		src := turnsFixture(5, func(i int) rawTurn { return rawTurn{question: "q", answer: "a"} })
		reader := newTestReader(src, nil)
		if _, err := reader.Read(t.Context(), consent, request(DefaultCaps())); err == nil || reader.TextRows() != 0 || src.calls != 0 {
			t.Errorf("%s: a read ran: err = %v calls = %d", name, err, src.calls)
		}
	}
	if _, err := NewGate(nil, &stubConsents{}); err == nil {
		t.Error("a gate without a setting source was built")
	}
	var none *Gate
	if _, _, err := none.Open(t.Context(), objectids.ProjectIDFromTestNumber(1)); err == nil {
		t.Error("a nil gate opened")
	}
	if _, _, err := (&Gate{settings: onSettings(), consents: &stubConsents{}}).Open(t.Context(), objectids.ProjectIDFromTestNumber(0)); err == nil {
		t.Error("a gate opened for no project")
	}
}

// Every read asks the gate again, so withdrawing stops the next read: the one
// after the withdrawal reaches no source at all.
func TestWithdrawingTheConsentStopsTheNextRead(t *testing.T) {
	consents := &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), State: "granted", DecidedAt: testNow.Add(-time.Hour)}}
	gate, _ := NewGate(onSettings(), consents)
	src := turnsFixture(5, func(i int) rawTurn { return rawTurn{question: "q", answer: "a"} })
	reader := newTestReader(src, nil)
	read := func() error {
		consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatal(err)
		}
		_, err = reader.Read(t.Context(), consent, request(DefaultCaps()))
		return err
	}
	if err := read(); err != nil {
		t.Fatalf("with the consent: %v", err)
	}
	callsBefore, rowsBefore := src.calls, reader.TextRows()
	consents.record = ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](4), State: "revoked", DecidedAt: testNow}
	if code, ok := refusalOf(read()); !ok || code != faults.MonitoringConsentMissing {
		t.Fatalf("after withdrawing: %v", code)
	}
	if src.calls != callsBefore || reader.TextRows() != rowsBefore {
		t.Fatalf("the reader reached the source after the withdrawal: calls %d -> %d", callsBefore, src.calls)
	}
}

func refusalOf(err error) (faults.Code, bool) { return RefusalCode(err) }

func TestParsePlatformSettings(t *testing.T) {
	if s := ParsePlatformSettings(nil); s.Enabled || s.Caps != DefaultCaps() || s.ReevaluateDays != 1 {
		t.Fatalf("empty section = %+v", s)
	}
	if s := ParsePlatformSettings(map[string]any{KeyChatHistoryEnabled: "true"}); s.Enabled {
		t.Fatal("a string was read as the switch")
	}
	s := ParsePlatformSettings(map[string]any{
		KeyChatHistoryEnabled: true, KeyChatHistoryEnabledSince: "2026-12-01T10:00:00.000001Z", KeyMaxTurnsPerAgent: float64(20),
	})
	if !s.Enabled || s.Caps.MaxTurnsPerAgent != 20 || s.EnabledSince.IsZero() || s.Caps.Validate() != nil {
		t.Fatalf("settings = %+v", s)
	}
	for name, value := range map[string]any{"string": "many", "fraction": 2.5, "huge": 1e12, "null": nil} {
		bad := ParsePlatformSettings(map[string]any{KeyMaxTurnsPerAgent: value})
		if bad.Caps.Validate() == nil {
			t.Errorf("%s: a mistyped cap passed its bound", name)
		}
	}
}

func TestValidateSave(t *testing.T) {
	for name, saved := range map[string]map[string]any{
		"lookback over the bound":        {KeyLookbackDays: float64(91)},
		"per agent under the bound":      {KeyMaxTurnsPerAgent: float64(2)},
		"min turns above per agent":      {KeyMaxTurnsPerAgent: float64(10), KeyMinTurns: float64(11)},
		"share over the bound":           {KeyMaxUserSharePercent: float64(51)},
		"watched agents above 25":        {KeyMaxWatchedAgents: float64(26)},
		"reevaluate over 30":             {KeyReevaluateDays: float64(31)},
		"reevaluate under 1":             {KeyReevaluateDays: float64(0)},
		"a cap that is not a number":     {KeyMaxTurnsPerConversation: "three"},
		"a switch that is not a boolean": {KeyChatHistoryEnabled: "yes"},
	} {
		if ValidateSave(nil, saved) == "" {
			t.Errorf("%s was accepted", name)
		}
	}
	if reason := ValidateSave(nil, map[string]any{KeyChatHistoryEnabled: true, KeyMaxWatchedAgents: float64(25), KeyReevaluateDays: float64(30)}); reason != "" {
		t.Errorf("a valid save was refused: %s", reason)
	}
	// min_turns is judged against what the save leaves in place.
	if ValidateSave(map[string]any{KeyMaxTurnsPerAgent: float64(10)}, map[string]any{KeyMinTurns: float64(11)}) == "" {
		t.Error("min_turns above the stored max_turns_per_agent was accepted")
	}
}

func TestDeriveStatusFromTheFinishedRuns(t *testing.T) {
	at := func(h int) *time.Time { v := testNow.Add(time.Duration(-h) * time.Hour); return &v }
	score := func(v float64) *float64 { return &v }
	watched := Watched{ApplicationID: objectids.ApplicationIDFromTestNumber(5), Mode: ModeHistory}
	none := Derive(watched, nil)
	if none.Status != StatusNotEvaluated || none.Reason != ReasonNeverRun || none.Score != nil || none.LastRun != nil {
		t.Fatalf("no run = %+v", none)
	}
	runs := []RunSummary{
		{ID: objectids.ObjectIDFromTestNumber(3), Mode: "history", Status: "errored", CreatedAt: *at(1), ErrorCode: "x"},
		{ID: objectids.ObjectIDFromTestNumber(2), Mode: "history", Status: "finished", Outcome: "warning", Headline: score(70), FinishedAt: at(25), CreatedAt: *at(26), Judged: 9},
		{ID: objectids.ObjectIDFromTestNumber(1), Mode: "history", Status: "finished", Outcome: "passed", Headline: score(82), FinishedAt: at(50), CreatedAt: *at(51)},
	}
	row := Derive(watched, runs)
	if row.Status != StatusWarning || row.Score == nil || *row.Score != 70 || row.LastRun.ID != objectids.ObjectIDFromTestNumber(3) {
		t.Fatalf("row = %+v", row)
	}
	if len(row.Trend) != 2 || row.Trend[0].RunID != objectids.ObjectIDFromTestNumber(1) || row.Trend[1].RunID != objectids.ObjectIDFromTestNumber(2) {
		t.Fatalf("the trend reads oldest first: %+v", row.Trend)
	}
	// A recorded reason of the last attempt wins over an older score.
	watched.NotEvaluatedReason = ReasonConsentMissing
	if row := Derive(watched, runs); row.Status != StatusNotEvaluated || row.Reason != ReasonConsentMissing || row.Score == nil {
		t.Fatalf("with a reason = %+v", row)
	}
	long := make([]RunSummary, 0, 30)
	for i := 30; i > 0; i-- {
		long = append(long, RunSummary{ID: objectids.ObjectIDFromTestNumber(uint64(i)), Status: "finished", Outcome: "passed", Headline: score(50), FinishedAt: at(i), CreatedAt: *at(i)})
	}
	if row := Derive(Watched{}, long); len(row.Trend) != TrendLength {
		t.Fatalf("trend length = %d", len(row.Trend))
	}
}
