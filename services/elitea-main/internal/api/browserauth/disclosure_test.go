package browserauth

// The security notice on both sign-in pages (ADR-0058 E0.13, issue 2340).

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// disclosureStub is a DisclosureSource that answers text or err and counts
// its reads.
type disclosureStub struct {
	text  string
	err   error
	reads atomic.Int32
}

func (s *disclosureStub) DisclosureText(context.Context) (string, error) {
	s.reads.Add(1)
	return s.text, s.err
}

// formPageWith renders the password page with source as the notice.
func formPageWith(t *testing.T, source DisclosureSource) string {
	t.Helper()
	handler, dependencies := newTestHandler(t)
	if source != nil {
		handler.disclosure = newDisclosureNotice(source)
	}
	request := httptest.NewRequest(http.MethodGet,
		BasePath+FormLoginPath+"?target_to="+dependencies.flow.beginResult.TransactionID, nil)
	request.AddCookie(sessionCookie(dependencies.flow.beginResult.SessionID))
	recorder := httptest.NewRecorder()
	mount(handler).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("password page status = %d", recorder.Code)
	}
	return recorder.Body.String()
}

// chooserPageWith renders the single sign-on chooser (two providers, so the
// page shows) with source as the notice.
func chooserPageWith(t *testing.T, source DisclosureSource) string {
	t.Helper()
	chooser := newTestChooser(t, nil, gitHubProvider(), entraProvider())
	if source != nil {
		chooser.disclosure = newDisclosureNotice(source)
	}
	recorder := getLogin(chooser, "target_to=%2F")
	if recorder.Code != http.StatusOK {
		t.Fatalf("chooser status = %d", recorder.Code)
	}
	return recorder.Body.String()
}

var signInPages = map[string]func(*testing.T, DisclosureSource) string{
	"password page": formPageWith,
	"sso chooser":   chooserPageWith,
}

// noticeParagraph is the rendered notice for text, as html/template escapes it.
func noticeParagraph(text string) string {
	return `<p class="security-notice" data-testid="security-notice">` + text + `</p>`
}

func TestSignInPagesShowTheConfiguredNotice(t *testing.T) {
	const configured = "Sign-ins and refusals on this system are recorded for security review."
	for name, render := range signInPages {
		body := render(t, &disclosureStub{text: configured})
		if !strings.Contains(body, noticeParagraph(configured)) {
			t.Errorf("%s does not show the configured notice", name)
		}
		if strings.Contains(body, html.EscapeString(DefaultDisclosureText)) {
			t.Errorf("%s shows the default next to the configured notice", name)
		}
	}
}

func TestSignInPagesShowTheDefaultWhenNothingIsConfiguredOrTheStoreFails(t *testing.T) {
	want := noticeParagraph(html.EscapeString(DefaultDisclosureText))
	for name, render := range signInPages {
		for source, value := range map[string]DisclosureSource{
			"no source composed": nil,
			"store error":        &disclosureStub{err: errors.New("store down")},
			"never saved":        &disclosureStub{text: DefaultDisclosureText},
		} {
			body := render(t, value)
			if !strings.Contains(body, want) {
				t.Errorf("%s, %s: the default notice is missing", name, source)
			}
		}
	}
}

func TestSignInPagesShowNoParagraphWhenTheNoticeIsEmptied(t *testing.T) {
	for name, render := range signInPages {
		body := render(t, &disclosureStub{text: ""})
		// The page inlines auth.css, whose `.security-notice` rule is always
		// there: look for the paragraph itself, not the class name.
		if strings.Contains(body, `<p class="security-notice"`) || strings.Contains(body, `data-testid="security-notice"`) {
			t.Errorf("%s shows a notice paragraph for an emptied setting", name)
		}
	}
}

func TestSignInPagesEscapeMarkupInTheNotice(t *testing.T) {
	const hostile = `Recorded.<script>alert(1)</script><a href="https://example.com">x</a><style>body{}</style>`
	for name, render := range signInPages {
		body := render(t, &disclosureStub{text: hostile})
		if !strings.Contains(body, noticeParagraph(html.EscapeString(hostile))) {
			t.Errorf("%s does not show the notice as escaped text", name)
		}
		for _, raw := range []string{"<script>alert", `<a href="https://example.com"`, "<style>body"} {
			if strings.Contains(body, raw) {
				t.Errorf("%s renders markup from the notice: %q", name, raw)
			}
		}
	}
}

