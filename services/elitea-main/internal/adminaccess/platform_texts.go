package adminaccess

// The platform texts (shared 0452): two kinds of configuration row that act on
// the whole platform although they are stored as rows of the public project.
//
//   - service_prompt, section service_prompts: the AI instructions behind the
//     pipeline content assistant, the agent AI edit and the canvas quick fix;
//   - environment_settings: the display settings (the name that captions the
//     assistant in a chat, the duration of an error toast).
//
// A write of either kind, through any route that writes configuration rows,
// takes PlatformTextsManage centrally (internal/api/v2/configurations,
// platform_texts.go). The rights of the project (configurations.configuration.*)
// no longer open it. The READS are unchanged: every member of every project
// reads the rows the way its features do today.
//
// The console page reaches the rows of the public project through the generic
// configuration routes, as the guarded project settings do (central_override.go):
// a caller who is not a member of the public project passes the route gate on
// platform.texts.view (reads) or platform.texts.manage (writes), only for these
// two types and only on the five routes below. The pairs are reviewed in
// testdata/platform_text_override.reviewed.

import (
	"slices"
	"strings"
)

// The configuration types of the platform texts.
const (
	ServicePromptConfigurationType       = "service_prompt"
	EnvironmentSettingsConfigurationType = "environment_settings"
)

var platformTextTypes = []string{EnvironmentSettingsConfigurationType, ServicePromptConfigurationType}

// PlatformTextTypes returns the two configuration types, sorted.
func PlatformTextTypes() []string { return slices.Clone(platformTextTypes) }

// IsPlatformTextType reports whether a configuration type is one of the two.
// It is for REFUSALS, so it is wider than the override's exact match: a type
// that differs only in case or in surrounding spaces counts as one, and a
// write of it needs the right as well.
func IsPlatformTextType(name string) bool {
	name = strings.TrimSpace(name)
	return slices.ContainsFunc(platformTextTypes, func(known string) bool { return strings.EqualFold(known, name) })
}

// platformTextRoutes are the five override routes with the platform text
// permissions in place of the project settings ones.
func platformTextRoutes() []OverrideRoute {
	routes := overrideRoutes()
	for i := range routes {
		if routes[i].Permission == ProjectsSettingsView {
			routes[i].Permission = PlatformTextsView
		} else {
			routes[i].Permission = PlatformTextsManage
		}
	}
	return routes
}

var platformTextPairs = func() []OverridePair {
	pairs := []OverridePair{}
	for _, route := range platformTextRoutes() {
		for _, typeName := range platformTextTypes {
			pairs = append(pairs, OverridePair{OverrideRoute: route, ConfigurationType: typeName})
		}
	}
	return pairs
}()

// PlatformTextPairs is the allowlist of the platform texts: every override
// route with each of the two types. Adding a pair is a security review:
// platform_texts_test.go fails until the same line is in
// testdata/platform_text_override.reviewed.
func PlatformTextPairs() []OverridePair { return slices.Clone(platformTextPairs) }

// PlatformTextRoutePermissions are the central permissions that admit a caller
// on (method, pattern) for the platform text types, or nil when the route is
// not one of them. platform.texts.manage also reads.
func PlatformTextRoutePermissions(method, pattern string) []string {
	for _, pair := range platformTextPairs {
		if pair.Method != method || pair.Pattern != pattern {
			continue
		}
		if pair.Permission == PlatformTextsView {
			return []string{PlatformTextsView, PlatformTextsManage}
		}
		return []string{pair.Permission}
	}
	return nil
}

// PlatformTextOverrideAllows reports whether every one of typeNames is one of
// the two types on (method, pattern). No type at all allows nothing; the match
// is exact.
func PlatformTextOverrideAllows(method, pattern string, typeNames ...string) bool {
	if len(typeNames) == 0 {
		return false
	}
	for _, typeName := range typeNames {
		if !slices.ContainsFunc(platformTextPairs, func(pair OverridePair) bool {
			return pair.Method == method && pair.Pattern == pattern && pair.ConfigurationType == typeName
		}) {
			return false
		}
	}
	return true
}
