import type { ReactNode } from 'react';
import { useCallback, useMemo } from 'react';

import { CredentialWarningBanner } from '@/entities/credential';
import { McpConnection, type McpConnectionState } from '@/entities/mcp';
import type { DelegationGrant } from '@/shared/api/generated/model';
import { toolkitTypeUnavailableReason } from '@/shared/lib/toolkitTypeAvailability';
import { BannerMessage } from '@/shared/ui/BannerMessage';

import { useBlockedToolkitTypes } from '../api/useBlockedToolkitTypes';
import { useToolkitTypeSchemas } from '../api/useToolkitTypeSchemas';
import { useDisassociateToolkit } from '../lib/hooks/useDisassociateToolkit.hooks';
import type { ToolRemovalUpdate } from '../lib/hooks/useDisassociateToolkit.hooks';
import type { ToolkitKeepReadyView } from '../lib/hooks/useKeepReadyPlan';
import { useSaveKeepReady } from '../lib/hooks/useSaveKeepReady.hooks';
import { useSaveSelectedTools } from '../lib/hooks/useSaveSelectedTools.hooks';
import { useToolkitCredentialIssue, type ToolkitCredentialIssue } from '../lib/hooks/useToolkitCredentialIssue';
import { useToolkitValidationError, type ToolkitValidationError } from '../lib/hooks/useToolkitValidationError';
import { toolkitAvailableTools } from '../lib/toolkitTypeToolNames';
import { isPrebuildMcpType } from '../lib/mcpType';
import { resolveToolkitId } from '../lib/toolRelation';
import type { AgentToolAssociation } from '../lib/types';

import { DelegationGrantStatus } from './DelegationGrantStatus';
import { KeepReadySwitch } from './KeepReadySwitch';
import { ToolCard } from './ToolCard';
import type { ToolCardDelegatedAuthProps, ToolCardValidationProps } from './ToolCard.types';
import type { AgentId, ToolkitId, VersionId } from '@elitea/client-core/ids';

/**
 * ONE attached tool, as a component rather than a `renderToolCard` inline
 * closure — `useDisassociateToolkit` takes the row's `index` and is one hook
 * call per row, and React hooks cannot be called from a `.map()` in the
 * parent. This is the whole reason `ApplicationTools` takes an injected
 * `renderToolCard` render-prop instead of rendering `ToolCard` itself (see
 * that file's own module doc comment): the caller owns the per-row state,
 * so the caller owns the per-row component too.
 *
 * `AgentToolsPanel` (sibling) is the only caller; this file exists
 * separately purely so both stay inside the §3.5 file-length/complexity
 * budgets.
 *
 * **`ToolCard` prop groups this row deliberately does NOT fill, each a real
 * gap rather than an oversight:**
 *  - `versionSelector` (sub-agent/pipeline version dropdown) — omitted, and
 *    `ToolCardBody` gates the whole selector on it being present, so nothing
 *    renders rather than an empty dropdown. Switching an attached sub-agent's
 *    version is `useApplicationChatSwitchVersion`/`useSaveChangedTools`
 *    territory and needs a version LIST per attached sub-agent, which no
 *    endpoint on this page's fetch returns.
 *  - `validation` is filled from two signals. A credential this toolkit names
 *    that no longer exists (#937, `useToolkitCredentialIssue`) shows
 *    "Credential setup required:". A credential that exists but fails
 *    (issue 3721: it does not resolve, or the provider rejected it) shows the
 *    version validator's `toolkit_errors` message, with the attention icon and
 *    a refresh button that re-runs the check (`useToolkitValidationError`).
 *  - `delegatedAuth` — only its MCP part is filled (issue 3959): an MCP row
 *    reads its connection state and Log in/Log out actions from
 *    `entities/mcp`'s `McpConnection` slot, which the app fills from
 *    `features/mcps`. The SharePoint and OpenAPI login slots stay empty.
 *  - **`variables` — WITHHELD ON PURPOSE (#248), and this is why `ToolCard`
 *    renders no variables toggle and no variables panel for these rows.**
 *    There is no per-tool variables column and no tool-variables table
 *    anywhere in the schema: `p_{id}.entity_tool_mapping` is
 *    `(id, entity_version_id, entity_id, entity_type, tool_id,
 *    selected_tools, created_at, updated_at)` and nothing else stores them,
 *    `applications`' `UpdateVersion` has no `tools` branch, and
 *    `fetchVersionDetails` emits no `variables` key on a tool row either — so
 *    the values could be neither written nor read back. An editable field
 *    that accepts input and discards it is precisely the defect class this
 *    change removes, so the control is not offered at all rather than offered
 *    and disabled: the legacy baseline
 *    (`EliteaUI/src/pages/Applications/Components/Tools/ToolCard.jsx:453-473`)
 *    gates that toggle on `hasVariables` alone and simply omits it when there
 *    is nothing behind it, and the conversation-starters port established
 *    hide-not-disable as this port's convention for the same situation.
 *    Restoring it means adding storage first — and then a caller passing
 *    `ToolCard`'s still-supported `variables` prop group.
 *
 * **`toolSelection.onSelectedToolsChange` DOES persist (#248).** It updates
 * the panel's in-memory `tools[]` mirror AND issues the relation PATCH with
 * the full new list, which the Go handler now writes to
 * `entity_tool_mapping.selected_tools` (upserting on `_entity_tool_unique`)
 * and `fetchVersionDetails` reads straight back into
 * `version_details.tools[].selected_tools`. Like attach and detach, it does
 * not go through the page's Save button — see `useSaveSelectedTools.hooks.ts`.
 */
