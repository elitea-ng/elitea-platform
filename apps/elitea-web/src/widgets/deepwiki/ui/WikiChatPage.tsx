/**
 * The wiki chat at full height (issue 3990, the owner's decision: its own
 * route, `/deepwiki/$toolkitId/ask`).
 *
 *   ┌──────────────────────────────────────────────────────────────┐
 *   │ Wiki chat · <wiki title>           [sessions ▾] [Dock beside wiki] │
 *   ├────────────────┬─────────────────────────────────────────────┤
 *   │ [+ New]        │ conversation                                │
 *   │ • Session A ●  │                                             │
 *   │ • Session B    │ [Whole wiki]                [model ▾]       │
 *   │                │ [question ………………………………………………] [➤]          │
 *   └────────────────┴─────────────────────────────────────────────┘
 *
 * THE SAME CHAT AS THE DOCKED PANEL: one headless controller
 * (`useWikiChatPanel`), one conversation key per toolkit, so "Dock beside the
 * wiki" and the docked panel's expand button move one session between the
 * two layouts. The open conversation's id is in the URL
 * (`?conversation=<id>`, `useConversationUrl`): a reload resumes it, Back
 * returns to the session before, and the link works for anyone whose own
 * listing has it.
 *
 * The whole wiki is the default scope here: there is no page beside it to
 * ask about. Pages can still be attached by hand.
 */
import { useCallback, useMemo, useState } from 'react';

import CloseFullscreenIcon from '@mui/icons-material/CloseFullscreen';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';

import type { RepositoryIdentity, ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { PageHeader } from '@/shared/ui/page-frame';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { findWikiConversation } from '../api/wikiHistoryApi';
import { WHOLE_WIKI, type WikiChatScope } from '../model/chatScope';
import { attachablePages, chatTargetFor } from '../model/chatTarget';
import { useConversationUrl } from '../model/useConversationUrl';
import { useWikiChatPanel } from '../model/useWikiChatPanel';
import { useOpenWiki } from '../model/useWikiWorkspace';
import type { WikiChatAttach } from './WikiChatComposer';
import { WikiChatPanel } from './WikiChatPanel';
import { WikiChatSessionList } from './WikiChatSessionList';
import { WikiChatSessions } from './WikiChatSessions';

const pageSx: SxProps<Theme> = { height: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 };
const headerSx: SxProps<Theme> = { flexShrink: 0, paddingTop: 2, paddingX: 3, paddingBottom: 1.5 };
const actionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const bodySx: SxProps<Theme> = {
  flex: 1,
  minHeight: 0,
  display: 'grid',
  gridTemplateColumns: { xs: 'minmax(0, 1fr)', md: '16rem minmax(0, 1fr)' },
  borderTopWidth: '0.0625rem',
  borderTopStyle: 'solid',
  borderTopColor: 'role.border',
};
const sessionsSx: SxProps<Theme> = {
  display: 'flex',
  minHeight: 0,
  paddingY: 2,
  paddingX: 1.5,
  borderRightWidth: '0.0625rem',
  borderRightStyle: 'solid',
  borderRightColor: 'role.border',
};
const chatSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minHeight: 0, minWidth: 0 };

export interface WikiChatPageProps {
  readonly projectId: string;
  readonly identity: RepositoryIdentity | null;
  readonly toolkitId: string;
  readonly settings: ToolkitSettings;
  /** The conversation in the URL, if any. */
  readonly conversationId: string | undefined;
  /** Put a conversation in the URL: pushed when the reader chose it, replaced when it followed the chat. */
  readonly onConversationChange: (id: string | undefined, options: { readonly replace: boolean }) => void;
  /** Back to the reader, with the chat docked beside it. */
  readonly onDock: () => void;
  /** The model chosen for the next question; '' for the toolkit's own. */
  readonly llmModel: string;
  readonly modelPicker: React.ReactNode;
}

type ChatProps = Omit<WikiChatPageProps, 'projectId' | 'identity' | 'toolkitId' | 'settings'> & {
  readonly target: WikiChatTarget;
  readonly contextPages: WikiChatAttach['contextPages'];
  /** The open wiki version: its title, and the commit a cited code range links at. */
  readonly manifest: WikiManifest | undefined;
};

function FullChat({ target, contextPages, manifest, conversationId, onConversationChange, onDock, llmModel, modelPicker }: ChatProps) {
  const wide = useMediaQuery((theme: Theme) => theme.breakpoints.up('md'));
  const title = manifest?.wiki_title || manifest?.wiki_id || '';
  const [scope, setScope] = useState<WikiChatScope>(WHOLE_WIKI);
  const panel = useWikiChatPanel({ open: true, target, scope, llmModel });
  const { history, chat } = panel;
  const followChat = useCallback(
    (id: string | undefined) => {
      onConversationChange(id, { replace: true });
    },
    [onConversationChange],
  );
  const lookup = useCallback(
    (id: string) => findWikiConversation(target.projectId, target.toolkitId, id),
    [target.projectId, target.toolkitId],
  );
  useConversationUrl(conversationId, followChat, history, lookup);

  return (
    <Box sx={pageSx} data-testid="wiki-chat-page">
      <Box sx={headerSx}>
        <PageHeader
          title={t('widgets.deepwiki.chat.title', 'Wiki chat')}
          subtitle={title}
          actions={
            <Box sx={actionsSx}>
              <WikiChatSessions
                conversations={history.conversations}
                currentConversationId={history.currentId}
                onResume={(conversation) => {
                  onConversationChange(conversation.id, { replace: false });
                }}
                onDelete={history.deleteConversation}
                disabled={chat.state.isLoading}
              />
              <BaseBtn
                variant="secondary"
                size="small"
                startIcon={<CloseFullscreenIcon fontSize="small" />}
                onClick={onDock}
                // Not while a turn runs: leaving the route unmounts the poll that files its answer.
                disabled={chat.state.isLoading}
                data-testid="wiki-chat-dock"
              >
                {t('widgets.deepwiki.chat.dock', 'Dock beside the wiki')}
              </BaseBtn>
            </Box>
          }
        />
      </Box>
      <Box sx={bodySx}>
        {wide ? (
          <Box sx={sessionsSx}>
            <WikiChatSessionList
              conversations={history.conversations}
              currentId={history.currentId}
              disabled={chat.state.isLoading}
              onSelect={(conversation) => {
                onConversationChange(conversation.id, { replace: false });
              }}
              onNew={() => {
                history.startNewConversation();
                onConversationChange(undefined, { replace: false });
              }}
            />
          </Box>
        ) : null}
        <Box sx={chatSx} data-testid="wiki-chat-full">
          <WikiChatPanel
            panel={panel}
            contextPages={contextPages}
            scope={scope}
            onClearScope={() => {
              setScope(WHOLE_WIKI);
            }}
            modelPicker={modelPicker}
            manifest={manifest}
          />
        </Box>
      </Box>
    </Box>
  );
}

export function WikiChatPage({ projectId, identity, toolkitId, settings, ...chat }: WikiChatPageProps): React.JSX.Element {
  const { query, open, tree } = useOpenWiki(projectId, identity, toolkitId);
  const contextPages = useMemo(() => attachablePages(tree), [tree]);
  const target = chatTargetFor(projectId, toolkitId, settings, open);
  // The version pins wait for the listing: a question asked before it lands
  // would go out unpinned, and the next one pinned.
  if (query.isPending || target === null) {
    return <AnimatedLoadingText text={t('deepwiki.loading', 'Loading wikis…')} />;
  }
  return (
    <FullChat
      {...chat}
      target={target}
      contextPages={contextPages}
      manifest={open}
    />
  );
}
