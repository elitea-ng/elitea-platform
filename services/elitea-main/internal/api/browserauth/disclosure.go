package browserauth

// The security notice on the sign-in pages (ADR-0058 section 7, story E0.13,
// issue 2340).
//
// People who sign in are told that security events are recorded. Both
// sign-in pages, the password page (handler.go) and the single sign-on
// chooser (chooser.go), show one configurable sentence under the form: the
// `disclosure_text` key of the `security_signals` section
// (platformconfig.KeySecuritySignalsDisclosureText).
//
//   - The text reaches the page through html/template auto-escaping and
//     never as template.HTML: it is operator-written, and under the page's
//     strict CSP it must not be able to add a script, a style or a link.
//   - An administrator may empty it; then the page shows no paragraph.
//   - When the store cannot be read, or no source is composed, the page shows
//     the default sentence. The notice is never silently dropped.
//   - What the source returns is kept for disclosureCacheTTL, so a burst of
//     sign-in page loads is one read, and a save shows within that time.

import (
	"context"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// DisclosureSource reads the sentence. It returns "" when an administrator
// emptied it, and an error when the store cannot be read.
// platformconfig.SecurityDisclosureReader satisfies it.
type DisclosureSource interface {
	DisclosureText(ctx context.Context) (string, error)
}

// DefaultDisclosureText is the sentence the pages show before any save and
// whenever the store cannot be read.
const DefaultDisclosureText = platformconfig.DefaultSecurityDisclosureText

// disclosureCacheTTL is how long one read serves the pages.
const disclosureCacheTTL = 15 * time.Second

// disclosureReadTimeout bounds one read, so a slow store delays a sign-in
// page by at most this long (and the page then shows the default).
const disclosureReadTimeout = 2 * time.Second

// disclosureNotice caches what a DisclosureSource returns. The zero value
// with a nil source always answers the default.
type disclosureNotice struct {
	source DisclosureSource
	now    func() time.Time

	mu      sync.Mutex
	text    string
	expires time.Time
}

func newDisclosureNotice(source DisclosureSource) *disclosureNotice {
	return &disclosureNotice{source: source, now: time.Now}
}

// Text is the sentence the page shows now; "" shows no paragraph.
func (d *disclosureNotice) Text(ctx context.Context) string {
	if d == nil || d.source == nil {
		return DefaultDisclosureText
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if now.Before(d.expires) {
		return d.text
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), disclosureReadTimeout)
	defer cancel()
	text, err := d.source.DisclosureText(readCtx)
	if err != nil {
		// Disclosure is never silently dropped: an unreadable store shows
		// the default. The failure is cached for the same short time, so
		// an outage is not one query per page load.
		text = DefaultDisclosureText
	}
	d.text = text
	d.expires = now.Add(disclosureCacheTTL)
	return text
}
