import type { ReactNode, Ref } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { CONVERSATION_COLUMN } from '@/shared/ui/conversation-column';
import { isEmptyNode } from '@/shared/ui/lib/isEmptyNode';
import { ScrollableContainer, type SimpleBarInstance } from '@/shared/ui/ScrollableContainer';

export interface WorkPageTemplateProps {
  /** A line above the conversation that does not scroll with it: "Forked from …". */
  readonly notice?: ReactNode;
  /** The messages, or what the page shows in their place: a greeting, loading, an error. */
  readonly children: ReactNode;
  /** The message input, or the notice that stands in its place when the conversation is read-only. */
  readonly composer?: ReactNode;
  /** A line at the bottom of the page, under the conversation and its composer: "This project may score …". */
  readonly footnote?: ReactNode;
  /** A conversation with no messages yet: the greeting and the composer stand together in the middle. */
  readonly centered?: boolean;
  /** The editor opened from the conversation. It stands beside it; a narrow window shows the editor alone. */
  readonly editor?: ReactNode;
  /** What the page puts in the shell's right panel: one `SidePanelTab` or more. */
  readonly sidePanel?: ReactNode;
  /** The dialogs and messages the page opens. */
  readonly overlays?: ReactNode;
  /** The scroll container of the messages: a page follows a growing answer with it. */
  readonly scrollRef?: Ref<SimpleBarInstance | null>;
}

/**
 * The working screen (ADR-0062 stage 3): a conversation and its composer in
 * one reading column. It is the frame the web chat spreads over five files
 * today: `processes/chat/ui/ChatWithEditors.tsx` (the page's space) and
 * `ChatEditorColumn.tsx` (the editor), `pages/chat/index.tsx` (the notice and the footnote), and
 * `ChatBox.tsx` with `TranscriptWorkbenchShell.tsx` (the messages and the
 * composer). The title is the shell's. No screen uses it yet: screens move in
 * stage 5.
 *
 * The composer has one place in the tree, so it keeps its draft and its focus
 * when the first message ends `centered` and when the editor opens beside it.
 * A narrow window hides it under the editor: the draft stays, the focus is the
 * editor's to take.
 */
export function WorkPageTemplate({
  notice,
  children,
  composer,
  footnote,
  centered = false,
  editor,
  sidePanel,
  overlays,
  scrollRef,
}: WorkPageTemplateProps): ReactNode {
  const hasEditor = !isEmptyNode(editor);
  return (
    <Box sx={pageSx}>
      {/* Hidden, not unmounted, under a narrow window's editor: the draft and the scroll position stay. */}
      <Box sx={hasEditor ? besideEditorSx : conversationSx}>
        {notice}
        <Box sx={centered ? centeredSx : threadSx}>
          {centered ? (
            <Box sx={greetingSx}>{children}</Box>
          ) : (
            <Box sx={messagesSx}>
              <ScrollableContainer {...(scrollRef === undefined ? {} : { ref: scrollRef })}>
                <Box sx={messagesColumnSx}>{children}</Box>
              </ScrollableContainer>
            </Box>
          )}
          {isEmptyNode(composer) ? null : (
            <Box sx={composerRowSx}>
              <Box sx={composerSx}>{composer}</Box>
            </Box>
          )}
        </Box>
        {footnote}
      </Box>
      {hasEditor ? <Box sx={editorSx}>{editor}</Box> : null}
      {sidePanel}
      {overlays}
    </Box>
  );
}

const pageSx: SxProps<Theme> = {
  display: 'flex',
  height: '100%',
  minHeight: 0,
  width: '100%',
  boxSizing: 'border-box',
  paddingY: 2,
  paddingX: 3,
};

const conversationSx = {
  display: 'flex',
  flexDirection: 'column',
  flexGrow: 1,
  minWidth: 0,
  height: '100%',
} as const satisfies SxProps<Theme>;

const besideEditorSx: SxProps<Theme> = { ...conversationSx, display: { xs: 'none', md: 'flex' } };

const threadSx = {
  flex: 1,
  minHeight: 0,
  minWidth: 0,
  display: 'flex',
  flexDirection: 'column',
} as const satisfies SxProps<Theme>;

const messagesSx: SxProps<Theme> = { flex: 1, minHeight: 0, minWidth: 0, paddingX: 2 };
const messagesColumnSx: SxProps<Theme> = { ...CONVERSATION_COLUMN, paddingTop: 2, paddingBottom: 1.5 };

const composerRowSx: SxProps<Theme> = { flexShrink: 0, minWidth: 0, paddingX: 2 };
const composerSx: SxProps<Theme> = { ...CONVERSATION_COLUMN, paddingTop: 1, paddingBottom: 2 };

// The auto margins centre the greeting and the composer as one block and, unlike
// `justifyContent: 'center'`, keep its top in reach when the window is lower
// than the block.
const centeredSx: SxProps<Theme> = {
  ...threadSx,
  overflow: 'auto',
  '& > :first-of-type': { marginTop: 'auto' },
  '& > :last-of-type': { marginBottom: 'auto' },
};
const greetingSx: SxProps<Theme> = { flexShrink: 0, paddingX: 2, paddingY: 4 };

const editorSx: SxProps<Theme> = {
  flex: '0 0 auto',
  width: { xs: '100%', md: '40rem' },
  maxWidth: '100%',
  height: '100%',
  minHeight: 0,
  // Alone in a narrow window it takes the whole width, with no room for margins.
  marginX: { xs: 0, md: 2 },
  display: 'flex',
  flexDirection: 'column',
  boxSizing: 'border-box',
};
