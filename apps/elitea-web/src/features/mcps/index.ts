/**
 * Public API — spec §3.3: named exports only, curated (§3.5 budget: ≤20
 * exported symbols, counted by `scripts/lib/budgets-core.mjs`'s
 * `countExports`, which counts type exports too). Consumed by
 * `pages/mcps/**` and, per the layer model, any `pages/`/`widgets/`
 * component ABOVE this slice that needs to embed MCP login/logout/status
 * UI (e.g. a future toolkit-settings form in `pages/toolkits`) — never by
 * a sideways `features/` import (R-L1).
 *
 * Deliberately NOT re-exported here (available inside the slice, not part
 * of the curated surface, to stay under budget): the props types of
 * `McpLogoutModal`, `McpAuthStatusBadge`, `McpLogInButton` and
 * `McpLogoutButton` and `useMcpLogin`'s `McpLoginAuthConfig` (no importer
 * outside this slice; callers infer them from the component or hook),
 * `useMcpAuthModal`/
 * `useConfigOAuthModal` (lower-level than `useMcpLogin`, which every
 * current UI export already composes), `McpAuthStatusBadgeValues`/
 * `McpTokenChangeOptions`/`McpTokenChangeResult` (structurally inferable
 * by callers from the functions that use them), `mcpLogout` (available as
 * `getAccessToken`'s sibling in `lib/storage.ts`, one layer down, if a
 * future caller needs it enough to justify a budget trade-off).
 */

// UI — the components other layers actually mount.
export { McpAuthModal } from './ui/McpAuthModal';
export type { McpAuthModalProps } from './ui/McpAuthModal';
export { McpLogoutModal } from './ui/McpLogoutModal';
export { McpAuthStatusBadge } from './ui/McpAuthStatusBadge';
/**
 * The connection state and Log in/Log out actions of an MCP where it is used
 * (issues 3959, 3961); `app/App.tsx` fills `entities/mcp`'s
 * `McpConnectionContext` with it. It takes the place of `McpLogInButton` and
 * `McpLogInLink` on this surface: neither had an importer outside this slice,
 * and the gate composes both (budget: 19/20).
 */
export { McpConnectionGate } from './ui/McpConnectionGate';
export { McpLogoutButton } from './ui/McpLogoutButton';

// model — the one hook a caller composing its own MCP-login affordance needs.
export { useMcpLogin } from './model/useMcpLogin';
export { useMcpTokenChange } from './model/useMcpTokenChange';

/**
 * The "Load Tools" fetch for a Remote or pre-built MCP toolkit.
 *
 * It is published now because `pages/toolkits` finally composes it. The
 * toolkit form has rendered a "Load Tools" action since the port, behind
 * `ToolBaseSlots.toolActionsExtra` — a caller-injected slot precisely because
 * `features/toolkits` may not import this slice (R-L1). No caller ever filled
 * it, so the action was permanently disabled and MCP tools could not be loaded
 * from the browser at all. `pages/toolkits/lib/useMcpLoadTools.tsx` is the
 * composition root that fills it, and this is the hook it needs.
 *
 * BUDGET (§3.5, ≤20 counting types). `UseMcpLoginOptions` and
 * `UseMcpLoginResult` come off to pay for it. Both had ZERO importers outside
 * this slice — verified by grep across all of `src/` — and both stay exported
 * from `model/useMcpLogin.ts` for in-slice use, so nothing is deleted, only
 * de-published. This is the same trade `features/toolkits/index.ts` records in
 * its own budget note. `McpConnectorApprovalRequired` (issue 1501) came in
 * with the five unused props types above going out: 16/20.
 *
 * NOT IN `shared/api/endpoints.manifest.json`, and that is deliberate. The
 * route this hook calls — `POST /elitea_core/mcp_sync_tools/prompt_lib/{id}` —
 * is not described in `api/openapi/v2.yaml`, and elitea-main's
 * `TestSpecRouterConformance/manifest_reverse_check` fails any manifest entry
 * the spec does not cover. Its allowlist may only shrink, so the entry cannot
 * be added until the operation is described. Describing it in v2.yaml, then
 * recording the endpoint, is the follow-up.
 */
export { useGetRemoteMcpTools, type McpConnectorApprovalRequired } from './model/useGetRemoteMcpTools';

// lib — the storage/flow primitives a non-UI caller (e.g. a chat tool-action
// handler reacting to `mcp_authorization_required`, per manifest JRNY-018)
// needs without pulling in React.
export { getAccessToken, logout as forgetAccessToken, setAccessToken } from './lib/storage';
export { getAllTokens } from './lib/tokenRefresh';
export { getExecutionTokens } from './lib/executionTokens';
export { startMcpAuthFlow } from './lib/oauthFlow';

export { getAuthorizationReference } from './lib/authorizationReference';
export { readMcpAuthorizationChallenge, type McpAuthorizationChallengeOutcome } from './api/mcpAuthorizationChallenge';
