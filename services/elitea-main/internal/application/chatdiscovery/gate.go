// Package chatdiscovery is the one place Main reads whether Auto-discovery in
// chats is available (ADR-0080): the installation setting `chat_discovery` and
// its release guard, `mode`. Every story that changes how discovery behaves
// asks the Gate, so no code path reads the setting a second way.
package chatdiscovery

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// SettingsReader reads the installation section; a platformconfig cached
// section satisfies it.
type SettingsReader interface {
	Get(ctx context.Context) (platformconfig.ChatDiscoverySettings, error)
}

// ErrProjectNotFound: no such project (no tenant schema).
var ErrProjectNotFound = errors.New("project not found")

// ProjectStore reads and writes a project's own switch. A project with no
// stored value is on.
type ProjectStore interface {
	// ProjectEnabled is false only for a project that switched it off.
	ProjectEnabled(ctx context.Context, projectID objectids.ProjectID) (bool, error)
	// SetProjectEnabled stores the project's value on behalf of actorID.
	SetProjectEnabled(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, enabled bool) error
}

// ProjectState is a project's switch.
type ProjectState struct {
	ProjectID objectids.ProjectID `json:"project_id"`
	// Enabled is the project's own switch. A project with no stored value is
	// on. The installation setting is separate: see Gate.Forbidden.
	Enabled bool `json:"enabled"`
}

// FindableSource says whether a project has an item that Auto-discovery can
// find. It is a project fact, not an actor's: it ignores folder restrictions,
// so it can say yes when one person finds nothing, and never says no while
// there is something.
type FindableSource interface {
	ProjectHasFindable(ctx context.Context, projectID objectids.ProjectID, mode chatdiscovery.Mode) (bool, error)
}

// FindableTTL bounds how stale the answer of a FindableSource may be. A
// project that gains its first item reads "nothing to find" for at most this
// long, in every Main process.
const FindableTTL = 5 * time.Second

// The reasons Auto-discovery is unavailable for a project, as the capability
// answer names them (client contract 2.7).
const (
	ReasonPlatformForbidden = "platform_forbidden"
	ReasonProjectOff        = "project_off"
	ReasonNothingToFind     = "nothing_to_find"
)

// findableKey: the modes do not find the same kinds.
type findableKey struct {
	projectID objectids.ProjectID
	mode      chatdiscovery.Mode
}

type findableEntry struct {
	findable bool
	expires  time.Time
}

// Gate answers what the installation and the project allow.
type Gate struct {
	settings SettingsReader
	projects ProjectStore
	findable FindableSource
	now      func() time.Time

	mu    sync.Mutex
	cache map[findableKey]findableEntry
}

// NewGate builds the gate. A nil reader means no setting was ever saved: the
// defaults, which are today's behaviour.
func NewGate(settings SettingsReader) *Gate {
	return &Gate{settings: settings, now: time.Now}
}

// WithFindable attaches the probe behind "nothing to find". Without it a
// project always has something to find.
func (g *Gate) WithFindable(source FindableSource) *Gate {
	if g != nil {
		g.findable = source
	}
	return g
}

// WithProjects attaches the store of the project switch. Without it every
// project is on.
func (g *Gate) WithProjects(projects ProjectStore) *Gate {
	if g != nil {
		g.projects = projects
	}
	return g
}

// read answers the section and whether it could be read.
func (g *Gate) read(ctx context.Context) (platformconfig.ChatDiscoverySettings, bool) {
	if g == nil || g.settings == nil {
		return platformconfig.DefaultChatDiscoverySettings(), true
	}
	settings, err := g.settings.Get(ctx)
	if err != nil {
		slog.WarnContext(ctx, "Auto-discovery setting could not be read", slog.Any("error", err))
		return platformconfig.DefaultChatDiscoverySettings(), false
	}
	return settings, true
}

// DiscoveryMode is the release guard. An unreadable setting answers legacy,
// today's behaviour.
func (g *Gate) DiscoveryMode(ctx context.Context) chatdiscovery.Mode {
	settings, _ := g.read(ctx)
	return settings.Mode
}

// FloorRequired is true when a run that Auto-discovery starts must ask before
// every call that changes something (ADR-0080): in every mode after legacy. An
// unreadable setting answers true, so a database fault never takes the
// questions away.
func (g *Gate) FloorRequired(ctx context.Context) bool {
	settings, ok := g.read(ctx)
	return !ok || settings.Mode.Governed()
}

