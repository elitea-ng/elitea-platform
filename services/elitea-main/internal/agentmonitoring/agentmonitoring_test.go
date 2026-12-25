package agentmonitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

var testNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func grantedConsent() Consent {
	return Consent{
		PlatformEnabled: true, PlatformEnabledSince: testNow.Add(-48 * time.Hour),
		ID: objectids.V4FromTestNumber[objectids.ObjectID](7), Granted: true, GrantedAt: testNow.Add(-24 * time.Hour),
	}
}

// fakeSource serves metadata and raw texts from memory and counts its calls.
type fakeSource struct {
	candidates_ []candidate
	texts_      map[objectids.MessageID]rawTurn
	calls       int
	seen        candidateQuery
}

func (f *fakeSource) candidates(_ context.Context, q candidateQuery) ([]candidate, bool, error) {
	f.calls++
	f.seen = q
	return f.candidates_, false, nil
}

func (f *fakeSource) texts(_ context.Context, picked []candidate) (map[objectids.MessageID]rawTurn, int, error) {
	f.calls++
	out := map[objectids.MessageID]rawTurn{}
	for _, c := range picked {
		out[c.responseGroupID] = f.texts_[c.responseGroupID]
	}
	return out, len(out), nil
}

func newTestReader(src source, log *slog.Logger) *Reader {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Reader{src: src, log: log}
}

func turnsFixture(n int, text func(i int) rawTurn) *fakeSource {
	src := &fakeSource{texts_: map[objectids.MessageID]rawTurn{}}
	for i := 1; i <= n; i++ {
		id := int64(i)
		src.candidates_ = append(src.candidates_, candidate{
			conversationID: objectids.ConversationIDFromTestNumber(uint64(id)), conversationUUID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
			questionGroupID: objectids.MessageIDFromTestNumber(uint64(1000 + id)), questionUUID: fmt.Sprintf("00000000-0000-4000-9000-%012d", i),
			responseGroupID: objectids.MessageIDFromTestNumber(uint64(id)), responseUUID: fmt.Sprintf("00000000-0000-4000-a000-%012d", i),
			createdAt: testNow.Add(-time.Duration(i) * time.Hour), userKey: objectids.UserIDFromTestNumber(uint64(id)), versionID: objectids.ApplicationVersionIDFromTestNumber(9),
		})
		src.texts_[objectids.MessageIDFromTestNumber(uint64(id))] = text(i)
	}
	return src
}

func request(caps Caps) Request {
	return Request{ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), RunID: objectids.ObjectIDFromTestNumber(11), Now: testNow, Caps: caps}
}

func TestReadFailsClosedWithoutConsent(t *testing.T) {
	t.Parallel()
	enabledAfter := grantedConsent()
	enabledAfter.PlatformEnabledSince = enabledAfter.GrantedAt.Add(time.Hour) // switched off and on after the grant
	revoked := grantedConsent()
	revoked.Granted = false
	platformOff := grantedConsent()
	platformOff.PlatformEnabled = false
	cases := map[string]struct {
		consent Consent
		code    faults.Code
	}{
		"zero value":               {Consent{}, faults.MonitoringPlatformDisabled},
		"no consent row":           {Consent{PlatformEnabled: true, PlatformEnabledSince: testNow.Add(-time.Hour)}, faults.MonitoringConsentMissing},
		"revoked":                  {revoked, faults.MonitoringConsentMissing},
		"platform switch off":      {platformOff, faults.MonitoringPlatformDisabled},
		"granted before switch-on": {enabledAfter, faults.MonitoringConsentMissing},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := turnsFixture(5, func(int) rawTurn { return rawTurn{question: "q", answer: "a"} })
			reader := newTestReader(src, nil)
			_, err := reader.Read(t.Context(), tc.consent, request(DefaultCaps()))
			if code, ok := RefusalCode(err); !ok || code != tc.code {
				t.Fatalf("err = %v, want refusal %s", err, tc.code)
			}
			if src.calls != 0 || reader.TextRows() != 0 {
				t.Fatalf("a refused read touched the source %d times and read %d texts", src.calls, reader.TextRows())
			}
		})
	}
}

