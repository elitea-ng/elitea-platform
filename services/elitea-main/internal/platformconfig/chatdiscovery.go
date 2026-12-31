package platformconfig

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// SectionChatDiscovery is the installation's setting for Auto-discovery in
// chats (ADR-0080): whether a chat with no agent may find and start the
// project's agents, pipelines and toolkits, and the release guard of the
// stories that change how it behaves.
//
// `chat` is `allowed` (the default) or `forbidden`, the emergency switch: a
// forbidden installation ends Auto-discovery in every mode at the next turn.
// `mode` is the guard, see chatdiscovery.Mode; a deployment that never saved
// the section runs `legacy`, which leaves the start of a chat, the list and the
// tools as they were. The project switch and the item switch are not here. The
// limits (chatdiscovery.LimitFields) hold in the modes after legacy.
const SectionChatDiscovery = "chat_discovery"

// ChatDiscoverySettingsTTL is how long a replica keeps the section. It bounds
// how late a save of `forbidden` reaches a replica other than the one that took
// the save: the next turn after this long.
const ChatDiscoverySettingsTTL = 5 * time.Second

// Keys of SectionChatDiscovery.
const (
	KeyChatDiscoveryChat = "chat"
	KeyChatDiscoveryMode = "mode"
)

// Values of KeyChatDiscoveryChat.
const (
	ChatDiscoveryAllowed   = "allowed"
	ChatDiscoveryForbidden = "forbidden"
)

// ChatDiscoverySettings is the section as read.
type ChatDiscoverySettings struct {
	// Forbidden ends Auto-discovery for the whole installation.
	Forbidden bool
	Mode      chatdiscovery.Mode
	Limits    chatdiscovery.Limits
}

// DefaultChatDiscoverySettings is a deployment that never saved the section.
func DefaultChatDiscoverySettings() ChatDiscoverySettings {
	return ChatDiscoverySettings{Mode: chatdiscovery.DefaultMode, Limits: chatdiscovery.DefaultLimits()}
}

// ChatDiscoverySettingsFromValues is the section as stored. Only the exact
// value `forbidden` forbids, and only a value of the vocabulary changes the
// mode: a misspelt hand-written row leaves the defaults, which are today's
// behaviour. A limit outside its bounds keeps its default the same way.
func ChatDiscoverySettingsFromValues(values Values) ChatDiscoverySettings {
	settings := DefaultChatDiscoverySettings()
	if raw, present := values[KeyChatDiscoveryChat]; present {
		text, _ := raw.(string)
		settings.Forbidden = strings.TrimSpace(text) == ChatDiscoveryForbidden
	}
	if raw, present := values[KeyChatDiscoveryMode]; present {
		text, _ := raw.(string)
		if mode, ok := chatdiscovery.ParseMode(text); ok {
			settings.Mode = mode
		}
	}
	for _, field := range chatdiscovery.LimitFields {
		number, ok := values[field.Key].(float64)
		if ok && number == float64(int(number)) && int(number) >= field.Min && int(number) <= field.Max {
			*field.Of(&settings.Limits) = int(number)
		}
	}
	return settings
}

// LoadChatDiscoverySettings reads the section. A database without the table
// never saved it and answers the defaults. Any other read error answers the
// defaults and the error; the caller decides what an unreadable setting means.
func LoadChatDiscoverySettings(ctx context.Context, pool *pgxpool.Pool) (ChatDiscoverySettings, error) {
	if pool == nil {
		return DefaultChatDiscoverySettings(), nil
	}
	values, err := Load(ctx, pool, SectionChatDiscovery)
	if UndefinedTable(err) {
		return DefaultChatDiscoverySettings(), nil
	}
	if err != nil {
		return DefaultChatDiscoverySettings(), err
	}
	return ChatDiscoverySettingsFromValues(values), nil
}
