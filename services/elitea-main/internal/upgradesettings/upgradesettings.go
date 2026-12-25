// Package upgradesettings carries the settings of a platform across the switch
// to GUIDs (ADR-0068, Amendment 2, A2.4).
//
// A setting such as ELITEA_AI_PROJECT_ID names a project by its number. After
// the switch a number names nothing. An operator does not have to edit a
// setting for the upgrade to work:
//
//   - the upgrade (Translator) reads every setting of the Catalog that its own
//     environment holds, translates the number with the mapping of the switch,
//     and stores the GUID in the converted database;
//   - the new server (Overlay) reads what is stored, uses it in place of the
//     setting, and logs that the setting can be removed.
//
// The stored form is a row of centry.platform_config in the section Section.
// Settings that are stored in the database already (platform_config rows such
// as support_project_id) are converted by the switch itself, by the rules of
// migrations/id_columns.json; this package is for the ones that live in the
// environment, a Helm value or a compose file.
//
// Not covered, on purpose: VITE_PUBLIC_PROJECT_ID is read by the browser only
// (the server publishes the resolved id and the browser prefers it), so the
// upgrade job never sees it.
package upgradesettings

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// Section is the section of centry.platform_config that holds the translations.
const Section = "upgrade_settings"

// Kinds of object that a setting can name.
const KindProject = "project"

// Setting is one setting of the platform that can name an object by its number.
type Setting struct {
	// Key is the key of the stored row. It is a stable name and it is not the name
	// of a variable: a setting can be read from more than one variable.
	Key string
	// Kind is the kind of object the number names.
	Kind string
	// Names are the environment variables that hold it, the canonical one first.
	// The variables of one setting must agree: the old servers refused to start
	// when they did not.
	Names []string
	// ServedByGUID says that the server reads this setting as a GUID after the
	// switch. When it is false the setting is a stop of the upgrade (see
	// Unserved): a converted platform would start with a project number that names
	// nothing, or not start at all.
	ServedByGUID bool
	// Form is "" for a value that is one object, or the form of a composite value
	// that holds objects inside it (FormSponsorGroups).
	Form string
}

// Catalog lists every setting that can hold the number of a project or of
// another object. The names of the public project come from the package that
// reads them, so the two cannot drift apart (a test holds that).
func Catalog() []Setting {
	public := append([]string{publicproject.Canonical}, publicproject.Deprecated...)
	return []Setting{
		// Served by GUID: the server reads the public project as a GUID, and stops
		// at start on a number (cmd/elitea-main/public_project_config.go).
		{Key: "public_project", Kind: KindProject, Names: public, ServedByGUID: true},
		// The support project is read as a GUID too: the admin permission matrix
		// takes this variable when the platform setting was never saved
		// (internal/api/v2/admin/roles.go). Apply puts the stored GUID in place of
		// the number before any request is served, so that reader sees a GUID.
		{Key: "support_project", Kind: KindProject, Names: []string{"SUPPORT_PROJECT_ID"}, ServedByGUID: true},
		// The Entra sponsor groups name projects by number INSIDE one value
		// (default=<group>,<project>=<group>). The server reads the keys as GUIDs
		// and stops at start on a number (cmd/elitea-main/agent_identity_entra.go).
		// The upgrade translates the keys and keeps the other entries. The same
		// block in the file named by ELITEA_ENTRA_AGENT_ID_CONFIG_FILE is not a
		// variable: the job cannot overlay it. The server translates a number key
		// of either source with the project numbers that the job stores
		// (SaveProjectNumbers), so the file needs no change before the upgrade.
		{Key: "entra_sponsor_groups", Kind: KindProject, Form: FormSponsorGroups, Names: []string{"ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS"}, ServedByGUID: true},
	}
}

// Entry is what is stored for one setting.
type Entry struct {
	// GUID is the translation. It is empty when the number named no object, so
	// the setting never worked and the server treats it as not set.
	GUID string `json:"guid"`
	// Old is the number as the setting held it.
	Old string `json:"old"`
	// Names are the variables that held it.
	Names []string `json:"names,omitempty"`
	// Reason is "no_such_object" when GUID is empty.
	Reason string `json:"reason,omitempty"`
	// Run is the id of the upgrade run that made the entry.
	Run string `json:"run,omitempty"`
	// Default says that no variable held the setting when the entry was made: the
	// GUID is the object that an empty setting always meant (the first project,
	// old number 1, for the public project). A variable that holds a GUID wins
	// over it.
	Default bool `json:"default,omitempty"`
}

// ReasonNoObject is the reason of an entry whose number named no object.
const ReasonNoObject = "no_such_object"

var (
	guidForm   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	numberForm = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

// IsGUID says that s is a GUID in its text form (lower case, as the database
// writes it).
func IsGUID(s string) bool { return guidForm.MatchString(strings.TrimSpace(s)) }

// ParseNumber reads an old object number: a positive whole number with no sign,
// no space and no leading zero.
func ParseNumber(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if !numberForm.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0
}

// Unserved returns the variables that the environment sets and that this build
// of the server cannot read as a GUID: after the switch the platform would not
// start with them, or would use a number that names nothing. The upgrade stops
// on them before anything changes. An empty value is not set.
func Unserved(lookup Lookup) []string {
	var out []string
	for _, st := range Catalog() {
		if st.ServedByGUID {
			continue
		}
		for _, name := range st.Names {
			if v, ok := lookup(name); ok && strings.TrimSpace(v) != "" {
				out = append(out, name)
			}
		}
	}
	return out
}
