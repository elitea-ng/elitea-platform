package configurations_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

// #3900: the credential form rendered the App key in a single-line input,
// which drops every line break of a pasted .pem. The stored value then ran
// header, body and footer together (or joined them with spaces), pem.Decode
// found no block, and Test connection refused a good key. Keys already stored
// that way must sign, in both forms GitHub users hold.
func TestToolkitCheckSignsWithAGitHubAppKeyWhoseLineBreaksWereLost(t *testing.T) {
	key, pkcs1 := testAppKey(t)
	pkcs8 := pkcs8PEM(t, key)

	flatten := map[string]func(string) string{
		"no separator (a single-line input's paste)": func(value string) string {
			return strings.ReplaceAll(value, "\n", "")
		},
		"spaces for line breaks": func(value string) string {
			return strings.ReplaceAll(strings.TrimSpace(value), "\n", " ")
		},
		"escaped \\n sequences": func(value string) string {
			return strings.ReplaceAll(strings.TrimSpace(value), "\n", `\n`)
		},
		"CRLF line breaks": func(value string) string {
			return strings.ReplaceAll(value, "\n", "\r\n")
		},
	}

	for encodingName, encoded := range map[string]string{"PKCS#1": pkcs1, "PKCS#8": pkcs8} {
		for flattenName, flattenWith := range flatten {
			t.Run(encodingName+", "+flattenName, func(t *testing.T) {
				stored := flattenWith(encoded)
				if flattenName != "CRLF line breaks" && strings.Contains(stored, "\n") {
					t.Fatal("the fixture still carries line breaks")
				}
				stub := newProviderStub(t, http.StatusOK)
				checker := handler.NewToolkitConnectionChecker(allowAnyHost())

				outcome := checker.CheckToolkit(context.Background(), "github", map[string]any{
					"base_url":        stub.server.URL,
					"app_id":          "424242",
					"app_private_key": stored,
				})

				if outcome.Reason != handler.ToolkitCheckReasonOK {
					t.Fatalf("a good key whose line breaks were lost must still sign, got %+v", outcome)
				}
				presented := strings.TrimPrefix(stub.lastAuth, "Bearer ")
				parsed, err := jwt.Parse(presented, func(*jwt.Token) (any, error) {
					return &key.PublicKey, nil
				}, jwt.WithValidMethods([]string{"RS256"}))
				if err != nil || !parsed.Valid {
					t.Fatalf("the token must be signed by the stored key: %v", err)
				}
			})
		}
	}
}

// A flattened value that is still not a usable key is refused with the same
// fixed message, and the message carries nothing of it.
func TestToolkitCheckRefusesAFlattenedPEMItCannotReadWithoutEchoingIt(t *testing.T) {
	_, pkcs1 := testAppKey(t)
	flat := strings.ReplaceAll(pkcs1, "\n", "")
	for name, stored := range map[string]string{
		"a body cut short":        flat[:len(flat)/2] + "-----END RSA PRIVATE KEY-----",
		"mismatched armour types": strings.Replace(flat, "-----END RSA PRIVATE KEY-----", "-----END PRIVATE KEY-----", 1),
		"an empty body":           "-----BEGIN RSA PRIVATE KEY----- -----END RSA PRIVATE KEY-----",
		"two blocks run together": flat + flat,
	} {
		t.Run(name, func(t *testing.T) {
			stub := newProviderStub(t, http.StatusOK)
			checker := handler.NewToolkitConnectionChecker(allowAnyHost())

			outcome := checker.CheckToolkit(context.Background(), "github", map[string]any{
				"base_url":        stub.server.URL,
				"app_id":          "424242",
				"app_private_key": stored,
			})

			if outcome.Reason != handler.ToolkitCheckReasonAuthFailed {
				t.Fatalf("an unreadable key must be auth_failed, got %+v", outcome)
			}
			if stub.lastPath != "" {
				t.Fatalf("nothing should have been asked of the provider, asked %q", stub.lastPath)
			}
			if strings.Contains(outcome.Message, "PRIVATE KEY") || strings.Contains(outcome.Message, flat[40:80]) {
				t.Fatalf("the message echoed the key material: %q", outcome.Message)
			}
		})
	}
}

// Two well-formed blocks keep the behaviour pem.Decode always had: the first
// one is read. Normalising must not merge them into one corrupt body.
func TestToolkitCheckStillReadsTheFirstOfTwoWellFormedBlocks(t *testing.T) {
	_, first := testAppKey(t)
	_, second := testAppKey(t)
	stub := newProviderStub(t, http.StatusOK)
	checker := handler.NewToolkitConnectionChecker(allowAnyHost())

	outcome := checker.CheckToolkit(context.Background(), "github", map[string]any{
		"base_url":        stub.server.URL,
		"app_id":          "424242",
		"app_private_key": first + second,
	})

	if outcome.Reason != handler.ToolkitCheckReasonOK {
		t.Fatalf("the first of two well-formed blocks must still sign, got %+v", outcome)
	}
}