/** Structural only — a caller builds this inline against `AgentToolRowProps`; un-exported so knip does not flag an unused named export (the `ToolCardIcon` precedent in `ToolCard.types.ts`). */
interface AgentToolRowEntity {
  readonly applicationId: AgentId | undefined;
  readonly versionId: VersionId | undefined;
  readonly projectId: string | undefined;
  /** `version_details.meta.attachment_toolkit_id` — drives the attachment-toolkit paperclip and remove-dialog copy. */
  readonly attachmentToolkitId?: ToolkitId | undefined;
}

/** Structural only, see `AgentToolRowEntity` above. */
interface AgentToolRowToolsState {
  readonly tools: readonly AgentToolAssociation[];
  /** The "Discard" baseline — `useDisassociateToolkit` rebases it as well as the live array on a successful removal. */
  readonly initialTools: readonly AgentToolAssociation[];
  /** Whether the host form already had unsaved edits BEFORE this removal (gates the hook's `setRefetch`). */
  readonly dirty: boolean;
  readonly onToolsChange: (tools: readonly AgentToolAssociation[]) => void;
  readonly onToolRemoved: (update: ToolRemovalUpdate) => void;
}

/** The grant of this row's edge (an attached agent or pipeline), with what the status needs to act on it. */
interface AgentToolRowDelegation {
  readonly grant: DelegationGrant;
  readonly projectId: string;
  /** The caller: the agent or pipeline whose panel this is. */
  readonly applicationId: AgentId;
  readonly readOnly: boolean;
  /** The deep link names this edge: open its review dialog on arrival. */
  readonly autoOpen?: boolean | undefined;
  readonly onAutoOpened?: (() => void) | undefined;
}

export interface AgentToolRowProps {
  readonly tool: AgentToolAssociation;
  readonly index: number;
  readonly isDuplicate: boolean;
  readonly disabled: boolean;
  readonly viewMode: string;
  readonly entity: AgentToolRowEntity;
  readonly toolsState: AgentToolRowToolsState;
  /** Set for an attached agent or pipeline whose edge has a delegation grant (ADR-0044 amendment 1). */
  readonly delegation?: AgentToolRowDelegation | undefined;
  /** "Keep ready" numbers of this toolkit row (ADR-0073); absent: not offered (a pipeline, an agent used as a tool). */
  readonly keepReady?: ToolkitKeepReadyView | undefined;
}

