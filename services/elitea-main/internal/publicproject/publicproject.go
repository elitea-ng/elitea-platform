// Package publicproject resolves the ONE id of the platform's public project —
// the project whose `shared = true` configurations every other project may use,
// and whose schema holds the published catalogue.
//
// # WHY THIS PACKAGE EXISTS
//
// The same value was configured in four different environment variables, read
// by six different call sites, with three different defaults:
//
//   - `ELITEA_AI_PROJECT_ID` (default 1) — internal/api/middleware/project.go,
//     cmd/elitea-main/configurations_config.go, and the LLM gateway.
//   - `AI_PROJECT_ID` (default 1) — the older name of the same variable.
//   - `PUBLIC_PROJECT_ID` (default 1) — internal/api/v2/eliteacore and
//     internal/api/v2/conversations.
//   - `SHARED_PROJECT_ID` (default 4) — a SECOND accepted project in the two
//     publish guards in internal/api/v2/eliteacore/handler.go.
//
// Nothing checked that the four agreed. They name one thing, so a deployment
// whose public project is not id 1 was correct on some surfaces and wrong on
// the others, with no error anywhere: the admin panel writes a shared
// credential into `p_{one value}` and the gateway resolves it out of
// `p_{another}`, so the credential is stored, listed, reported healthy, and
// resolves for nobody.
//
// `SHARED_PROJECT_ID` was drift rather than a real second project. The
// reference compares a published agent's `model_project_id` against exactly one
// id (legacy/plugins/elitea_core/utils/publish_utils.py `_check_shared_llm`,
// which takes a single `public_project_id`), and the reference reads that id
// from one place (`elitea_core/utils/utils.py get_public_project_id`, default
// 1). This package restores that: one id, one default.
//
// # TWO ENTRY POINTS, ON PURPOSE
//
// Resolve is STRICT and runs once, at startup: it refuses a value that is not a
// project GUID (an old number gets a text that says what to do), and it refuses
// two names that disagree. An operator reads the reason on the terminal that
// started the process.
//
// ID is LENIENT and runs per request: it takes the first name that carries a
// GUID and otherwise gives the zero id. It cannot fail, because a request
// handler has no way to report a configuration error to the caller that the
// caller could act on. The strict check at startup is what makes the lenient
// one safe — a process that reached a request handler has already proved its
// names agree.
//
// # GUIDS ONLY (ADR-0068)
//
// A project has no number any more, so the setting holds a GUID in the text
// form the database writes (lower case, dashes). A number is refused, and there
// is no default: an unset setting is the zero id, which is no public project.
// The upgrade to GUIDs translates an old number and stores the GUID in the
// database (internal/upgradesettings), and the process puts that value in place
// of the setting before the strict check runs. ResolveLegacy reads the old
// numbers, for the one command that converts a database (cmd/elitea-migrate).
package publicproject

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Canonical is the one variable an operator should set. It is the name the LLM
// gateway reads (services/elitea-llm-gateway/internal/config), the name
// cmd/elitea-main/configurations_config.go requires, and the name the Helm
// chart derives every component's copy from.
const Canonical = "ELITEA_AI_PROJECT_ID"

// Deprecated names still resolve, so no deployed values file breaks, but each
// one that carries a value is reported at startup. They are listed in
// precedence order after Canonical.
//
// `SHARED_PROJECT_ID` is here rather than gone because a deployment that set it
// must keep working; it is an ALIAS now, not a second project.
var Deprecated = []string{"AI_PROJECT_ID", "PUBLIC_PROJECT_ID", "SHARED_PROJECT_ID"}

// names is the full precedence order: the canonical name first.
func names() []string {
	all := make([]string, 0, 1+len(Deprecated))
	all = append(all, Canonical)
	return append(all, Deprecated...)
}

// ErrNumber is the refusal of a value that is an old project number. The
// message tells the operator what to do.
var ErrNumber = errors.New("a project is a GUID now, not a number")

