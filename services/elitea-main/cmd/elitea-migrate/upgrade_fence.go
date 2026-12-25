package main

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func init() {
	factories.Fence = func(e *upgradeEnv) (upgrade.Fence, error) {
		f, _ := fencePlatform(e.Lookup)
		return f, nil
	}
	factories.Opener = func(e *upgradeEnv) (upgrade.Opener, error) {
		_, o := fencePlatform(e.Lookup)
		return o, nil
	}
}

// platformOf says where the job runs, from the environment:
//
//   - the native script sets ELITEA_UPGRADE_NATIVE_STATE_DIR. It comes first,
//     because the CI pool that runs the native stack is a Kubernetes pod too;
//   - a pod has KUBERNETES_SERVICE_HOST;
//   - anything else is a compose project on a container engine.
func platformOf(lookup func(string) (string, bool)) string {
	if v, _ := lookup(upgrade.EnvNativeStateDir); v != "" {
		return "process"
	}
	if v, _ := lookup("KUBERNETES_SERVICE_HOST"); v != "" {
		return "kubernetes"
	}
	return "engine"
}

// fencePlatform makes the fence and the opener of the platform. Nothing is read
// or called here: a fresh install and a converted database use neither, and have
// no token, no socket and no state directory to read. The first use does that.
func fencePlatform(lookup func(string) (string, bool)) (upgrade.Fence, upgrade.Opener) {
	switch platformOf(lookup) {
	case "process":
		return upgrade.NewProcessFenceFromEnv(lookup)
	case "kubernetes":
		return upgrade.NewKubeFenceFromEnv(lookup)
	}
	return upgrade.NewEngineFenceFromEnv(lookup)
}
