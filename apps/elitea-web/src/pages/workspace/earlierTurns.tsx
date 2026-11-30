/**
 * A reopened thread's earlier turns (`useThreadHistory`), above the ones
 * this session started: replayed from this computer's record, else the
 * conversation's messages.
 */
import { useMemo } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { replayView, TurnTranscript } from '@/features/workspace';
import type { StoredTurn } from '@/shared/desktop/workspaceIpc';
import { t } from '@/shared/i18n';
import { Markdown } from '@/shared/ui/Markdown';
import { conversationBubbleSx } from '@/shared/ui/conversation-column';
import { useTail } from '@/shared/ui/transcript-tail';

import { InterruptedNote, type ResumeAction } from './InterruptedNote';
import { forkAction, ShowEarlierTurns, TURN_CHUNK, turnForkPoint, TURNS_SHOWN, useCopyMenu, YourPrompt, type OnFork } from './sessionParts';
import { ProfileAvatar, TurnSideTalk } from './subAgentAvatars';
import type { ServerMessage, ThreadHistory } from './useThreadHistory';

const quietSx = (theme: Theme) => ({ color: theme.vars.palette.text.metrics });

/** One recorded turn: its prompt, then its events replayed as the live transcript showed them. */
function RecordedTurn({ stored, onFork, resume }: { stored: StoredTurn; onFork: OnFork; resume: ResumeAction | undefined }): React.JSX.Element {
  const copyMenu = useCopyMenu();
  const view = useMemo(() => replayView(stored.events), [stored.events]);
  const fork = forkAction(onFork, stored.state === 'running' ? null : turnForkPoint(stored.turn_id, view.done));
  return (
    <Box data-testid="history-turn" sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }}>
      {view.continuation === undefined && (view.agent?.position ?? 0) === 0 && <YourPrompt text={stored.prompt} fork={fork} images={stored.images} />}
      <TurnTranscript view={view} busy={false} continuation={view.continuation} onTextContextMenu={(text, event) => copyMenu(text, event, fork)} subAgentAvatar={ProfileAvatar} sideTalk={TurnSideTalk} />
      {stored.state === 'interrupted' && view.done === undefined && (
        <InterruptedNote turnId={stored.turn_id} resumable={stored.resumable === true} resume={resume} />
      )}
      {stored.events_truncated && (
        <Typography variant="bodySmall" sx={quietSx}>
          {t('workspace.history.truncated', 'Part of this turn was too long to keep on this computer.')}
        </Typography>
      )}
    </Box>
  );
}

function ServerTurn({ message, onFork }: { message: ServerMessage; onFork: OnFork }): React.JSX.Element {
  const copyMenu = useCopyMenu();
  // A thread this computer has no record of forks on the server only (no turn to copy).
  const fork = forkAction(onFork, { messageId: message.id });
  if (message.role === 'user') return <YourPrompt text={message.content} fork={fork} />;
  return (
    // The chat's own renderer; raw HTML from the model is dropped, not rendered.
    <Box onContextMenu={(event) => copyMenu(message.content, event, fork)} sx={conversationBubbleSx(false)}>
      <Markdown renderHtml={false} data-testid="history-answer">
        {message.content}
      </Markdown>
    </Box>
  );
}

/** The turns recorded here, the newest mounted (an unmounted one is not even replayed). */
function RecordedTurns({ turns, onFork, resume }: { turns: readonly StoredTurn[]; onFork: OnFork; resume: ResumeAction | undefined }): React.JSX.Element {
  const tail = useTail(turns.length, TURNS_SHOWN, TURN_CHUNK);
  return (
    <>
      {tail.start > 0 && <ShowEarlierTurns hidden={tail.start} onClick={tail.showEarlier} />}
      {turns.slice(tail.start).map((stored) => (
        <RecordedTurn key={stored.turn_id} stored={stored} onFork={onFork} resume={resume} />
      ))}
    </>
  );
}

/** The thread's earlier turns, above this session's: recorded on this computer, else the conversation's messages. */
export function EarlierTurns({
  history,
  shown,
  onFork,
  resume,
}: {
  history: ThreadHistory;
  shown: ReadonlySet<string>;
  /** "Fork from here" on each message; absent = not offered. */
  onFork?: OnFork;
  /** Continue on a turn that ran when the app stopped; absent = not offered. */
  resume?: ResumeAction;
}): React.JSX.Element | null {
  switch (history.kind) {
    case 'loading':
      return (
        <Typography variant="bodySmall" component="output" sx={{ alignSelf: 'center' }}>
          {t('workspace.history.loading', 'Loading earlier messages')}
        </Typography>
      );
    case 'local':
      return <RecordedTurns turns={history.turns.filter((stored) => !shown.has(stored.turn_id))} onFork={onFork} resume={resume} />;
    case 'server':
      return (
        <>
          {history.messages.map((message) => (
            <ServerTurn key={message.id} message={message} onFork={onFork} />
          ))}
        </>
      );
    case 'none':
    case 'unavailable':
      return null;
  }
}
