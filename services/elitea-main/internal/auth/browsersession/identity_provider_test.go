package browsersession

import "testing"

// A session stores only a provider key in the form the idp_id column admits
// (shared 0314): anything else could forge a field of the lifecycle audit
// row's entity name, so it is dropped.
func TestIdentityProviderKeyAdmitsOnlyTheKeyForm(t *testing.T) {
	long := make([]byte, maxIdentityProviderKey+1)
	for i := range long {
		long[i] = 'a'
	}
	for key, want := range map[string]string{
		"corporate_sso":      "corporate_sso",
		"okta2":              "okta2",
		"":                   "",
		"@environment":       "",
		"Corporate":          "",
		"x reason=absolute":  "",
		"a=b":                "",
		"_leading":           "",
		"trailing_":          "",
		"double__underscore": "",
		string(long[:128]):   string(long[:128]),
		string(long):         "",
	} {
		if got := IdentityProviderKey(key); got != want {
			t.Errorf("IdentityProviderKey(%q) = %q, want %q", key, got, want)
		}
		if got := identityProviderParameter(key); (want == "") != (got == nil) {
			t.Errorf("identityProviderParameter(%q) = %v", key, got)
		}
	}
}
