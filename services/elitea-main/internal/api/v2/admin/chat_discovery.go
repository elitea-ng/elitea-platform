package admin

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// chatDiscoverySection is the installation's setting for Auto-discovery in
// chats (ADR-0080). It is LIVE: Main reads it through a per-replica cache at
// the start of every turn that asks for discovery. A platform section with no
// narrower permission, like share_links.
//
// `chat` is the emergency switch. `mode` is the release guard of the stories
// that change how discovery behaves; `legacy` keeps today's behaviour.
func chatDiscoverySection() map[string]any {
	const section = platformconfig.SectionChatDiscovery
	modes := make([]string, 0, len(chatdiscovery.Modes))
	for _, mode := range chatdiscovery.Modes {
		modes = append(modes, string(mode))
	}
	return map[string]any{
		"id":     section,
		"access": platformConfigAccess(adminaccess.AreaPlatform),
		"title":  "Auto-discovery",
		"description": "Whether a chat with no agent may find and start the agents, pipelines and toolkits of its " +
			"project on its own. Each project and each item can also switch it off. Forbidden ends it for every " +
			"project from the next turn.",
		"order": 19,
		"icon":  "explore",
		"fields": []map[string]any{
			{
				"key":         platformconfig.KeyChatDiscoveryChat,
				"type":        "string",
				"title":       "Availability",
				"description": "allowed or forbidden. A deployment that never saved this is allowed.",
				"section":     section,
				"default":     platformconfig.ChatDiscoveryAllowed,
				"enum":        []string{platformconfig.ChatDiscoveryAllowed, platformconfig.ChatDiscoveryForbidden},
			},
			{
				"key":   platformconfig.KeyChatDiscoveryMode,
				"type":  "string",
				"title": "Release guard",
				"description": "legacy keeps the behaviour of earlier releases. The other values switch on, one step " +
					"at a time, the rules that come with Auto-discovery. Leave it on legacy until told otherwise.",
				"section": section,
				"default": string(chatdiscovery.DefaultMode),
				"enum":    modes,
			},
		},
	}
}
