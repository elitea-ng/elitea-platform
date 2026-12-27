package browserauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func consentBody(t *testing.T, consent NativeConsent) *httptest.ResponseRecorder {
	t.Helper()
	page := httptest.NewRecorder()
	NewNativePages(nil).RenderConsent(page, httptest.NewRequest(http.MethodGet, "/", nil), consent)
	return page
}

func TestTheConsentPageOfAnAgentClient(t *testing.T) {
	resource := &NativeResourceConsent{Title: "the test resource", URI: "https://elitea.example.test/resource",
		Paragraph: "It asks to use the test resource in your name.",
		Groups: []NativeScopeGroup{
			{Title: "Security", Scopes: []NativeScope{
				{Name: "x:read", Label: "Read", Checked: true, Requested: true}, {Name: "x:write", Label: "Write"}}},
			{Title: "Personal data", Scopes: []NativeScope{{Name: "x:personal", Label: "People"}}},
		},
		Notes: []string{"Projects is not offered <because>"}}
	page := consentBody(t, NativeConsent{ClientName: "Agent <b>", ClientID: "agent", DeviceName: `Agent "on" macOS`, Resource: resource})
	body := page.Body.String()
	for _, want := range []string{"It asks to use the test resource in your name.", "https://elitea.example.test/resource", "Agent &lt;b&gt;",
		`value="x:read" checked>`, `value="x:write">`, `value="x:personal">`, "Projects is not offered &lt;because&gt;",
		"You will not see or copy a token", "in your device list", `value="Agent &#34;on&#34; macOS"`, "native-consent-allow"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if page.Code != http.StatusOK || strings.Count(body, " checked>") != 1 || strings.Contains(body, "/mcp/console") ||
		strings.Contains(body, "elitea_") || strings.Contains(body, "<script src") {
		t.Errorf("page = %d %s", page.Code, body)
	}
	resource.Notice = "Correct this."
	if page := consentBody(t, NativeConsent{Resource: resource}); page.Code != http.StatusUnprocessableEntity || !strings.Contains(page.Body.String(), "Correct this.") {
		t.Errorf("an answer to correct = %d", page.Code)
	}
	if body := consentBody(t, NativeConsent{Resource: &NativeResourceConsent{}}).Body.String(); strings.Contains(body, "native-consent-allow") || !strings.Contains(body, "native-consent-deny") {
		t.Error("a page with nothing to grant can be approved")
	}
}

// The page names no resource of its own: every sentence about one comes from
// the resource's server. Without it the page says nothing about administration.
func TestTheSharedConsentPageHasNoSentenceAboutAnyResource(t *testing.T) {
	groups := []NativeScopeGroup{{Title: "Tools", Scopes: []NativeScope{{Name: "x", Label: "Use x", Checked: true}}}}
	body := consentBody(t, NativeConsent{ClientName: "Agent", Resource: &NativeResourceConsent{Title: "t", Groups: groups}}).Body.String()
	nothing := consentBody(t, NativeConsent{ClientName: "Agent", Resource: &NativeResourceConsent{Title: "t"}}).Body.String()
	for _, text := range []string{body, nothing} {
		for _, word := range []string{"administration", "Administration", "roles hold"} {
			if strings.Contains(text, word) {
				t.Errorf("the shared page says %q on its own", word)
			}
		}
	}
	if strings.Contains(body, "native-consent-paragraph") || strings.Contains(nothing, "native-consent-nothing\">Your") {
		t.Error("the page invents a paragraph")
	}
	with := consentBody(t, NativeConsent{Resource: &NativeResourceConsent{Nothing: "Nothing to approve <here>."}}).Body.String()
	if !strings.Contains(with, "Nothing to approve &lt;here&gt;.") {
		t.Errorf("the resource's own sentence for no scopes is not shown: %s", with)
	}
}

func TestTheConsentPageShowsTheLifetimeTheProjectChoiceAndTheToken(t *testing.T) {
	resource := &NativeResourceConsent{Title: "t", Paragraph: "P", Lifetime: "Stays for 30 days.", CSRF: "tok123",
		ProjectLabel: "Bill the model calls to",
		Projects:     []NativeProject{{ID: "7", Name: "Your personal project"}, {ID: "9", Name: "Team <A>", Selected: true}},
		Groups:       []NativeScopeGroup{{Title: "Models", Scopes: []NativeScope{{Name: "llm.invoke", Label: "Use models", Checked: true}}}}}
	body := consentBody(t, NativeConsent{ClientName: "Agent", DeviceName: "Agent on Linux", Resource: resource}).Body.String()
	for _, want := range []string{"Stays for 30 days.", `name="csrf" value="tok123"`, "Bill the model calls to",
		`<option value="7">Your personal project</option>`, `<option value="9" selected>Team &lt;A&gt;</option>`,
		`name="project_id"`, `name="device_name" value="Agent on Linux"`, `value="llm.invoke" checked>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	plain := consentBody(t, NativeConsent{Resource: &NativeResourceConsent{Groups: resource.Groups}}).Body.String()
	if strings.Contains(plain, `name="csrf"`) || strings.Contains(plain, `name="project_id"`) {
		t.Error("a resource that asks for neither gets a token or a chooser")
	}
}

func TestTheConsentPageOfAnAppIsUnchanged(t *testing.T) {
	body := consentBody(t, NativeConsent{ClientName: "App", ClientID: "app", DeviceName: "Phone", Platform: "ios"}).Body.String()
	if !strings.Contains(body, "The app says this device is <strong>Phone</strong> (ios).") || !strings.Contains(body, "native-consent-allow") ||
		strings.Contains(body, "checkbox") || strings.Contains(body, `name="device_name"`) || strings.Contains(body, "formnovalidate") {
		t.Fatalf("page = %s", body)
	}
}
