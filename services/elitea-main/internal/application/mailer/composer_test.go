package mailer

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2branding "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/branding"
	transport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/mailer"
)

type brandStub struct{ pack *v2branding.Pack }

func (s brandStub) Current(context.Context) v2branding.Snapshot {
	return v2branding.Snapshot{Pack: s.pack}
}

type recordingTransport struct{ sent []transport.Message }

func (r *recordingTransport) Send(_ context.Context, m transport.Message) error {
	r.sent = append(r.sent, m)
	return nil
}

func ptr(s string) *string { return &s }

func brandedPack() *v2branding.Pack {
	pack := v2branding.DefaultPack()
	pack.Product.Name = "Acme <AI>"
	pack.Product.SenderName = ptr("Acme Platform")
	pack.Product.SupportEmail = ptr("help@acme.example")
	pack.Brand.Hue = "#FF6600"
	pack.Brand.OnBrand = ptr("#101010")
	pack.Assets.LogoEmail = ptr("/api/v2/branding/assets/logo-email/" + strings.Repeat("ab", 32) + ".png")
	pack.Typography.FontFamily = `"Inter", Arial`
	pack.Shape.RadiusMd = 12
	return pack
}

func TestSendInvitation_IsBrandedAndEscaped(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, Brand: brandStub{brandedPack()}, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !composer.Configured(context.Background()) {
		t.Fatal("a real transport must report configured")
	}
	err = composer.SendInvitation(context.Background(), Invitation{
		Email: "ada@example.com", Name: "Ada", InvitedBy: "Grace <Ops>", ProjectName: "R&D",
	})
	if err != nil {
		t.Fatalf("SendInvitation: %v", err)
	}
	if len(sink.sent) != 1 {
		t.Fatalf("sent %d messages", len(sink.sent))
	}
	m := sink.sent[0]
	if m.To.Address != "ada@example.com" || m.To.Name != "Ada" || m.FromName != "Acme Platform" {
		t.Fatalf("envelope = %+v", m.To)
	}
	if m.Subject != "You've been invited to Acme <AI>" {
		t.Fatalf("subject = %q", m.Subject)
	}
	for _, want := range []string{
		`<img src="https://ai.acme.example/api/v2/branding/assets/logo-email/`,
		`alt="Acme &lt;AI&gt;"`,
		"Grace &lt;Ops&gt; has invited you",
		"<strong>R&amp;D</strong>",
		"background:#ff6600;color:#101010",
		`href="https://ai.acme.example/"`,
		`mailto:help@acme.example`,
		`font-family:Inter, Arial, Helvetica, Arial, sans-serif`,
		"border-radius:12px",
	} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("html lacks %q:\n%s", want, m.HTML)
		}
	}
	for _, forbidden := range []string{"<AI>", "<Ops>"} {
		if strings.Contains(m.HTML, forbidden) {
			t.Errorf("html carries unescaped %q", forbidden)
		}
	}
	for _, want := range []string{
		"You've been invited to Acme <AI>",
		"Grace <Ops> has invited you to the project \"R&D\".",
		"Sign in with ada@example.com",
		"https://ai.acme.example/",
		"Need help? help@acme.example",
	} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, m.Text)
		}
	}
}

func TestSendInvitation_KeepsFreeTextOnOneLine(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := composer.SendInvitation(context.Background(), Invitation{
		Email: "ada@example.com", InvitedBy: "grace@example.com", ProjectName: "Alpha\r\n\r\nSecond paragraph\u2028third",
	}); err != nil {
		t.Fatalf("SendInvitation: %v", err)
	}
	if want := `to the project "Alpha Second paragraph third".`; !strings.Contains(sink.sent[0].Text, want) {
		t.Fatalf("text part lacks %q:\n%s", want, sink.sent[0].Text)
	}
}

