// Package chatdiscovery is the one place Main reads whether Auto-discovery in
// chats is available (ADR-0080): the installation setting `chat_discovery` and
// its release guard, `mode`. Every story that changes how discovery behaves
// asks the Gate, so no code path reads the setting a second way.
package chatdiscovery

import (
	"context"
	"errors"
	"log/slog"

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

// Gate answers what the installation and the project allow.
type Gate struct {
	settings SettingsReader
	projects ProjectStore
}

// NewGate builds the gate. A nil reader means no setting was ever saved: the
// defaults, which are today's behaviour.
func NewGate(settings SettingsReader) *Gate {
	return &Gate{settings: settings}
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

// Forbidden is true when the installation ended Auto-discovery. An unreadable
// setting counts as forbidden: a database fault never widens what a chat may
// start on its own, and the chat itself still runs as a plain model chat.
func (g *Gate) Forbidden(ctx context.Context) bool {
	settings, ok := g.read(ctx)
	return !ok || settings.Forbidden
}

// Off is true when something switched Auto-discovery off for this project's
// turn: the installation forbids it, or the project administrator did. The
// project and item switches work in every mode. A project switch that cannot
// be read counts as off, for the same reason an unreadable installation
// setting does.
func (g *Gate) Off(ctx context.Context, projectID objectids.ProjectID) bool {
	if g.Forbidden(ctx) {
		return true
	}
	if g == nil || g.projects == nil {
		return false
	}
	enabled, err := g.projects.ProjectEnabled(ctx, projectID)
	if err != nil {
		slog.WarnContext(ctx, "Auto-discovery project switch could not be read",
			slog.String("project_id", projectID.String()), slog.Any("error", err))
		return true
	}
	return !enabled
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
