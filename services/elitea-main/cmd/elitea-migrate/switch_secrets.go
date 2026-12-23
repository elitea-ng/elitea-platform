package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// sealedSecretTargets are the stores whose secrets are sealed again for the
// GUIDs. A store joins when the form of its additional data after the switch
// is written (each one names a project, a toolkit or another id that moves).
// Until then it is in the awaiting list of the step, and the switch stops if
// such a store holds a secret, because the secret would not open afterwards.
func sealedSecretTargets() []guidswitch.SealTarget { return nil }

// secretsStep builds the step that seals the stored secrets again. It reads the
// vault key ring like the server and the vault command do, and it needs one
// only when a table holds a secret that must be sealed again.
func secretsStep(ctx context.Context, list []byte, lookup func(string) (string, bool)) (guidswitch.Step, func(), error) {
	entries, err := guidswitch.LoadList(list)
	if err != nil {
		return nil, nil, err
	}
	loaded, err := vaultring.FromEnv(ctx, lookup)
	if err != nil {
		return nil, nil, fmt.Errorf("vault key ring: %w", err)
	}
	release := func() {
		if loaded.Ring != nil {
			loaded.Ring.Destroy()
		}
	}
	targets := sealedSecretTargets()
	step := guidswitch.SecretsStep{
		Targets: targets,
		Awaiting: guidswitch.AwaitingTables(entries, vaultrotation.Tables(), targets,
			"the form of its additional data after the switch is not written yet"),
		Sealers: func(label string) (*vaultseal.Sealer, error) {
			if loaded.Ring == nil {
				return nil, errors.New("no vault key ring is configured (ELITEA_VAULT_KEYRING_FILE or SECRETS_MASTER_KEY)")
			}
			return vaultseal.New(loaded.Ring, label)
		},
	}
	return step, release, nil
}
