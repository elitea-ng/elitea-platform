package platformconfig

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/clientversion"
)

// SectionNativeClientPolicy is the server-driven native client policy
// (ADR-0025 decision 5). The admin Configuration page writes it through the
// generic plugin-config door; internal/application/nativepolicy reads it for
// three consumers: the discovery document's public subset, the `client_policy`
// of every native token response, and the `426` minimum-version gate.
const SectionNativeClientPolicy = "native_client_policy"

// Field keys of SectionNativeClientPolicy.
const (
	KeyNativeRequireDeviceLock    = "require_device_lock"
	KeyNativeIdleLockSeconds      = "idle_lock_seconds"
	KeyNativeAllowScreenshots     = "allow_screenshots"
	KeyNativeOfflineRetentionDays = "offline_retention_days"
	KeyNativeOfflineMaxMB         = "offline_max_mb"
	KeyNativeOfflineAttachments   = "offline_attachments"
	KeyNativeMinClientVersion     = "min_client_version"

	// Data controls (client contract 1.3). Each one gates a client feature
	// that moves content across the app's boundary; an enterprise admin can
	// switch each off.
	KeyNativeAllowShareOut            = "allow_share_out"
	KeyNativeAllowShareIn             = "allow_share_in"
	KeyNativeAllowCloudSTT            = "allow_cloud_stt"
	KeyNativeNotificationPreview      = "notification_preview"
	KeyNativeAllowNotificationActions = "allow_notification_actions"
	KeyNativeAllowSystemSurfaces      = "allow_system_surfaces"

	// KeyNativeSupportContact is the IT support line the apps show in About
	// and Settings (ADR-0052 decision 7, client contract 1.45). A device's
	// managed `support_contact` wins over it.
	KeyNativeSupportContact = "support_contact"

	// Local work on the desktop (ADR-0029 decision 6, client contract 1.5).
	// The section stores flat keys, because the admin form and the save
	// validator are flat; the policy delivers them as one `local_work` group.
	KeyNativeLocalWorkAllowed        = "local_work_allowed"
	KeyNativeLocalWorkShell          = "local_work_shell"
	KeyNativeLocalWorkMaxSandboxMode = "local_work_max_sandbox_mode"
	KeyNativeLocalWorkNetwork        = "local_work_network"
	KeyNativeLocalWorkCommandAllow   = "local_work_command_allow"
	KeyNativeLocalWorkCommandDeny    = "local_work_command_deny"
	KeyNativeLocalWorkPathDeny       = "local_work_path_deny"
	KeyNativeLocalWorkLocalMCP       = "local_work_local_mcp"
	KeyNativeLocalWorkLocalIndex     = "local_work_local_index"
	KeyNativeLocalWorkCloudSync      = "local_work_cloud_sync"
	KeyNativeLocalWorkMemoryWrite    = "local_work_memory_write"
	// KeyNativeLocalWorkCloudHandoff is the device switch of the desktop ⇄
	// cloud handoff (ADR-0034 decision 11). It is not local_work_cloud_sync,
	// which ADR-0029 decision 7 ties to DeepWiki and Inventory.
	KeyNativeLocalWorkCloudHandoff = "local_work_cloud_handoff"
	// KeyNativeLocalWorkIndexLocalEmbeddings and
	// KeyNativeLocalWorkIndexRemoteEmbeddings gate the vectors of the local
	// index (client contract 1.9). Embeddings stay off per workspace until
	// the user turns them on and picks how; these say which ways the user may
	// pick. Local embeddings run a model on the device (nothing leaves it);
	// remote embeddings send the workspace's text to this deployment's
	// /llm/v1/embeddings route and spend the user's budget.
	KeyNativeLocalWorkIndexLocalEmbeddings  = "local_work_index_local_embeddings"
	KeyNativeLocalWorkIndexRemoteEmbeddings = "local_work_index_remote_embeddings"
	// KeyNativeLocalWorkIndexModelMirrorURL is where the desktop downloads
	// the on-device embedding models from instead of Hugging Face (client
	// contract 1.9): an https base URL laid out as the Hugging Face CDN
	// (`<base>/<repo>/resolve/<revision>/<file>`). Empty: Hugging Face. The
	// app checks every file against the SHA-256 it pins, whatever serves it.
	KeyNativeLocalWorkIndexModelMirrorURL = "local_work_index_model_mirror_url"
	// KeyNativeLocalWorkWeb and KeyNativeLocalWorkHostIntel let a local turn
	// use the web toolkit and the host_intel toolkit (#1238). Absent is off:
	// both send the turn's queries to third-party providers.
	KeyNativeLocalWorkWeb       = "local_work_web"
	KeyNativeLocalWorkHostIntel = "local_work_host_intel"
	// KeyNativeLocalWorkComputerUse lets a local turn see and act on the
	// user's other applications (ADR-0047 decision 3, client contract 1.36).
	// Off unless an administrator turns it on; the user also turns it on per
	// device. KeyNativeLocalWorkComputerUseAppsAllow is a ceiling of bundle
	// ids (empty: no ceiling); KeyNativeLocalWorkComputerUseAppsDeny adds to
	// the platform deny list the desktop always applies (password managers,
	// terminals, Elitea itself and the system's security surfaces).
	KeyNativeLocalWorkComputerUse          = "local_work_computer_use"
	KeyNativeLocalWorkComputerUseAppsAllow = "local_work_computer_use_apps_allow"
	KeyNativeLocalWorkComputerUseAppsDeny  = "local_work_computer_use_apps_deny"
	// KeyNativeLocalWorkBrowser is the desktop's browser pane and its
	// toolset for local threads (ADR-0048 decision 8, client contract 1.39).
	// On by default. KeyNativeLocalWorkBrowserAgent lets the agent drive the
	// pane (off: the person can still browse). The domain lists are a
	// ceiling (allow, empty: no ceiling) and a deny list; a deny wins.
	// KeyNativeLocalWorkBrowserHTTP lets plain http pages load and
	// KeyNativeLocalWorkBrowserPrivateNetwork loopback and private
	// addresses (both off by default).
	KeyNativeLocalWorkBrowser               = "local_work_browser"
	KeyNativeLocalWorkBrowserAgent          = "local_work_browser_agent"
	KeyNativeLocalWorkBrowserAllowDomains   = "local_work_browser_allow_domains"
	KeyNativeLocalWorkBrowserDenyDomains    = "local_work_browser_deny_domains"
	KeyNativeLocalWorkBrowserHTTP           = "local_work_browser_http"
	KeyNativeLocalWorkBrowserPrivateNetwork = "local_work_browser_private_network"
	// KeyNativeLocalWorkFolderTrust lets a person mark one desktop folder
	// trusted ("no sandbox", ADR-0061 decision 5b, client contract 1.67): its
	// commands then run as the person's own processes, under approvals. On by
	// default, but effective only while local_work_max_sandbox_mode is
	// full-access and local_work_network and local_work_shell are on; the
	// default ceiling is workspace-write, so a default deployment has no trust.
	KeyNativeLocalWorkFolderTrust = "local_work_folder_trust"
	// KeyNativeLocalWorkFullAuto lets a person run a desktop thread in Full
	// auto (ADR-0061 amendment of 2026-11-26, issue 3079, client contract
	// 1.69): it answers every approval question Bypass answers and the
	// "read untrusted, then act" gate's too, except a built-in hard-deny
	// list. On by default; off hides the mode and the desktop refuses a turn
	// in it.
	KeyNativeLocalWorkFullAuto = "local_work_full_auto"
)

