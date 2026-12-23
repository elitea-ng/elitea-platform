package admin

import (
	"fmt"
	"math"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/clientversion"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The `native_client_policy` Configuration section (ADR-0025 decision 5,
// WP4). It is LIVE — no unavailable_reason — because three consumers read it
// through internal/application/nativepolicy: the discovery document's public
// subset, the `client_policy` object of every native token response, and the
// 426 minimum-version gate (apimw.ClientVersion and the token endpoint). The
// device-side fields (lock, screenshots, offline limits) are enforced by the
// client; the server's part is to deliver them with every token.

// PolicyInvalidator drops a cached policy after a save (*nativepolicy.Service).
type PolicyInvalidator interface {
	Invalidate()
}

// WithNativeClientPolicy supplies the cache a save invalidates. Without it a
// save still lands; replicas pick it up within the cache TTL.
func WithNativeClientPolicy(policy PolicyInvalidator) Option {
	return func(h *Handler) {
		if policy == nil {
			return
		}
		h.nativePolicy = policy
	}
}

func (h *Handler) invalidateNativeClientPolicy() {
	if h.nativePolicy != nil {
		h.nativePolicy.Invalidate()
	}
}

// nativeClientPolicySection is declared in config_schemas.go's list. Its
// permission is the one both native admin surfaces share (coordinator
// decision 6), granted by shared 0141 — no migration of its own.
func nativeClientPolicySection() map[string]any {
	const section = platformconfig.SectionNativeClientPolicy
	defaults := platformconfig.DefaultNativeClientPolicy()
	return map[string]any{
		"id":     section,
		"access": nativeClientsSectionAccess,
		"title":  "Native client policy",
		"description": "What this deployment requires of its mobile and desktop apps. The policy is sent with " +
			"every token an app receives, so a change reaches signed-in devices within one access-token " +
			"lifetime. The app enforces the device settings; the server refuses app versions below the minimum.",
		"order":               7,
		"icon":                "phonelink_lock",
		"always_visible":      true,
		"required_permission": adminaccess.ConfigurationNativeClients,
		"fields": append([]map[string]any{
			{
				"key":         platformconfig.KeyNativeRequireDeviceLock,
				"type":        "boolean",
				"title":       "Require Device Lock",
				"description": "The app refuses to run on a device without a passcode or biometric lock.",
				"section":     section,
				"default":     defaults.RequireDeviceLock,
			},
			{
				"key":   platformconfig.KeyNativeIdleLockSeconds,
				"type":  "integer",
				"title": "Idle Lock (seconds)",
				"description": fmt.Sprintf("Lock the app after this many seconds in the background. 0 never "+
					"locks. At most %d.", platformconfig.MaxIdleLockSeconds),
				"section": section,
				"default": defaults.IdleLockSeconds,
				"minimum": 0,
				"maximum": platformconfig.MaxIdleLockSeconds,
			},
			{
				"key":         platformconfig.KeyNativeAllowScreenshots,
				"type":        "boolean",
				"title":       "Allow Screenshots",
				"description": "When off, the app blocks screenshots and screen recording where the platform allows it.",
				"section":     section,
				"default":     defaults.AllowScreenshots,
			},
			{
				"key":   platformconfig.KeyNativeOfflineRetentionDays,
				"type":  "integer",
				"title": "Offline Retention (days)",
				"description": fmt.Sprintf("How long the app may keep conversations on the device without "+
					"reaching this deployment. 0 disables offline storage. At most %d.",
					platformconfig.MaxOfflineRetentionDays),
				"section": section,
				"default": defaults.OfflineRetentionDays,
				"minimum": 0,
				"maximum": platformconfig.MaxOfflineRetentionDays,
			},
			{
				"key":         platformconfig.KeyNativeOfflineMaxMB,
				"type":        "integer",
				"title":       "Offline Storage Limit (MB)",
				"description": "The most the app may store on the device for offline use.",
				"section":     section,
				"default":     defaults.OfflineMaxMB,
				"minimum":     0,
				"maximum":     platformconfig.MaxOfflineMB,
			},
			{
				"key":         platformconfig.KeyNativeOfflineAttachments,
				"type":        "boolean",
				"title":       "Offline Attachments",
				"description": "Whether attachments are kept on the device for offline use, or only messages.",
				"section":     section,
				"default":     defaults.OfflineAttachments,
			},
			{
				"key":   platformconfig.KeyNativeMinClientVersion,
				"type":  "string",
				"title": "Minimum App Version",
				"description": "Apps older than this version (for example 2.1.0) are told to update and refused " +
					"with 426. It cannot be lower than " + clientversion.ContractMinimum + ", the first app " +
					"version that reads this server; leave empty for that. A registered app can set a " +
					"higher minimum of its own.",
				"section": section,
				"default": defaults.MinClientVersion,
			},
			// Data controls (client contract 1.3). The app enforces each one;
			// discovery publishes them so a share extension or a widget obeys
			// them before the app holds a token.
			{
				"key":         platformconfig.KeyNativeAllowShareOut,
				"type":        "boolean",
				"title":       "Allow Copy, Share and Export",
				"description": "Whether people may copy, share or export messages and transcripts out of the app.",
				"section":     section,
				"default":     defaults.AllowShareOut,
			},
			{
				"key":         platformconfig.KeyNativeAllowShareIn,
				"type":        "boolean",
				"title":       "Allow Sharing Into the App",
				"description": "Whether other apps may send text, links, files or photos to an agent through the system share sheet.",
				"section":     section,
				"default":     defaults.AllowShareIn,
			},
			{
				"key":   platformconfig.KeyNativeAllowCloudSTT,
				"type":  "boolean",
				"title": "Allow Cloud Speech Recognition",
				"description": "When off, dictation runs on the device only. When on, the app may use a recogniser " +
					"that sends audio off the device.",
				"section": section,
				"default": defaults.AllowCloudSTT,
			},
			{
				"key":   platformconfig.KeyNativeNotificationPreview,
				"type":  "string",
				"title": "Notification Preview",
				"description": "What a notification shows on the lock screen: `none` shows a generic text only, " +
					"`title` shows the conversation or item title. Message content is never shown.",
				"section": section,
				"default": defaults.NotificationPreview,
				"enum":    platformconfig.NotificationPreviewValues(),
			},
			{
				"key":         platformconfig.KeyNativeAllowNotificationActions,
				"type":        "boolean",
				"title":       "Allow Notification Actions",
				"description": "Whether a notification offers actions such as Mark as read. A decision always needs the app unlocked.",
				"section":     section,
				"default":     defaults.AllowNotificationActions,
			},
			{
				"key":   platformconfig.KeyNativeAllowSystemSurfaces,
				"type":  "boolean",
				"title": "Show Titles on Widgets and Quick Actions",
				"description": "When off, widgets and home-screen quick actions show counts only. When on, they may " +
					"show conversation and agent titles, which are then visible outside the app's lock.",
				"section": section,
				"default": defaults.AllowSystemSurfaces,
			},
			{
				"key":   platformconfig.KeyNativeSupportContact,
				"type":  "string",
				"title": "IT Support Contact",
				"description": "Shown in the apps' About and Settings, for example `IT Service Desk, +1 555 0100` " +
					"or `help@example.com`. An email address, a phone number or an https address is a link. " +
					"A device's managed configuration can set its own. Leave empty to show none.",
				"section":   section,
				"default":   defaults.SupportContact,
				"maxLength": platformconfig.MaxSupportContactRunes,
			},
		}, localWorkFields(section, defaults.LocalWork)...),
	}
}

// localWorkFields are the `local_work` group (ADR-0029 decision 6, client
// contract 1.5). The desktop enforces every field. The server refuses a local
// turn start while Allow Local Work is off. The other fields show only when
// it is on.
func localWorkFields(section string, defaults platformconfig.LocalWorkPolicy) []map[string]any {
	visible := map[string]any{"field": platformconfig.KeyNativeLocalWorkAllowed, "value": true}
	patternList := func(key, title, description string) map[string]any {
		return map[string]any{
			"key":          key,
			"type":         "array",
			"items":        map[string]any{"type": "string"},
			"title":        title,
			"description":  description,
			"section":      section,
			"default":      []any{},
			"maxItems":     platformconfig.MaxLocalWorkPatterns,
			"visible_when": visible,
		}
	}
	return []map[string]any{
		{
			"key":   platformconfig.KeyNativeLocalWorkAllowed,
			"type":  "boolean",
			"title": "Allow Local Work",
			"description": "Whether the desktop app may run agents on the user's machine, against local folders. " +
				"When off, the server refuses every local turn.",
			"section": section,
			"default": defaults.Allowed,
		},
		{
			"key":          platformconfig.KeyNativeLocalWorkShell,
			"type":         "boolean",
			"title":        "Allow Shell Commands",
			"description":  "Whether local turns may run shell commands in the workspace.",
			"section":      section,
			"default":      defaults.Shell,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkMaxSandboxMode,
			"type":  "string",
			"title": "Widest Sandbox Mode",
			"description": "The least confined sandbox a local command may use: `read-only`, `workspace-write` " +
				"(writes inside the workspace only) or `full-access`. A user can always choose a narrower one.",
			"section":      section,
			"default":      defaults.MaxSandboxMode,
			"enum":         platformconfig.SandboxModeValues(),
			"visible_when": visible,
		},
		{
			"key":          platformconfig.KeyNativeLocalWorkNetwork,
			"type":         "boolean",
			"title":        "Allow Network in the Sandbox",
			"description":  "Whether sandboxed local commands may reach the network.",
			"section":      section,
			"default":      defaults.Network,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkFolderTrust,
			"type":  "boolean",
			"title": "Allow Trusted Folders (No Sandbox)",
			"description": "Whether a person may trust a desktop folder so that its commands run outside the sandbox, " +
				"as their own user with their login environment and the network, still under approvals and the " +
				"denied commands. Takes effect only while the Widest Sandbox Mode is full-access and the shell and the " +
				"network are allowed. Turning it off suspends every trusted folder on its next policy refresh.",
			"section":      section,
			"default":      defaults.FolderTrust,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkFullAuto,
			"type":  "boolean",
			"title": "Allow Full Auto Mode",
			"description": "Whether a person may run a desktop thread in Full auto: it answers every approval question " +
				"Bypass answers, and also the questions asked after the agent read content from outside the folder. " +
				"Denied commands, forbidden rules and a built-in list (recursive deletes outside the folder, credential " +
				"stores, shell profiles, the app's own settings) still apply. Off hides the mode on the desktop.",
			"section":      section,
			"default":      defaults.FullAuto,
			"visible_when": visible,
		},
		patternList(platformconfig.KeyNativeLocalWorkCommandAllow, "Allowed Commands",
			fmt.Sprintf("Command patterns that run without asking the user. At most %d patterns of %d bytes.",
				platformconfig.MaxLocalWorkPatterns, platformconfig.MaxLocalWorkPatternBytes)),
		patternList(platformconfig.KeyNativeLocalWorkCommandDeny, "Denied Commands",
			fmt.Sprintf("Command patterns that never run. A deny wins over an allow. At most %d patterns of %d bytes.",
				platformconfig.MaxLocalWorkPatterns, platformconfig.MaxLocalWorkPatternBytes)),
		patternList(platformconfig.KeyNativeLocalWorkPathDeny, "Denied Paths",
			fmt.Sprintf("Path patterns local tools must not read or write, for example **/.env. At most %d "+
				"patterns of %d bytes.", platformconfig.MaxLocalWorkPatterns, platformconfig.MaxLocalWorkPatternBytes)),
		{
			"key":          platformconfig.KeyNativeLocalWorkLocalMCP,
			"type":         "boolean",
			"title":        "Allow Local MCP Servers",
			"description":  "Whether users may add MCP servers that run on their own machine.",
			"section":      section,
			"default":      defaults.LocalMCP,
			"visible_when": visible,
		},
		{
			"key":          platformconfig.KeyNativeLocalWorkLocalIndex,
			"type":         "boolean",
			"title":        "Allow Local Index",
			"description":  "Whether the app may index a workspace folder on the device (text and code structure; vectors are the two embedding switches below).",
			"section":      section,
			"default":      defaults.LocalIndex,
			"visible_when": visible,
		},
		{
			"key":          platformconfig.KeyNativeLocalWorkCloudSync,
			"type":         "boolean",
			"title":        "Allow Cloud Sync of Folders",
			"description":  "Whether a workspace folder may be synced to an artifact bucket, which sends its files to this deployment.",
			"section":      section,
			"default":      defaults.CloudSync,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkMemoryWrite,
			"type":  "boolean",
			"title": "Allow Local Turns to Save Memories",
			"description": "Whether a local turn may save to the user's cloud memory, which can carry workspace " +
				"content off the device. Recall is always allowed.",
			"section":      section,
			"default":      defaults.MemoryWrite,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkCloudHandoff,
			"type":  "boolean",
			"title": "Allow Send to Cloud",
			"description": "Whether a Local work thread may be sent to the cloud executor, which uploads the folder's " +
				"files to this deployment. The Cloud executor section and the project settings can narrow it.",
			"section":      section,
			"default":      defaults.CloudHandoff,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkIndexLocalEmbeddings,
			"type":  "boolean",
			"title": "Allow On-Device Index Embeddings",
			"description": "Whether users may add vectors to a local index with an embedding model that runs on their " +
				"own machine (downloaded when they choose one). Nothing leaves the device. Embeddings stay off " +
				"until the user turns them on for a workspace.",
			"section":      section,
			"default":      defaults.IndexLocalEmbeddings,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkIndexRemoteEmbeddings,
			"type":  "boolean",
			"title": "Allow Index Embeddings Through This Deployment",
			"description": "Whether users may embed a local index through this deployment's embeddings route, which " +
				"receives the workspace's text and spends the user's budget. Turning it off makes the app drop the " +
				"vectors made this way.",
			"section":      section,
			"default":      defaults.IndexRemoteEmbeddings,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkIndexModelMirrorURL,
			"type":  "string",
			"title": "Embedding Model Mirror URL",
			"description": "Where the app downloads on-device embedding models from instead of Hugging Face: an " +
				"https base URL laid out as the Hugging Face CDN (<base>/<repo>/resolve/<revision>/<file>). Leave " +
				"empty for Hugging Face. Every file is checked against the checksum built into the app.",
			"section":      section,
			"default":      defaults.IndexModelMirrorURL,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkWeb,
			"type":  "boolean",
			"title": "Allow Web Search and Fetch",
			"description": "Whether a local turn may use the Web Search toolkit, which sends the turn's queries " +
				"and URLs to the search providers enabled under Web search. The server refuses those calls while it is off.",
			"section":      section,
			"default":      defaults.Web,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkHostIntel,
			"type":  "boolean",
			"title": "Allow Internet Host Intelligence",
			"description": "Whether a local turn may use the Host Intelligence toolkit (Shodan host search and " +
				"lookup). The server refuses those calls while it is off.",
			"section":      section,
			"default":      defaults.HostIntel,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkComputerUse,
			"type":  "boolean",
			"title": "Allow Computer Use",
			"description": "Whether a local turn may see and use the user's other applications through the " +
				"accessibility interface (macOS). The user also turns it on per device and approves each " +
				"application. An unattended run never acts on an application.",
			"section":      section,
			"default":      defaults.ComputerUse,
			"visible_when": visible,
		},
		bundleIDList(platformconfig.KeyNativeLocalWorkComputerUseAppsAllow, "Computer Use: Allowed Apps",
			fmt.Sprintf("When not empty, the only applications computer use may touch, by bundle id (for "+
				"example com.apple.mail, or com.example.* for a vendor's apps). At most %d entries.",
				platformconfig.MaxBundleIDPatterns), section, visible),
		bundleIDList(platformconfig.KeyNativeLocalWorkComputerUseAppsDeny, "Computer Use: Denied Apps",
			fmt.Sprintf("Applications computer use never touches, by bundle id. They are added to the "+
				"built-in list (Elitea, password managers, terminals, Screen Time, the login window and "+
				"the security settings), which cannot be removed. A deny wins over an allow. At most %d entries.",
				platformconfig.MaxBundleIDPatterns), section, visible),
		{
			"key":   platformconfig.KeyNativeLocalWorkBrowser,
			"type":  "boolean",
			"title": "Allow the Browser Pane",
			"description": "Whether the desktop app shows its browser pane beside a local thread, and offers the " +
				"agent the browser tools. Off, neither the person nor the agent can open a page in the app.",
			"section":      section,
			"default":      defaults.Browser,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkBrowserAgent,
			"type":  "boolean",
			"title": "Let the Agent Drive the Browser Pane",
			"description": "Whether the agent may open, read and act on pages in the browser pane. Off, the person " +
				"can still browse there. Form submits, uploads and downloads are asked; buying, paying, deleting, " +
				"sending and signing are asked every time.",
			"section":      section,
			"default":      defaults.BrowserAgent,
			"visible_when": visible,
		},
		browserDomainList(platformconfig.KeyNativeLocalWorkBrowserAllowDomains, "Browser Pane: Allowed Domains",
			fmt.Sprintf("When not empty, the only hosts the browser pane loads. example.com covers it and every "+
				"host under it; *.example.com only the hosts under it. At most %d entries.",
				platformconfig.MaxBrowserDomains), section, visible),
		browserDomainList(platformconfig.KeyNativeLocalWorkBrowserDenyDomains, "Browser Pane: Denied Domains",
			fmt.Sprintf("Hosts the browser pane never loads, written as for the allowed domains. A deny wins over "+
				"an allow. At most %d entries.", platformconfig.MaxBrowserDomains), section, visible),
		{
			"key":          platformconfig.KeyNativeLocalWorkBrowserHTTP,
			"type":         "boolean",
			"title":        "Browser Pane: Allow Plain HTTP",
			"description":  "Whether the browser pane may load plain http pages. Off, https only.",
			"section":      section,
			"default":      defaults.BrowserHTTP,
			"visible_when": visible,
		},
		{
			"key":   platformconfig.KeyNativeLocalWorkBrowserPrivateNetwork,
			"type":  "boolean",
			"title": "Browser Pane: Allow Local and Private Addresses",
			"description": "Whether the browser pane may load localhost, loopback and private network addresses (for " +
				"developers testing a local app). Link-local and metadata addresses stay refused.",
			"section":      section,
			"default":      defaults.BrowserPrivateNetwork,
			"visible_when": visible,
		},
	}
}

// browserDomainList is a browser pane domain list field (ADR-0048 decision 8).
func browserDomainList(key, title, description, section string, visible map[string]any) map[string]any {
	return map[string]any{
		"key":          key,
		"type":         "array",
		"items":        map[string]any{"type": "string"},
		"title":        title,
		"description":  description,
		"section":      section,
		"default":      []any{},
		"maxItems":     platformconfig.MaxBrowserDomains,
		"visible_when": visible,
	}
}

// bundleIDList is a computer-use app list field (ADR-0047 decision 3).
func bundleIDList(key, title, description, section string, visible map[string]any) map[string]any {
	return map[string]any{
		"key":          key,
		"type":         "array",
		"items":        map[string]any{"type": "string"},
		"title":        title,
		"description":  description,
		"section":      section,
		"default":      []any{},
		"maxItems":     platformconfig.MaxBundleIDPatterns,
		"visible_when": visible,
	}
}

// validateNativeClientPolicyValues applies the rules the schema cannot: integer
// ranges (JSON numbers arrive as float64, so integrality too), the version
// grammar, and the notification_preview values (also an `enum` in the schema;
// checked here as well so this function alone is the whole rule). The generic validator has already checked each value's JSON type.
func validateNativeClientPolicyValues(values map[string]any) string {
	bounds := map[string]int64{
		platformconfig.KeyNativeIdleLockSeconds:      platformconfig.MaxIdleLockSeconds,
		platformconfig.KeyNativeOfflineRetentionDays: platformconfig.MaxOfflineRetentionDays,
		platformconfig.KeyNativeOfflineMaxMB:         platformconfig.MaxOfflineMB,
	}
	for _, key := range []string{
		platformconfig.KeyNativeIdleLockSeconds,
		platformconfig.KeyNativeOfflineRetentionDays,
		platformconfig.KeyNativeOfflineMaxMB,
	} {
		raw, present := values[key]
		if !present {
			continue
		}
		number, ok := raw.(float64)
		if !ok || math.IsNaN(number) || number != math.Trunc(number) || number < 0 || number > float64(bounds[key]) {
			return fmt.Sprintf("%q must be a whole number from 0 to %d", key, bounds[key])
		}
	}
	if raw, present := values[platformconfig.KeyNativeNotificationPreview]; present {
		preview, _ := raw.(string)
		if !platformconfig.ValidNotificationPreview(preview) {
			return fmt.Sprintf("%q must be one of: %s", platformconfig.KeyNativeNotificationPreview,
				strings.Join(platformconfig.NotificationPreviewValues(), ", "))
		}
	}
	if raw, present := values[platformconfig.KeyNativeSupportContact]; present {
		contact, ok := raw.(string)
		if !ok || !platformconfig.ValidSupportContact(strings.TrimSpace(contact)) {
			return fmt.Sprintf("%q must be text of at most %d characters on one line", platformconfig.KeyNativeSupportContact,
				platformconfig.MaxSupportContactRunes)
		}
	}
	if raw, present := values[platformconfig.KeyNativeLocalWorkMaxSandboxMode]; present {
		mode, _ := raw.(string)
		if !platformconfig.ValidSandboxMode(mode) {
			return fmt.Sprintf("%q must be one of: %s", platformconfig.KeyNativeLocalWorkMaxSandboxMode,
				strings.Join(platformconfig.SandboxModeValues(), ", "))
		}
	}
	for _, key := range []string{
		platformconfig.KeyNativeLocalWorkCommandAllow,
		platformconfig.KeyNativeLocalWorkCommandDeny,
		platformconfig.KeyNativeLocalWorkPathDeny,
	} {
		raw, present := values[key]
		if !present {
			continue
		}
		patterns, ok := raw.([]any)
		if !ok {
			return fmt.Sprintf("%q must be an array of patterns", key)
		}
		if len(patterns) > platformconfig.MaxLocalWorkPatterns {
			return fmt.Sprintf("%q has too many patterns (limit %d)", key, platformconfig.MaxLocalWorkPatterns)
		}
		for index, entry := range patterns {
			pattern, _ := entry.(string)
			if !platformconfig.ValidLocalWorkPattern(pattern) {
				return fmt.Sprintf("%q[%d] must be a non-blank pattern of at most %d bytes without control "+
					"characters", key, index, platformconfig.MaxLocalWorkPatternBytes)
			}
		}
	}
	for _, key := range []string{
		platformconfig.KeyNativeLocalWorkComputerUseAppsAllow,
		platformconfig.KeyNativeLocalWorkComputerUseAppsDeny,
	} {
		raw, present := values[key]
		if !present {
			continue
		}
		entries, ok := raw.([]any)
		if !ok {
			return fmt.Sprintf("%q must be an array of bundle ids", key)
		}
		if len(entries) > platformconfig.MaxBundleIDPatterns {
			return fmt.Sprintf("%q has too many entries (limit %d)", key, platformconfig.MaxBundleIDPatterns)
		}
		for index, entry := range entries {
			pattern, _ := entry.(string)
			if !platformconfig.ValidBundleIDPattern(pattern) {
				return fmt.Sprintf("%q[%d] must be a bundle id such as com.apple.mail, or a prefix such as "+
					"com.example.* (letters, digits and -, in dot-separated parts, at most %d bytes)",
					key, index, platformconfig.MaxBundleIDBytes)
			}
		}
	}
	for _, key := range []string{
		platformconfig.KeyNativeLocalWorkBrowserAllowDomains,
		platformconfig.KeyNativeLocalWorkBrowserDenyDomains,
	} {
		raw, present := values[key]
		if !present {
			continue
		}
		entries, ok := raw.([]any)
		if !ok {
			return fmt.Sprintf("%q must be an array of domains", key)
		}
		if len(entries) > platformconfig.MaxBrowserDomains {
			return fmt.Sprintf("%q has too many entries (limit %d)", key, platformconfig.MaxBrowserDomains)
		}
		for index, entry := range entries {
			domain, _ := entry.(string)
			if !platformconfig.ValidBrowserDomain(strings.ToLower(strings.TrimSpace(domain))) {
				return fmt.Sprintf("%q[%d] must be a host name such as example.com, or *.example.com for the "+
					"hosts under it (no scheme, port, path or IP address, at most %d bytes)",
					key, index, platformconfig.MaxBrowserDomainBytes)
			}
		}
	}
	if raw, present := values[platformconfig.KeyNativeLocalWorkIndexModelMirrorURL]; present {
		mirror, ok := raw.(string)
		if !ok || !platformconfig.ValidModelMirrorURL(mirror) {
			return fmt.Sprintf("%q must be empty or an https URL without credentials, query or fragment",
				platformconfig.KeyNativeLocalWorkIndexModelMirrorURL)
		}
	}
	if raw, present := values[platformconfig.KeyNativeMinClientVersion]; present {
		version, _ := raw.(string)
		if version != "" && !clientversion.Valid(version) {
			return fmt.Sprintf("%q must be empty or a version MAJOR.MINOR.PATCH with an optional -prerelease "+
				"(for example 2.1.0)", platformconfig.KeyNativeMinClientVersion)
		}
		if version != "" && clientversion.Max(version, clientversion.ContractMinimum) != version {
			return fmt.Sprintf("%q cannot be lower than %s, the first app version that reads this server",
				platformconfig.KeyNativeMinClientVersion, clientversion.ContractMinimum)
		}
	}
	return ""
}
