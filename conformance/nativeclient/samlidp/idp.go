// Package samlidp is a minimal SAML 2.0 identity provider: HTTP-Redirect
// binding in, HTTP-POST binding out, one signed assertion per sign-in. It
// signs with a key it generates at start, and the caller registers its
// certificate inline through the admin identity-provider API, so the
// deployment never calls it: only the browser does. That is also why it may
// listen on loopback over plain HTTP, which the provider validation admits
// for loopback hosts only.
//
// Two callers run it. The conformance suite's SSO leg starts one in process
// (Start) and names the person with SignInAs. The web E2E stack runs it as a
// service (cmd/saml-idp, the `saml-idp` service of
// deploy/docker-compose.e2e-standalone.yml), and a journey names the person
// with the `login_hint` the SAML login forwards, or types it into the
// sign-in form the IdP shows when there is none.
//
// ForceAuthn is honoured as an identity provider with a session of its own
// honours it: a request with ForceAuthn="true" authenticates the person again
// and states that new time as the AuthnInstant; a request without it answers
// from the person's earlier authentication, with that earlier AuthnInstant.
// GET /status reports the requests answered, the ForceAuthn ones among them,
// and what a caller needs to register the provider.
package samlidp

import (
	"bytes"
	"compress/flate"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/beevik/etree"
	dsig "github.com/russellhaering/goxmldsig"
)

const (
	protocolNS  = "urn:oasis:names:tc:SAML:2.0:protocol"
	assertionNS = "urn:oasis:names:tc:SAML:2.0:assertion"
)

// IdP is one running identity provider.
type IdP struct {
	EntityID string
	SSOURL   string
	// CertificatePEM is the public signing certificate to register.
	CertificatePEM string

	server   *http.Server
	listener net.Listener
	cert     tls.Certificate

	mu       sync.Mutex
	subject  string
	audience string
	// Requests counts the authentication requests answered.
	requests int
	// forced counts the answered requests that carried ForceAuthn.
	forced int
	// authenticated is when each person last authenticated here: the
	// AuthnInstant of an answer without ForceAuthn.
	authenticated map[string]time.Time
}

// Options configure Listen.
type Options struct {
	// Addr is the listen address; "" is a free loopback port.
	Addr string
	// BaseURL is the origin the browser reaches the IdP at; "" is
	// http://<the listen address>. The entity id and the SSO URL are under
	// it.
	BaseURL string
}

// Start listens on a free loopback port.
func Start() (*IdP, error) { return Listen(Options{}) }

// Listen serves /sso, /metadata and /status.
func Listen(options Options) (*IdP, error) {
	cert, certPEM, err := selfSigned()
	if err != nil {
		return nil, err
	}
	addr := options.Addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(options.BaseURL, "/")
	if base == "" {
		base = "http://" + listener.Addr().String()
	}
	idp := &IdP{
		EntityID:       base + "/metadata",
		SSOURL:         base + "/sso",
		CertificatePEM: certPEM,
		listener:       listener,
		cert:           cert,
		authenticated:  map[string]time.Time{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sso", idp.sso)
	mux.HandleFunc("GET /metadata", idp.metadata)
	mux.HandleFunc("GET /status", idp.status)
	idp.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = idp.server.Serve(listener) }()
	return idp, nil
}

// Addr is the address the IdP listens on.
func (idp *IdP) Addr() string { return idp.listener.Addr().String() }

// Close stops the server.
func (idp *IdP) Close() error { return idp.server.Close() }

// SignInAs sets the person the next assertions name (NameID and the `email`
// attribute), whatever the request's login_hint. audience overrides the
// AudienceRestriction; "" names the requesting service provider, as a
// correct identity provider does.
func (idp *IdP) SignInAs(email, audience string) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.subject, idp.audience = email, audience
}

// Requests reports how many authentication requests the IdP answered.
func (idp *IdP) Requests() int {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	return idp.requests
}

// Status is what GET /status answers.
type Status struct {
	EntityID          string `json:"entity_id"`
	SSOURL            string `json:"sso_url"`
	CertificatePEM    string `json:"certificate_pem"`
	Requests          int    `json:"requests"`
	ForceAuthnAnswers int    `json:"force_authn_requests"`
}

// Status reports the counters and the registration values.
func (idp *IdP) Status() Status {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	return Status{
		EntityID: idp.EntityID, SSOURL: idp.SSOURL, CertificatePEM: idp.CertificatePEM,
		Requests: idp.requests, ForceAuthnAnswers: idp.forced,
	}
}

func (idp *IdP) status(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(idp.Status())
}

