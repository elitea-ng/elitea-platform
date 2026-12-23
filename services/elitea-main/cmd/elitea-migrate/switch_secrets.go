package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitchstores"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// sealingPlan says which stores of sealed secrets the switch seals again, and
// which hold a form that nothing covers yet (the awaiting list). It reads no
// database and no key.
func sealingPlan(list []byte) ([]guidswitch.SealTarget, []guidswitch.AwaitingForm, error) {
	entries, err := guidswitch.LoadList(list)
	if err != nil {
		return nil, nil, err
	}
	targets := guidswitchstores.Targets(entries)
	return targets, guidswitch.AwaitingTables(entries, vaultrotation.Tables(), targets,
		"the form of its additional data after the switch is not written yet"), nil
}

// secretsStep builds the step that seals the stored secrets again. The vault key
// ring is read like the server and the vault command read it, but only when a
// table holds a secret to seal again, so a database with no sealed secret needs
// no key. No server runs during the switch, so the rule that keeps an older LLM
// gateway able to open project vaults does not apply here.
func secretsStep(ctx context.Context, list []byte, lookup func(string) (string, bool)) (guidswitch.SecretsStep, func(), error) {
	targets, awaiting, err := sealingPlan(list)
	if err != nil {
		return guidswitch.SecretsStep{}, nil, err
	}
	var (
		once   sync.Once
		loaded vaultring.Loaded
		loadOK error
	)
	ring := func() (vaultring.Loaded, error) {
		once.Do(func() {
			loaded, loadOK = vaultring.FromEnv(ctx, func(name string) (string, bool) {
				if name == vaultring.GatewayDetachedEnvVar {
					return "true", true
				}
				return lookup(name)
			})
		})
		return loaded, loadOK
	}
	release := func() {
		if loaded.Ring != nil {
			loaded.Ring.Destroy()
		}
	}
	step := guidswitch.SecretsStep{
		Targets:  targets,
		Awaiting: awaiting,
		Sealers: func(label string) (*vaultseal.Sealer, error) {
			got, err := ring()
			if err != nil {
				return nil, fmt.Errorf("vault key ring: %w", err)
			}
			if got.Ring == nil {
				return nil, errors.New("no vault key ring is configured (ELITEA_VAULT_KEYRING_FILE or SECRETS_MASTER_KEY)")
			}
			return vaultseal.New(got.Ring, label)
		},
	}
	return step, release, nil
}