// MaxBrowserDomains and MaxBrowserDomainBytes bound the browser pane's domain
// lists. The save path refuses a list over them; the loader keeps only valid
// entries and at most MaxBrowserDomains of them.
const (
	MaxBrowserDomains     = 200
	MaxBrowserDomainBytes = 253
)

// ValidBrowserDomain reports whether entry may be stored in a browser domain
// list: a lowercase host name of at least two labels (example.com, which also
// covers every host under it), or `*.` and such a name (*.example.com: only
// the hosts under it). No scheme, port, path or IP literal. The desktop applies
// the same rule (libs/rust/local-tools policy.rs).
func ValidBrowserDomain(entry string) bool {
	return len(entry) <= MaxBrowserDomainBytes && ValidCloudExecutorHost(entry) &&
		strings.Trim(strings.TrimPrefix(entry, "*."), "0123456789.") != ""
}

// NoBrowserHost is a valid domain no host has (the reserved .invalid TLD). A
// loaded browser allow list whose every stored entry was invalid becomes
// [NoBrowserHost]: the ceiling stays closed rather than opening to every host.
const NoBrowserHost = "no-host.elitea.invalid"

// MaxBundleIDPatterns and MaxBundleIDBytes bound the computer-use app lists.
// The save path refuses a list over them; the loader keeps only valid entries
// and at most MaxBundleIDPatterns of them.
const (
	MaxBundleIDPatterns = 200
	MaxBundleIDBytes    = 255
)

