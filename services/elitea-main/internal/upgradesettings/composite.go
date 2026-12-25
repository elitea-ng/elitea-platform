package upgradesettings

import (
	"fmt"
	"strings"
)

// A composite setting holds several objects in one value. The only one today is
// the Entra sponsor groups: "default=<group id>,<project>=<group id>,...", where
// <project> was a project number. The upgrade translates the numbers INSIDE the
// value and keeps every other entry.

// FormSponsorGroups is the form of ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS.
const FormSponsorGroups = "sponsor_groups"

// sponsorKeyDefault is the key that covers every project without an entry.
const sponsorKeyDefault = "default"

// sponsorPair is one entry of the value.
type sponsorPair struct{ key, group string }

func splitSponsorGroups(raw string) ([]sponsorPair, error) {
	var out []sponsorPair
	for _, part := range strings.Split(raw, ",") {
		key, group, ok := strings.Cut(strings.TrimSpace(part), "=")
		key, group = strings.TrimSpace(key), strings.TrimSpace(group)
		if !ok || key == "" || group == "" {
			return nil, fmt.Errorf("an entry is not <project id>=<group id> or default=<group id>")
		}
		out = append(out, sponsorPair{key: key, group: group})
	}
	return out, nil
}

// SponsorGroupsHaveNumbers says that the value has an entry whose key is a
// project number. A value that is not in the form says false: the server reports
// that itself.
func SponsorGroupsHaveNumbers(raw string) bool {
	pairs, err := splitSponsorGroups(raw)
	if err != nil {
		return false
	}
	for _, p := range pairs {
		if _, ok := ParseNumber(p.key); ok {
			return true
		}
	}
	return false
}

// TranslateSponsorGroups rewrites every entry whose key is a project number to
// the GUID that guidOf gives, and keeps every other entry as it is. An entry whose
// number names no project is dropped (it never worked) and its number is returned
// in dropped. A key that is neither "default", a GUID nor a number is an error:
// the old servers would not have started with it.
func TranslateSponsorGroups(raw string, guidOf func(number int64) (string, bool, error)) (value string, dropped []string, err error) {
	pairs, err := splitSponsorGroups(raw)
	if err != nil {
		return "", nil, err
	}
	var out []string
	for _, p := range pairs {
		switch {
		case p.key == sponsorKeyDefault || IsGUID(p.key):
			out = append(out, p.key+"="+p.group)
		default:
			n, ok := ParseNumber(p.key)
			if !ok {
				return "", nil, fmt.Errorf("the key %q is not default, a project number or a project GUID", truncateKey(p.key))
			}
			guid, exists, err := guidOf(n)
			if err != nil {
				return "", nil, err
			}
			if !exists {
				dropped = append(dropped, p.key)
				continue
			}
			out = append(out, guid+"="+p.group)
		}
	}
	return strings.Join(out, ","), dropped, nil
}

func truncateKey(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
