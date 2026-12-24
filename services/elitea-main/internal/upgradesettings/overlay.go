package upgradesettings

import (
	"fmt"
	"strings"
)

// Lookup is os.LookupEnv, or a lookup that wraps it.
type Lookup func(string) (string, bool)

// Note is one thing the server says about a setting at start.
type Note struct {
	// Setting is the key of the setting.
	Setting string
	// Name is the variable, empty when the setting is read from the database only.
	Name string
	// Message is plain text for the log.
	Message string
	// Info says that nothing is wrong and nothing needs to be done: the log says
	// it at the info level.
	Info bool
}

// Overlay makes the lookup that the server reads its settings through. A setting
// that the upgrade translated reads as its stored GUID:
//
//   - a variable that still holds the old number reads as the GUID, and the
//     note says that it can be removed;
//   - when no variable of the setting is set, the canonical one reads as the GUID
//     (for a default entry, the object that an empty setting always meant);
//   - a variable that holds a GUID was set after the upgrade by a person: it
//     wins and nothing is said;
//   - a variable that holds another number is an error. Since the upgrade a
//     number names nothing, and the stored translation was made for the number
//     in Entry.Old.
//
// An entry with no GUID (the number named no object) makes the variables of the
// setting read as not set.
func Overlay(base Lookup, stored map[string]Entry) (Lookup, []Note, error) {
	over := map[string]overlaid{}
	var notes []Note
	for _, s := range Catalog() {
		e, ok := stored[s.Key]
		if !ok {
			continue
		}
		anySet := false
		for _, name := range s.Names {
			raw, present := base(name)
			if !present || raw == "" {
				continue
			}
			anySet = true
			switch {
			case IsGUID(raw) || (s.Form == FormSponsorGroups && !SponsorGroupsHaveNumbers(raw)):
				// Set by a person after the upgrade (a GUID, or a composite value
				// that holds no number any more).
			case raw == e.Old:
				over[name] = overlaid{value: e.GUID, set: e.GUID != ""}
				notes = append(notes, Note{Setting: s.Key, Name: name, Message: noteFor(name, e)})
			default:
				return nil, nil, fmt.Errorf("%s holds %q, which is a number or not a value at all: since the switch to GUIDs a number names no object. "+
					"The upgrade translated %q for this setting and stored it. Remove %s", name, raw, e.Old, name)
			}
		}
		if !anySet && e.GUID != "" && s.Form == "" {
			over[s.Names[0]] = overlaid{value: e.GUID, set: true}
			if e.Default {
				notes = append(notes, Note{Setting: s.Key, Info: true, Message: "the setting " + s.Names[0] + " is not set, so the server uses the first project of the platform, GUID " + e.GUID + ", as it always did. Nothing needs to be done. Set " + s.Names[0] + " to another GUID to name another project"})
				continue
			}
			notes = append(notes, Note{Setting: s.Key, Message: "the setting " + s.Names[0] + " is not set; the server uses the GUID " + e.GUID + " that the upgrade stored. Set " + s.Names[0] + " to it: the LLM gateway and the web app read the setting themselves"})
		}
	}
	return func(name string) (string, bool) {
		if o, ok := over[name]; ok {
			return o.value, o.set
		}
		return base(name)
	}, notes, nil
}

type overlaid struct {
	value string
	set   bool
}

func noteFor(name string, e Entry) string {
	if e.GUID != "" && strings.Contains(e.GUID, "=") {
		return fmt.Sprintf("%s holds project numbers inside its value. The upgrade stored the value with their GUIDs in the database and this server uses that. Replace the numbers by the GUIDs in %s", name, name)
	}
	if e.GUID == "" {
		return fmt.Sprintf("%s holds the number %s, which named no object when the platform was upgraded. The server ignores it. Remove %s", name, e.Old, name)
	}
	return fmt.Sprintf("%s holds the old number %s. The upgrade stored its GUID %s in the database and this server uses that. Set %s to the GUID: the LLM gateway and the web app read the setting themselves and cannot use a number", name, e.Old, e.GUID, name)
}
