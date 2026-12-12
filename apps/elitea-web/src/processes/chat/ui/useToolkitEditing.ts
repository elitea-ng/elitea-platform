/**
 * The toolkit half of `ChatWithEditors.hooks.ts`, in its own file for that
 * file's §3.5 400-line budget. Nothing about it changed in the move apart from
 * the attach's `entity_meta` gaining the entity NAME — see the call site.
 */
import { useCallback, useMemo } from 'react';

import { toolkitEditorHooks, useToolkitCreate, useToolkitEdit } from '@/features/toolkits';
import { ChatParticipantType } from '@/shared/lib/chat';
import { t } from '@/shared/i18n';
import { useEditorStateStore } from '@/shared/lib/editorState';
import { useNavBlockerStore } from '@/widgets/app-shell';

import type { CreatedParticipantSelection } from '@/shared/lib/createdParticipantChannel';

import type { AttachCreatedParticipant } from '../lib/useAttachCreatedParticipant';

/** The same warning the agent and pipeline editors block navigation with — restated here rather than exported from the sibling, which would be a circular import. */
const NAV_BLOCK_WARNING = t(
  'processes.chat.chatWithEditors.navBlockWarning',
  'You have unsaved changes in the editor. Are you sure you want to leave?',
);

/**
 * The `entity_settings` a toolkit created from chat is attached with: the
 * keys the participants rail classifies a toolkit by (`toolkit_type`,
 * `mcp_server_url`) plus its version. This used to be
 * `version_id` alone, which a toolkit create response does not carry, so the
 * row was stored with empty settings and no `toolkit_type`, and the
 * participants rail could not tell an MCP from a toolkit (issue 3536).
 */
function createdToolkitSettings(created: {
  readonly type?: string;
  readonly settings?: Readonly<Record<string, unknown>>;
  readonly version_details?: { readonly id?: string | number };
}): Record<string, unknown> {
  const url = created.settings?.['url'];
  return {
    ...(created.type !== undefined ? { toolkit_type: created.type } : {}),
    ...(typeof url === 'string' && url !== '' ? { mcp_server_url: url } : {}),
    ...(created.version_details?.id !== undefined ? { version_id: created.version_details.id } : {}),
  };
}

/**
 * Toolkit editing is opened from the conversation participant rail. The page
 * normalizes the wire participant and calls `handleShowToolkitEditor`, which
 * enters the same editor mutex used by agent and pipeline editors. MCP
 * participants use this path too because they are toolkit participants with
 * `meta.mcp` set.
 */
export function useToolkitEditing(
  isEditingToolkit: boolean,
  attach: AttachCreatedParticipant,
  toChat: (selection: CreatedParticipantSelection) => boolean,
) {
  const setToolkitEditingBlockNav = useCallback((blocked: boolean) => {
    useEditorStateStore.getState().setEditingToolkit(blocked);
    useNavBlockerStore.getState().setBlockNav(blocked, NAV_BLOCK_WARNING);
  }, []);
  // Baseline: a Redux `isToolkitCreateMode` flag distinct from
  // `isEditingToolkit`. No consumer anywhere else in this worktree reads an
  // equivalent flag (`useEditToolkit`'s OWN `isToolkitCreateMode` return
  // value already tracks this locally for its own callers) — a disclosed
  // no-op, not a silently-dropped write.
  const setToolkitCreateMode = useCallback((_creating: boolean) => {}, []);

  const editToolkit = toolkitEditorHooks.useEditToolkit({
    navBlocker: { isEditingToolkit, setToolkitEditingBlockNav, setToolkitCreateMode },
  });

  // `addNewParticipants` hands the created toolkit to the chat it was created
  // from (`toChat`), the same path `useAgentEditing` uses: the chat box picks
  // it like a "+"-menu row, so it is attached, and a still-draft chat is
  // created first (issue 3395). `attach` is the fallback when no chat box is
  // listening. Toolkits are never activated (they are tools, not
  // conversational entities — `useToolkitCreation`'s own doc comment).
  const toolkitCreation = toolkitEditorHooks.useToolkitCreation({
    onToolkitEditorCreated: editToolkit.onToolkitEditorCreated,
    addNewParticipants: async (participants) => {
      const created = participants[0];
      if (!created) return;
      if (toChat({ ...created, participantType: ChatParticipantType.Toolkits })) return;
      await attach({
        entity_name: ChatParticipantType.Toolkits,
        // The NAME travels with the id (#940 A12) — same fix, same reason as
        // the agent and pipeline branches in `ChatWithEditors.hooks.ts`: a
        // toolkit created from chat drew a nameless rail row.
        entity_meta: {
          id: created.id,
          ...(created.name !== undefined ? { name: created.name } : {}),
        },
        entity_settings: createdToolkitSettings(created),
      });
    },
  });

  // The REAL create/save mutations for `<ToolkitEditor>`'s non-optional
  // `deps.createToolkit`/`deps.saveToolkit`. These used to be a
  // reject-with-"no backend endpoint yet" stub — stale since Phase 1c made
  // both generated operations real (`features/toolkits/api/toolkits.ts`'s
  // CORRECTION; `pages/toolkits` already saves through the same hooks), so
  // every toolkit create/save FROM CHAT failed by construction.
  const createToolkit = useToolkitCreate();
  const saveToolkit = useToolkitEdit();
  const toolkitWriteDeps = useMemo(() => ({ createToolkit, saveToolkit }), [createToolkit, saveToolkit]);

  return { editToolkit, toolkitCreation, toolkitWriteDeps };
}