func TestSend_DefaultBrandAndHostileValues(t *testing.T) {
	sink := &recordingTransport{}
	composer, _ := New(Config{Transport: sink, Brand: brandStub{nil}, PublicBaseURL: "https://x.example"})
	if err := composer.SendTest(context.Background(), "ops@example.com"); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if !strings.Contains(sink.sent[0].HTML, ">Elitea AI</p>") || strings.Contains(sink.sent[0].HTML, "<img") {
		t.Fatalf("default brand html:\n%s", sink.sent[0].HTML)
	}

	hostile := v2branding.DefaultPack()
	hostile.Brand.Hue = `#fff" onload="x`
	hostile.Assets.LogoEmail = ptr("https://evil.example/l.png")
	hostile.Typography.FontFamily = "Inter; }"
	hostile.Product.SupportEmail = ptr("Help <help@acme.example>")
	composer, _ = New(Config{Transport: sink, Brand: brandStub{hostile}, PublicBaseURL: "https://x.example"})
	if err := composer.SendModerationDecision(context.Background(), ModerationDecision{Email: "u@example.com", Message: "Your app request has been approved."}); err != nil {
		t.Fatalf("SendModerationDecision: %v", err)
	}
	html := sink.sent[1].HTML
	if strings.Contains(html, "evil.example") || strings.Contains(html, "onload") || strings.Contains(html, "Inter;") || strings.Contains(html, "mailto:") {
		t.Fatalf("hostile values reached the html:\n%s", html)
	}
	if !strings.Contains(html, "background:"+defaultColors.Brand) {
		t.Errorf("brand colour did not fall back to the default")
	}
	if !strings.Contains(html, "Your app request has been approved.") {
		t.Errorf("decision message missing")
	}
}

func TestSend_Refusals(t *testing.T) {
	sink := &recordingTransport{}
	suppressed, _ := New(Config{Transport: sink, Suppressed: true, PublicBaseURL: "https://x.example"})
	if err := suppressed.SendTest(context.Background(), "a@b.example"); !errors.Is(err, ErrSuppressed) || len(sink.sent) != 0 {
		t.Fatalf("shadow mode must refuse without sending: %v, sent %d", err, len(sink.sent))
	}
	if suppressed.Configured(context.Background()) {
		t.Fatal("a suppressed composer must not report configured")
	}

	null, _ := New(Config{})
	if null.Configured(context.Background()) {
		t.Fatal("the null transport must not report configured")
	}
	if err := null.SendTest(context.Background(), "a@b.example"); !errors.Is(err, transport.ErrNotConfigured) {
		t.Fatalf("null transport: %v", err)
	}

	real, _ := New(Config{Transport: sink})
	if err := real.SendTest(context.Background(), "Ada <ada@example.com>"); err == nil {
		t.Fatal("a display-name recipient must be refused")
	}
	if _, err := New(Config{PublicBaseURL: "ftp://x"}); err == nil {
		t.Fatal("a non-http base URL must be refused")
	}
}

// accessNotice is a notice of kind with every field a template can show.
func accessNotice(kind adminaccess.NoticeKind) adminaccess.Notice {
	id := uuid.MustParse("0b5a1c8e-2f41-4c55-9a7e-2d1f3e4a5b6c")
	notice := adminaccess.Notice{
		ID: uuid.New(), Kind: kind, RecipientEmail: "approver@example.com", RecipientName: "Approver",
		ElevationID: id, PersonName: "Grace <Ops>", Level: adminaccess.ElevationLevelAdmin,
		Path: adminaccess.ElevationPathApproved, ReasonCode: adminaccess.ElevationReasonIncident,
		Reason: "the provider is down", ExpiresAt: time.Date(2026, 11, 25, 12, 30, 0, 0, time.UTC),
	}
	switch kind {
	case adminaccess.NoticeRequest:
		notice.ApprovalPath = adminaccess.ElevationApprovalPath(id)
		notice.ApprovalURL = "https://console.acme.example" + notice.ApprovalPath
	case adminaccess.NoticeCriticalChange:
		notice.Action = "identity.sso.trust.manage"
		notice.ActorName = "Ada"
	case adminaccess.NoticeReviewUnauthorized:
		notice.ActorName = "Auditor"
	}
	return notice
}

