package inventoryrefresh

// Who an automatic refresh runs as, and what that person confirmed (#4213,
// review round 1).
//
// The refresh runs with the identity and credential visibility of the person
// who switched it on, as a run that person starts from the page does. That
// person is recorded by the SERVER, on the toolkit's write path
// (Recorder.Record, called by the toolkit handler with the authenticated
// principal), in a table no client can write. Nothing in the settings names
// the person, so no client value can.
//
// What the person confirmed is what decides what the source READS:
//
//   - ScopeHash: the source's entry of the Inventory toolkit (the switch, the
//     branch, the patterns, the interval).
//   - Fingerprint: where the source TOOLKIT reads from (type, host and
//     credential reference, repository, branches), taken from its stored row.
//
// When the scope differs from the recorded one, nobody confirmed it: the
// refresh stops (inventory.refresh_not_confirmed) until a person saves it
// switched on. When the fingerprint differs the refresh stops
// (inventory.refresh_source_changed) until a person switches it on again. A
// path that writes a toolkit without the handler (import, fork, copy,
// marketplace, a direct row write) records nothing, so it confers nobody's
// authority: its auto_refresh is read as not confirmed.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Grant is what a person confirmed for one source.
type Grant struct {
	Key         Key
	ActorUserID objectids.UserID
	ScopeHash   string
	Fingerprint string
	EnabledAt   time.Time
}

// GrantStore is the table of confirmations and the one read of a source
// toolkit's stored row the fingerprint needs.
type GrantStore interface {
	Grant(ctx context.Context, key Key) (Grant, bool, error)
	Put(ctx context.Context, grant Grant) error
	// Keep deletes the grants of the toolkit's sources that are not in keep.
	Keep(ctx context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, keep []objectids.ToolkitID) error
	// SourceRow reads a toolkit's type and stored settings.
	SourceRow(ctx context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID) (toolkitType string, settings map[string]any, found bool, err error)
}

// Recorder records confirmations.
type Recorder struct {
	Store GrantStore
	Now   func() time.Time
}

// Record is called after an Inventory toolkit was saved by a person. Every
// source the save leaves switched on is confirmed by that person, unless the
// scope is the one a person confirmed before: then the earlier person stays,
// since nothing that decides what is read changed. A source the save no
// longer has switched on loses its confirmation, so switching it on again
// makes the person who does it the one it runs as.
func (r Recorder) Record(ctx context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, actorUserID objectids.UserID, settings map[string]any) error {
	if !actorUserID.Valid() {
		return nil
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	var keep []objectids.ToolkitID
	for _, setting := range ParseSettings(settings) {
		keep = append(keep, setting.SourceID)
		key := Key{ProjectID: project, ToolkitID: toolkit, SourceID: setting.SourceID}
		scope := ScopeHash(settings, setting.SourceID)
		held, found, err := r.Store.Grant(ctx, key)
		if err != nil {
			return err
		}
		if found && held.ScopeHash == scope {
			continue
		}
		fingerprint := ""
		if kind, row, ok, err := r.Store.SourceRow(ctx, project, setting.SourceID); err != nil {
			return err
		} else if ok {
			fingerprint = Fingerprint(kind, row)
		}
		if err := r.Store.Put(ctx, Grant{Key: key, ActorUserID: actorUserID, ScopeHash: scope,
			Fingerprint: fingerprint, EnabledAt: now().UTC()}); err != nil {
			return err
		}
	}
	return r.Store.Keep(ctx, project, toolkit, keep)
}

// ScopeHash is a digest of one source's entry of the Inventory toolkit, minus
// the two keys the server writes back. Whatever decides what is read is in it.
func ScopeHash(settings map[string]any, sourceID objectids.ToolkitID) string {
	entry := map[string]any{}
	configs := objectOf(firstSet(settings, sourceConfigsKey, legacyConfigsKey))
	for key, value := range objectOf(configs[sourceID.String()]) {
		if key == KeyReason || key == KeyCheckedAt {
			continue
		}
		entry[key] = value
	}
	return digest(map[string]any{"source": sourceID.String(), "entry": entry})
}

// fingerprintKeys are the keys of a source toolkit's settings that decide
// where it reads from, besides every `*_configuration` object (host and
// credential reference).
var fingerprintKeys = []string{"repository", "repository_id", "project", "active_branch", "base_branch"}

// Fingerprint is a digest of where a source toolkit reads from: its type, its
// configuration objects (host, credential reference), repository and
// branches, as stored. Nothing of it is kept but the digest.
func Fingerprint(toolkitType string, settings map[string]any) string {
	picked := map[string]any{"type": strings.ToLower(toolkitType)}
	for key, value := range settings {
		if strings.HasSuffix(key, "_configuration") {
			picked[key] = value
		}
	}
	for _, key := range fingerprintKeys {
		if value, ok := settings[key]; ok {
			picked[key] = value
		}
	}
	return digest(picked)
}

func digest(value any) string {
	encoded, _ := json.Marshal(value) // maps marshal with sorted keys
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// WithoutAutoRefresh returns settings with the switch off in every source's
// entry: what an imported or forked toolkit starts with.
func WithoutAutoRefresh(settings map[string]any) map[string]any {
	out := make(map[string]any, len(settings))
	for key, value := range settings {
		out[key] = value
	}
	for _, name := range []string{sourceConfigsKey, legacyConfigsKey} {
		configs, ok := out[name].(map[string]any)
		if !ok {
			continue
		}
		cleaned := make(map[string]any, len(configs))
		ids := make([]string, 0, len(configs))
		for id := range configs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			entry, isObject := configs[id].(map[string]any)
			if !isObject {
				cleaned[id] = configs[id]
				continue
			}
			copied := make(map[string]any, len(entry))
			for key, value := range entry {
				if key == KeyAutoRefresh || key == KeyReason || key == KeyCheckedAt {
					continue
				}
				copied[key] = value
			}
			cleaned[id] = copied
		}
		out[name] = cleaned
	}
	return out
}