var metadataTemplate = template.Must(template.New("metadata").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<md:EntityDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata" xmlns:ds="http://www.w3.org/2000/09/xmldsig#" entityID="{{.EntityID}}">
<md:IDPSSODescriptor protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol" WantAuthnRequestsSigned="false">
<md:KeyDescriptor use="signing"><ds:KeyInfo><ds:X509Data><ds:X509Certificate>{{.Certificate}}</ds:X509Certificate></ds:X509Data></ds:KeyInfo></md:KeyDescriptor>
<md:NameIDFormat>urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress</md:NameIDFormat>
<md:SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect" Location="{{.SSOURL}}"/>
</md:IDPSSODescriptor>
</md:EntityDescriptor>
`))

// metadata answers the IdP metadata: entity id, signing certificate and the
// redirect-binding SSO endpoint.
func (idp *IdP) metadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_ = metadataTemplate.Execute(w, map[string]string{
		"EntityID":    idp.EntityID,
		"SSOURL":      idp.SSOURL,
		"Certificate": base64.StdEncoding.EncodeToString(idp.cert.Certificate[0]),
	})
}

// authnRequest is what the service provider asked for.
type authnRequest struct {
	ID         string
	Issuer     string
	ACSURL     string
	ForceAuthn bool
}

func parseRedirectRequest(encoded string) (authnRequest, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return authnRequest{}, fmt.Errorf("SAMLRequest is not base64: %w", err)
	}
	inflated, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(raw)), 1<<20))
	if err != nil {
		return authnRequest{}, fmt.Errorf("SAMLRequest does not inflate: %w", err)
	}
	document := etree.NewDocument()
	if err := document.ReadFromBytes(inflated); err != nil {
		return authnRequest{}, fmt.Errorf("SAMLRequest is not XML: %w", err)
	}
	root := document.Root()
	if root == nil || root.Tag != "AuthnRequest" {
		return authnRequest{}, errors.New("SAMLRequest is not an AuthnRequest")
	}
	request := authnRequest{
		ID:     root.SelectAttrValue("ID", ""),
		ACSURL: root.SelectAttrValue("AssertionConsumerServiceURL", ""),
		// xs:boolean: "true" or "1".
		ForceAuthn: root.SelectAttrValue("ForceAuthn", "") == "true" || root.SelectAttrValue("ForceAuthn", "") == "1",
	}
	if issuer := root.SelectElement("Issuer"); issuer != nil {
		request.Issuer = issuer.Text()
	}
	if request.ID == "" || request.ACSURL == "" || request.Issuer == "" {
		return authnRequest{}, fmt.Errorf("AuthnRequest lacks ID, ACS URL or Issuer: %s", inflated)
	}
	return request, nil
}

var postForm = template.Must(template.New("post").Parse(`<!doctype html>
<html><body onload="document.forms[0].submit()">
<form method="post" action="{{.ACS}}">
<input type="hidden" name="SAMLResponse" value="{{.Response}}">
{{if .RelayState}}<input type="hidden" name="RelayState" value="{{.RelayState}}">{{end}}
<noscript><button type="submit">Continue</button></noscript>
</form></body></html>`))

// signInForm asks for the person when neither SignInAs nor login_hint names
// one. It submits to /sso again with the same request and a login_hint.
var signInForm = template.Must(template.New("sign-in").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>E2E SAML identity provider</title></head>
<body><form method="get" action="sso">
<input type="hidden" name="SAMLRequest" value="{{.Request}}">
{{if .RelayState}}<input type="hidden" name="RelayState" value="{{.RelayState}}">{{end}}
<label>Email <input type="email" name="login_hint" required></label>
<button type="submit">Sign in</button>
</form></body></html>`))

// hintedSubject is the login_hint when it is one plain address.
func hintedSubject(hint string) string {
	address, err := mail.ParseAddress(hint)
	if err != nil || address.Name != "" || address.Address != hint {
		return ""
	}
	return hint
}

// authnInstant is the AuthnInstant to state for subject: now when the
// request forces a new authentication or the person has none here yet, else
// the earlier one. It counts the answer.
func (idp *IdP) authnInstant(subject string, force bool, now time.Time) time.Time {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.requests++
	if force {
		idp.forced++
	}
	at, ok := idp.authenticated[subject]
	if force || !ok {
		at = now
		idp.authenticated[subject] = at
	}
	return at
}