// Each access notice renders in HTML and text under the brand view: the
// brand colour and product name are in it, user values are escaped, the
// subject carries no reason text, and the request links to its approval
// page under the public origin the sender built it from (ADR-0059 R2.5a).
func TestAccessNoticesRenderWithTheBrandView(t *testing.T) {
	composer, err := New(Config{Transport: &recordingTransport{}, Brand: brandStub{brandedPack()},
		PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	kinds := AccessNoticeKinds()
	if len(kinds) != 6 {
		t.Fatalf("kinds = %v, want the six elevation kinds", kinds)
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			notice := accessNotice(kind)
			subject, html, text, err := composer.RenderAccessNotice(context.Background(), notice)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if !strings.HasPrefix(subject, "Acme <AI>: ") || strings.Contains(subject, "provider is down") {
				t.Errorf("subject = %q", subject)
			}
			for _, want := range []string{"background:#ff6600;color:#101010", `alt="Acme &lt;AI&gt;"`} {
				if !strings.Contains(html, want) {
					t.Errorf("html lacks %q:\n%s", want, html)
				}
			}
			if strings.Contains(html, "<Ops>") || strings.Contains(html, "<deploy>") {
				t.Errorf("html carries an unescaped value:\n%s", html)
			}
			if strings.TrimSpace(text) == "" || strings.Contains(text, "&lt;") {
				t.Errorf("text = %q", text)
			}
			for _, want := range []string{"Grace <Ops>", "Reason code: incident", "Reason: the provider is down",
				"2026-11-25 12:30 UTC"} {
				if !strings.Contains(text, want) {
					t.Errorf("text lacks %q:\n%s", want, text)
				}
			}
		})
	}

	request := accessNotice(adminaccess.NoticeRequest)
	_, html, text, err := composer.RenderAccessNotice(context.Background(), request)
	if err != nil {
		t.Fatalf("render the request: %v", err)
	}
	link := "https://console.acme.example/admin/app/break-glass/requests/0b5a1c8e-2f41-4c55-9a7e-2d1f3e4a5b6c"
	if !strings.Contains(html, `href="`+link+`"`) || !strings.Contains(text, link) {
		t.Errorf("the request does not link to the approval page under the public origin:\n%s\n%s", html, text)
	}
	// Without a public origin the link falls back to the mailer's resolved
	// origin, never to a relative or request-derived one.
	request.ApprovalURL = ""
	if _, html, _, _ = composer.RenderAccessNotice(context.Background(), request); !strings.Contains(html,
		`href="https://ai.acme.example/admin/app/break-glass/requests/0b5a1c8e-2f41-4c55-9a7e-2d1f3e4a5b6c"`) {
		t.Errorf("fallback link missing:\n%s", html)
	}
	// A recipient who may not read the reason gets the code only.
	request.Reason = ""
	if _, _, text, _ = composer.RenderAccessNotice(context.Background(), request); strings.Contains(text, "Reason: ") ||
		!strings.Contains(text, "Reason code: incident") {
		t.Errorf("reason without permission:\n%s", text)
	}
}

// An activation with approval off, or by the sealed credential, says that no
// approver was involved; an approved one does not.
func TestActivationNoticeSaysWhenNoApproverWasInvolved(t *testing.T) {
	composer, _ := New(Config{Transport: &recordingTransport{}, PublicBaseURL: "https://x.example"})
	for path, want := range map[string]string{
		adminaccess.ElevationPathSelf:     "No approver was involved: approval is switched off.",
		adminaccess.ElevationPathSealed:   "No approver was involved: the sealed credential was used.",
		adminaccess.ElevationPathApproved: "",
	} {
		notice := accessNotice(adminaccess.NoticeActivation)
		notice.Path = path
		_, html, text, err := composer.RenderAccessNotice(context.Background(), notice)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if want == "" {
			if strings.Contains(text, "No approver") || strings.Contains(html, "No approver") {
				t.Errorf("%s: says no approver:\n%s", path, text)
			}
			continue
		}
		if !strings.Contains(text, want) || !strings.Contains(html, want) {
			t.Errorf("%s: lacks %q:\n%s\n%s", path, want, text, html)
		}
	}
}

