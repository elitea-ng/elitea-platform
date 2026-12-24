package mailer

// The immediate e-mail of a security signal notification route (ADR-0058
// decision 9, story E5.6c, issue 2672): one message per (route, signal,
// recipient), sent by the notification dispatcher
// (internal/securitysignal/notify).
//
// The message holds no content. SignalNotice is built from the same fields
// as the bell row's meta (notify.SignalMeta), and has nothing more: the
// severity, type, category and confidence of the signal, the project's name
// or "the platform", the time and a link to the console. It never names a
// person, not even for a recipient who may see the name in the console:
// a mail leaves the deployment, and the name of an erasure-pending person
// must never leave it. It says only that a person is involved. It never
// carries a label value, a matched text, an excerpt or an e-mail address
// other than the recipient's own in the envelope. The type, category,
// severity, confidence and event id are checked against their grammars, so
// a value that is not one is refused and nothing is sent.
//
// The template pair is security_signal_route; security_signal is the
// security contact's mail (security_signal.go), a different message.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// securitySignalRouteTemplate is the template pair of the message.
const securitySignalRouteTemplate = "security_signal_route"

// signalNoticeProjectNameMax bounds the project name the message shows.
const signalNoticeProjectNameMax = 200

var (
	securitySignalConfidences     = []string{"low", "medium", "high"}
	securitySignalCategoryPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// SignalNotice is one signal for one route recipient.
type SignalNotice struct {
	// EventID is the signal's event id: the console's signal page.
	EventID  string
	Type     string
	Category string
	// Severity is info, low, medium, high or critical.
	Severity string
	// Confidence is low, medium or high; empty when the signal has none.
	Confidence string
	// ProjectID is the project; 0 is the platform. ProjectName is its name
	// when the project has one.
	ProjectID   objectids.ProjectID
	ProjectName string
	Time        time.Time
	// ConsoleLink is true when the recipient may open the signal in the
	// admin console (a holder of the central view permission). Anyone else
	// gets no link: the project view of the signals has no web page yet.
	ConsoleLink bool
	// InvolvesPerson is true when the signal is about a person. The
	// message never says who.
	InvolvesPerson bool
}

func (n SignalNotice) validate() error {
	if len(n.Type) > 128 || !securitySignalTypePattern.MatchString(n.Type) {
		return fmt.Errorf("mailer: security signal type is not a signal type")
	}
	if len(n.Category) > 64 || !securitySignalCategoryPattern.MatchString(n.Category) {
		return fmt.Errorf("mailer: security signal category is not a category")
	}
	if !slices.Contains(securitySignalSeverities, n.Severity) {
		return fmt.Errorf("mailer: security signal severity is not a severity")
	}
	if n.Confidence != "" && !slices.Contains(securitySignalConfidences, n.Confidence) {
		return fmt.Errorf("mailer: security signal confidence is not a confidence")
	}
	if _, err := uuid.Parse(n.EventID); err != nil || n.ProjectID < 0 {
		return fmt.Errorf("mailer: security signal ids are not ids")
	}
	return nil
}

// Where is "the platform" or the project, for the message. A project
// without a usable name is named by its id.
func (n SignalNotice) Where() string {
	if n.ProjectID == 0 {
		return "the platform"
	}
	if name := cleanProjectName(n.ProjectName); name != "" {
		return fmt.Sprintf("project %s", name)
	}
	return fmt.Sprintf("project %d", n.ProjectID)
}

// cleanProjectName drops control characters and bounds the length: a
// project name is chosen by its owner and must not shape the message.
func cleanProjectName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if runes := []rune(name); len(runes) > signalNoticeProjectNameMax {
		name = string(runes[:signalNoticeProjectNameMax])
	}
	return name
}

// SendSignalNotice mails one signal to one route recipient. A notice whose
// fields are not of their grammar is refused and nothing is sent. On a
// shadow deployment it renders and returns ErrSuppressed; with no transport
// it returns the transport's ErrNotConfigured.
func (c *Composer) SendSignalNotice(ctx context.Context, to string, notice SignalNotice) error {
	if err := notice.validate(); err != nil {
		return err
	}
	send := c.resolve(ctx)
	view := c.signalNoticeView(c.brandView(ctx, send.baseURL), send.baseURL, notice)
	return c.send(ctx, send, securitySignalRouteTemplate, to, "", view)
}

// RenderSignalNotice renders the message without sending, for the tests.
func (c *Composer) RenderSignalNotice(ctx context.Context, notice SignalNotice) (subject, html, text string, err error) {
	if err := notice.validate(); err != nil {
		return "", "", "", err
	}
	send := c.resolve(ctx)
	view := c.signalNoticeView(c.brandView(ctx, send.baseURL), send.baseURL, notice)
	html, text, err = c.render(securitySignalRouteTemplate, view)
	return view.Subject, html, text, err
}

func (c *Composer) signalNoticeView(view View, baseURL string, notice SignalNotice) View {
	view.SignalNotice = notice
	view.Subject = fmt.Sprintf("%s: %s security signal %s", view.ProductName, notice.Severity, notice.Type)
	if notice.ConsoleLink {
		view.ActionLabel = "Open the signal"
		view.ActionURL = absolute(baseURL, securitySignalsConsolePath+"/"+notice.EventID)
	}
	return view
}