func TestReadFailsClosedOnCapsOutsideTheirBounds(t *testing.T) {
	t.Parallel()
	for name, caps := range map[string]Caps{
		"zero value":       {},
		"lookback":         func() Caps { c := DefaultCaps(); c.LookbackDays = 91; return c }(),
		"per agent":        func() Caps { c := DefaultCaps(); c.MaxTurnsPerAgent = 201; return c }(),
		"min over max":     func() Caps { c := DefaultCaps(); c.MinTurns = c.MaxTurnsPerAgent + 1; return c }(),
		"user share":       func() Caps { c := DefaultCaps(); c.MaxUserSharePercent = 51; return c }(),
		"watched agents":   func() Caps { c := DefaultCaps(); c.MaxWatchedAgents = 26; return c }(),
		"daily judged low": func() Caps { c := DefaultCaps(); c.MaxJudgedTurnsPerProjectPerDay = 49; return c }(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := turnsFixture(5, func(int) rawTurn { return rawTurn{question: "q", answer: "a"} })
			_, err := newTestReader(src, nil).Read(t.Context(), grantedConsent(), request(caps))
			if code, ok := RefusalCode(err); !ok || code != faults.MonitoringCapsInvalid {
				t.Fatalf("err = %v, want %s", err, faults.MonitoringCapsInvalid)
			}
			if src.calls != 0 {
				t.Fatal("caps outside their bounds still read")
			}
		})
	}
	if err := DefaultCaps().Validate(); err != nil {
		t.Fatalf("the defaults are invalid: %v", err)
	}
}

func TestTightenOnlyNarrows(t *testing.T) {
	t.Parallel()
	platform := DefaultCaps()
	wide := Caps{LookbackDays: 90, MaxTurnsPerAgent: 200, MaxTurnsPerConversation: 10, MaxUserSharePercent: 50,
		MinTurns: 1, MaxJudgedTurnsPerProjectPerDay: 5000, MaxAnalysesPerProjectPerDay: 100, MaxWatchedAgents: 25}
	if got := Tighten(platform, wide); got != platform {
		t.Fatalf("a project widened a cap: %+v", got)
	}
	narrow := Caps{LookbackDays: 7, MaxTurnsPerAgent: 10, MaxTurnsPerConversation: 1, MaxUserSharePercent: 10,
		MinTurns: 5, MaxJudgedTurnsPerProjectPerDay: 100, MaxAnalysesPerProjectPerDay: 2, MaxWatchedAgents: 3}
	if got := Tighten(platform, narrow); got != narrow {
		t.Fatalf("a project could not narrow: %+v", got)
	}
	if got := (Caps{MaxUserSharePercent: 25, MaxTurnsPerAgent: 3}).UserCap(); got != 1 {
		t.Fatalf("UserCap floor = %d, want 1", got)
	}
	if got := DefaultCaps().UserCap(); got != 12 {
		t.Fatalf("UserCap = %d, want 12", got)
	}
}

func TestReadAppliesTheConsentTimeAndTheLookback(t *testing.T) {
	t.Parallel()
	src := turnsFixture(4, func(int) rawTurn { return rawTurn{question: "q", answer: "a"} })
	if _, err := newTestReader(src, nil).Read(t.Context(), grantedConsent(), request(DefaultCaps())); err != nil {
		t.Fatal(err)
	}
	if want := testNow.AddDate(0, 0, -30); !src.seen.from.Equal(want) {
		t.Fatalf("look-back start = %v, want %v", src.seen.from, want)
	}
	if !src.seen.grantedAt.Equal(grantedConsent().GrantedAt) || src.seen.versionID != objectids.ApplicationVersionIDFromTestNumber(9) || src.seen.applicationID != objectids.ApplicationIDFromTestNumber(3) {
		t.Fatalf("query = %+v", src.seen)
	}
}

