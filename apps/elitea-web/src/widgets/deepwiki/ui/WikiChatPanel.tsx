/**
 * The wiki chat's body (issue 3990): the research todos, the conversation, the
 * error, and the composer. The same body in both layouts — the docked panel
 * beside the reader (`WikiChatDrawer`) and the full-height page
 * (`WikiChatPage`); each layout adds its own header around it.
 *
 * WHY A WIDGET. `features/wiki-chat` is headless: it owns the conversation and
 * nothing that renders. This layer is where the pieces meet, and it is the
 * only layer allowed to reach `features/chat-messages`.
 */
import { useMemo } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';

import type { WikiChatScope } from '../model/chatScope';
import type { WikiChatPanelController } from '../model/useWikiChatPanel';
import { ResearchTodosPanel } from './ResearchTodosPanel';
import { WikiChatComposer, type WikiChatAttach, type WikiChatComposerProps } from './WikiChatComposer';
import { WikiChatMessages } from './WikiChatMessages';

export interface WikiChatPanelProps {
  readonly panel: WikiChatPanelController;
  /** The open version's pages, offered as attachable context. */
  readonly contextPages: WikiChatAttach['contextPages'];
  readonly scope: WikiChatScope;
  readonly onClearScope: () => void;
  readonly modelPicker?: React.ReactNode;
  readonly prefill?: WikiChatComposerProps['prefill'];
  /** The open wiki version: a cited code range links to the code host at its commit (issue 3993). */
  readonly manifest?: WikiManifest | undefined;
}

export function WikiChatPanel({
  panel,
  contextPages,
  scope,
  onClearScope,
  modelPicker,
  prefill,
  manifest,
}: WikiChatPanelProps): React.JSX.Element {
  const { chat, history } = panel;
  // Memoised: the composer is `memo`, and this panel re-renders on every streamed frame.
  const attach = useMemo<WikiChatAttach>(
    () => ({
      contextPages,
      contextPaths: panel.contextPaths,
      onContextPathsChange: panel.onContextPathsChange,
      attachments: panel.attachments,
      onAttachmentsChange: panel.onAttachmentsChange,
    }),
    [contextPages, panel.contextPaths, panel.onContextPathsChange, panel.attachments, panel.onAttachmentsChange],
  );
  return (
    <>
      <ResearchTodosPanel todos={chat.state.todos} />

      {chat.state.messages.length === 0 && chat.state.streamingText === '' ? (
        <Box sx={{ p: 2, flex: 1 }}>
          <Typography variant="bodyMedium" color="text.secondary">
            {t(
              'widgets.deepwiki.chat.empty',
              'Ask a question about this repository, or switch to Research for a longer investigation.',
            )}
          </Typography>
        </Box>
      ) : (
        <WikiChatMessages
          messages={chat.state.messages}
          streamingText={chat.state.streamingText}
          toolkitId={panel.toolkitId}
          manifest={manifest}
        />
      )}

      {/* The error is shown ALONGSIDE the failed turn, not instead of it: the
          banner is what makes a failure visible when the list is scrolled away. */}
      {chat.state.error ? (
        <Alert severity="error" variant="outlined" sx={{ mx: 1.5 }} data-testid="wiki-chat-error">
          {chat.state.error}
        </Alert>
      ) : null}

      <WikiChatComposer
        mode={chat.state.mode}
        onModeChange={chat.setMode}
        onSend={chat.send}
        onRegenerate={panel.canRegenerate ? chat.regenerate : undefined}
        onClear={history.startNewConversation}
        isLoading={chat.state.isLoading}
        onStop={chat.stop}
        attach={attach}
        scope={scope}
        onClearScope={onClearScope}
        modelPicker={modelPicker}
        prefill={prefill}
      />
    </>
  );
}
