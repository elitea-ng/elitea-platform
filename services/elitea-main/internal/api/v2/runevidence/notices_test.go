package runevidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// TestGuardrailNoticesMergeTheRunsVerdicts: the chat gets one typed notice per
// guardrail and kind, with the labels merged and the requests counted, in
// first-seen order, and nothing a person would read as content.
func TestGuardrailNoticesMergeTheRunsVerdicts(t *testing.T) {
	store := chain(t, []byte(`{"q":1}`))
	at := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	store.notices = []repos.GuardrailNoticeVerdict{
		{OccurredAt: at, Stage: "input", Row: "pii", Detector: "personal_data", Action: "mask", Outcome: "masked", Labels: []string{"email"}},
		{OccurredAt: at.Add(time.Second), Stage: "input", Row: "pii", Detector: "personal_data", Action: "mask", Outcome: "masked", Labels: []string{"iban", "email"}},
		{OccurredAt: at.Add(2 * time.Second), Stage: "output", Row: "heads-up", Detector: "secrets", Action: "warn", Outcome: "warned", Labels: []string{"jwt"}},
		{OccurredAt: at.Add(3 * time.Second), Stage: "input", Row: "keys", Detector: "secrets", Action: "block", Outcome: "blocked", Labels: []string{"github-token", "slot:prompt_injection"}},
		{OccurredAt: at.Add(4 * time.Second), Stage: "input", Row: "cloud", Detector: "azure", Action: "block", Outcome: "error_closed", Labels: []string{"detector_error"}},
		{OccurredAt: at.Add(5 * time.Second), Stage: "input", Row: "audit", Detector: "regex", Action: "flag", Outcome: "flagged", Labels: []string{"x"}},
	}
	recorder := serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/run-1", NewHandler(store, nil).GuardrailNotices)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d %s", recorder.Code, recorder.Body)
	}
	got := decode[NoticesResponse](t, recorder)
	if got.RunID != "run-1" || len(got.Notices) != 4 {
		t.Fatalf("notices = %+v", got)
	}
	pii := got.Notices[0]
	if pii.Kind != NoticeRedacted || pii.Guardrail != "pii" || pii.Stage != "input" || pii.Action != "mask" ||
		pii.Requests != 2 || strings.Join(pii.Labels, ",") != "email,iban" || !pii.FirstSeenAt.Equal(at) {
		t.Fatalf("redacted notice = %+v", pii)
	}
	if n := got.Notices[1]; n.Kind != NoticeWarned || n.Stage != "output" || n.Action != "warn" {
		t.Fatalf("warned notice = %+v", n)
	}
	if n := got.Notices[2]; n.Kind != NoticeBlocked || strings.Join(n.Labels, ",") != "github-token" {
		t.Fatalf("blocked notice = %+v (the slot label is a detector detail, not a finding)", n)
	}
	if n := got.Notices[3]; n.Kind != NoticeUnavailable {
		t.Fatalf("unavailable notice = %+v", n)
	}
	for _, n := range got.Notices {
		if n.Kind == "flagged" || n.Guardrail == "audit" {
			t.Fatalf("a flag verdict became a notice: %+v", n)
		}
	}
	var raw struct {
		Notices []map[string]any `json:"notices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for key := range raw.Notices[0] {
		if strings.Contains(key, "content") || strings.Contains(key, "text") || strings.Contains(key, "match") || strings.Contains(key, "value") {
			t.Fatalf("notice field %q could carry content", key)
		}
	}
}

func TestGuardrailNoticesOfAnUnknownRunAreEmpty(t *testing.T) {
	store := chain(t, []byte(`{"q":1}`))
	recorder := serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/other-run", NewHandler(store, nil).GuardrailNotices)
	got := decode[map[string]any](t, recorder)
	notices, ok := got["notices"].([]any)
	if recorder.Code != http.StatusOK || !ok || len(notices) != 0 {
		t.Fatalf("%d %s: an empty list must be [], not null", recorder.Code, recorder.Body)
	}
}

func TestGuardrailNoticesWithoutStoreAre503(t *testing.T) {
	recorder := serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/run-1", NewHandler(nil, nil).GuardrailNotices)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", recorder.Code)
	}
}

// TestGuardrailNoticesAreScopedToTheCaller: another member of the project reads
// nothing of a run that is not theirs, and a caller without a user is refused.
func TestGuardrailNoticesAreScopedToTheCaller(t *testing.T) {
	store := chain(t, []byte(`{"q":1}`))
	store.notices = []repos.GuardrailNoticeVerdict{{Stage: "input", Row: "keys", Detector: "secrets", Action: "block", Outcome: "blocked", Labels: []string{"jwt"}}}
	handler := NewHandler(store, nil)

	router := chi.NewRouter()
	router.Get(NoticesPath, handler.GuardrailNotices)
	as := func(user auth.User) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/run-1", nil)
		request = request.WithContext(auth.ContextWithUser(request.Context(), user))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	owner := decode[NoticesResponse](t, as(auth.User{ID: "00000000-0000-0000-0000-000000000008", UserID: "00000000-0000-0000-0000-000000000008"}))
	if len(owner.Notices) != 1 {
		t.Fatalf("the owner's notices = %+v", owner)
	}
	other := as(auth.User{ID: "00000000-0000-0000-0000-000000000009", UserID: "00000000-0000-0000-0000-000000000009"})
	if got := decode[NoticesResponse](t, other); other.Code != http.StatusOK || len(got.Notices) != 0 {
		t.Fatalf("another member read %d %s", other.Code, other.Body)
	}
	if anonymous := as(auth.User{}); anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("no user = %d", anonymous.Code)
	}
}

// TestGuardrailNoticesSumTheGroupsRequests: SQL aggregation hands one row per
// group with its request count; the merge sums them.
func TestGuardrailNoticesSumTheGroupsRequests(t *testing.T) {
	store := chain(t, []byte(`{"q":1}`))
	store.notices = []repos.GuardrailNoticeVerdict{
		{Stage: "input", Row: "pii", Detector: "p", Action: "mask", Outcome: "masked", Labels: []string{"email"}, Requests: 40},
		{Stage: "input", Row: "pii", Detector: "p", Action: "mask", Outcome: "masked", Labels: []string{"iban"}, Requests: 2},
	}
	got := decode[NoticesResponse](t, serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/run-1", NewHandler(store, nil).GuardrailNotices))
	if len(got.Notices) != 1 || got.Notices[0].Requests != 42 || strings.Join(got.Notices[0].Labels, ",") != "email,iban" {
		t.Fatalf("notices = %+v", got.Notices)
	}
}

/* ── The typed blocked notice (ADR-0058 E6.1b, issue 2679) ─────────────── */

type noticeSettingsStub struct {
	settings platformconfig.SecurityNoticeSettings
}

func (s noticeSettingsStub) NoticeSettings(context.Context) platformconfig.SecurityNoticeSettings {
	return s.settings
}

const (
	refBlocked     = "0123456789abcdef0123456789abcdef"
	refUnavailable = "fedcba9876543210fedcba9876543210"
)

// blockedNoticeStore holds one notice of each kind; the blocked and the
// unavailable verdicts have a resolving reference.
func blockedNoticeStore(t *testing.T) *fakeStore {
	t.Helper()
	store := chain(t, []byte(`{"q":1}`))
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	store.notices = []repos.GuardrailNoticeVerdict{
		{OccurredAt: at, Stage: "input", Row: "Personal data", Detector: "personal_data", Action: "mask", Outcome: "masked", Labels: []string{"email"}, EventIDs: []string{"e-mask"}},
		{OccurredAt: at.Add(time.Second), Stage: "output", Row: "Heads up", Detector: "secrets", Action: "warn", Outcome: "warned", Labels: []string{"jwt"}, EventIDs: []string{"e-warn"}},
		{OccurredAt: at.Add(2 * time.Second), Stage: "input", Row: "Credential leaks", Detector: "secrets_detector", Action: "block", Outcome: "blocked", Labels: []string{"github-token"}, EventIDs: []string{"e-none", "e-block"}},
		{OccurredAt: at.Add(3 * time.Second), Stage: "output", Row: "Cloud moderation", Detector: "azure_detector", Action: "block", Outcome: "error_closed", Labels: []string{"detector_error"}, EventIDs: []string{"e-closed"}},
	}
	store.references = map[string]string{"e-block": refBlocked, "e-closed": refUnavailable, "e-mask": "11111111111111111111111111111111"}
	return store
}

func readNotices(t *testing.T, handler *Handler) (NoticesResponse, []byte) {
	t.Helper()
	recorder := serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/run-1", handler.GuardrailNotices)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d %s", recorder.Code, recorder.Body)
	}
	return decode[NoticesResponse](t, recorder), recorder.Body.Bytes()
}

// AC (E6.1b #2679): a blocked and an unavailable notice carry
// blocked_notice (kind guardrail, the stage, the reference, reported) and
// no policy while notice_show_control_name is off; redacted and warned get
// none; blocked_notices lists the same notices.
func TestGuardrailNoticesCarryTheBlockedNotice(t *testing.T) {
	store := blockedNoticeStore(t)
	got, _ := readNotices(t, NewHandler(store, nil,
		WithNoticeSettings(noticeSettingsStub{platformconfig.SecurityNoticeSettings{Reported: true}})))
	if len(got.Notices) != 4 {
		t.Fatalf("notices = %+v", got.Notices)
	}
	for _, n := range got.Notices[:2] {
		if n.BlockedNotice != nil {
			t.Errorf("%s notice has a blocked notice: %+v", n.Kind, n.BlockedNotice)
		}
	}
	wantBlocked := BlockedNotice{Kind: "guardrail", Stage: "input", Reference: refBlocked, Reported: true}
	wantClosed := BlockedNotice{Kind: "guardrail", Stage: "output", Reference: refUnavailable, Reported: true}
	if n := got.Notices[2]; n.Kind != NoticeBlocked || n.BlockedNotice == nil || *n.BlockedNotice != wantBlocked {
		t.Fatalf("blocked = %+v / %+v", n, n.BlockedNotice)
	}
	if n := got.Notices[3]; n.Kind != NoticeUnavailable || n.BlockedNotice == nil || *n.BlockedNotice != wantClosed {
		t.Fatalf("unavailable = %+v / %+v", n, n.BlockedNotice)
	}
	if len(got.BlockedNotices) != 2 || got.BlockedNotices[0] != wantBlocked || got.BlockedNotices[1] != wantClosed {
		t.Fatalf("blocked_notices = %+v", got.BlockedNotices)
	}
	// Only the refusals' own event ids are looked up.
	if strings.Join(store.referenceAsked, ",") != "e-none,e-block,e-closed" {
		t.Fatalf("references asked for %v", store.referenceAsked)
	}
	// The old fields stay for older clients.
	if n := got.Notices[2]; n.Guardrail != "Credential leaks" || n.Detector != "secrets_detector" || strings.Join(n.Labels, ",") != "github-token" {
		t.Fatalf("the old notice fields changed: %+v", n)
	}
}

// AC (E6.1b #2679): with the setting on, policy is the guardrail row's
// name; the detector and the labels appear nowhere in a blocked notice (a
// walk over every value under blocked_notice and blocked_notices).
func TestBlockedNoticeNamesTheControlOnlyWhenAllowed(t *testing.T) {
	store := blockedNoticeStore(t)
	got, body := readNotices(t, NewHandler(store, nil,
		WithNoticeSettings(noticeSettingsStub{platformconfig.SecurityNoticeSettings{Reported: true, ShowControlName: true}})))
	if p := got.Notices[2].BlockedNotice.Policy; p != "Credential leaks" {
		t.Fatalf("policy = %q, want the row's name", p)
	}
	if p := got.BlockedNotices[1].Policy; p != "Cloud moderation" {
		t.Fatalf("policy = %q, want the row's name", p)
	}
	var raw struct {
		Notices []struct {
			BlockedNotice any `json:"blocked_notice"`
		} `json:"notices"`
		BlockedNotices any `json:"blocked_notices"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	var strs []string
	walk(raw.BlockedNotices, &strs)
	for _, n := range raw.Notices {
		walk(n.BlockedNotice, &strs)
	}
	if len(strs) == 0 {
		t.Fatal("walked nothing")
	}
	for _, s := range strs {
		for _, secret := range []string{"secrets_detector", "azure_detector", "github-token", "detector_error", "personal_data", "email", "jwt"} {
			if strings.Contains(s, secret) {
				t.Fatalf("a blocked notice carries %q (%q): %s", secret, s, body)
			}
		}
	}
}

