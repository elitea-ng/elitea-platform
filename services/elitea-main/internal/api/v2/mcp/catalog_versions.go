package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Every version of an agent or pipeline that carries the `mcp` tag is a tool.
//
// The newest tagged version of an application keeps the bare tool name it has
// always had, so a client that is already configured sees no change. Each older
// tagged version is a second tool whose name is built from the application name
// and the version name:
//
//	<application>__<version>             Release_Notes__v1
//	<application>__<version>_<hash>      when that name is taken, or too long
//
// The hash is the first six hex digits of SHA-256 over the application name and
// the version name, so it is the same on every request and carries no row id. The
// project is not part of it: a listing belongs to one project, and the way a
// project is identified may change. A name that would pass the length limit is
// shortened and always carries the hash; the description names the full
// application and version. tools/call resolves a name against the same listing,
// so a name runs exactly the version that tools/list showed under it.

// maxToolNameLength is the length limit of a tool name that this service builds
// for a version. It is the limit most MCP clients and model APIs apply to a tool
// name. A bare name is unchanged and may be longer.
const maxToolNameLength = 64

const (
	versionNameSeparator = "__"
	versionHashLength    = 6
	// versionPartBudget keeps the version part from using the whole name when
	// the application name is long, so both stay recognisable.
	versionPartBudget = 24
)

// agentRow is one tagged version of an application, newest first per application.
type agentRow struct {
	applicationID objectids.ApplicationID
	versionID     objectids.ApplicationVersionID
	name          string
	description   string
	versionName   string
	newest        bool
	tagged        int // tagged versions of the application
}

func versionHash(application, version string, round int) string {
	sum := sha256.Sum256([]byte(application + "\x00" + version + "\x00" + strconv.Itoa(round)))
	return hex.EncodeToString(sum[:])[:versionHashLength]
}

// versionedPlainName is the name without a hash, and whether it fits the limit.
func versionedPlainName(application, version string) (string, bool) {
	name := toolIdentifier(application) + versionNameSeparator + toolIdentifier(version)
	return name, len(name) <= maxToolNameLength
}

// versionedHashedName builds the name with the hash, shortening the two parts
// when needed so that the whole name stays within the limit.
func versionedHashedName(application, version string, round int) string {
	suffix := "_" + versionHash(application, version, round)
	a, v := toolIdentifier(application), toolIdentifier(version)
	budget := maxToolNameLength - len(suffix) - len(versionNameSeparator)
	if len(a)+len(v) > budget {
		if len(v) > versionPartBudget && len(v) > budget-len(a) {
			v = v[:max(versionPartBudget, budget-len(a))]
		}
		if len(a)+len(v) > budget {
			a = a[:budget-len(v)]
		}
	}
	return a + versionNameSeparator + v + suffix
}

// buildAgentTools turns the tagged versions into tools. rows are ordered by
// application, newest version first. reserved holds names of other tools in the
// same listing that a version name must not take.
func buildAgentTools(rows []agentRow, reserved map[string]struct{}) []Tool {
	tools := make([]Tool, len(rows))
	taken := make(map[string]struct{}, len(rows)+len(reserved))
	for name := range reserved {
		taken[name] = struct{}{}
	}
	// Bare names first: they are the names clients already use, and a duplicate
	// keeps the first, as before.
	keep := make([]bool, len(rows))
	for i, row := range rows {
		if !row.newest {
			continue
		}
		tool := rowTool(row, toolIdentifier(row.name))
		if _, duplicate := taken[tool.Name]; duplicate {
			continue
		}
		taken[tool.Name] = struct{}{}
		tools[i] = tool
		keep[i] = true
	}
	// Plain names of the older versions; a plain name that two versions share is
	// a collision for both of them, whichever comes first.
	plain := make(map[string]int, len(rows))
	for _, row := range rows {
		if !row.newest {
			if name, fits := versionedPlainName(row.name, row.versionName); fits {
				plain[name]++
			}
		}
	}
	for i, row := range rows {
		if row.newest {
			continue
		}
		name, fits := versionedPlainName(row.name, row.versionName)
		_, isTaken := taken[name]
		if !fits || isTaken || plain[name] > 1 {
			for round := 0; ; round++ {
				name = versionedHashedName(row.name, row.versionName, round)
				if _, clash := taken[name]; !clash {
					break
				}
			}
		}
		taken[name] = struct{}{}
		tools[i] = rowTool(row, name)
		keep[i] = true
	}
	out := make([]Tool, 0, len(rows))
	for i := range rows {
		if keep[i] {
			out = append(out, tools[i])
		}
	}
	return out
}

func rowTool(row agentRow, name string) Tool {
	return Tool{
		Name:                 name,
		Description:          versionDescription(row),
		InputSchema:          agentTaskSchema(),
		applicationID:        row.applicationID,
		applicationVersionID: row.versionID,
	}
}

// versionDescription says which version a tool runs. An application with one
// tagged version keeps its description as it is.
func versionDescription(row agentRow) string {
	if row.tagged <= 1 {
		return row.description
	}
	note := `Runs version "` + row.versionName + `" of "` + row.name + `"`
	if row.newest {
		note += ", the newest version tagged mcp."
	} else {
		note += ", an earlier version tagged mcp."
	}
	if strings.TrimSpace(row.description) == "" {
		return note
	}
	return row.description + "\n\n" + note
}

// versionScopeDescription is the description of the tool of the version-scoped
// URL, which always runs the version in the URL.
func versionScopeDescription(description, application, version string) string {
	note := `Runs version "` + version + `" of "` + application + `".`
	if strings.TrimSpace(description) == "" {
		return note
	}
	return description + "\n\n" + note
}