// DiscoveryLimits is what one chat may use of Auto-discovery in the modes
// after legacy. An unreadable setting answers the defaults.
func (g *Gate) DiscoveryLimits(ctx context.Context) chatdiscovery.Limits {
	settings, _ := g.read(ctx)
	return settings.Limits
}

// Forbidden is true when the installation ended Auto-discovery. An unreadable
// setting counts as forbidden: a database fault never widens what a chat may
// start on its own, and the chat itself still runs as a plain model chat.
func (g *Gate) Forbidden(ctx context.Context) bool {
	settings, ok := g.read(ctx)
	return !ok || settings.Forbidden
}

// Reason says why Auto-discovery is off for this project's turn, or "" when it
// is on. The installation's emergency switch comes first, then the project's;
// "nothing to find" applies only once the release guard is past legacy, so a
// project that switched nothing off keeps today's behaviour in legacy. The
// project and item switches work in every mode. A switch that cannot be read
// counts as off, for the same reason an unreadable installation setting does;
// an unreadable "anything findable" probe counts as findable, which is today's
// behaviour.
func (g *Gate) Reason(ctx context.Context, projectID objectids.ProjectID) string {
	if g.Forbidden(ctx) {
		return ReasonPlatformForbidden
	}
	if g == nil {
		return ""
	}
	if g.projects != nil {
		enabled, err := g.projects.ProjectEnabled(ctx, projectID)
		if err != nil {
			slog.WarnContext(ctx, "Auto-discovery project switch could not be read",
				slog.String("project_id", projectID.String()), slog.Any("error", err))
			return ReasonProjectOff
		}
		if !enabled {
			return ReasonProjectOff
		}
	}
	if g.findable != nil {
		if mode := g.DiscoveryMode(ctx); mode.Governed() && !g.hasFindable(ctx, projectID, mode) {
			return ReasonNothingToFind
		}
	}
	return ""
}

// PlatformReason is Reason without a project: what the installation alone
// says.
func (g *Gate) PlatformReason(ctx context.Context) string {
	if g.Forbidden(ctx) {
		return ReasonPlatformForbidden
	}
	return ""
}

// Off is true when Reason names one.
func (g *Gate) Off(ctx context.Context, projectID objectids.ProjectID) bool {
	return g.Reason(ctx, projectID) != ""
}

// hasFindable answers the probe through a short cache.
func (g *Gate) hasFindable(ctx context.Context, projectID objectids.ProjectID, mode chatdiscovery.Mode) bool {
	key := findableKey{projectID: projectID, mode: mode}
	g.mu.Lock()
	entry, ok := g.cache[key]
	g.mu.Unlock()
	if ok && g.now().Before(entry.expires) {
		return entry.findable
	}
	findable, err := g.findable.ProjectHasFindable(ctx, projectID, mode)
	if err != nil {
		slog.WarnContext(ctx, "Auto-discovery could not tell whether the project has anything to find",
			slog.String("project_id", projectID.String()), slog.Any("error", err))
		return true
	}
	g.mu.Lock()
	if g.cache == nil {
		g.cache = map[findableKey]findableEntry{}
	}
	g.cache[key] = findableEntry{findable: findable, expires: g.now().Add(FindableTTL)}
	g.mu.Unlock()
	return findable
}

// Forget drops what the gate remembers about the project's findable items, so
// the next question reads them again. An item switch calls it: the answer is
// then right at once on this instance, and at most FindableTTL late on any
// other.
func (g *Gate) Forget(projectID objectids.ProjectID) {
	if g == nil {
		return
	}
	g.mu.Lock()
	for _, mode := range chatdiscovery.Modes {
		delete(g.cache, findableKey{projectID: projectID, mode: mode})
	}
	g.mu.Unlock()
}

// State answers the project's own switch.
func (g *Gate) State(ctx context.Context, projectID objectids.ProjectID) (ProjectState, error) {
	if g == nil || g.projects == nil {
		return ProjectState{}, errors.New("project switch is unavailable")
	}
	enabled, err := g.projects.ProjectEnabled(ctx, projectID)
	if err != nil {
		return ProjectState{}, err
	}
	return ProjectState{ProjectID: projectID, Enabled: enabled}, nil
}

// Set stores the project's switch and answers the new state.
func (g *Gate) Set(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, enabled bool) (ProjectState, error) {
	if g == nil || g.projects == nil {
		return ProjectState{}, errors.New("project switch is unavailable")
	}
	if err := g.projects.SetProjectEnabled(ctx, projectID, actorID, enabled); err != nil {
		return ProjectState{}, err
	}
	return g.State(ctx, projectID)
}