// ValidBundleIDPattern reports whether pattern may be stored in a computer-use
// app list: an application bundle id (ASCII letters, digits and `-`, in
// `.`-separated components none of which is empty, for example
// com.apple.mail), or such an id followed by `.*`, which names every bundle id
// under that prefix (com.example.*). At most MaxBundleIDBytes. The desktop
// applies the same rule (libs/rust/local-tools policy.rs).
// bundleIDByte reports whether c may appear in a bundle id component:
// ASCII letters, digits and '-'.
func bundleIDByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}

func ValidBundleIDPattern(pattern string) bool {
	if pattern == "" || len(pattern) > MaxBundleIDBytes {
		return false
	}
	id := strings.TrimSuffix(pattern, ".*")
	if id == "" {
		return false
	}
	for _, part := range strings.Split(id, ".") {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			if !bundleIDByte(part[i]) {
				return false
			}
		}
	}
	return true
}

// MaxModelMirrorURLBytes bounds KeyNativeLocalWorkIndexModelMirrorURL.
const MaxModelMirrorURLBytes = 2048

// ValidModelMirrorURL reports whether raw may be the model mirror: empty, or
// an absolute https URL with a host, no credentials, query or fragment, of at
// most MaxModelMirrorURLBytes.
func ValidModelMirrorURL(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > MaxModelMirrorURLBytes || strings.TrimSpace(raw) != raw {
		return false
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil &&
		parsed.RawQuery == "" && parsed.Fragment == "" && !parsed.ForceQuery
}

// The values of KeyNativeLocalWorkMaxSandboxMode, from the most to the least
// confined. The policy names the WIDEST mode the desktop may use; a workspace
// or the user can always choose a narrower one.
const (
	SandboxModeReadOnly       = "read-only"
	SandboxModeWorkspaceWrite = "workspace-write"
	SandboxModeFullAccess     = "full-access"
)

// SandboxModeValues lists the allowed max_sandbox_mode values, most confined
// first, in the order the admin form offers them.
func SandboxModeValues() []string {
	return []string{SandboxModeReadOnly, SandboxModeWorkspaceWrite, SandboxModeFullAccess}
}

// ValidSandboxMode reports whether value is an allowed max_sandbox_mode,
// compared exactly.
func ValidSandboxMode(value string) bool {
	for _, allowed := range SandboxModeValues() {
		if value == allowed {
			return true
		}
	}
	return false
}

// Bounds of the local_work pattern lists (command_allow, command_deny,
// path_deny). The save path refuses a list over them; the loader keeps only
// valid patterns and at most MaxLocalWorkPatterns of them.
const (
	MaxLocalWorkPatterns     = 200
	MaxLocalWorkPatternBytes = 512
)

// ValidLocalWorkPattern reports whether one command or path pattern may be
// stored: not blank, at most MaxLocalWorkPatternBytes, valid UTF-8 and free of
// control characters (a pattern is shown to the user and matched by the
// desktop; a newline or NUL in it is never intended).
func ValidLocalWorkPattern(pattern string) bool {
	return strings.TrimSpace(pattern) != "" && len(pattern) <= MaxLocalWorkPatternBytes && plainLine(pattern)
}

// plainLine reports whether text is valid UTF-8 with no control character
// (C0, DEL, C1) and no bidirectional embedding, override or isolate
// (U+202A..U+202E, U+2066..U+2069), which could make a shown line read
// differently from what it is. The clients apply the same rule
// (@elitea/client-core/support, apps/elitea-desktop src/managed.rs).
func plainLine(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return false
		}
	}
	return true
}

