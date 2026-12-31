package seed

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// The seed signs every user in the way a browser does, through the installation's
// OpenID Connect login, and the only identity provider it can do that with is the
// TEST one (oidc-provider-mock), whose sign-in page asks for a "Subject" and
// signs in whatever name is typed. A real provider has no such page, so this
// tool cannot sign anybody in at a real installation: the page it finds is also
// the guard (see guard.go).

// loginForm is the test identity provider's authorize form.
type loginForm struct {
	action string
	fields url.Values
	// submit is the name and value of the "Authorize" button, when it has one.
	submitName  string
	submitValue string
}

var (
	formTag     = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	inputTag    = regexp.MustCompile(`(?is)<input\b([^>]*)>`)
	textareaTag = regexp.MustCompile(`(?is)<textarea\b([^>]*)>(.*?)</textarea>`)
	buttonTag   = regexp.MustCompile(`(?is)<button\b([^>]*)>(.*?)</button>`)
	attrPair    = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	htmlTag     = regexp.MustCompile(`(?s)<[^>]*>`)
)

func attributes(raw string) map[string]string {
	out := map[string]string{}
	for _, match := range attrPair.FindAllStringSubmatch(raw, -1) {
		value := match[2]
		if value == "" {
			value = match[3]
		}
		if value == "" {
			value = match[4]
		}
		out[strings.ToLower(match[1])] = html.UnescapeString(value)
	}
	return out
}

// parseLoginForm finds the form that has a `sub` field. The second result is
// false when the page is not the test identity provider's sign-in page.
func parseLoginForm(page string, at *url.URL) (*loginForm, bool) {
	for _, form := range formTag.FindAllStringSubmatch(page, -1) {
		attrs := attributes(form[1])
		fields := url.Values{}
		hasSub := false
		for _, in := range inputTag.FindAllStringSubmatch(form[2], -1) {
			a := attributes(in[1])
			name := a["name"]
			if name == "" {
				continue
			}
			if name == "sub" {
				hasSub = true
			}
			switch strings.ToLower(a["type"]) {
			case "submit", "button", "image", "reset":
				continue
			case "checkbox", "radio":
				if _, checked := a["checked"]; !checked {
					continue
				}
			}
			fields.Set(name, a["value"])
		}
		if !hasSub {
			continue
		}
		for _, ta := range textareaTag.FindAllStringSubmatch(form[2], -1) {
			if name := attributes(ta[1])["name"]; name != "" {
				fields.Set(name, html.UnescapeString(strings.TrimSpace(ta[2])))
			}
		}
		result := &loginForm{fields: fields}
		for _, b := range buttonTag.FindAllStringSubmatch(form[2], -1) {
			a := attributes(b[1])
			label := strings.ToLower(a["value"] + " " + htmlTag.ReplaceAllString(b[2], ""))
			if a["name"] != "" && strings.Contains(label, "authorize") {
				result.submitName, result.submitValue = a["name"], a["value"]
			}
		}
		action := attrs["action"]
		target, err := at.Parse(action)
		if err != nil {
			return nil, false
		}
		result.action = target.String()
		return result, true
	}
	return nil, false
}

var errNotTestIdentityProvider = errors.New("the sign-in page is not the test identity provider's (it has no \"Subject\" form)")

// fetchLoginForm starts a browser sign-in and returns the form the identity
// provider shows, writing nothing anywhere.
func fetchLoginForm(ctx context.Context, c *client) (*loginForm, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/auth/oidc/login", nil)
	if err != nil {
		return nil, err
	}
	response, err := c.hc.Do(request)
	if err != nil {
		return nil, fmt.Errorf("start sign-in: %s", redactURLError(err))
	}
	defer func() { _ = response.Body.Close() }()
	page, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("start sign-in: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("start sign-in: GET /auth/oidc/login ended with %d", response.StatusCode)
	}
	form, ok := parseLoginForm(string(page), response.Request.URL)
	if !ok {
		return nil, errNotTestIdentityProvider
	}
	return form, nil
}

// signIn signs the email in through the test identity provider and leaves the
// session cookie in the client's jar. It returns the user's id.
func signIn(ctx context.Context, c *client, email string) (string, error) {
	form, err := fetchLoginForm(ctx, c)
	if err != nil {
		return "", err
	}
	values := url.Values{}
	for k, v := range form.fields {
		values[k] = v
	}
	values.Set("sub", email)
	if form.submitName != "" {
		values.Set(form.submitName, form.submitValue)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, form.action, strings.NewReader(values.Encode()))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := c.hc.Do(request)
	if err != nil {
		return "", fmt.Errorf("sign in: %s", redactURLError(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	_ = response.Body.Close()
	// The provider redirects back through the installation's callback, which sets
	// the session cookie; the client followed that chain.
	var info struct {
		Authenticated bool   `json:"authenticated"`
		UserID        string `json:"user_id"`
	}
	if err := c.do(ctx, http.MethodGet, "/auth/info", nil, &info); err != nil {
		return "", fmt.Errorf("sign in: reading the session: %w", err)
	}
	if !info.Authenticated || !isGUID(info.UserID) {
		return "", errors.New("sign in: the installation did not accept the sign-in (no session, or a user id that is not a GUID)")
	}
	return info.UserID, nil
}

var guidShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// isGUID is true for a lower-case canonical GUID, the only id form of the
// platform: a number or an empty string is a sign that the installation is not
// the one this tool was written for.
func isGUID(s string) bool { return guidShape.MatchString(strings.ToLower(s)) }