func TestSendAccessNoticeSendsOneMessage(t *testing.T) {
	sink := &recordingTransport{}
	composer, _ := New(Config{Transport: sink, PublicBaseURL: "https://x.example"})
	if err := composer.SendAccessNotice(context.Background(), accessNotice(adminaccess.NoticeActivation)); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(sink.sent) != 1 || sink.sent[0].To.Address != "approver@example.com" ||
		sink.sent[0].Subject != "Elitea AI: break-glass access started" {
		t.Fatalf("sent = %+v", sink.sent)
	}
	if err := composer.SendAccessNotice(context.Background(),
		adminaccess.Notice{Kind: "other", RecipientEmail: "a@b.example"}); err == nil {
		t.Fatal("an unknown kind was sent")
	}
}

// --- The immediate e-mail of a security signal route (ADR-0058 decision 9,
// --- story E5.6c, issue 2672).

const routeNoticeEventID = "3f1c2b4a-5d6e-4f70-8192-a3b4c5d6e7f8"

func routeNotice() SignalNotice {
	return SignalNotice{
		EventID: routeNoticeEventID, Type: "derived.secret_exposure", Category: "derived",
		Severity: "high", Confidence: "medium", ProjectID: objectids.ProjectIDFromTestNumber(7), ProjectName: "Payments",
		Time: time.Date(2026, 12, 9, 10, 15, 0, 0, time.UTC), ConsoleLink: true, InvolvesPerson: true,
	}
}

// signalNoticeTextGolden is the whole text part of a route's e-mail under
// the branded pack: the listed fields and nothing more.
const signalNoticeTextGolden = `Security signal - Acme <AI>

A security signal was recorded that matches a notification route you are a recipient of.

Severity: high
Type: derived.secret_exposure
Category: derived
Confidence: medium
Where: project Payments
Time: 2026-12-09 10:15:00 UTC
A person is involved; this message does not name them.

Review it in the console:
https://ai.acme.example/admin/app/security/signals/3f1c2b4a-5d6e-4f70-8192-a3b4c5d6e7f8

Need help? help@acme.example
`

func TestSignalNoticeRendersWithTheBrandAndOnlyItsFields(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, Brand: brandStub{brandedPack()}, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := composer.SendSignalNotice(context.Background(), "auditor@acme.example", routeNotice()); err != nil {
		t.Fatalf("SendSignalNotice: %v", err)
	}
	if len(sink.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sink.sent))
	}
	m := sink.sent[0]
	if m.Text != signalNoticeTextGolden {
		t.Fatalf("text part:\n%s\nwant:\n%s", m.Text, signalNoticeTextGolden)
	}
	if m.Subject != "Acme <AI>: high security signal derived.secret_exposure" {
		t.Fatalf("subject %q", m.Subject)
	}
	if m.FromName != "Acme Platform" {
		t.Fatalf("sender name %q, want the pack's", m.FromName)
	}
	for _, want := range []string{"#ff6600", "Acme &lt;AI&gt;", "derived.secret_exposure", "project Payments",
		"https://ai.acme.example/admin/app/security/signals/" + routeNoticeEventID} {
		if !strings.Contains(m.HTML, want) {
			t.Fatalf("the html part lacks %q", want)
		}
	}
}

