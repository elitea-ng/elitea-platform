package samlidp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
)

// get answers the body of a GET to the IdP.
func get(t *testing.T, address string) (int, []byte) {
	t.Helper()
	response, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body
}

// authnInstantOf answers the AuthnInstant and the NameID of the response in
// the auto-posting form body.
func authnInstantOf(t *testing.T, body []byte) (time.Time, string) {
	t.Helper()
	match := hiddenValue.FindSubmatch(body)
	if match == nil {
		t.Fatalf("no SAMLResponse in %s", body)
	}
	raw, err := base64.StdEncoding.DecodeString(html.UnescapeString(string(match[1])))
	if err != nil {
		t.Fatal(err)
	}
	document := etree.NewDocument()
	if err := document.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	statement := document.FindElement(".//AuthnStatement")
	nameID := document.FindElement(".//NameID")
	if statement == nil || nameID == nil {
		t.Fatalf("no AuthnStatement or NameID: %s", raw)
	}
	at, err := time.Parse(time.RFC3339, statement.SelectAttrValue("AuthnInstant", ""))
	if err != nil {
		t.Fatal(err)
	}
	return at, nameID.Text()
}

func ssoURL(t *testing.T, idp *IdP, id, extra, hint string) string {
	t.Helper()
	query := url.Values{"SAMLRequest": {redirectRequestWith(t, id, "https://sp.example/metadata", "https://sp.example/acs", extra)}}
	if hint != "" {
		query.Set("login_hint", hint)
	}
	return idp.SSOURL + "?" + query.Encode()
}

func TestTheServiceAnswersTheLoginHintAndHonoursForceAuthn(t *testing.T) {
	idp, err := Listen(Options{BaseURL: "http://saml.localhost:9410/"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idp.Close() }()
	if idp.EntityID != "http://saml.localhost:9410/metadata" || idp.SSOURL != "http://saml.localhost:9410/sso" {
		t.Fatalf("the base URL is not the one the browser reaches: %s %s", idp.EntityID, idp.SSOURL)
	}
	// The handler is reached at the listen address; the URLs above name the
	// browser's origin.
	idp.SSOURL = "http://" + idp.Addr() + "/sso"

	status, body := get(t, ssoURL(t, idp, "_a", "", "ann@example.com"))
	if status != http.StatusOK {
		t.Fatalf("HTTP %d: %s", status, body)
	}
	first, subject := authnInstantOf(t, body)
	if subject != "ann@example.com" {
		t.Fatalf("the NameID is %q, want the login_hint", subject)
	}

	// Without ForceAuthn the IdP answers from its own session: the same
	// AuthnInstant, even a second later.
	time.Sleep(1100 * time.Millisecond)
	_, body = get(t, ssoURL(t, idp, "_b", "", "ann@example.com"))
	if again, _ := authnInstantOf(t, body); !again.Equal(first) {
		t.Fatalf("an answer without ForceAuthn stated %s, want the earlier %s", again, first)
	}

	// ForceAuthn authenticates the person again: a newer AuthnInstant.
	_, body = get(t, ssoURL(t, idp, "_c", `ForceAuthn="true"`, "ann@example.com"))
	if forced, _ := authnInstantOf(t, body); !forced.After(first) {
		t.Fatalf("a ForceAuthn answer stated %s, not after the earlier %s", forced, first)
	}

	_, body = get(t, "http://"+idp.Addr()+"/status")
	var counters Status
	if err := json.Unmarshal(body, &counters); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if counters.Requests != 3 || counters.ForceAuthnAnswers != 1 || !strings.Contains(counters.CertificatePEM, "BEGIN CERTIFICATE") ||
		counters.EntityID != "http://saml.localhost:9410/metadata" {
		t.Fatalf("status: %+v", counters)
	}
}

func TestWithNoPersonTheIdPAsksForOne(t *testing.T) {
	idp, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idp.Close() }()
	for _, hint := range []string{"", "Ann <ann@example.com>", "not an address"} {
		status, body := get(t, ssoURL(t, idp, "_f", "", hint))
		if status != http.StatusOK || !bytes.Contains(body, []byte(`name="login_hint"`)) || hiddenValue.Match(body) {
			t.Fatalf("login_hint %q: HTTP %d: %s", hint, status, body)
		}
	}
	if idp.Requests() != 0 {
		t.Fatalf("the sign-in form counted as %d answered requests", idp.Requests())
	}
}

func TestTheMetadataNamesTheEndpointAndTheCertificate(t *testing.T) {
	idp, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idp.Close() }()
	status, body := get(t, idp.EntityID)
	if status != http.StatusOK {
		t.Fatalf("HTTP %d: %s", status, body)
	}
	document := etree.NewDocument()
	if err := document.ReadFromBytes(body); err != nil {
		t.Fatal(err)
	}
	root := document.Root()
	if root.Tag != "EntityDescriptor" || root.SelectAttrValue("entityID", "") != idp.EntityID {
		t.Fatalf("metadata root: %s", body)
	}
	service := root.FindElement(".//SingleSignOnService")
	if service == nil || service.SelectAttrValue("Location", "") != idp.SSOURL ||
		service.SelectAttrValue("Binding", "") != "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect" {
		t.Fatalf("SSO endpoint: %s", body)
	}
	certificate := root.FindElement(".//X509Certificate")
	if certificate == nil || !strings.Contains(idp.CertificatePEM, certificate.Text()[:40]) {
		t.Fatalf("the metadata certificate is not the signing one: %s", body)
	}
}
