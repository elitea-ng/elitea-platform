package mailer

// The daily digest of a security signal notification route (ADR-0058
// decision 9, story E5.7, issue 2409): one message per (route, recipient,
// day) for a route that lists the email_digest channel, sent by the
// notification dispatcher (internal/securitysignal/notify).
//
// The message holds counts and a link, and nothing else: how many signals
// the route matched since the last digest, how many of each severity and of
// each type, and, for a recipient who may open the admin console, a link to
// the signal list. No signal id, no project, no time of a signal, no person
// and no label value. The severities and types are checked against their
// grammars and the counts must add up, so a digest that is not of its shape
// is refused and nothing is sent.

import (
	"context"
	"fmt"
	"slices"
)

// securitySignalDigestTemplate is the template pair of the message.
const securitySignalDigestTemplate = "security_signal_digest"

// MaxDigestTypes bounds the types a digest lists; the rest are counted in
// OtherTypes.
const MaxDigestTypes = 50

// DigestCount is one line of a digest: a severity or a type, and how many.
type DigestCount struct {
	Name  string
	Count int
}

// SignalDigest is one route's digest for one recipient.
type SignalDigest struct {
	// Total is the number of signals in the digest.
	Total int
	// BySeverity counts the signals by severity, the most severe first;
	// only severities with signals.
	BySeverity []DigestCount
	// ByType counts the signals by type, the most frequent first, at most
	// MaxDigestTypes.
	ByType []DigestCount
	// OtherTypes counts the signals of the types past MaxDigestTypes.
	OtherTypes int
	// ConsoleLink is true when the recipient may open the signal list in
	// the admin console (a holder of the central view permission).
	ConsoleLink bool
}

func (d SignalDigest) validate() error {
	if d.Total <= 0 {
		return fmt.Errorf("mailer: a security signal digest has no signal")
	}
	severities := 0
	for _, c := range d.BySeverity {
		if !slices.Contains(securitySignalSeverities, c.Name) || c.Count <= 0 {
			return fmt.Errorf("mailer: security signal digest severity is not a severity")
		}
		severities += c.Count
	}
	if len(d.ByType) > MaxDigestTypes || d.OtherTypes < 0 {
		return fmt.Errorf("mailer: security signal digest lists too many types")
	}
	types := d.OtherTypes
	for _, c := range d.ByType {
		if len(c.Name) > 128 || !securitySignalTypePattern.MatchString(c.Name) || c.Count <= 0 {
			return fmt.Errorf("mailer: security signal digest type is not a signal type")
		}
		types += c.Count
	}
	if severities != d.Total || types != d.Total {
		return fmt.Errorf("mailer: security signal digest counts do not add up")
	}
	return nil
}

// SendSignalDigest mails one route digest to one recipient. A digest that
// is not of its shape is refused and nothing is sent. On a shadow
// deployment it renders and returns ErrSuppressed; with no transport it
// returns the transport's ErrNotConfigured.
func (c *Composer) SendSignalDigest(ctx context.Context, to string, digest SignalDigest) error {
	if err := digest.validate(); err != nil {
		return err
	}
	send := c.resolve(ctx)
	view := c.signalDigestView(c.brandView(ctx, send.baseURL), send.baseURL, digest)
	return c.send(ctx, send, securitySignalDigestTemplate, to, "", view)
}

// RenderSignalDigest renders the message without sending, for the tests.
func (c *Composer) RenderSignalDigest(ctx context.Context, digest SignalDigest) (subject, html, text string, err error) {
	if err := digest.validate(); err != nil {
		return "", "", "", err
	}
	send := c.resolve(ctx)
	view := c.signalDigestView(c.brandView(ctx, send.baseURL), send.baseURL, digest)
	html, text, err = c.render(securitySignalDigestTemplate, view)
	return view.Subject, html, text, err
}

func (c *Composer) signalDigestView(view View, baseURL string, digest SignalDigest) View {
	view.SignalDigest = digest
	noun := "signals"
	if digest.Total == 1 {
		noun = "signal"
	}
	view.Subject = fmt.Sprintf("%s: daily security digest, %d %s", view.ProductName, digest.Total, noun)
	if digest.ConsoleLink {
		view.ActionLabel = "Open the signal list"
		view.ActionURL = absolute(baseURL, securitySignalsConsolePath)
	}
	return view
}
