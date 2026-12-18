/**
 * The DeepWiki workspace's surfaces around the reader (issue 3984): the left
 * rail with its generation card (issue 3989), the page tree's drawer on
 * narrow screens, and the drawers and dialogs over the workspace.
 */
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import type { ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '@/shared/ui/ResizableDrawer';

import type { WikiChatTarget } from '../api/wikiChatApi';
import type { WikiChatScope } from '../model/chatScope';
import { WikiChatDrawer, type WikiChatDrawerProps } from './WikiChatDrawer';
import { WikiPageEditor } from './WikiPageEditor';
import { WikiSettingsDrawer } from './WikiSettingsDrawer';
import type { SettingsModelPicker } from './WikiSettingsForm';

/** The one surface open over the workspace at a time. The page editor is apart: it holds a page. */
export type Overlay = 'chat' | 'settings' | 'delete' | 'tree' | null;

const railSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  minHeight: 0,
  borderRightWidth: '0.0625rem',
  borderRightStyle: 'solid',
  borderRightColor: 'role.border',
};
const treeSx: SxProps<Theme> = { flex: 1, minHeight: 0, overflowY: 'auto', paddingY: 2, paddingX: 1.5 };
const footerSx: SxProps<Theme> = { flexShrink: 0, paddingX: 1.5, paddingBottom: 1.5 };

/**
 * The left rail: the page tree, scrolling on its own, and under it the
 * running generation's card, which stays in view however long the tree is.
 */
export function TreeRail({
  footer,
  children,
}: {
  readonly footer: React.ReactNode;
  readonly children: React.ReactNode;
}): React.JSX.Element {
  return (
    <Box sx={railSx} data-testid="wiki-rail">
      <Box sx={treeSx}>{children}</Box>
      <Box sx={footerSx} data-testid="wiki-rail-footer">
        {footer}
      </Box>
    </Box>
  );
}

/** Below 900px the page tree is a drawer, opened from the header. */
export function TreeDrawer({
  open,
  onClose,
  children,
}: {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly children: React.ReactNode;
}): React.JSX.Element {
  const title = t('deepwiki.tree.label', 'Wiki pages');
  return (
    <ResizableDrawer
      open={open}
      onClose={onClose}
      width={{ xs: '85%', sm: '20rem' }}
      modal
      aria-label={title}
      data-testid="wiki-tree-drawer"
    >
      <ResizableDrawerHeader title={title} onClose={onClose} />
      <ResizableDrawerBody>{children}</ResizableDrawerBody>
    </ResizableDrawer>
  );
}

/** What the PAGE composes into the chat (issue 3990): it may import other widgets and the router. */
export interface WikiChatSlots {
  /** The model chosen for the next question; '' for the toolkit's own. */
  readonly llmModel: string;
  readonly modelPicker: React.ReactNode;
  /** Open the conversation on the full-height page. */
  readonly onExpand?: ((conversationId: string | undefined) => void) | undefined;
  /** Open the docked chat when the workspace mounts (back from the full-height page). */
  readonly openOnLoad?: boolean | undefined;
}

/** The docked chat: the target, the open version's pages, the scope and the page's slots. */
interface DockedChat {
  readonly target: WikiChatTarget | null;
  /** The open version's pages a question can attach: failed pages left out, titled. */
  readonly contextPages: NonNullable<WikiChatDrawerProps['contextPages']>;
  readonly scope: WikiChatScope;
  readonly onClearScope: () => void;
  readonly prefill: WikiChatDrawerProps['prefill'];
  readonly onDockedWidth: (width: number) => void;
  readonly slots: WikiChatSlots | undefined;
  /** The open wiki version; the chat's code chips link at its commit (issue 3993). */
  readonly manifest: WikiManifest | undefined;
}

interface WorkspaceDrawersProps {
  readonly projectId: string;
  readonly toolkitId: string | undefined;
  readonly settings: ToolkitSettings | undefined;
  readonly toolkit: Record<string, unknown> | undefined;
  readonly overlay: Overlay;
  readonly onClose: () => void;
  readonly chat: DockedChat;
  readonly editing: { readonly pageKey: string; readonly markdown: string } | null;
  readonly onCloseEditor: () => void;
  /** The editor saved the page (the reader shows when it was edited). */
  readonly onSaved?: ((pageKey: string) => void) | undefined;
  /** The page's chat-model picker for the settings form (issue 3994 L8). */
  readonly settingsModelPicker?: SettingsModelPicker | undefined;
}

/**
 * The surfaces over the workspace. The settings and chat drawers stay MOUNTED
 * while closed: the settings panel keeps its "saved" notice across the listing
 * reload a save causes, and the chat keeps its conversation.
 */
export function WorkspaceDrawers(props: WorkspaceDrawersProps): React.JSX.Element {
  const { projectId, toolkitId, settings, toolkit, overlay, onClose, chat, editing } = props;
  return (
    <>
      {editing === null ? null : (
        <WikiPageEditor
          open
          onClose={props.onCloseEditor}
          projectId={projectId}
          pageKey={editing.pageKey}
          markdown={editing.markdown}
          onSaved={() => {
            props.onSaved?.(editing.pageKey);
          }}
        />
      )}
      {toolkitId === undefined || settings === undefined || toolkit === undefined ? null : (
        <WikiSettingsDrawer
          open={overlay === 'settings'}
          onClose={onClose}
          projectId={projectId}
          toolkitId={toolkitId}
          toolkit={toolkit}
          settings={settings}
          modelPicker={props.settingsModelPicker}
        />
      )}
      {chat.target === null ? null : (
        <WikiChatDrawer
          open={overlay === 'chat'}
          onClose={onClose}
          target={chat.target}
          contextPages={chat.contextPages}
          scope={chat.scope}
          onClearScope={chat.onClearScope}
          prefill={chat.prefill}
          onDockedWidth={chat.onDockedWidth}
          model={chat.slots && { llmModel: chat.slots.llmModel, picker: chat.slots.modelPicker }}
          manifest={chat.manifest}
          onExpand={chat.slots?.onExpand}
        />
      )}
    </>
  );
}