/** An MCP connection: a remote MCP or a pre-built one (the same test as `ToolCard`'s `isMcp`). */
function isMcpTool(tool: AgentToolAssociation): boolean {
  return tool.meta?.mcp === true || tool.type === 'mcp' || isPrebuildMcpType(tool.type);
}

/** A toolkit whose type lists its tools in the catalogue; a sub-agent and an MCP connection do not. */
function hasStaticToolList(tool: AgentToolAssociation): boolean {
  return tool.type !== 'application' && !isMcpTool(tool);
}

/** The card's MCP status and actions from the connection slot (issue 3959). An unknown state claims nothing. */
function mcpDelegatedAuth(state: McpConnectionState): { delegatedAuth?: ToolCardDelegatedAuthProps } {
  if (state.isConnected === undefined) return {};
  return { delegatedAuth: { mcpIsAuthorized: state.isConnected, mcpLoginSlot: state.loginAction, mcpLogoutSlot: state.logoutAction } };
}

/**
 * The card's `validation` group. A missing credential wins: its banner offers
 * to create one, which is the fix. Otherwise the server's message for a
 * credential that fails.
 */
function toolCardValidation(
  credentialIssue: ToolkitCredentialIssue | null,
  validationError: ToolkitValidationError | null,
): { validation?: ToolCardValidationProps } {
  if (credentialIssue !== null) {
    return {
      validation: {
        hasIssue: true,
        banner: (
          <CredentialWarningBanner
            credentialId={credentialIssue.reference.eliteaTitle}
            credentialType={credentialIssue.reference.credentialType}
            section="credentials"
            createHref={credentialIssue.createHref}
          />
        ),
      },
    };
  }
  if (validationError !== null) {
    return {
      validation: {
        hasIssue: true,
        banner: <BannerMessage message={validationError.message} />,
        onRevalidate: validationError.revalidate,
      },
    };
  }
  return {};
}

/** The Keep ready switch of a toolkit row; an agent used as a tool has none (it is not a toolkit). */
function keepReadySwitch(
  tool: AgentToolAssociation,
  keepReady: ToolkitKeepReadyView | undefined,
  disabled: boolean,
  onChange: (keepReady: boolean) => void,
): ReactNode {
  if (keepReady === undefined || tool.type === 'application') return null;
  return (
    <KeepReadySwitch
      name={`toolkit-${tool.tool_id ?? tool.name ?? ''}`}
      checked={tool.keep_ready === true}
      onCheckedChange={onChange}
      displayName={tool.name ?? tool.type ?? ''}
      tokens={keepReady.tokens}
      sizeUnknown={keepReady.tokens === undefined}
      doesNotFit={keepReady.doesNotFit}
      fitUnknown={keepReady.fitUnknown}
      disabled={disabled}
    />
  );
}

