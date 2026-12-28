package api

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/emailsettings"
)

// emailFacts answers plan_branding_and_email what it reads of the e-mail
// settings: the stored layer over the environment's, from the same resolver the
// save route and the mailer use. It reads rows and the vault's presence of a
// login secret; it never reads the secret and never connects to a relay.
type emailFacts struct{ resolver *emailsettings.Resolver }

func newEmailFacts(resolver *emailsettings.Resolver) emailFacts {
	return emailFacts{resolver: resolver}
}

func (f emailFacts) Resolution(ctx context.Context) (emailsettings.Resolution, bool) {
	if f.resolver == nil || !f.resolver.Store().Ready() {
		return emailsettings.Resolution{}, false
	}
	return f.resolver.Resolve(ctx), true
}