// Resolution is what Resolve found.
type Resolution struct {
	// ID is the resolved public project id. It is the zero id when nothing was
	// set.
	ID objectids.ProjectID
	// Source is the variable the id came from, or "" when nothing was set.
	Source string
	// DeprecatedNames lists the deprecated variables that carried a value, in
	// precedence order. Log a deprecation warning for each.
	DeprecatedNames []string
}

// Resolve reads the public project id from lookup and refuses a configuration
// that names more than one project, a value that is not a GUID, and an old
// number.
//
// It returns the zero id with an empty Source when no name is set: there is no
// default project, because no project has a fixed id.
func Resolve(lookup func(string) (string, bool)) (Resolution, error) {
	if lookup == nil {
		return Resolution{}, fmt.Errorf("public project environment lookup is required")
	}
	var res Resolution
	for _, name := range names() {
		raw, present := lookup(name)
		if !present || raw == "" {
			continue
		}
		id, err := objectids.ParseProjectID(raw)
		switch {
		case err == nil && id.Valid():
		case isNumber(raw):
			return Resolution{}, fmt.Errorf("%s=%s: %w. Set %s to the GUID of the public project; the upgrade to GUIDs stores the translated value in the database, so run it first", name, raw, ErrNumber, Canonical)
		default:
			return Resolution{}, fmt.Errorf("%s is invalid: it must be the GUID of the public project in lower case, got %q", name, raw)
		}
		if name != Canonical {
			res.DeprecatedNames = append(res.DeprecatedNames, name)
		}
		if res.Source == "" {
			res.ID = id
			res.Source = name
			continue
		}
		if id != res.ID {
			return Resolution{}, fmt.Errorf(
				"%s=%s and %s=%s name different public projects; they are one setting, so set only %s",
				res.Source, res.ID, name, id, Canonical)
		}
	}
	return res, nil
}

// isNumber says that raw is an old project number: ASCII digits only.
func isNumber(raw string) bool {
	if raw == "" {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

// ID is the per-request resolution. See the package comment for why it is
// lenient where Resolve is strict. It is the zero id when no name holds a GUID.
func ID() objectids.ProjectID {
	for _, name := range names() {
		if id, err := objectids.ParseProjectID(strings.TrimSpace(os.Getenv(name))); err == nil && id.Valid() {
			return id
		}
	}
	return objectids.ProjectID{}
}

// IDString is ID rendered for the string comparisons the publish guards make
// against a jsonb `model_project_id`. It is empty when no public project is
// set: compare it only after asking Valid of the id.
func IDString() string {
	id := ID()
	if !id.Valid() {
		return ""
	}
	return id.String()
}

// LegacyResolution is what ResolveLegacy found: the setting as it was before the
// switch.
type LegacyResolution struct {
	// Number is the old project number, 0 when nothing was set or the setting
	// holds a GUID.
	Number int64
	// Source is the variable the setting came from, "" when nothing was set.
	Source string
}

// ResolveLegacy reads the setting as an old project number, for the command that
// converts a database. A GUID is accepted and gives Number 0, as does an unset
// setting. Two names that disagree are refused, as Resolve does.
func ResolveLegacy(lookup func(string) (string, bool)) (LegacyResolution, error) {
	if lookup == nil {
		return LegacyResolution{}, fmt.Errorf("public project environment lookup is required")
	}
	var res LegacyResolution
	var first string
	for _, name := range names() {
		raw, present := lookup(name)
		if !present || raw == "" {
			continue
		}
		var number int64
		key := raw
		if id, err := objectids.ParseProjectID(raw); err == nil && id.Valid() {
			// A GUID, as the upgrade stores it. It has no number.
		} else {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n <= 0 {
				return LegacyResolution{}, fmt.Errorf("%s is invalid: it must be a positive project number, got %q", name, raw)
			}
			number, key = n, strconv.FormatInt(n, 10)
		}
		if res.Source == "" {
			res.Number, res.Source, first = number, name, key
			continue
		}
		if key != first {
			return LegacyResolution{}, fmt.Errorf(
				"%s=%s and %s=%s name different public projects; they are one setting, so set only %s",
				res.Source, first, name, key, Canonical)
		}
	}
	return res, nil
}
