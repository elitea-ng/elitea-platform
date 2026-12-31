// Package chatdiscovery is the one place Main reads whether Auto-discovery in
// chats is available (ADR-0080): the installation setting `chat_discovery` and
// its release guard, `mode`. Every story that changes how discovery behaves
// asks the Gate, so no code path reads the setting a second way.
package chatdiscovery

import (
	"context"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// SettingsReader reads the installation section; a platformconfig cached
// section satisfies it.
type SettingsReader interface {
	Get(ctx context.Context) (platformconfig.ChatDiscoverySettings, error)
}

// Gate answers what the installation allows.
type Gate struct {
	settings SettingsReader
}

// NewGate builds the gate. A nil reader means no setting was ever saved: the
// defaults, which are today's behaviour.
func NewGate(settings SettingsReader) *Gate {
	return &Gate{settings: settings}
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