// LocalWorkPolicy is the `local_work` group of the policy (ADR-0029 decision
// 6). The desktop enforces it. The server enforces `allowed` (it refuses a
// local turn start when it is false), and `web` and `host_intel` on the
// remote toolkit calls of a turn. Field order is the JSON key order.
type LocalWorkPolicy struct {
	// Allowed: local work (agent turns that run on the user's machine) is
	// permitted. Off unless an administrator enables it.
	Allowed bool `json:"allowed"`
	// Shell: local turns may run shell commands.
	Shell bool `json:"shell"`
	// MaxSandboxMode is the widest sandbox mode the desktop may use, one of
	// SandboxModeValues.
	MaxSandboxMode string `json:"max_sandbox_mode"`
	// Network: sandboxed commands may reach the network.
	Network bool `json:"network"`
	// CommandAllow and CommandDeny are command patterns the desktop's approval
	// rules apply before any workspace or user rule. A deny wins.
	CommandAllow []string `json:"command_allow"`
	CommandDeny  []string `json:"command_deny"`
	// PathDeny are path patterns local tools must not read or write.
	PathDeny []string `json:"path_deny"`
	// LocalMCP: the user may configure local (stdio) MCP servers.
	LocalMCP bool `json:"local_mcp"`
	// LocalIndex: the desktop may build a local index of a workspace.
	LocalIndex bool `json:"local_index"`
	// CloudSync: a workspace folder may be synced to an artifact bucket.
	CloudSync bool `json:"cloud_sync"`
	// MemoryWrite: local turns may save to cloud memory. Recall stays allowed.
	MemoryWrite bool `json:"memory_write"`
	// CloudHandoff: a Local work thread may be sent to the cloud executor
	// (ADR-0034). The server also refuses a send while it is false; the
	// platform and project settings can narrow it further.
	CloudHandoff bool `json:"cloud_handoff"`
	// IndexLocalEmbeddings: the user may embed a local index with a model
	// that runs on the device.
	IndexLocalEmbeddings bool `json:"index_local_embeddings"`
	// IndexRemoteEmbeddings: the user may embed a local index through this
	// deployment's embeddings route, which receives the workspace's text.
	// Turning it off makes the desktop drop the vectors made that way.
	IndexRemoteEmbeddings bool `json:"index_remote_embeddings"`
	// IndexModelMirrorURL: where the on-device embedding models are
	// downloaded from; empty is Hugging Face.
	IndexModelMirrorURL string `json:"index_model_mirror_url"`
	// Web: local turns may use the web toolkit (web_search, web_fetch).
	Web bool `json:"web"`
	// HostIntel: local turns may use the host_intel toolkit (Shodan).
	HostIntel bool `json:"host_intel"`
	// ComputerUse: local turns may see and act on the user's other
	// applications (ADR-0047). The desktop enforces it, asks the user per
	// application, and never lets an unattended run act on one.
	ComputerUse bool `json:"computer_use"`
	// ComputerUseAppsAllow: when non-empty, the only bundle ids computer use
	// may touch. ComputerUseAppsDeny: bundle ids it never touches, added to
	// the desktop's own platform list. A deny wins.
	ComputerUseAppsAllow []string `json:"computer_use_apps_allow"`
	ComputerUseAppsDeny  []string `json:"computer_use_apps_deny"`
	// Browser: the desktop's browser pane and its toolset exist for local
	// threads (ADR-0048). BrowserAgent: the agent may drive the pane.
	Browser      bool `json:"browser"`
	BrowserAgent bool `json:"browser_agent"`
	// BrowserAllowDomains: when non-empty, the only hosts the pane loads.
	// BrowserDenyDomains: hosts it never loads. A deny wins.
	BrowserAllowDomains []string `json:"browser_allow_domains"`
	BrowserDenyDomains  []string `json:"browser_deny_domains"`
	// BrowserHTTP: plain http pages may load. BrowserPrivateNetwork:
	// loopback and private addresses may load.
	BrowserHTTP           bool `json:"browser_http"`
	BrowserPrivateNetwork bool `json:"browser_private_network"`
	// FolderTrust: the person may trust a folder so its commands run outside
	// the sandbox (ADR-0061 decision 5b). The desktop allows a grant only
	// with Allowed, Shell, Network and MaxSandboxMode full-access too, and
	// suspends every trusted folder when the policy stops allowing it.
	FolderTrust bool `json:"folder_trust"`
	// FullAuto: the person may run a thread in Full auto (ADR-0061
	// amendment of 2026-11-26). Off: the desktop hides the mode, refuses a
	// turn in it and decides as Bypass.
	FullAuto bool `json:"full_auto"`
}

