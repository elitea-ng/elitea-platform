// Package rootset builds the roots of the project keys from the environment
// (ADR-0063, decision 3). One root is the active one and wraps new keys. Every
// provider that is configured can open the keys it wrapped, so while keys move
// from one root to another (elitea-main storage-encryption rewrap) both are
// readable, and an operator who removes the old provider's configuration
// before the move is finished gets a refusal to start, not a key that does not open.
//
// There is no fallback between providers: the active one that does not work is
// an error, never a quiet switch to the ring.
package rootset

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/awskms"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/azurekv"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/gcpkms"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/transit"
)

// EnvRoot selects the active provider: ring (the default), transit, awskms,
// gcpkms or azurekv.
const EnvRoot = "ELITEA_OBJECT_ENCRYPTION_ROOT"

// Providers lists the providers that exist.
var Providers = []string{objectkeys.ProviderRing, transit.Provider, awskms.Provider, gcpkms.Provider, azurekv.Provider}

// ErrInvalid refuses the start. Its text names a variable or a provider, never a value.
var ErrInvalid = errors.New("object encryption root is invalid")

// Set is the roots of one process.
type Set struct {
	// Active is the provider that wraps new project keys.
	Active string
	// Roots holds every configured provider, the active one included. Each root
	// counts its calls (elitea_object_key_root_requests_total).
	Roots map[string]objcrypt.RootWrapper
}

// Root returns the root of a provider, or false when it is not configured.
func (s Set) Root(provider string) (objcrypt.RootWrapper, bool) {
	root, ok := s.Roots[provider]
	return root, ok
}

// ActiveRoot is the root that wraps new keys.
func (s Set) ActiveRoot() objcrypt.RootWrapper { return s.Roots[s.Active] }

// Readable is every root except the active one: what the store may open with.
func (s Set) Readable() map[string]objcrypt.RootWrapper {
	others := make(map[string]objcrypt.RootWrapper, len(s.Roots))
	for name, root := range s.Roots {
		if name != s.Active {
			others[name] = root
		}
	}
	return others
}

// Names lists the configured providers, sorted.
func (s Set) Names() []string {
	names := make([]string, 0, len(s.Roots))
	for name := range s.Roots {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Build reads the environment. ring may be nil, then the ring is not a root.
// meter may be nil (the global meter).
func Build(ctx context.Context, lookup func(string) (string, bool), ring *vaultkey.Ring, meter metric.Meter) (Set, error) {
	if lookup == nil {
		return Set{}, errors.New("rootset: an environment lookup is required")
	}
	value, _ := lookup(EnvRoot)
	active := strings.TrimSpace(value)
	if active == "" {
		active = objectkeys.ProviderRing
	}
	if !slices.Contains(Providers, active) {
		return Set{}, fmt.Errorf("%w: %s must be one of %s", ErrInvalid, EnvRoot, strings.Join(Providers, ", "))
	}
	metrics := objectroots.NewMetrics(meter)
	set := Set{Active: active, Roots: map[string]objcrypt.RootWrapper{}}
	add := func(provider string, root objcrypt.RootWrapper) {
		set.Roots[provider] = objectroots.Instrument(provider, root, metrics)
	}
	if ring != nil {
		root, err := objectkeys.NewRingRoot(ring)
		if err != nil {
			return Set{}, err
		}
		add(objectkeys.ProviderRing, root)
	}
	if transit.Configured(lookup) {
		cfg, err := transit.ConfigFromEnv(lookup)
		if err != nil {
			return Set{}, err
		}
		root, err := transit.New(cfg)
		if err != nil {
			return Set{}, err
		}
		add(transit.Provider, root)
	}
	if awskms.Configured(lookup) {
		cfg, err := awskms.ConfigFromEnv(lookup)
		if err != nil {
			return Set{}, err
		}
		root, err := awskms.New(ctx, cfg)
		if err != nil {
			return Set{}, err
		}
		add(awskms.Provider, root)
	}
	if gcpkms.Configured(lookup) {
		cfg, err := gcpkms.ConfigFromEnv(lookup)
		if err != nil {
			return Set{}, err
		}
		root, err := gcpkms.New(ctx, cfg)
		if err != nil {
			return Set{}, err
		}
		add(gcpkms.Provider, root)
	}
	if azurekv.Configured(lookup) {
		cfg, err := azurekv.ConfigFromEnv(lookup)
		if err != nil {
			return Set{}, err
		}
		root, err := azurekv.New(cfg)
		if err != nil {
			return Set{}, err
		}
		add(azurekv.Provider, root)
	}
	if _, ok := set.Roots[active]; !ok {
		if active == objectkeys.ProviderRing {
			return Set{}, fmt.Errorf("%w: %s is ring and no vault key ring is configured", ErrInvalid, EnvRoot)
		}
		return Set{}, fmt.Errorf("%w: %s is %s and its variables are not set", ErrInvalid, EnvRoot, active)
	}
	return set, nil
}
