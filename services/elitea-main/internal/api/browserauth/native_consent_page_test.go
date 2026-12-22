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
		Groups: []NativeScopeGroup{
			{Title: "Security", Scopes: []NativeScope{
				{Name: "x:read", Label: "Read", Checked: true, Requested: true}, {Name: "x:write", Label: "Write"}}},
			{Title: "Personal data", Scopes: []NativeScope{{Name: "x:personal", Label: "People"}}},
		},
		Notes: []string{"Projects is not offered <because>"}}
	page := consentBody(t, NativeConsent{ClientName: "Agent <b>", ClientID: "agent", DeviceName: `Agent "on" macOS`, Resource: resource})
	body := page.Body.String()
	for _, want := range []string{"the test resource", "https://elitea.example.test/resource", "Agent &lt;b&gt;",
		`value="x:read" checked>`, `value="x:write">`, `value="x:personal">`, "Projects is not offered &lt;because&gt;",
		"You will not see or copy a token", "in your device list", `value="Agent &#34;on&#34; macOS"`, "native-consent-allow"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if page.Code != http.StatusOK || strings.Count(body, " checked>") != 1 || strings.Contains(body, "/mcp/admin") ||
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

func TestTheConsentPageOfAnAppIsUnchanged(t *testing.T) {
	body := consentBody(t, NativeConsent{ClientName: "App", ClientID: "app", DeviceName: "Phone", Platform: "ios"}).Body.String()
	if !strings.Contains(body, "The app says this device is <strong>Phone</strong> (ios).") || !strings.Contains(body, "native-consent-allow") ||
		strings.Contains(body, "checkbox") || strings.Contains(body, `name="device_name"`) || strings.Contains(body, "formnovalidate") {
		t.Fatalf("page = %s", body)
	}
}
