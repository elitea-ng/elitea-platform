package seed

import (
	"context"
	"errors"
	"fmt"
	"net/url"
)

// The seed writes thousands of users, projects, agents and conversations into a
// database. It must therefore refuse anything that is not clearly a disposable
// test installation, and it asks for three things before it writes anything:
//
//  1. there is no default target: --base-url is always typed;
//  2. the caller types the target's host a second time in
//     --disposable-test-installation, which says in so many words that this
//     installation may be filled with test data and is thrown away (a host copied
//     from the wrong terminal, or an environment variable that still points at a
//     real installation, does not match what was typed beside it);
//  3. the installation answers with the TEST identity provider's sign-in page.
//     The seed signs users in by typing their address into that page, which only
//     the test provider has; a real installation (a company's single sign-on)
//     cannot be mistaken for it, and the seed has no other way in. No password,
//     key or token is read from the caller at all.
//
// All three are checked, in this order, before the first write; the third is
// the only one that talks to the installation, and it only reads.

// checkDisposable is the guard. It returns nil only when all three hold.
func checkDisposable(ctx context.Context, cfg Config) error {
	if cfg.BaseURL == "" {
		return errors.New("refusing to run: no --base-url (this tool has no default target)")
	}
	target, err := url.Parse(cfg.BaseURL)
	if err != nil || target.Host == "" {
		return errors.New("refusing to run: --base-url is not an origin")
	}
	if cfg.DisposableHost == "" {
		return fmt.Errorf("refusing to run: this tool writes thousands of rows and may only be pointed at a "+
			"disposable test installation. Confirm it with --disposable-test-installation=%s", target.Host)
	}
	if cfg.DisposableHost != target.Host {
		return fmt.Errorf("refusing to run: --disposable-test-installation=%s does not match the host of --base-url (%s)",
			cfg.DisposableHost, target.Host)
	}
	c, err := newClient(cfg.BaseURL, cfg.Sleep)
	if err != nil {
		return err
	}
	if _, err := fetchLoginForm(ctx, c); err != nil {
		if errors.Is(err, errNotTestIdentityProvider) {
			return fmt.Errorf("refusing to run: %w. This is not a test installation, or not one that signs in "+
				"through the test identity provider; nothing was written", err)
		}
		return fmt.Errorf("refusing to run: cannot reach the installation's sign-in: %w", err)
	}
	return nil
}
