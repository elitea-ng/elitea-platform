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
//   - When the store cannot be read, the page keeps showing the last text it
//     read (the administrator's wording, or no paragraph if they emptied it);
//     before any successful read, and when no source is composed, it shows
//     the default sentence. The notice is never silently dropped.
//   - What the source returns is kept for disclosureCacheTTL, so a burst of
//     sign-in page loads is one read, and a save shows within that time. One
//     request refreshes at a time and without the lock: the others are
//     served the cached text meanwhile and never wait on a slow store.
//   - A deployment whose chooser redirects straight to its one single
//     sign-on provider renders no page here, so it shows no notice; the
//     identity provider's own sign-in page is where such a deployment puts
//     it (data-protection.mdx says so).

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

	mu         sync.Mutex
	text       string
	loaded     bool // text is what the source last returned
	refreshing bool // one request is reading the source
	expires    time.Time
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
	now := d.now()
	if now.Before(d.expires) || d.refreshing {
		text := d.current()
		d.mu.Unlock()
		return text
	}
	d.refreshing = true
	d.mu.Unlock()

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), disclosureReadTimeout)
	defer cancel()
	text, err := d.source.DisclosureText(readCtx)

	d.mu.Lock()
	defer d.mu.Unlock()
	d.refreshing = false
	// A failure is cached for the same short time, so an outage is not one
	// query per page load; it keeps the last text read (current).
	d.expires = now.Add(disclosureCacheTTL)
	if err != nil {
		return d.current()
	}
	d.text, d.loaded = text, true
	return text
}

// current is the cached text, or the default before any successful read.
// The caller holds d.mu.
func (d *disclosureNotice) current() string {
	if !d.loaded {
		return DefaultDisclosureText
	}
	return d.text
}