// DefaultLocalWorkPolicy is the group of a deployment that never saved it:
// local work is off. The other values apply once an administrator turns it
// on, and they are the conservative ones: workspace-write sandbox without
// network, no local MCP servers, no cloud sync.
func DefaultLocalWorkPolicy() LocalWorkPolicy {
	return LocalWorkPolicy{
		Allowed:        false,
		Shell:          true,
		MaxSandboxMode: SandboxModeWorkspaceWrite,
		Network:        false,
		CommandAllow:   []string{},
		CommandDeny:    []string{},
		PathDeny:       []string{},
		LocalMCP:       false,
		LocalIndex:     true,
		CloudSync:      false,
		MemoryWrite:    true,
		CloudHandoff:   false,
		// On-device embeddings send nothing anywhere; remote ones send the
		// folder's text to the deployment, so they wait for an administrator.
		IndexLocalEmbeddings:  true,
		IndexRemoteEmbeddings: false,
		IndexModelMirrorURL:   "",
		Web:                   false,
		HostIntel:             false,
		// Computer use controls other applications: it waits for an
		// administrator.
		ComputerUse:          false,
		ComputerUseAppsAllow: []string{},
		ComputerUseAppsDeny:  []string{},
		// The browser pane shows public https pages to the person, who
		// sees every action (ADR-0048, owner decision at acceptance 1).
		Browser:               true,
		BrowserAgent:          true,
		BrowserAllowDomains:   []string{},
		BrowserDenyDomains:    []string{},
		BrowserHTTP:           false,
		BrowserPrivateNetwork: false,
		// Owner decision at acceptance (ADR-0061 question 1): on, because the
		// workspace-write ceiling already keeps trust off by default.
		FolderTrust: true,
		// Owner decision of 2026-11-26 (issue 3079): an administrator or the
		// device management can forbid it; the person still opts in per thread.
		FullAuto: true,
	}
}

func localWorkPolicyFromValues(values Values) LocalWorkPolicy {
	policy := DefaultLocalWorkPolicy()
	policy.Allowed = values.Bool(KeyNativeLocalWorkAllowed, policy.Allowed)
	policy.Shell = values.Bool(KeyNativeLocalWorkShell, policy.Shell)
	if mode, ok := values[KeyNativeLocalWorkMaxSandboxMode].(string); ok && ValidSandboxMode(mode) {
		policy.MaxSandboxMode = mode
	}
	policy.Network = values.Bool(KeyNativeLocalWorkNetwork, policy.Network)
	policy.CommandAllow = localWorkPatterns(values, KeyNativeLocalWorkCommandAllow)
	policy.CommandDeny = localWorkPatterns(values, KeyNativeLocalWorkCommandDeny)
	policy.PathDeny = localWorkPatterns(values, KeyNativeLocalWorkPathDeny)
	policy.LocalMCP = values.Bool(KeyNativeLocalWorkLocalMCP, policy.LocalMCP)
	policy.LocalIndex = values.Bool(KeyNativeLocalWorkLocalIndex, policy.LocalIndex)
	policy.CloudSync = values.Bool(KeyNativeLocalWorkCloudSync, policy.CloudSync)
	policy.MemoryWrite = values.Bool(KeyNativeLocalWorkMemoryWrite, policy.MemoryWrite)
	policy.CloudHandoff = values.Bool(KeyNativeLocalWorkCloudHandoff, policy.CloudHandoff)
	policy.IndexLocalEmbeddings = values.Bool(KeyNativeLocalWorkIndexLocalEmbeddings, policy.IndexLocalEmbeddings)
	policy.IndexRemoteEmbeddings = values.Bool(KeyNativeLocalWorkIndexRemoteEmbeddings, policy.IndexRemoteEmbeddings)
	policy.Web = values.Bool(KeyNativeLocalWorkWeb, policy.Web)
	policy.HostIntel = values.Bool(KeyNativeLocalWorkHostIntel, policy.HostIntel)
	policy.ComputerUse = values.Bool(KeyNativeLocalWorkComputerUse, policy.ComputerUse)
	policy.ComputerUseAppsAllow = bundleIDPatterns(values, KeyNativeLocalWorkComputerUseAppsAllow)
	policy.ComputerUseAppsDeny = bundleIDPatterns(values, KeyNativeLocalWorkComputerUseAppsDeny)
	policy.Browser = values.Bool(KeyNativeLocalWorkBrowser, policy.Browser)
	policy.BrowserAgent = values.Bool(KeyNativeLocalWorkBrowserAgent, policy.BrowserAgent)
	policy.BrowserAllowDomains = browserDomains(values, KeyNativeLocalWorkBrowserAllowDomains)
	policy.BrowserDenyDomains = browserDomains(values, KeyNativeLocalWorkBrowserDenyDomains)
	policy.BrowserHTTP = values.Bool(KeyNativeLocalWorkBrowserHTTP, policy.BrowserHTTP)
	policy.BrowserPrivateNetwork = values.Bool(KeyNativeLocalWorkBrowserPrivateNetwork, policy.BrowserPrivateNetwork)
	policy.FolderTrust = values.Bool(KeyNativeLocalWorkFolderTrust, policy.FolderTrust)
	policy.FullAuto = values.Bool(KeyNativeLocalWorkFullAuto, policy.FullAuto)
	if mirror, ok := values[KeyNativeLocalWorkIndexModelMirrorURL].(string); ok && ValidModelMirrorURL(mirror) {
		policy.IndexModelMirrorURL = mirror
	}
	return policy
}