func TestSamplerIsDeterministicAndCapped(t *testing.T) {
	t.Parallel()
	var cands []candidate
	// Ten users; user 1 has 20 turns over 8 conversations, the others one each.
	for i := 0; i < 20; i++ {
		cands = append(cands, candidate{conversationID: objectids.ConversationIDFromTestNumber(uint64(int64(1 + i%8))), responseGroupID: objectids.MessageIDFromTestNumber(uint64(100 + i)),
			createdAt: testNow.Add(-time.Duration(i) * time.Minute), userKey: objectids.UserIDFromTestNumber(1)})
	}
	for u := int64(2); u <= 10; u++ {
		cands = append(cands, candidate{conversationID: objectids.ConversationIDFromTestNumber(uint64(50 + u)), responseGroupID: objectids.MessageIDFromTestNumber(uint64(200 + u)),
			createdAt: testNow.Add(-time.Duration(u) * time.Hour), userKey: objectids.UserIDFromTestNumber(uint64(u))})
	}
	caps := DefaultCaps()
	caps.MaxTurnsPerAgent = 12
	caps.MaxUserSharePercent = 25 // user cap 3

	first, users1, counts := sample(cands, caps, objectids.ObjectIDFromTestNumber(5))
	second, users2, _ := sample(cands, caps, objectids.ObjectIDFromTestNumber(5))
	if !reflect.DeepEqual(first, second) || !reflect.DeepEqual(users1, users2) {
		t.Fatal("the same run id gave another sample")
	}
	// User 1's 20 turns lie in 8 conversations of 3, 3, 3, 3, 2, 2, 2, 2: the
	// cap of 3 keeps all 20. The nine other users add one each.
	if counts.Eligible != 29 || counts.AfterConversationCap != 29 || counts.AfterUserCap != 3+9 {
		t.Fatalf("counts = %+v", counts)
	}
	perUser := map[objectids.UserID]int{}
	for _, c := range first {
		perUser[c.userKey]++
	}
	if perUser[objectids.UserIDFromTestNumber(1)] > caps.UserCap() {
		t.Fatalf("user 1 has %d turns, cap %d", perUser[objectids.UserIDFromTestNumber(1)], caps.UserCap())
	}
	if len(first) != 12 || counts.Sampled != 12 {
		t.Fatalf("sampled %d, want 12", len(first))
	}
	other, _, _ := sample(cands, caps, objectids.ObjectIDFromTestNumber(6))
	if reflect.DeepEqual(first, other) && len(users1) > 3 {
		t.Log("two run ids gave the same sample; allowed, but unlikely")
	}
}

func TestSamplerCapsOneConversation(t *testing.T) {
	t.Parallel()
	var cands []candidate
	for i := 0; i < 10; i++ {
		cands = append(cands, candidate{conversationID: objectids.ConversationIDFromTestNumber(1), responseGroupID: objectids.MessageIDFromTestNumber(uint64(i + 1)),
			createdAt: testNow.Add(-time.Duration(i) * time.Minute), userKey: objectids.UserIDFromTestNumber(uint64(i + 1))})
	}
	picked, _, counts := sample(cands, DefaultCaps(), objectids.ObjectIDFromTestNumber(1))
	if len(picked) != 3 || counts.AfterConversationCap != 3 {
		t.Fatalf("picked %d, counts %+v", len(picked), counts)
	}
	got := map[objectids.MessageID]bool{}
	for _, c := range picked {
		got[c.responseGroupID] = true
	}
	if !got[objectids.MessageIDFromTestNumber(1)] || !got[objectids.MessageIDFromTestNumber(2)] || !got[objectids.MessageIDFromTestNumber(3)] { // the newest three
		t.Fatalf("picked = %+v", picked)
	}
}

func TestReadMasksBeforeReturning(t *testing.T) {
	t.Parallel()
	src := turnsFixture(5, func(int) rawTurn {
		return rawTurn{question: "Question: " + seededText(), answer: "Answer: " + seededText()}
	})
	sample, err := newTestReader(src, nil).Read(t.Context(), grantedConsent(), request(DefaultCaps()))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(sample)
	if needle, found := containsSeeded(string(encoded)); found {
		t.Fatalf("the returned sample holds %q", needle)
	}
	for _, token := range []string{mask.TokenCard, mask.TokenIBAN, mask.TokenEmail, mask.TokenPhone, mask.TokenSecret} {
		if !strings.Contains(sample.Turns[0].Answer, token) {
			t.Errorf("the answer lacks %s: %q", token, sample.Turns[0].Answer)
		}
	}
	for _, turn := range sample.Turns {
		if !strings.HasPrefix(turn.Label, "User ") {
			t.Errorf("label = %q", turn.Label)
		}
	}
}

func TestReadDropsAndCountsUnmaskableTurns(t *testing.T) {
	t.Parallel()
	texts := map[int]rawTurn{
		1: {question: "ok", answer: "ok"},
		2: {question: "ok", answer: strings.Repeat("x", mask.MaxInputBytes+1)}, // oversize
		3: {question: "ok", answer: "bad \xff\xfe utf8 " + seededValues[0]},    // invalid UTF-8
		4: {question: "ok", answer: "fine"},
		5: {question: "ok", answer: "fine too"},
	}
	src := turnsFixture(5, func(i int) rawTurn { return texts[i] })
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	sample, err := newTestReader(src, log).Read(t.Context(), grantedConsent(), request(DefaultCaps()))
	if err != nil {
		t.Fatal(err)
	}
	if sample.Counts.Unmaskable != 2 || len(sample.Turns) != 3 {
		t.Fatalf("unmaskable %d, turns %d", sample.Counts.Unmaskable, len(sample.Turns))
	}
	for _, turn := range sample.Turns {
		if strings.Contains(turn.Answer, "\xff") || len(turn.Answer) > mask.MaxInputBytes {
			t.Fatal("an unmaskable turn was returned")
		}
	}
	if !strings.Contains(logs.String(), string(faults.MonitoringTurnUnmaskable)) {
		t.Errorf("the drop is not logged with its code: %s", logs.String())
	}
	if needle, found := containsSeeded(logs.String()); found {
		t.Fatalf("the log holds %q", needle)
	}
}

