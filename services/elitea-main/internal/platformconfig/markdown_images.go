package platformconfig

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// SectionMarkdownImages is the image host list of the clients (ADR-0058
// section 3, story E3.13, issue 2658). An image address in model output is a
// way to send data out: a client that renders markdown fetches the image
// with no click. The list says which hosts a client may load a markdown
// image from.
//
//   - `mode`: `open` loads an image from any host (the behaviour before this
//     setting); `allowlist` loads one only from the deployment's own origin,
//     the hosts below and the artifact hosts the server adds, and is the
//     default of a deployment that never saved the section.
//   - `hosts`: exact hosts or `*.domain` entries in the egresslib host
//     grammar (egresslib.ParseHostEntry), at most MaxMarkdownImageHosts. A
//     wildcard matches names under the domain, never the domain itself and
//     never an IP address.
//
// A fresh install gets `allowlist` with no hosts (shared 0351). An upgrade
// gets no row, and a deployment with no row is `allowlist` with no hosts too
// (issue 3938): the web client already treated a missing mode as
// `allowlist` (issue 3758), and the server answering `open` for the same
// deployment let outside images load. Only a saved `open` opens.
//
// The web client applies the list (story E3.11b, issue 2384); the mobile app
// never loads a remote image at all (E3.11c, issue 2385), which is stricter.
// Main reads the section on every platform settings call: there is no cache.
const SectionMarkdownImages = "markdown_images"

// Field keys of SectionMarkdownImages.
const (
	KeyMarkdownImagesMode  = "mode"
	KeyMarkdownImagesHosts = "hosts"
)

// MarkdownImageMode is the mode of the list.
type MarkdownImageMode string

const (
	MarkdownImagesOpen      MarkdownImageMode = "open"
	MarkdownImagesAllowlist MarkdownImageMode = "allowlist"
)

// MaxMarkdownImageHosts bounds the list, the bound of the exfil_url
// detector's allowed_hosts.
const MaxMarkdownImageHosts = 64

// MaxMarkdownImageHostBytes bounds one entry: a 253-byte name, a colon and a
// port.
const MaxMarkdownImageHostBytes = 261

// MarkdownImageSettings is the section as Main applies it.
type MarkdownImageSettings struct {
	Mode MarkdownImageMode
	// Hosts are the stored entries that parse, normalised, in stored order
	// without duplicates. An entry that does not parse is dropped: it can
	// only have arrived by hand, and dropping it narrows the list.
	Hosts []string
}

// DefaultMarkdownImageSettings is a deployment that never saved the section:
// `allowlist` with no configured host (issue 3938), the same answer as a
// fresh install. It was `open` until then, which let an upgraded deployment
// load images from any host while the documentation and the client said
// they show as links.
func DefaultMarkdownImageSettings() MarkdownImageSettings {
	return MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{}}
}

// UnreadableMarkdownImageSettings is the answer while the store cannot be
// read: `allowlist` with no configured host, so a database fault never opens
// the control. The client still loads images from the deployment origin and
// the artifact hosts.
func UnreadableMarkdownImageSettings() MarkdownImageSettings {
	return MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{}}
}

// MarkdownImageSettingsFromValues is the overlay of the stored rows on the
// default. A mode row that is not `open` reads as `allowlist`: a misspelt
// hand-written row narrows, never widens. A row of the section with no mode
// key is the default mode, `allowlist`.
func MarkdownImageSettingsFromValues(values Values) MarkdownImageSettings {
	settings := DefaultMarkdownImageSettings()
	if raw, present := values[KeyMarkdownImagesMode]; present {
		mode, _ := raw.(string)
		if MarkdownImageMode(strings.TrimSpace(mode)) == MarkdownImagesOpen {
			settings.Mode = MarkdownImagesOpen
		}
	}
	for _, raw := range values.Strings(KeyMarkdownImagesHosts) {
		entry, err := egresslib.ParseHostEntry(raw)
		if err != nil {
			continue
		}
		if host := entry.String(); !slices.Contains(settings.Hosts, host) {
			settings.Hosts = append(settings.Hosts, host)
		}
	}
	return settings
}

