/**
 * The mount point of `features/chat-messages`' `PlaybackChatBox`.
 *
 * **Why `processes/chat/ui/`** — the same reason `ChatWithEditors` lives here: this needs `features/chat-messages` AND
 * `widgets/app-shell`'s selected project at once, and `.dependency-
 * cruiser.cjs` puts `processes/` above both.
 *
 * **Why the URL and not component state.** Playback is entered from a row
 * of the sidebar's chat list (`widgets/chat-rail`), outside this page;
 * routing the signal through `?playback=1` on the conversation the user is
 * already navigating to keeps the two columns from having to share a store,
 * and makes the surface linkable, reloadable and testable. A playback view
 * reachable only from in-memory state is a view nothing can reach twice.
 *
 * The transcript is built by `usePlaybackConversation` from the message list; further pages are the box's own `useLoadPlaybackMessages` concern.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { PlaybackChatBox, usePlaybackConversation } from '@/features/chat-messages';
import { t } from '@/shared/i18n';
import { ErrorToast } from '@/shared/ui/ErrorToast';
import { useSelectedProject } from '@/widgets/app-shell';

export interface ChatPlaybackProps {
  /** The conversation to replay — `/chat/$conversationId`'s own param. */
  readonly conversationId: string;
}

/** @public Rendered by `ChatWithEditors` in place of the live chat when `?playback=1`. */
export function ChatPlayback({ conversationId }: ChatPlaybackProps): ReactNode {
  const { project } = useSelectedProject();
  const projectId = project?.id;

  // No project yet: nothing to fetch, so the same pending state a disabled query showed.
  if (projectId === undefined) return <PlaybackShell><LinearProgress /></PlaybackShell>;

  return (
    <LoadedPlayback
      conversationId={conversationId}
      projectId={projectId}
    />
  );
}

function PlaybackShell({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <Box
      data-testid="chat-playback"
      sx={{ height: '100%', p: 2 }}
    >
      {children}
    </Box>
  );
}

/**
 * The transcript comes from `usePlaybackConversation` — details PLUS the message list, because the details
 * endpoint carries neither `chat_history` nor `messages_count`; seeding the box from details alone showed an
 * empty replay with Forward permanently disabled.
 */
function LoadedPlayback({ conversationId, projectId }: { readonly conversationId: string; readonly projectId: string }): ReactNode {
  const [errorMessage, setErrorMessage] = useState<string | undefined>(undefined);
  const { conversation, isError, isLoading } = usePlaybackConversation({ projectId, conversationId });

  if (isError) {
    return (
      <PlaybackShell>
        <Alert severity="error">
          {t('processes.chat.playback.loadError', 'This conversation could not be loaded for playback.')}
        </Alert>
      </PlaybackShell>
    );
  }

  if (isLoading || conversation === undefined) {
    return (
      <PlaybackShell>
        <LinearProgress />
      </PlaybackShell>
    );
  }

  return (
    <Box
      data-testid="chat-playback"
      sx={{ height: '100%', minHeight: 0, display: 'flex', flexDirection: 'column', p: 2 }}
    >
      <Typography variant="headingSmall">{conversation.name}</Typography>
      <PlaybackChatBox
        conversation={conversation}
        projectId={projectId}
        toastError={setErrorMessage}
      />
      {/* A local toast: this app has no global toast host. */}
      <ErrorToast
        message={errorMessage}
        onClose={() => setErrorMessage(undefined)}
      />
    </Box>
  );
}