func (idp *IdP) sso(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	request, err := parseRedirectRequest(query.Get("SAMLRequest"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	idp.mu.Lock()
	subject, audience := idp.subject, idp.audience
	idp.mu.Unlock()
	if subject == "" {
		subject = hintedSubject(query.Get("login_hint"))
	}
	if subject == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = signInForm.Execute(w, map[string]string{"Request": query.Get("SAMLRequest"), "RelayState": query.Get("RelayState")})
		return
	}
	if audience == "" {
		audience = request.Issuer
	}
	now := time.Now().UTC()
	response, err := idp.response(request, subject, audience, now, idp.authnInstant(subject, request.ForceAuthn, now))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = postForm.Execute(w, map[string]string{
		"ACS":        request.ACSURL,
		"Response":   base64.StdEncoding.EncodeToString(response),
		"RelayState": query.Get("RelayState"),
	})
}

func newID() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	return fmt.Sprintf("_%x", raw)
}

// response builds a Response whose Assertion is signed (enveloped, exclusive
// C14N), with the Signature placed after the assertion's Issuer as the SAML
// schema orders it. authenticated is the AuthnInstant.
func (idp *IdP) response(request authnRequest, subject, audience string, now, authenticated time.Time) ([]byte, error) {
	instant := now.Format(time.RFC3339)
	expires := now.Add(5 * time.Minute).Format(time.RFC3339)

	assertion := etree.NewElement("saml:Assertion")
	assertion.CreateAttr("xmlns:saml", assertionNS)
	assertion.CreateAttr("ID", newID())
	assertion.CreateAttr("Version", "2.0")
	assertion.CreateAttr("IssueInstant", instant)
	assertion.CreateElement("saml:Issuer").SetText(idp.EntityID)
	subjectElement := assertion.CreateElement("saml:Subject")
	nameID := subjectElement.CreateElement("saml:NameID")
	nameID.CreateAttr("Format", "urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress")
	nameID.SetText(subject)
	confirmation := subjectElement.CreateElement("saml:SubjectConfirmation")
	confirmation.CreateAttr("Method", "urn:oasis:names:tc:SAML:2.0:cm:bearer")
	data := confirmation.CreateElement("saml:SubjectConfirmationData")
	data.CreateAttr("InResponseTo", request.ID)
	data.CreateAttr("NotOnOrAfter", expires)
	data.CreateAttr("Recipient", request.ACSURL)
	conditions := assertion.CreateElement("saml:Conditions")
	conditions.CreateAttr("NotBefore", now.Add(-time.Minute).Format(time.RFC3339))
	conditions.CreateAttr("NotOnOrAfter", expires)
	conditions.CreateElement("saml:AudienceRestriction").CreateElement("saml:Audience").SetText(audience)
	statement := assertion.CreateElement("saml:AuthnStatement")
	statement.CreateAttr("AuthnInstant", authenticated.Format(time.RFC3339))
	statement.CreateAttr("SessionIndex", newID())
	statement.CreateElement("saml:AuthnContext").CreateElement("saml:AuthnContextClassRef").
		SetText("urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport")
	attribute := assertion.CreateElement("saml:AttributeStatement").CreateElement("saml:Attribute")
	attribute.CreateAttr("Name", "email")
	attribute.CreateElement("saml:AttributeValue").SetText(subject)

	signing := dsig.NewDefaultSigningContext(dsig.TLSCertKeyStore(idp.cert))
	signing.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err := signing.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		return nil, err
	}
	// The schema orders the Signature right after the assertion's Issuer.
	// Build it over the unsigned assertion and insert it there: appending
	// (SignEnveloped) and then moving the element afterwards does not verify.
	signature, err := signing.ConstructSignature(assertion, true)
	if err != nil {
		return nil, fmt.Errorf("sign the assertion: %w", err)
	}
	signed := assertion.Copy()
	signed.InsertChildAt(1, signature)

	response := etree.NewElement("samlp:Response")
	response.CreateAttr("xmlns:samlp", protocolNS)
	response.CreateAttr("xmlns:saml", assertionNS)
	response.CreateAttr("ID", newID())
	response.CreateAttr("Version", "2.0")
	response.CreateAttr("IssueInstant", instant)
	response.CreateAttr("Destination", request.ACSURL)
	response.CreateAttr("InResponseTo", request.ID)
	response.CreateElement("saml:Issuer").SetText(idp.EntityID)
	response.CreateElement("samlp:Status").CreateElement("samlp:StatusCode").
		CreateAttr("Value", "urn:oasis:names:tc:SAML:2.0:status:Success")
	response.AddChild(signed)

	document := etree.NewDocument()
	document.SetRoot(response)
	return document.WriteToBytes()
}

func selfSigned() (tls.Certificate, string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "elitea test SAML IdP"},
		NotBefore:    time.Now().Add(-time.Hour),
		// A local E2E stack can stay up for days; the key is regenerated on
		// every start, and the stack registers the new certificate.
		NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, certPEM, nil
}