export function AgentToolRow({ tool, index, isDuplicate, disabled, viewMode, entity, toolsState, delegation, keepReady }: AgentToolRowProps): ReactNode {
  const { onDisassociateTool, isLoading } = useDisassociateToolkit({
    applicationId: entity.applicationId,
    versionId: entity.versionId,
    index,
    tools: toolsState.tools,
    initialTools: toolsState.initialTools,
    dirty: toolsState.dirty,
    onToolRemoved: toolsState.onToolRemoved,
    // `onDeleteAttachmentTool` (the hook's "the removed tool WAS the
    // attachment toolkit, clear `meta.attachment_toolkit_id`" signal) is
    // deliberately not passed: nothing in this composition sets that meta key
    // — the attachment toolkit is `AttachmentSwitch`'s territory and it is not
    // mounted on this page. A pass-through callback with no state behind it
    // would be dead wiring, which this codebase has been bitten by repeatedly.
  });

  const { onSelectedToolsChange } = useSaveSelectedTools({
    tool,
    index,
    applicationId: entity.applicationId,
    versionId: entity.versionId,
    tools: toolsState.tools,
    onToolsChange: toolsState.onToolsChange,
  });

  const { onKeepReadyChange } = useSaveKeepReady({
    tool,
    index,
    applicationId: entity.applicationId,
    versionId: entity.versionId,
    tools: toolsState.tools,
    onToolsChange: toolsState.onToolsChange,
  });

  // The guardrails blocklist, finally sourced. `ToolCard.types.ts` declared
  // this field and no production caller ever filled it, so `isBlockedToolkit`
  // was structurally always false and the "blocked by your organization"
  // banner could not appear on any screen — see the hook's own header.
  const blockedToolkitTypes = useBlockedToolkitTypes();

  // Issue 3468: the toolkit's own tools that its type still offers, from the
  // type catalogue the Tools panel already reads (one cached read, no
  // discovery run). The server leaves out every tool the guardrails block, so
  // a chosen tool missing from it gets the "not available anymore" notice and
  // an unavailable chip. A sub-agent or MCP row has no static tool list.
  const { toolkitTypeSchemas } = useToolkitTypeSchemas(entity.projectId);
  const availableTools = useMemo(
    () => (hasStaticToolList(tool) ? toolkitAvailableTools(toolkitTypeSchemas, tool.type, tool.settings?.available_tools) : undefined),
    [toolkitTypeSchemas, tool],
  );

  // #3982: the type catalogue's verdict on this toolkit's TYPE. A toolkit the
  // agent worker cannot run stays attached (nothing is deleted) and the card
  // says so, instead of looking healthy and being skipped at run time. A
  // sub-agent row has no toolkit type to ask about.
  const unavailableReason = tool.type === 'application' ? undefined : toolkitTypeUnavailableReason(toolkitTypeSchemas, tool.type);

  // #937: the credential this toolkit names, checked against the project that
  // would hold it. `null` whenever there is no reference, no verdict, or the
  // credential resolves — the banner is a claim, not a default.
  const credentialIssue = useToolkitCredentialIssue(tool.settings, entity.projectId);
  // Issue 3721: the server's verdict on this toolkit's credential.
  const validationError = useToolkitValidationError(entity, resolveToolkitId(tool));

  const handleDisassociate = useCallback(
    ({ isAttachmentToolkit }: { readonly isAttachmentToolkit: boolean }) => {
      void onDisassociateTool({ tool, isAttachmentToolkit });
    },
    [onDisassociateTool, tool],
  );

  const renderCard = (mcpState?: McpConnectionState) => (
    <ToolCard
      tool={tool}
      disabled={disabled}
      isDuplicate={isDuplicate}
      context={{
        selectedProjectId: entity.projectId,
        viewMode,
        versionId: entity.versionId,
        attachmentToolkitId: entity.attachmentToolkitId,
        blockedToolkitTypes,
        unavailableReason,
      }}
      icon={{ url: tool.icon_meta?.url }}
      disassociate={{ onDisassociateTool: handleDisassociate, isDisassociating: isLoading }}
      toolSelection={{ onSelectedToolsChange, availableTools }}
      keepReadySlot={keepReadySwitch(tool, keepReady, disabled, onKeepReadyChange)}
      {...toolCardValidation(credentialIssue, validationError)}
      {...(mcpState === undefined ? {} : mcpDelegatedAuth(mcpState))}
    />
  );
  const card = isMcpTool(tool) ? (
    <McpConnection
      // The toolkit's own id (`tool_id`): the OAuth exchange names the toolkit by it.
      mcp={{ ...tool, id: resolveToolkitId(tool) }}
      projectId={entity.projectId}
    >
      {renderCard}
    </McpConnection>
  ) : (
    renderCard()
  );

  if (delegation === undefined) return card;
  return (
    <>
      {card}
      <DelegationGrantStatus
        projectId={delegation.projectId}
        applicationId={delegation.applicationId}
        grant={delegation.grant}
        readOnly={delegation.readOnly}
        autoOpen={delegation.autoOpen}
        onAutoOpened={delegation.onAutoOpened}
      />
    </>
  );
}