// LoadMarkdownImageSettings reads the section. A database without the table
// never saved it: the default, no error. Any other read error answers
// UnreadableMarkdownImageSettings and the error.
func LoadMarkdownImageSettings(ctx context.Context, pool *pgxpool.Pool) (MarkdownImageSettings, error) {
	if pool == nil {
		return DefaultMarkdownImageSettings(), nil
	}
	values, err := Load(ctx, pool, SectionMarkdownImages)
	if UndefinedTable(err) {
		return DefaultMarkdownImageSettings(), nil
	}
	if err != nil {
		return UnreadableMarkdownImageSettings(), err
	}
	return MarkdownImageSettingsFromValues(values), nil
}

// EffectiveMarkdownImageHosts is the list a client is sent: in `allowlist`
// mode the configured hosts, then the artifact hosts (the public hosts of
// the object store, storage.PublicImageHosts), without duplicates; in `open`
// mode none, because the list does not apply. The deployment's own origin is
// never listed: a client always allows it.
func EffectiveMarkdownImageHosts(settings MarkdownImageSettings, artifactHosts []string) []string {
	out := []string{}
	if settings.Mode != MarkdownImagesAllowlist {
		return out
	}
	for _, list := range [][]string{settings.Hosts, artifactHosts} {
		for _, host := range list {
			if host != "" && !slices.Contains(out, host) {
				out = append(out, host)
			}
		}
	}
	return out
}

// ValidateMarkdownImageValues checks a save of the section: the mode is
// `open` or `allowlist`; the host list is a list of strings, at most
// MaxMarkdownImageHosts, each a host entry the egresslib host grammar
// accepts. It answers the sentence the administrator is shown, "" when the
// save may be stored.
func ValidateMarkdownImageValues(values map[string]any) string {
	if raw, present := values[KeyMarkdownImagesMode]; present {
		mode, _ := raw.(string)
		switch MarkdownImageMode(mode) {
		case MarkdownImagesOpen, MarkdownImagesAllowlist:
		default:
			return fmt.Sprintf("%q must be open or allowlist", KeyMarkdownImagesMode)
		}
	}
	raw, present := values[KeyMarkdownImagesHosts]
	if !present {
		return ""
	}
	items, ok := raw.([]any)
	if !ok {
		return fmt.Sprintf("%q must be a list of hosts", KeyMarkdownImagesHosts)
	}
	if len(items) > MaxMarkdownImageHosts {
		return fmt.Sprintf("%q lists %d hosts; the limit is %d", KeyMarkdownImagesHosts, len(items), MaxMarkdownImageHosts)
	}
	for index, item := range items {
		entry, ok := item.(string)
		if !ok {
			return fmt.Sprintf("%q[%d] must be a string", KeyMarkdownImagesHosts, index)
		}
		if len(entry) > MaxMarkdownImageHostBytes {
			return fmt.Sprintf("%q[%d] is too long", KeyMarkdownImagesHosts, index)
		}
		if _, err := egresslib.ParseHostEntry(entry); err != nil {
			return fmt.Sprintf("%q[%d]: %v", KeyMarkdownImagesHosts, index, err)
		}
	}
	return ""
}

// MarkdownImagesWidened reports whether a save widens the list: the mode in
// effect goes from `allowlist` to `open`, or, in `allowlist` mode after the
// save, an entry is listed that no entry before covered (egresslib
// Entry.Covers). Coverage, not the entry text: tightening `*.example.com`
// to `images.example.com`, or `host` to `host:8443`, narrows the list and
// raises nothing; `host:8443` to `host`, or a new suffix, widens it. prior is the section as stored
// before the save, saved the keys of the save. A save that narrows, keeps the
// list, or changes an `open` list widens nothing. A section never saved is
// `allowlist` with no host (issue 3938), so its first save of `open` or of a
// host widens it.
func MarkdownImagesWidened(prior Values, saved map[string]any) bool {
	after := Values{}
	for key, value := range prior {
		after[key] = value
	}
	for key, value := range saved {
		after[key] = value
	}
	before, now := MarkdownImageSettingsFromValues(prior), MarkdownImageSettingsFromValues(after)
	if before.Mode == MarkdownImagesOpen {
		return false
	}
	if now.Mode == MarkdownImagesOpen {
		return true
	}
	var covered []egresslib.Entry
	for _, host := range before.Hosts {
		if entry, err := egresslib.ParseHostEntry(host); err == nil {
			covered = append(covered, entry)
		}
	}
	for _, host := range now.Hosts {
		entry, err := egresslib.ParseHostEntry(host)
		if err != nil {
			continue
		}
		if !slices.ContainsFunc(covered, func(p egresslib.Entry) bool { return p.Covers(entry) }) {
			return true
		}
	}
	return false
}
