package adminmcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The read of the e-mail settings answers whether a login secret is set and
// never the secret: the answer is cut to the fields of the contract, so even a
// route that put the secret in its body, under any name, would not pass it on.
func TestTheEmailSettingsReadNeverHoldsTheLoginSecret(t *testing.T) {
	const secret = "s3cr3t-relay-password-0042"
	r := newReadRig(t, adminaccess.PlatformEmailManage)
	r.getter.reply.Body = []byte(`{"settings":{"host":"smtp.example.org","port":587,"username":"mailer","tls":"starttls",` +
		`"from":"noreply@example.org","reply_to":"","public_base_url":"https://x.example.org","password":"` + secret + `"},` +
		`"effective":{"host":"smtp.example.org","port":587,"username":"mailer","tls":"starttls","from":"noreply@example.org",` +
		`"reply_to":"","public_base_url":"https://x.example.org","smtp_password":"` + secret + `"},` +
		`"sources":{"host":"database"},"password_set":true,"password_source":"database","relay_login_set":true,"relay_login_source":"database","configured":true,` +
		`"password":"` + secret + `","smtp_login":"` + secret + `"}`)
	user := userWith(scopesFor(adminaccess.PlatformEmailManage))
	out, err := r.call(t, "read_platform", user, `{"view":"email_settings"}`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("the secret is in the answer: %s", raw)
	}
	if !strings.Contains(string(raw), `"relay_login_set":true`) || !strings.Contains(string(raw), "smtp.example.org") {
		t.Fatalf("the answer lacks what it should say: %s", raw)
	}
	if len(r.getter.routes) != 1 || r.getter.routes[0] != "/api/v2/console/email/console" {
		t.Fatalf("routes = %v", r.getter.routes)
	}
}