func TestTheNoticeIsReadOncePerCacheWindow(t *testing.T) {
	source := &disclosureStub{text: "Recorded."}
	notice := newDisclosureNotice(source)
	now := time.Unix(1_700_000_000, 0)
	notice.now = func() time.Time { return now }
	for range 5 {
		if got := notice.Text(context.Background()); got != "Recorded." {
			t.Fatalf("text = %q", got)
		}
	}
	if reads := source.reads.Load(); reads != 1 {
		t.Fatalf("reads in one window = %d, want 1", reads)
	}
	source.text = "Changed."
	now = now.Add(disclosureCacheTTL)
	if got := notice.Text(context.Background()); got != "Changed." {
		t.Fatalf("a save is not shown after the window: %q", got)
	}
	if reads := source.reads.Load(); reads != 2 {
		t.Fatalf("reads after the window = %d, want 2", reads)
	}
}

func TestAFailedReadShowsTheDefaultAndRecoversAfterTheWindow(t *testing.T) {
	source := &disclosureStub{err: errors.New("store down")}
	notice := newDisclosureNotice(source)
	now := time.Unix(1_700_000_000, 0)
	notice.now = func() time.Time { return now }
	if got := notice.Text(context.Background()); got != DefaultDisclosureText {
		t.Fatalf("an unreadable store shows %q, want the default", got)
	}
	source.err, source.text = nil, ""
	now = now.Add(disclosureCacheTTL)
	if got := notice.Text(context.Background()); got != "" {
		t.Fatalf("after recovery the emptied setting shows %q", got)
	}
}

// The login preview of a branding package shows the default notice: the
// package carries the brand, not a deployment's notice (branding.go).
func TestLoginPreviewShowsTheDefaultNotice(t *testing.T) {
	body, err := RenderLoginPreview(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), noticeParagraph(html.EscapeString(DefaultDisclosureText))) {
		t.Error("the preview does not show the default notice")
	}
}

func TestAFailedReadKeepsTheLastTextRead(t *testing.T) {
	for name, last := range map[string]string{"custom wording": "Legal's wording.", "emptied": ""} {
		source := &disclosureStub{text: last}
		notice := newDisclosureNotice(source)
		now := time.Unix(1_700_000_000, 0)
		notice.now = func() time.Time { return now }
		notice.Text(context.Background())
		source.err = errors.New("store down")
		now = now.Add(disclosureCacheTTL)
		if got := notice.Text(context.Background()); got != last {
			t.Errorf("%s: an outage shows %q, want the last text read %q", name, got, last)
		}
	}
}

// blockingSource holds every read until release is closed.
type blockingSource struct {
	entered chan struct{}
	release chan struct{}
	reads   atomic.Int32
}

func (s *blockingSource) DisclosureText(context.Context) (string, error) {
	s.reads.Add(1)
	s.entered <- struct{}{}
	<-s.release
	return "Recorded.", nil
}

// While one request reads a slow store, the others are served the cached
// text at once and do not start reads of their own.
func TestASlowRefreshDoesNotBlockOtherPageLoads(t *testing.T) {
	source := &blockingSource{entered: make(chan struct{}, 1), release: make(chan struct{})}
	notice := newDisclosureNotice(source)
	done := make(chan string)
	go func() { done <- notice.Text(context.Background()) }()
	<-source.entered
	for range 3 {
		got := make(chan string)
		go func() { got <- notice.Text(context.Background()) }()
		select {
		case text := <-got:
			if text != DefaultDisclosureText {
				t.Fatalf("during the first read a page shows %q, want the default", text)
			}
		case <-time.After(time.Second):
			t.Fatal("a page load waited for another request's read")
		}
	}
	close(source.release)
	if text := <-done; text != "Recorded." {
		t.Fatalf("the reading request shows %q", text)
	}
	if n := source.reads.Load(); n != 1 {
		t.Fatalf("%d reads, want 1", n)
	}
}

// A deployment with one single sign-on provider and no password login is
// redirected straight to the provider: no page here, so no notice (the
// documented limit; the identity provider's page carries it).
func TestOneProviderRedirectsWithoutANoticePage(t *testing.T) {
	chooser := newTestChooser(t, nil, gitHubProvider())
	chooser.disclosure = newDisclosureNotice(&disclosureStub{text: "Recorded."})
	recorder := getLogin(chooser, "target_to=%2F")
	if recorder.Code != http.StatusFound && recorder.Code != http.StatusSeeOther {
		t.Fatalf("one provider: status %d, want a redirect to the provider", recorder.Code)
	}
	if strings.Contains(recorder.Body.String(), `data-testid="security-notice"`) {
		t.Fatal("a redirect body carries the notice")
	}
}
