package signaltest

// Main's own egress refusals in the no-content journey (ADR-0058 E3.5a,
// issue 2373): real guards of internal/infra/egress refuse destinations
// whose path, query, userinfo and fragment carry the marker texts, and
// whose host position holds a marker text; the production observer derives the
// signals and they are stored. Nothing but the host, the port, the reason
// and the surface may reach a row: a marker text in the host position is
// not a host and is dropped.

import (
	"context"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "egress-main", Trigger: triggerEgressMain})
}

// journeyResolver resolves every name to the metadata address, so each
// destination is refused on its address.
type journeyResolver struct{}

func (journeyResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
}

func triggerEgressMain(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	var (
		mu       sync.Mutex
		refusals []egress.Refusal
	)
	observe := func(_ context.Context, r egress.Refusal) {
		mu.Lock()
		defer mu.Unlock()
		refusals = append(refusals, r)
	}
	g := egress.NewForSurface(egress.SurfaceWebhook, nil,
		egress.WithResolver(journeyResolver{}), egress.WithRefusalObserver(observe))
	planted := "https://" + url.UserPassword(m.Secret, m.SecretText()).String() + "@hooks.example/" +
		url.PathEscape(m.PromptText()) + "?token=" + url.QueryEscape(m.SecretText()) + "#" + url.QueryEscape(m.ToolResultText())
	ctx = egress.WithProject(ctx, Project)
	for _, destination := range []string{
		planted,
		"ftp://hooks.example/" + url.PathEscape(m.ToolResultText()),
		"https://" + url.PathEscape(m.PromptText()) + "/x",
		"https://" + m.PromptText() + "/x",
	} {
		_ = g.Validate(ctx, destination)
	}
	g.WithSurface(egress.SurfaceToolkitCheck).HostNotAllowed(ctx, planted)
	_ = g.WithSurface(egress.SurfaceDBAction).ValidateHostPort(ctx, m.SecretText(), 5432)
	var inputs []securitysignal.Input
	for _, r := range refusals {
		if in, ok := securitysignal.EgressRefusalInput(r, objectids.UserID{}, time.Now()); ok {
			inputs = append(inputs, in)
		}
	}
	return ingest(ctx, env, inputs)
}