// walk collects every key and string value under v.
func walk(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			*out = append(*out, k)
			walk(e, out)
		}
	case []any:
		for _, e := range x {
			walk(e, out)
		}
	case string:
		*out = append(*out, x)
	case nil:
	default:
		*out = append(*out, fmt.Sprint(x))
	}
}

// AC (E6.1b #2679): reported is true exactly when disclosure_text is not
// empty, whatever the verdict (blocked or unavailable) and whatever the
// signal type.
func TestBlockedNoticeReportedFollowsTheDisclosureText(t *testing.T) {
	for name, tc := range map[string]struct {
		values platformconfig.Values
		want   bool
	}{
		"never saved (the default text)": {platformconfig.Values{}, true},
		"own text":                       {platformconfig.Values{platformconfig.KeySecuritySignalsDisclosureText: "Recorded."}, true},
		"emptied":                        {platformconfig.Values{platformconfig.KeySecuritySignalsDisclosureText: ""}, false},
	} {
		settings := platformconfig.SecurityNoticeSettingsFromValues(tc.values)
		got, _ := readNotices(t, NewHandler(blockedNoticeStore(t), nil, WithNoticeSettings(noticeSettingsStub{settings})))
		if len(got.BlockedNotices) != 2 {
			t.Fatalf("%s: %+v", name, got.BlockedNotices)
		}
		for _, n := range got.BlockedNotices {
			if n.Reported != tc.want {
				t.Errorf("%s: reported = %v, want %v (%+v)", name, n.Reported, tc.want, n)
			}
		}
	}
	// Without a settings source the default text applies.
	got, _ := readNotices(t, NewHandler(blockedNoticeStore(t), nil))
	if !got.BlockedNotices[0].Reported || got.BlockedNotices[0].Policy != "" {
		t.Fatalf("defaults = %+v", got.BlockedNotices[0])
	}
}