// localWorkPatterns keeps the valid patterns of a stored list, at most
// MaxLocalWorkPatterns. It never answers nil, so the JSON is always an array.
func localWorkPatterns(values Values, key string) []string {
	out := []string{}
	for _, pattern := range values.Strings(key) {
		if len(out) == MaxLocalWorkPatterns {
			break
		}
		if ValidLocalWorkPattern(pattern) {
			out = append(out, pattern)
		}
	}
	return out
}

// bundleIDPatterns keeps the valid entries of a stored computer-use app list,
// at most MaxBundleIDPatterns. It never answers nil, so the JSON is always an
// array.
//
// An allow list that loses entries narrows the ceiling (fewer apps); an
// allow list that loses ALL of them would turn into "no ceiling", so a stored
// non-empty allow list with no valid entry is kept as one entry that matches
// no application, and the desktop admits nothing.
func bundleIDPatterns(values Values, key string) []string {
	out := []string{}
	stored := values.Strings(key)
	for _, pattern := range stored {
		if len(out) == MaxBundleIDPatterns {
			break
		}
		if ValidBundleIDPattern(pattern) {
			out = append(out, pattern)
		}
	}
	if key == KeyNativeLocalWorkComputerUseAppsAllow && len(stored) > 0 && len(out) == 0 {
		out = append(out, NoAppBundleID)
	}
	return out
}

