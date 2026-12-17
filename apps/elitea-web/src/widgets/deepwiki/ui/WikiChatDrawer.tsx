/**
 * The DeepWiki chat, DOCKED beside the reader (issue 3990): the shared
 * `ChatDock` around the headless panel (`useWikiChatPanel` + `WikiChatPanel`).
 *
 * Resizable as before, and the workspace keeps its strip clear while it is
 * open (`onDockedWidth`), so the panel takes the place of the page's "On this
 * page" rail instead of covering the text. Below 900px it opens over the page
 * as a modal, full screen on a phone.
 *
 * The header's expand button opens the same conversation on the full-height
 * page (`/deepwiki/$toolkitId/ask`); both layouts read one conversation key,
 * so the session follows.
 */
import { memo } from 'react';

import OpenInFullIcon from '@mui/icons-material/OpenInFull';
import IconButton from '@mui/material/IconButton';
import type { Theme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';
import useMediaQuery from '@mui/material/useMediaQuery';

import type { WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { ChatDock } from '@/shared/ui/ChatDock';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { WHOLE_WIKI, type WikiChatScope } from '../model/chatScope';
import { useWikiChatPanel } from '../model/useWikiChatPanel';
import type { WikiChatAttach, WikiChatComposerProps } from './WikiChatComposer';
import { WikiChatPanel } from './WikiChatPanel';
import { WikiChatSessions } from './WikiChatSessions';

/**
 * Resize bounds in CSS pixels: the drawer measures the pointer, so its
 * arithmetic is px by nature. 480px is the 30rem the app's other right-hand
 * surfaces open at.
 */
const DOCKED_WIDTH = { initial: 480, min: 352, max: 800 } as const;

const IGNORE = (): void => {};

export interface WikiChatDrawerProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly target: WikiChatTarget;
  /**
   * The open wiki version's pages, offered as attachable context. They come
   * from the manifest the page already has open, so the picker can only offer
   * what the provider will accept for that version.
   */
  readonly contextPages?: WikiChatAttach['contextPages'];
  /** What the next question is about; the whole wiki when absent. */
  readonly scope?: WikiChatScope | undefined;
  readonly onClearScope?: (() => void) | undefined;
  /**
   * The model for the next question ('' for the toolkit's own) and the
   * picker it is chosen with, composed by the page.
   */
  readonly model?: { readonly llmModel: string; readonly picker: React.ReactNode } | undefined;
  /** The open wiki version, so a cited code range links to the code host at its commit (issue 3993). */
  readonly manifest?: WikiManifest | undefined;
  readonly prefill?: WikiChatComposerProps['prefill'];
  /** Open this conversation on the full-height page; no button without it. */
  readonly onExpand?: ((conversationId: string | undefined) => void) | undefined;
  /** The docked width as the user leaves it, so the page keeps the strip clear. */
  readonly onDockedWidth?: ((width: number) => void) | undefined;
  /** A fresh identifier. Injected so a test can make ids predictable. */
  readonly newId?: () => string;
}

const EMPTY_PAGES: WikiChatAttach['contextPages'] = [];

export const WikiChatDrawer = memo(function WikiChatDrawer({
  open,
  onClose,
  target,
  contextPages,
  scope = WHOLE_WIKI,
  onClearScope = IGNORE,
  model,
  manifest,
  prefill,
  onExpand,
  onDockedWidth,
  newId,
}: WikiChatDrawerProps) {
  const docked = !useMediaQuery((theme: Theme) => theme.breakpoints.down('md'));
  const panel = useWikiChatPanel({ open, target, scope, llmModel: model?.llmModel ?? '', newId });
  const { history, chat } = panel;
  const expandLabel = t('widgets.deepwiki.chat.expand', 'Open in full height');

  return (
    <ChatDock
      open={open}
      onClose={onClose}
      docked={docked}
      title={t('widgets.deepwiki.chat.title', 'Wiki chat')}
      dockedWidth={DOCKED_WIDTH}
      onDockedWidth={onDockedWidth}
      closeLabel={t('widgets.deepwiki.chat.close', 'Close')}
      data-testid="wiki-chat-drawer"
      actions={
        <>
          <WikiChatSessions
            conversations={history.conversations}
            currentConversationId={history.currentId}
            onResume={history.resumeConversation}
            onDelete={history.deleteConversation}
            disabled={chat.state.isLoading}
          />
          {onExpand === undefined ? null : (
            <Tooltip title={expandLabel}>
              {/* Not while a turn runs: leaving the route unmounts the poll that files its answer. */}
              <span>
                <IconButton
                  size="small"
                  aria-label={expandLabel}
                  data-testid="wiki-chat-expand"
                  disabled={chat.state.isLoading}
                  onClick={() => {
                    onExpand(history.currentId);
                  }}
                >
                  <OpenInFullIcon fontSize="small" />
                </IconButton>
              </span>
            </Tooltip>
          )}
        </>
      }
    >
      <WikiChatPanel
        panel={panel}
        contextPages={contextPages ?? EMPTY_PAGES}
        scope={scope}
        onClearScope={onClearScope}
        modelPicker={model?.picker}
        prefill={prefill}
        manifest={manifest}
      />
    </ChatDock>
  );
});
