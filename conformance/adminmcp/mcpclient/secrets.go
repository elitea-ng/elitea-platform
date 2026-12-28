package mcpclient

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// credentialShape is what a native credential looks like: the prefix of an
// access token, a refresh token or an authorization code, and the 43
// characters of 32 random bytes (nativeauth/credential.go). A page that
// shows one is wrong whoever the credential belongs to.
var credentialShape = regexp.MustCompile(`eln(?:at|rt|ac)_[A-Za-z0-9_-]{43}`)

// Secrets is every credential this run has held. Scan answers an error that
// names the page and never the value, so a failure cannot print a token.
type Secrets struct {
	mu     sync.Mutex
	values map[string]struct{}
}

// NewSecrets returns an empty set.
func NewSecrets() *Secrets { return &Secrets{values: map[string]struct{}{}} }

// Add remembers a credential.
func (s *Secrets) Add(value string) {
	if value == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[value] = struct{}{}
}

// Scan fails when body holds a credential this run has held or anything in the
// shape of one. where names the page or the response for the message.
func (s *Secrets) Scan(where string, body []byte) error {
	text := string(body)
	if credentialShape.MatchString(text) {
		return fmt.Errorf("%s shows a credential (the shape of a native token or code)", where)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for value := range s.values {
		if strings.Contains(text, value) {
			return fmt.Errorf("%s shows a credential this run holds", where)
		}
	}
	return nil
}
