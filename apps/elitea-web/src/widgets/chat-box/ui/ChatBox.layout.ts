/**
 * `ChatBox`'s two layout modes, as `sx` objects.
 *
 * EMPTY — no turns and no conversation starters: the greeting and the
 * composer are centred together as one block in the middle of the chat
 * column, which is what production shows on a brand-new chat.
 *
 * ACTIVE — anything else: the transcript takes the free height and scrolls,
 * and the composer sits below it at the bottom of the column.
 *
 * Kept out of `ChatBox.tsx` because the component is already at its
 * `max-lines` and `complexity` ceilings; inline ternaries in the JSX pushed
 * it over both. Plain data, so they are also directly assertable in a test
 * without mounting the widget.
 */
import type { ReactNode } from 'react';
import type { SxProps, Theme } from '@mui/material/styles';

/** The outer column that holds the single-tree transcript workbench region. */
export function chatShellSx(): SxProps<Theme> {
  return {
    display: 'flex',
    flexDirection: 'column',
    height: '100%',
    width: '100%',
  };
}

/** The transcript region that delegates empty centering + split panes cleanly to `TranscriptWorkbenchShell`. */
export function chatColumnSx(): SxProps<Theme> {
  return { flex: 1, minHeight: 0, width: '100%', display: 'flex', flexDirection: 'column', overflow: 'hidden', px: 0 };
}

/** Places the composer inside one stable `ChatMessageList` left-column slot across empty and active states. */
export function resolveChatSteering(
  isEmpty: boolean,
  composerNode: ReactNode,
  pipeline?: {
    readonly enabled?: boolean;
    readonly isPipeline?: boolean;
    readonly isStopping?: boolean;
    readonly onStopRun?: ((messageId: string) => void) | undefined;
  },
): {
  readonly enabled: boolean;
  readonly footer: ReactNode;
  readonly centered: boolean;
  readonly isPipeline?: boolean;
  readonly isStopping?: boolean;
  readonly onStopRun?: ((messageId: string) => void) | undefined;
} {
  return { enabled: true, footer: composerNode, centered: isEmpty, ...pipeline };
}

/** Resolves `ChatBox` read-only / pipeline-aware steering configuration. */
export function buildChatBoxSteering(
  isEmpty: boolean,
  composerNode: ReactNode,
  opts: {
    readonly isReadOnly: boolean;
    readonly isPipeline: boolean;
    readonly isStopping: boolean;
    readonly onStopRun: (messageId?: string) => void;
  },
) {
  return resolveChatSteering(isEmpty, composerNode, {
    enabled: !opts.isReadOnly,
    isPipeline: opts.isPipeline,
    isStopping: opts.isReadOnly ? false : opts.isStopping,
    onStopRun: opts.isReadOnly ? undefined : opts.onStopRun,
  });
}
