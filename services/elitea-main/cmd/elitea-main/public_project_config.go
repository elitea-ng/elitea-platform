package main

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// resolvePublicProject settles the ONE id of the platform's public project and
// refuses to continue when the environment names more than one.
//
// # WHY IT IS A REFUSAL AND NOT A WARNING
//
// This value ends up in a schema name. The admin panel writes a shared
// credential into `p_{id}`, the LLM gateway resolves shared credentials out of
// `p_{id}`, the publish guards compare a version's `model_project_id` against
// it, and the SPA decides "is this the public project?" with it. Two names that
// disagree therefore do not produce a wrong answer on one surface — they
// produce a system where the credential is stored, listed, and reported
// healthy, and resolves for nobody. Nothing logs, nothing 500s, and every probe
// stays green. That is the failure a boot refusal costs one message to remove.
//
// It runs EARLY, before the database pool and before any handler is composed,
// for the same reason the vault master-key check above it does: the fault it
// catches is invisible everywhere later.
//
// A project is a GUID (ADR-0068): the setting holds the GUID of the public
// project, and an old number stops the process with a text that says what to do.
// There is no default: an unset setting is no public project.
//
// A deprecated name is a WARNING rather than a refusal. `PUBLIC_PROJECT_ID`,
// `SHARED_PROJECT_ID` and `AI_PROJECT_ID` are deployed today, so refusing them
// would break a running installation to fix a naming problem. They keep
// working, and the log line names the variable to remove.
func resolvePublicProject(logger *slog.Logger, lookup func(string) (string, bool)) (objectids.ProjectID, error) {
	resolution, err := publicproject.Resolve(lookup)
	if err != nil {
		return objectids.ProjectID{}, fmt.Errorf("resolve the public project id: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	for _, name := range resolution.DeprecatedNames {
		logger.Warn("deprecated public project variable",
			"variable", name,
			"use", publicproject.Canonical,
			"public_project_id", resolution.ID.String())
	}
	return resolution.ID, nil
}

// resolvePublicProjectBeforeUpgrade is resolvePublicProject for the first look
// at the environment, which happens before the database is open. A platform
// that was upgraded to GUIDs may still carry the old number there: the upgrade
// stored the translation in the database, and the process puts it in place of
// the setting once the pool is open (upgradesettings.Apply). So an old number is
// not a refusal yet. It gives no public project until the second look, which is
// resolvePublicProject and refuses a number that nothing translated.
func resolvePublicProjectBeforeUpgrade(logger *slog.Logger, lookup func(string) (string, bool)) (objectids.ProjectID, error) {
	id, err := resolvePublicProject(logger, lookup)
	if errors.Is(err, publicproject.ErrNumber) {
		return objectids.ProjectID{}, nil
	}
	return id, err
}