// The notice type is the list of fields the message may carry: a field
// added to it is a field added to every route's e-mail, and must be added
// here on purpose.
func TestSignalNoticeHasNoFieldBeyondTheList(t *testing.T) {
	want := []string{"EventID", "Type", "Category", "Severity", "Confidence", "ProjectID", "ProjectName",
		"Time", "ConsoleLink", "InvolvesPerson"}
	typ := reflect.TypeFor[SignalNotice]()
	var got []string
	for i := range typ.NumField() {
		got = append(got, typ.Field(i).Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SignalNotice fields %v, want %v", got, want)
	}
}

func TestSignalNoticeWithoutConsoleLinkOrProjectNameOrPerson(t *testing.T) {
	composer, err := New(Config{Transport: &recordingTransport{}, PublicBaseURL: "https://ai.acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	notice := routeNotice()
	notice.ConsoleLink, notice.InvolvesPerson, notice.ProjectName, notice.Confidence = false, false, "  \x07 ", ""
	_, html, text, err := composer.RenderSignalNotice(context.Background(), notice)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{html, text} {
		if strings.Contains(part, "/security/signals") || strings.Contains(part, "person") || strings.Contains(part, "Confidence") {
			t.Fatalf("the message carries a link, a person or an empty confidence:\n%s", part)
		}
		if !strings.Contains(part, "project 7") || !strings.Contains(part, "Sign in to review the signal.") {
			t.Fatalf("the message does not name the project by id or ask to sign in:\n%s", part)
		}
	}
	notice.ProjectID = objectids.ProjectIDFromTestNumber(0)
	if _, _, text, err = composer.RenderSignalNotice(context.Background(), notice); err != nil || !strings.Contains(text, "Where: the platform") {
		t.Fatalf("platform notice: %v\n%s", err, text)
	}
}

func TestSignalNoticeRefusesValuesOutsideTheirGrammar(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, PublicBaseURL: "https://ai.acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*SignalNotice){
		"type":       func(n *SignalNotice) { n.Type = "derived.secret_exposure ghp_planted" },
		"category":   func(n *SignalNotice) { n.Category = "Derived<b>" },
		"severity":   func(n *SignalNotice) { n.Severity = "urgent" },
		"confidence": func(n *SignalNotice) { n.Confidence = "certain" },
		"event id":   func(n *SignalNotice) { n.EventID = "not-a-uuid" },
		"project":    func(n *SignalNotice) { n.ProjectID = -1 },
	} {
		notice := routeNotice()
		mutate(&notice)
		if err := composer.SendSignalNotice(context.Background(), "auditor@acme.example", notice); err == nil {
			t.Fatalf("%s: a notice outside its grammar was sent", name)
		}
	}
	if len(sink.sent) != 0 {
		t.Fatalf("sent %d refused messages", len(sink.sent))
	}
}

func TestSignalNoticeIsSuppressedOnAShadowDeploymentAndNotConfiguredWithoutTransport(t *testing.T) {
	sink := &recordingTransport{}
	shadow, err := New(Config{Transport: sink, Suppressed: true, PublicBaseURL: "https://ai.acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	if err := shadow.SendSignalNotice(context.Background(), "auditor@acme.example", routeNotice()); !errors.Is(err, ErrSuppressed) {
		t.Fatalf("shadow deployment: %v, want ErrSuppressed", err)
	}
	if len(sink.sent) != 0 {
		t.Fatal("a shadow deployment sent the message")
	}
	null, err := New(Config{Transport: transport.NullTransport{}, PublicBaseURL: "https://ai.acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	if err := null.SendSignalNotice(context.Background(), "auditor@acme.example", routeNotice()); !errors.Is(err, transport.ErrNotConfigured) {
		t.Fatalf("no transport: %v, want ErrNotConfigured", err)
	}
}

// --- The daily digest of a security signal route (ADR-0058 decision 9,
// --- story E5.7, issue 2409).

func routeDigest() SignalDigest {
	return SignalDigest{
		Total:       5,
		BySeverity:  []DigestCount{{Name: "critical", Count: 1}, {Name: "high", Count: 4}},
		ByType:      []DigestCount{{Name: "content.prompt_injection", Count: 3}, {Name: "derived.secret_exposure", Count: 2}},
		ConsoleLink: true,
	}
}

// signalDigestTextGolden is the whole text part of a route's digest under
// the branded pack: the counts, the link and nothing more.
const signalDigestTextGolden = `Daily security digest - Acme <AI>

5 security signals matched a notification route you are a recipient of since the last digest.

By severity:
  critical: 1
  high: 4

By type:
  content.prompt_injection: 3
  derived.secret_exposure: 2

Review them in the console:
https://ai.acme.example/admin/app/security/signals

Need help? help@acme.example
`

func TestSignalDigestRendersCountsAndALinkOnly(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, Brand: brandStub{brandedPack()}, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := composer.SendSignalDigest(context.Background(), "auditor@acme.example", routeDigest()); err != nil {
		t.Fatalf("SendSignalDigest: %v", err)
	}
	if len(sink.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sink.sent))
	}
	m := sink.sent[0]
	if m.Text != signalDigestTextGolden {
		t.Fatalf("text part:\n%s\nwant:\n%s", m.Text, signalDigestTextGolden)
	}
	if m.Subject != "Acme <AI>: daily security digest, 5 signals" {
		t.Fatalf("subject %q", m.Subject)
	}
	for _, want := range []string{"#ff6600", "content.prompt_injection", "derived.secret_exposure",
		"https://ai.acme.example/admin/app/security/signals\""} {
		if !strings.Contains(m.HTML, want) {
			t.Fatalf("the html part lacks %q", want)
		}
	}
}

// The digest type is the list of fields the message may carry: counts and
// whether there is a link. A field added to it is added to every digest.
func TestSignalDigestHasNoFieldBeyondTheList(t *testing.T) {
	want := []string{"Total", "BySeverity", "ByType", "OtherTypes", "ConsoleLink"}
	typ := reflect.TypeFor[SignalDigest]()
	var got []string
	for i := range typ.NumField() {
		got = append(got, typ.Field(i).Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SignalDigest fields %v, want %v", got, want)
	}
	count := reflect.TypeFor[DigestCount]()
	if count.NumField() != 2 || count.Field(0).Name != "Name" || count.Field(1).Name != "Count" {
		t.Fatalf("DigestCount has fields beyond Name and Count")
	}
}

func TestSignalDigestWithoutConsoleLinkAndWithOtherTypes(t *testing.T) {
	composer, err := New(Config{Transport: &recordingTransport{}, PublicBaseURL: "https://ai.acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	digest := routeDigest()
	digest.ConsoleLink = false
	digest.ByType, digest.OtherTypes = digest.ByType[:1], 2
	_, html, text, err := composer.RenderSignalDigest(context.Background(), digest)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{html, text} {
		if strings.Contains(part, "/security/signals") || !strings.Contains(part, "Sign in to review the signals.") ||
			!strings.Contains(part, "other types") {
			t.Fatalf("the digest carries a link, or lacks the sign-in line or the other types:\n%s", part)
		}
	}
	one := SignalDigest{Total: 1, BySeverity: []DigestCount{{Name: "high", Count: 1}},
		ByType: []DigestCount{{Name: "content.prompt_injection", Count: 1}}}
	if subject, _, _, err := composer.RenderSignalDigest(context.Background(), one); err != nil ||
		subject != "Elitea AI: daily security digest, 1 signal" {
		t.Fatalf("one-signal subject %q: %v", subject, err)
	}
}

func TestSignalDigestRefusesAShapeItIsNot(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, PublicBaseURL: "https://ai.acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*SignalDigest){
		"empty":          func(d *SignalDigest) { *d = SignalDigest{} },
		"severity":       func(d *SignalDigest) { d.BySeverity[0].Name = "urgent" },
		"type":           func(d *SignalDigest) { d.ByType[0].Name = "content.prompt_injection ghp_planted" },
		"severity count": func(d *SignalDigest) { d.BySeverity[1].Count = 3 },
		"type count":     func(d *SignalDigest) { d.ByType[1].Count = 9 },
		"zero count":     func(d *SignalDigest) { d.ByType = append(d.ByType, DigestCount{Name: "access.authz_denied"}) },
		"negative other": func(d *SignalDigest) { d.OtherTypes = -1 },
	} {
		digest := routeDigest()
		digest.BySeverity = slices.Clone(digest.BySeverity)
		digest.ByType = slices.Clone(digest.ByType)
		mutate(&digest)
		if err := composer.SendSignalDigest(context.Background(), "auditor@acme.example", digest); err == nil {
			t.Fatalf("%s: a digest outside its shape was sent", name)
		}
	}
	if len(sink.sent) != 0 {
		t.Fatalf("sent %d refused messages", len(sink.sent))
	}
}