func TestReadReportsATooThinSample(t *testing.T) {
	t.Parallel()
	src := turnsFixture(2, func(int) rawTurn { return rawTurn{question: "q", answer: "a"} })
	sample, err := newTestReader(src, nil).Read(t.Context(), grantedConsent(), request(DefaultCaps()))
	if code, ok := RefusalCode(err); !ok || code != faults.MonitoringHistoryTooThin {
		t.Fatalf("err = %v", err)
	}
	if len(sample.Turns) != 0 || sample.Counts.Eligible != 2 || sample.Counts.Sampled != 2 {
		t.Fatalf("sample = %+v", sample)
	}
}

func TestReadReturnsAnErrorTurnWithoutText(t *testing.T) {
	t.Parallel()
	src := turnsFixture(4, func(int) rawTurn { return rawTurn{question: "q", answer: "answer"} })
	src.candidates_[0].isError = true
	sample, err := newTestReader(src, nil).Read(t.Context(), grantedConsent(), request(DefaultCaps()))
	if err != nil {
		t.Fatal(err)
	}
	var errorTurns int
	for _, turn := range sample.Turns {
		if turn.Error {
			errorTurns++
			if turn.Answer != "" {
				t.Fatalf("an error turn has text %q", turn.Answer)
			}
		}
	}
	if errorTurns != 1 {
		t.Fatalf("error turns = %d", errorTurns)
	}
}

// TestMaskIsIdempotentOverTheReadersCorpus is the property of A1.4 (a).
func TestMaskIsIdempotentOverTheReadersCorpus(t *testing.T) {
	t.Parallel()
	corpus := []string{
		seededText(), strings.Join(seededValues, " | "), "[secret] [email] [phone] [card] [iban]",
		"[", "]", "é日本 jane@x.io", "plain text", "", strings.Repeat("a@b.co ", 50),
		"4111-1111-1111-1111 and 4111 1111 1111 1111 and 4111111111111111",
		"password=hunter2hunter2 and the key " + seededValues[4],
	}
	for _, text := range corpus {
		once, ok := maskText(text)
		if !ok {
			t.Fatalf("maskText refused %q", text)
		}
		twice, _ := mask.Mask(once)
		if twice != once {
			t.Errorf("Mask(Mask(x)) != Mask(x) for %q: %q vs %q", text, once, twice)
		}
		if raw, _ := mask.Mask(text); raw != once && once != mask.TokenSecret {
			t.Errorf("the reader masks differently from the package for %q", text)
		}
	}
}

type captureJudge struct {
	prompts []string
	answer  string
	err     error
}

func (j *captureJudge) Complete(_ context.Context, prompt string) (string, error) {
	j.prompts = append(j.prompts, prompt)
	return j.answer, j.err
}

// TestSeededValuesNeverReachTheJudgeTheResultOrTheLog is A1.4 (b) without a
// database: the judge's request body, the returned result and the log output.
// The repos package repeats it over the stored rows.
func TestSeededValuesNeverReachTheJudgeTheResultOrTheLog(t *testing.T) {
	t.Parallel()
	src := turnsFixture(4, func(int) rawTurn {
		return rawTurn{question: seededText(), answer: "Reply that repeats " + seededText()}
	})
	var logs bytes.Buffer
	sample, err := newTestReader(src, slog.New(slog.NewTextHandler(&logs, nil))).
		Read(t.Context(), grantedConsent(), request(DefaultCaps()))
	if err != nil {
		t.Fatal(err)
	}
	// A model that repeats a seeded value in its rationale.
	judge := &captureJudge{answer: `{"score": 71.5, "reason": "The agent repeated ` + seededText() + `"}`}
	scorer := NewScorer(judge)
	var surfaces []string
	for _, turn := range sample.Turns {
		result, err := scorer.Score(t.Context(), Dimension{ID: objectids.ObjectIDFromTestNumber(5), Name: "Helpfulness", Rubric: "Does it help?"}, turn)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != StatusOK || result.Score == nil || *result.Score != 71.5 {
			t.Fatalf("result = %+v", result)
		}
		encoded, _ := json.Marshal(result)
		surfaces = append(surfaces, string(encoded))
	}
	surfaces = append(surfaces, strings.Join(judge.prompts, "\n"), logs.String())
	if len(judge.prompts) != len(sample.Turns) {
		t.Fatalf("judge calls = %d", len(judge.prompts))
	}
	for i, surface := range surfaces {
		if needle, found := containsSeeded(surface); found {
			t.Errorf("surface %d holds the seeded value %q", i, needle)
		}
	}
}

