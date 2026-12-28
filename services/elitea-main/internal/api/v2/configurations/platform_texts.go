package configurations

// The platform texts (shared 0452): the AI instructions (`service_prompt`)
// and the display settings (`environment_settings`).
//
// Both are configuration rows of the public project, and both act on the whole
// platform: every project's pipeline content assistant, agent AI edit and
// canvas quick fix read the prompts, and a project's `environment_settings`
// row is overlaid on the platform settings answer of that project. Writing
// them is a platform decision, so a write needs platform.texts.manage in the
// administration mode, wherever the row is and whatever the caller holds in
// the project. The project rights (configurations.configuration.create,
// .update, .delete) still open the route; they no longer open these two types.
//
// READS ARE NOT CHANGED. Listing and reading a row by id stay with the member
// gate, so each project's features go on reading the prompts and settings
// without the new permission. A caller who is not a member reads them through
// the central branch (platform.texts.view, project_settings_central.go).
//
// ONE CHECK, many write paths. platformTextWriteForbidden is called by:
//   - the compatibility Handler: Create, Update (the stored type and the type
//     the update asks for) and Delete, on both route forms. The internal MCP
//     tools post_configurations_configurations and put_configurations_configuration
//     and the builder operations of the same names run these handlers, so they
//     are held to it too;
//   - the reviewed mutation route (mutation.go): create, update and delete;
//   - both through projectSettingsWriteForbidden, which every write path of
//     the two implementations already calls, so a write path that is added
//     later and calls the guarded-type rule gets this check with it.
// The restore of a project backup does not write these types (it carries the
// credential sections only); see the architecture note on write paths.

import (
	"context"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// platformTextsPermissionMessage is the 403 of a write of one of the two types
// by a caller who lacks platform.texts.manage, on every implementation.
const platformTextsPermissionMessage = "this setting needs the AI instructions permission"

// HasPlatformTextType reports whether one of typeNames is a platform text type.
func hasPlatformTextType(typeNames []string) bool {
	for _, name := range typeNames {
		if adminaccess.IsPlatformTextType(name) {
			return true
		}
	}
	return false
}

// withoutPlatformTextTypes is typeNames without the two platform text types.
func withoutPlatformTextTypes(typeNames []string) []string {
	rest := make([]string, 0, len(typeNames))
	for _, name := range typeNames {
		if !adminaccess.IsPlatformTextType(name) {
			rest = append(rest, name)
		}
	}
	return rest
}

// platformTextWriteForbidden reports a write of a platform text type by a
// caller who does not hold platform.texts.manage in the administration mode.
// It fails closed: no principal, no resolver or a failed resolution forbid.
func platformTextWriteForbidden(ctx context.Context, resolver auth.PermissionResolver, typeNames ...string) bool {
	if !hasPlatformTextType(typeNames) {
		return false
	}
	held, err := middleware.HoldsCentralPermission(ctx, resolver, adminaccess.PlatformTextsManage)
	return err != nil || !held
}

// onlyPlatformTexts reports a write whose every named type is a platform text.
func onlyPlatformTexts(typeNames []string) bool {
	named := 0
	for _, name := range typeNames {
		if strings.TrimSpace(name) == "" {
			continue
		}
		if !adminaccess.IsPlatformTextType(name) {
			return false
		}
		named++
	}
	return named > 0
}

// settingsForbiddenMessage is the 403 text of a refused write: the platform
// texts name their own permission, every other guarded setting the project
// settings one.
func settingsForbiddenMessage(typeNames ...string) string {
	if hasPlatformTextType(typeNames) {
		return platformTextsPermissionMessage
	}
	return projectSettingsPermissionMessage
}
