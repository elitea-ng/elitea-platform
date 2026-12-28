package main

import (
	"errors"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

type currentConfigurationsConfig struct {
	Enabled         bool
	MutationEnabled bool
	PublicProjectID objectids.ProjectID
	// VaultRing is the process's vault key ring (internal/vaultring), the one
	// the secrets handler wraps every project vault key with. The
	// Configurations runtime reads vaults that handler wrote, so it takes the
	// same ring; a reader with a key source of its own opened wrapped rows as
	// if they were unwrapped and every model-catalogue read answered 500.
	VaultRing *vaultkey.Ring
	// AllowProjectOwnLLMs is product policy, not transport: it decides whether
	// a project may define its own provider credentials and models instead of
	// using only the shared public project's. It is enforced through the
	// lifecycle's status_ok write, and status_ok is a read filter for the
	// Bifrost gateway's credential loader and for the model/embedding
	// catalogues, so it outlived LiteLLM. Its env var was renamed off the
	// retired ELITEA_LITELLM_ prefix accordingly.
	AllowProjectOwnLLMs bool
}

func currentConfigurationsConfigFromEnv(
	lookup func(string) (string, bool),
) (currentConfigurationsConfig, error) {
	return currentConfigurationsConfigFrom(lookup, lookup)
}

// currentConfigurationsConfigFrom is the loader with two views of the
// environment. lookup is what the process reads (after upgradesettings.Apply
// put the stored public project in place of an empty setting). declared is what
// the operator wrote: the refusal of settings with the plane off looks at that
// one, because the default that the upgrade stored is no setting of a person and
// is read with the plane off too (every reader of publicproject.ID).
func currentConfigurationsConfigFrom(
	lookup func(string) (string, bool),
	declared func(string) (string, bool),
) (currentConfigurationsConfig, error) {
	if lookup == nil || declared == nil {
		return currentConfigurationsConfig{}, errors.New("current Configurations environment lookup is required")
	}
	enabled, _ := lookup("ELITEA_CONFIGURATIONS_ENABLED")
	switch enabled {
	case "", "false":
		if value, present := lookup("ELITEA_CONFIGURATIONS_MUTATION_ENABLED"); present && value != "" && value != "false" {
			return currentConfigurationsConfig{}, errors.New("current Configurations settings require explicit enablement")
		}
		for _, name := range []string{
			"ELITEA_AI_PROJECT_ID",
			// ELITEA_VAULT_MASTER_KEY_FILE is not listed: it is a source of
			// the process's vault key ring (internal/vaultring), which every
			// vault reader uses whether or not Configurations is enabled.
			"ELITEA_ALLOW_PROJECT_OWN_LLMS",
			// Retired with the LiteLLM facade; still rejected here so a stale
			// deployment cannot look configured while being ignored.
			"ELITEA_LITELLM_ALLOW_PROJECT_OWN_LLMS",
		} {
			if value, present := declared(name); present && value != "" {
				return currentConfigurationsConfig{}, errors.New("current Configurations settings require explicit enablement")
			}
		}
		return currentConfigurationsConfig{}, nil
	case "true":
	default:
		return currentConfigurationsConfig{}, errors.New("ELITEA_CONFIGURATIONS_ENABLED must be true or false")
	}

	mutationEnabledValue, _ := lookup("ELITEA_CONFIGURATIONS_MUTATION_ENABLED")
	mutationEnabled := false
	switch mutationEnabledValue {
	case "", "false":
	case "true":
		mutationEnabled = true
	default:
		return currentConfigurationsConfig{}, errors.New("ELITEA_CONFIGURATIONS_MUTATION_ENABLED must be true or false")
	}

	publicProject, present := lookup("ELITEA_AI_PROJECT_ID")
	if !present || publicProject == "" || publicProject != strings.TrimSpace(publicProject) {
		return currentConfigurationsConfig{}, errors.New("ELITEA_AI_PROJECT_ID is required: it is empty and the upgrade job stored no public project; run elitea-upgrade, or set the GUID of the public project")
	}
	parsed, err := objectids.ParseProjectID(publicProject)
	if err != nil || !parsed.Valid() {
		return currentConfigurationsConfig{}, errors.New("ELITEA_AI_PROJECT_ID is invalid: it must be the GUID of the public project")
	}

	// The vault key ring is validated here but not required here: start-up
	// (requireVaultMasterKey in master_key_gate.go) already refuses a missing
	// key unless the development opt-out is set, and that opt-out still leaves
	// the unwrapped shape (deploy/scripts/standalone-stack.sh seeds it) valid
	// for this loader. ELITEA_VAULT_MASTER_KEY_FILE is one of the ring's
	// sources (internal/vaultring), validated there. The DISABLED path's
	// chat-config loader takes the same ring through the helper below.
	ring, err := vaultRingFromEnv(lookup)
	if err != nil {
		return currentConfigurationsConfig{}, err
	}
	// ELITEA_LITELLM_BASE_URL and ELITEA_LITELLM_MASTER_KEY_FILE are gone with
	// the facade they configured — there is no proxy deployment to address and
	// no administration key to hold. Silently ignoring them is harmless
	// (nothing they enabled still exists), so they are simply no longer read.
	//
	// ELITEA_LITELLM_ALLOW_PROJECT_OWN_LLMS is the opposite case: the policy
	// survives, only its name changed. Ignoring a deployment's `false` would
	// fail OPEN — every project would silently regain permission to define its
	// own LLM credentials, and status_ok would start admitting rows the
	// operator meant to exclude. So the retired name is rejected loudly rather
	// than accepted as a quiet alias. No compose file, Helm chart or values.yaml
	// in this repo sets it, so nothing deployed breaks on the hard rename.
	if _, present := lookup("ELITEA_LITELLM_ALLOW_PROJECT_OWN_LLMS"); present {
		return currentConfigurationsConfig{}, errors.New(
			"ELITEA_LITELLM_ALLOW_PROJECT_OWN_LLMS was renamed to ELITEA_ALLOW_PROJECT_OWN_LLMS",
		)
	}
	allowProjectOwnLLMs := true
	if value, present := lookup("ELITEA_ALLOW_PROJECT_OWN_LLMS"); present {
		switch value {
		case "true":
		case "false":
			allowProjectOwnLLMs = false
		default:
			return currentConfigurationsConfig{}, errors.New("ELITEA_ALLOW_PROJECT_OWN_LLMS must be true or false")
		}
	}
	// Configuration mutation deliberately requires no LLM transport settings at
	// all. The configuration lifecycle used to push each credential and model
	// into the LiteLLM proxy, so a deployment could not accept configuration
	// writes without one. The Bifrost gateway reads the same configuration rows
	// the lifecycle writes, so mutation composes on a gateway-only stack.
	return currentConfigurationsConfig{
		Enabled:             true,
		MutationEnabled:     mutationEnabled,
		PublicProjectID:     parsed,
		VaultRing:           ring,
		AllowProjectOwnLLMs: allowProjectOwnLLMs,
	}, nil
}

// vaultRingFromEnv returns the process's vault key ring (internal/vaultring),
// or nil when no key source is set. Every vault reader and writer composed
// here takes this ring, so a secret one writes is one the others can open
// (#399). The ring is shared: the constructors take a copy, and no caller
// destroys it.
func vaultRingFromEnv(lookup func(string) (string, bool)) (*vaultkey.Ring, error) {
	if lookup == nil {
		return nil, errors.New("vault master key environment lookup is required")
	}
	return v2secrets.RingFromEnv(lookup)
}