// browserDomains keeps the valid entries of a stored browser domain list,
// lowercased and deduplicated, at most MaxBrowserDomains. It never answers
// nil. As with bundleIDPatterns, a stored non-empty allow list with no valid
// entry loads as [NoBrowserHost], so the ceiling stays closed.
func browserDomains(values Values, key string) []string {
	out := []string{}
	seen := map[string]bool{}
	stored := values.Strings(key)
	for _, entry := range stored {
		if len(out) == MaxBrowserDomains {
			break
		}
		entry = strings.ToLower(strings.TrimSpace(entry))
		if ValidBrowserDomain(entry) && !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	if key == KeyNativeLocalWorkBrowserAllowDomains && len(stored) > 0 && len(out) == 0 {
		out = append(out, NoBrowserHost)
	}
	return out
}

// NoAppBundleID is a valid bundle id no application has. A loaded allow list
// whose every stored entry was invalid becomes [NoAppBundleID]: the ceiling
// stays closed rather than opening to every application.
const NoAppBundleID = "invalid.elitea.no-app"

// The values of KeyNativeNotificationPreview: what a notification may show on
// the lock screen and in the notification centre.
const (
	// NotificationPreviewNone: a generic text only ("New activity").
	NotificationPreviewNone = "none"
	// NotificationPreviewTitle: the conversation or item title, never content.
	NotificationPreviewTitle = "title"
)

// NotificationPreviewValues lists the allowed notification_preview values in
// the order the admin form offers them.
func NotificationPreviewValues() []string {
	return []string{NotificationPreviewNone, NotificationPreviewTitle}
}

// Bounds the save path enforces (admin.validateNativeClientPolicyValues). The
// loader re-applies them, so a row written by hand cannot widen them either.
const (
	MaxIdleLockSeconds = 86400
	// MaxOfflineRetentionDays caps how long a client may keep data offline.
	// The sync tombstone retention (ADR-0025 WP6) is derived from it: a
	// cursor can be at most this old, so tombstones must outlive it.
	MaxOfflineRetentionDays = 90
	MaxOfflineMB            = 102400
)

// MaxSupportContactRunes bounds KeyNativeSupportContact, in characters.
const MaxSupportContactRunes = 200

// ValidSupportContact reports whether a trimmed support line may be stored:
// empty (none), or at most MaxSupportContactRunes characters on one plain line
// (plainLine). It is shown as text, so a newline is never intended.
func ValidSupportContact(value string) bool {
	return value == strings.TrimSpace(value) && utf8.RuneCountInString(value) <= MaxSupportContactRunes && plainLine(value)
}

// NativeClientPolicy is the full policy. Field order is the JSON key order of
// the `client_policy` object in a token response; adding a field is additive,
// renaming or removing one is a client_contract major bump.
type NativeClientPolicy struct {
	RequireDeviceLock    bool   `json:"require_device_lock"`
	IdleLockSeconds      int64  `json:"idle_lock_seconds"`
	AllowScreenshots     bool   `json:"allow_screenshots"`
	OfflineRetentionDays int64  `json:"offline_retention_days"`
	OfflineMaxMB         int64  `json:"offline_max_mb"`
	OfflineAttachments   bool   `json:"offline_attachments"`
	MinClientVersion     string `json:"min_client_version"`

	// Data controls (client contract 1.3).
	//
	// AllowShareOut: copy, share and export of messages and transcripts.
	AllowShareOut bool `json:"allow_share_out"`
	// AllowShareIn: the system share sheet may send content into the app.
	AllowShareIn bool `json:"allow_share_in"`
	// AllowCloudSTT: dictation may use a speech recogniser that sends audio
	// off the device (the platform's server recogniser or the workspace's
	// transcription model). Off means on-device recognition only.
	AllowCloudSTT bool `json:"allow_cloud_stt"`
	// NotificationPreview is NotificationPreviewNone or NotificationPreviewTitle.
	NotificationPreview string `json:"notification_preview"`
	// AllowNotificationActions: actions on a notification (mark read, open an
	// approval) without opening the app first. A decision always needs the
	// app unlocked.
	AllowNotificationActions bool `json:"allow_notification_actions"`
	// AllowSystemSurfaces: widgets, quick actions and other surfaces outside
	// the app may show titles. Off means they show counts only.
	AllowSystemSurfaces bool `json:"allow_system_surfaces"`

	// LocalWork is the desktop's local work group (client contract 1.5).
	LocalWork LocalWorkPolicy `json:"local_work"`

	// SupportContact is the IT support line (client contract 1.45): free
	// text, an email address, a phone number or an https address; empty
	// means none. The apps show it in About and Settings.
	SupportContact string `json:"support_contact"`

	// ClientTelemetry is the client telemetry entry for the kind of the
	// device the tokens were issued to (client contract 1.79, ADR-0058 §12):
	// nativepolicy.Service.Decorate fills it from the device session's
	// platform, never from anything the client claims. Nil (absent) for a
	// device whose platform maps to no kind.
	ClientTelemetry *ClientTelemetry `json:"client_telemetry,omitempty"`

	// Telemetry is the whole client_telemetry section, loaded beside this
	// policy so the one nativepolicy cache serves both and a save of either
	// section reaches the next token response. Never serialised.
	Telemetry ClientTelemetryPolicy `json:"-"`
}

// DefaultNativeClientPolicy is the policy of a deployment that never saved the
// section: nothing is required of the device, offline use is allowed with
// conservative limits, and every client that speaks client contract 2.0 is
// served: the minimum version is clientversion.ContractMinimum.
func DefaultNativeClientPolicy() NativeClientPolicy {
	return NativeClientPolicy{
		RequireDeviceLock:    false,
		IdleLockSeconds:      0,
		AllowScreenshots:     true,
		OfflineRetentionDays: 30,
		OfflineMaxMB:         512,
		OfflineAttachments:   true,
		MinClientVersion:     clientversion.ContractMinimum,

		AllowShareOut:            true,
		AllowShareIn:             true,
		AllowCloudSTT:            false,
		NotificationPreview:      NotificationPreviewNone,
		AllowNotificationActions: true,
		AllowSystemSurfaces:      false,

		LocalWork:      DefaultLocalWorkPolicy(),
		SupportContact: "",
		Telemetry:      DefaultClientTelemetryPolicy(),
	}
}

// ValidNotificationPreview reports whether value is an allowed
// notification_preview, compared exactly (no trimming or case folding).
func ValidNotificationPreview(value string) bool {
	for _, allowed := range NotificationPreviewValues() {
		if value == allowed {
			return true
		}
	}
	return false
}

// OfflineEnabled is the public bit: retention 0 disables offline storage.
func (p NativeClientPolicy) OfflineEnabled() bool { return p.OfflineRetentionDays > 0 }

// LoadNativeClientPolicy reads the section and overlays it on the defaults. A
// value of the wrong type, out of range or (for the version) unparsable is
// ABSENT and keeps its default — the wrong-type-is-absent rule Values applies.
// A nil pool yields the defaults; a query error of the native section yields
// the error and the defaults, and the caller decides (nativepolicy keeps its
// last good value). A query error of the client_telemetry section keeps the
// native policy and forbids telemetry (UnreadableClientTelemetryPolicy).
func LoadNativeClientPolicy(ctx context.Context, pool *pgxpool.Pool) (NativeClientPolicy, error) {
	if pool == nil {
		return DefaultNativeClientPolicy(), nil
	}
	return LoadNativeClientPolicyVia(ctx, func(ctx context.Context, sql string, args ...any) (Rows, error) {
		return pool.Query(ctx, sql, args...)
	})
}

// LoadNativeClientPolicyVia is LoadNativeClientPolicy through query.
func LoadNativeClientPolicyVia(ctx context.Context, query QueryFunc) (NativeClientPolicy, error) {
	values, err := LoadVia(ctx, query, SectionNativeClientPolicy)
	if err != nil {
		return DefaultNativeClientPolicy(), err
	}
	policy := NativeClientPolicyFromValues(values)
	// The telemetry section is read beside it. Its failure must not cost the
	// native policy that loaded (device lock, minimum version): the policy is
	// kept and telemetry is forbidden for every kind until a read succeeds.
	telemetry, err := loadClientTelemetryPolicyVia(ctx, query)
	if err != nil {
		slog.ErrorContext(ctx, "native client policy: client telemetry read failed; telemetry forbidden", "err", err)
		telemetry = UnreadableClientTelemetryPolicy()
	}
	policy.Telemetry = telemetry
	return policy, nil
}

// NativeClientPolicyFromValues is the overlay, separated for tests.
func NativeClientPolicyFromValues(values Values) NativeClientPolicy {
	policy := DefaultNativeClientPolicy()
	policy.RequireDeviceLock = values.Bool(KeyNativeRequireDeviceLock, policy.RequireDeviceLock)
	policy.AllowScreenshots = values.Bool(KeyNativeAllowScreenshots, policy.AllowScreenshots)
	policy.OfflineAttachments = values.Bool(KeyNativeOfflineAttachments, policy.OfflineAttachments)
	if n, ok := values.Int(KeyNativeIdleLockSeconds); ok && n >= 0 && n <= MaxIdleLockSeconds {
		policy.IdleLockSeconds = n
	}
	if n, ok := values.Int(KeyNativeOfflineRetentionDays); ok && n >= 0 && n <= MaxOfflineRetentionDays {
		policy.OfflineRetentionDays = n
	}
	if n, ok := values.Int(KeyNativeOfflineMaxMB); ok && n >= 0 && n <= MaxOfflineMB {
		policy.OfflineMaxMB = n
	}
	if version := values.trimmed(KeyNativeMinClientVersion); version != "" && clientversion.Valid(version) {
		// Saved below the contract minimum, it is the minimum: an app older
		// than client contract 2.0 cannot read what this server sends.
		policy.MinClientVersion = clientversion.Max(version, clientversion.ContractMinimum)
	}
	policy.AllowShareOut = values.Bool(KeyNativeAllowShareOut, policy.AllowShareOut)
	policy.AllowShareIn = values.Bool(KeyNativeAllowShareIn, policy.AllowShareIn)
	policy.AllowCloudSTT = values.Bool(KeyNativeAllowCloudSTT, policy.AllowCloudSTT)
	policy.AllowNotificationActions = values.Bool(KeyNativeAllowNotificationActions, policy.AllowNotificationActions)
	policy.AllowSystemSurfaces = values.Bool(KeyNativeAllowSystemSurfaces, policy.AllowSystemSurfaces)
	if preview, ok := values[KeyNativeNotificationPreview].(string); ok && ValidNotificationPreview(preview) {
		policy.NotificationPreview = preview
	}
	policy.LocalWork = localWorkPolicyFromValues(values)
	if contact := values.trimmed(KeyNativeSupportContact); ValidSupportContact(contact) {
		policy.SupportContact = contact
	}
	return policy
}