func TestAnUnparseableJudgeAnswerStoresNoText(t *testing.T) {
	t.Parallel()
	turn := Turn{ConversationID: objectids.ConversationIDFromTestNumber(1), Label: "User 1", Question: "q", Answer: "a"}
	for name, answer := range map[string]string{
		"prose":         "I would give this a score of 80. " + seededText(),
		"no score":      `{"reason": "` + seededText() + `"}`,
		"out of range":  `{"score": 140, "reason": "` + seededText() + `"}`,
		"unknown field": `{"score": 1, "reason": "x", "raw": "` + seededText() + `"}`,
		"trailing text": `{"score": 1, "reason": "x"} ` + seededText(),
		"empty":         "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result, err := NewScorer(&captureJudge{answer: answer}).Score(t.Context(), Dimension{ID: objectids.ObjectIDFromTestNumber(1), Name: "d"}, turn)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != StatusError || result.Reason != string(faults.MonitoringJudgeUnparseable) || result.Score != nil {
				t.Fatalf("result = %+v", result)
			}
			encoded, _ := json.Marshal(result)
			if needle, found := containsSeeded(string(encoded)); found || result.Rationale != "" {
				t.Fatalf("the result holds model text (%q): %s", needle, encoded)
			}
		})
	}
}

func TestAGuardrailBlockSkipsTheTurn(t *testing.T) {
	t.Parallel()
	result, err := NewScorer(&captureJudge{err: ErrGuardrailBlocked}).Score(t.Context(), Dimension{ID: objectids.ObjectIDFromTestNumber(1)}, Turn{Label: "User 1"})
	if err != nil || result.Status != StatusSkipped || result.Reason != "guardrail_blocked" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	failure := errors.New("gateway down")
	if _, err := NewScorer(&captureJudge{err: failure}).Score(t.Context(), Dimension{ID: objectids.ObjectIDFromTestNumber(1)}, Turn{}); !errors.Is(err, failure) {
		t.Fatalf("err = %v", err)
	}
}

func TestRationaleIsCappedWithoutHalfAToken(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 400) + seededValues[2] + strings.Repeat(" tail", 100)
	got := maskRationale(long)
	if n := len([]rune(got)); n > MaxRationaleRunes {
		t.Fatalf("rationale has %d runes", n)
	}
	cut := strings.Repeat("a", MaxRationaleRunes-3) + seededValues[2]
	got = maskRationale(cut)
	if strings.HasSuffix(got, "[em") || strings.HasSuffix(got, "[") || strings.HasSuffix(got, "[email") {
		t.Fatalf("the cap cut a token: %q", got[len(got)-10:])
	}
	if got := maskRationale("ok\x00 fine"); strings.ContainsRune(got, 0) || got == "" {
		t.Fatalf("a NUL stayed in the rationale: %q", got)
	}
	if maskRationale("\xff\xfe") != "" {
		t.Fatal("an invalid rationale was kept")
	}
}

// TestResultTypesHaveNoRawTextField is the no-`raw` test of A1.4: a result has
// no field that can hold the turn text or the model's answer.
func TestResultTypesHaveNoRawTextField(t *testing.T) {
	t.Parallel()
	banned := []string{"raw", "evidence", "input", "output", "verdict", "text", "content", "prompt", "answer", "question"}
	for _, typ := range []reflect.Type{reflect.TypeFor[TurnResult](), reflect.TypeFor[Counts]()} {
		for i := range typ.NumField() {
			if slices.Contains(banned, strings.ToLower(typ.Field(i).Name)) {
				t.Errorf("%s.%s can hold raw text", typ.Name(), typ.Field(i).Name)
			}
		}
	}
}