// A verdict with no reference gives a notice without one, and a failed
// lookup still answers the notices.
func TestBlockedNoticeWithoutAReference(t *testing.T) {
	store := blockedNoticeStore(t)
	store.references = nil
	got, body := readNotices(t, NewHandler(store, nil))
	if got.BlockedNotices[0].Reference != "" || strings.Contains(string(body), `"reference"`) {
		t.Fatalf("a reference was sent: %s", body)
	}
	store.referenceErr = errors.New("down")
	if got, _ := readNotices(t, NewHandler(store, nil)); len(got.BlockedNotices) != 2 || got.BlockedNotices[0].Reference != "" {
		t.Fatalf("a failed lookup = %+v", got.BlockedNotices)
	}
}

// blocked_notices is bounded (the schema's maxItems) and an empty run
// answers [], not null; a long control name is cut to the schema's bound.
func TestBlockedNoticesAreBounded(t *testing.T) {
	store := chain(t, []byte(`{"q":1}`))
	long := strings.Repeat("é", 130)
	for i := range 20 {
		store.notices = append(store.notices, repos.GuardrailNoticeVerdict{
			Stage: "input", Row: fmt.Sprintf("%s-%d", long, i), Detector: "d", Action: "block", Outcome: "blocked",
		})
	}
	got, _ := readNotices(t, NewHandler(store, nil,
		WithNoticeSettings(noticeSettingsStub{platformconfig.SecurityNoticeSettings{ShowControlName: true}})))
	if len(got.Notices) != 20 || len(got.BlockedNotices) != MaxBlockedNotices {
		t.Fatalf("%d notices, %d blocked notices", len(got.Notices), len(got.BlockedNotices))
	}
	if p := got.BlockedNotices[0].Policy; len([]rune(p)) != 120 {
		t.Fatalf("policy has %d characters", len([]rune(p)))
	}
	empty := chain(t, []byte(`{"q":1}`))
	recorder := serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/run-1", NewHandler(empty, nil).GuardrailNotices)
	if !strings.Contains(recorder.Body.String(), `"blocked_notices":[]`) {
		t.Fatalf("empty = %s", recorder.Body)
	}
}
