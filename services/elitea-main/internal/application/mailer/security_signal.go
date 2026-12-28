package mailer

// The out-of-band security contact mail (ADR-0058 decision 2, story E0.15b,
// issue 2641): one message per floor-type signal to the address
// main.securitySignals.securityContact names, independent of notification
// routes by design.
//
// The message holds no content. It names the signal type, the severity, the
// time, the project id, the signal's ledger id and event id, and links to
// the console: SecuritySignal has no field that could carry a label value,
// a host name or a user name, and the type, severity and event id are
// checked against their grammars, so a value that is not one is refused and
// nothing is sent.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// securitySignalTemplate is the template pair of the message.
const securitySignalTemplate = "security_signal"

// securitySignalsConsolePath is the console's security signal page.
const securitySignalsConsolePath = consoleaddr.UIBase + "/security/signals"

// SecuritySignal is one floor-type signal for the security contact.
type SecuritySignal struct {
	// ID is the ledger row id; EventID the signal's event id.
	ID      int64
	EventID string
	Type    string
	// Severity is info, low, medium, high or critical.
	Severity string
	Time     time.Time
	// ProjectID is the project; the zero id is the platform.
	ProjectID objectids.ProjectID
}

var (
	securitySignalTypePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$`)
	securitySignalSeverities  = []string{"info", "low", "medium", "high", "critical"}
)

func (s SecuritySignal) validate() error {
	if len(s.Type) > 128 || !securitySignalTypePattern.MatchString(s.Type) {
		return fmt.Errorf("mailer: security signal type is not a signal type")
	}
	if !slices.Contains(securitySignalSeverities, s.Severity) {
		return fmt.Errorf("mailer: security signal severity is not a severity")
	}
	if _, err := uuid.Parse(s.EventID); err != nil || s.ID <= 0 {
		return fmt.Errorf("mailer: security signal ids are not ids")
	}
	return nil
}

// Scope is "platform" or "project <id>", for the message.
func (s SecuritySignal) Scope() string {
	if s.ProjectID.IsZero() {
		return "platform"
	}
	return fmt.Sprintf("project %s", s.ProjectID)
}

// SendSecuritySignal mails one signal to the security contact. With the
// contact empty it sends nothing and answers nil. A signal whose fields are
// not of their grammar is refused and nothing is sent.
func (c *Composer) SendSecuritySignal(ctx context.Context, contact string, signal SecuritySignal) error {
	if strings.TrimSpace(contact) == "" {
		return nil
	}
	if err := signal.validate(); err != nil {
		return err
	}
	send := c.resolve(ctx)
	view := c.securitySignalView(c.brandView(ctx, send.baseURL), send.baseURL, signal)
	return c.send(ctx, send, securitySignalTemplate, contact, "", view)
}

func (c *Composer) securitySignalView(view View, baseURL string, signal SecuritySignal) View {
	view.SecuritySignal = signal
	view.Subject = fmt.Sprintf("%s: security signal %s (%s)", view.ProductName, signal.Type, signal.Severity)
	view.ActionLabel = "Open the security signals"
	view.ActionURL = absolute(baseURL, securitySignalsConsolePath)
	return view
}

// RenderSecuritySignal renders the message without sending, for the tests.
func (c *Composer) RenderSecuritySignal(ctx context.Context, signal SecuritySignal) (subject, html, text string, err error) {
	if err := signal.validate(); err != nil {
		return "", "", "", err
	}
	send := c.resolve(ctx)
	view := c.securitySignalView(c.brandView(ctx, send.baseURL), send.baseURL, signal)
	html, text, err = c.render(securitySignalTemplate, view)
	return view.Subject, html, text, err
}
