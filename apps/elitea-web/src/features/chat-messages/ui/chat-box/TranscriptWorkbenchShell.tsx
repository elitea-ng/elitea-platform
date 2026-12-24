import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { TranscriptViewerProvider, useTranscriptViewer } from '../../model/transcriptViewerContext';
import type { HitlResumePayload } from '../chat-hitl-actions/ChatHitlActions';
import type { ApplicationAnswerStaticPause } from './ApplicationAnswer.types';
import { ExecutionTreeRail } from './ExecutionTreeRail';
import { RunsStatusPill } from './RunsStatusPill';
import { TranscriptViewerPane } from './TranscriptViewerPane';
import type { ProjectId } from '@elitea/client-core/ids';

function WorkbenchBody({
  footer,
  centered = false,
  children,
}: {
  readonly footer?: ReactNode;
  readonly centered?: boolean;
  readonly children: ReactNode;
}): ReactNode {
  const viewer = useTranscriptViewer();
  const isOpen = Boolean(viewer && viewer.viewerMode !== 'closed' && viewer.activeRun);
  const isFull = Boolean(viewer && viewer.viewerMode === 'full' && viewer.activeRun);
  const isCentered = Boolean(centered && !isOpen);

  return (
    <Box
      sx={{
        flex: 1,
        minHeight: 0,
        minWidth: 0,
        width: '100%',
        display: 'flex',
        flexDirection: 'row',
        overflow: 'hidden',
      }}
    >
      <Box
        sx={{
          flex: isOpen && !isFull ? '1 1 52%' : 1,
          minHeight: 0,
          minWidth: isOpen && !isFull ? { xs: 0, md: 320 } : 0,
          display: isFull ? 'none' : isOpen ? (viewer?.railOpen ? { xs: 'none', lg: 'flex' } : { xs: 'none', md: 'flex' }) : 'flex',
          flexDirection: 'column',
          ...(isCentered && { justifyContent: 'center' }),
          overflow: 'hidden',
        }}
      >
        <Box sx={{ flex: isCentered ? '0 0 auto' : 1, ...(isCentered ? {} : { minHeight: 0 }), minWidth: 0, display: 'flex', flexDirection: 'column', overflowX: 'hidden', overflowY: 'hidden', px: 2 }}>
          {children}
        </Box>
        <RunsStatusPill />
        {footer ? <Box sx={{ flexShrink: 0, minWidth: 0, px: isCentered ? 0 : 2 }}>{footer}</Box> : null}
      </Box>
      {isOpen && (
        <>
          <TranscriptViewerPane />
          <ExecutionTreeRail />
        </>
      )}
    </Box>
  );
}

export interface TranscriptWorkbenchShellProps {
  readonly runs: readonly ExecutionRunNode[];
  readonly onSteerRun?: ((runId: string, text: string) => Promise<void> | void) | undefined;
  readonly onStopRun?: ((messageId: string) => void) | undefined;
  readonly isStopping?: boolean | undefined;
  readonly hideHitlActions?: boolean | undefined;
  readonly onHitlResume?: ((payload: HitlResumePayload) => void) | undefined;
  readonly staticPause?: ApplicationAnswerStaticPause | undefined;
  readonly staticPauseMessageId?: string | undefined;
  readonly projectId?: ProjectId | undefined;
  readonly footer?: ReactNode;
  readonly centered?: boolean;
  readonly children: ReactNode;
}

export function TranscriptWorkbenchShell({
  runs,
  onSteerRun,
  onStopRun,
  isStopping,
  hideHitlActions,
  onHitlResume,
  staticPause,
  staticPauseMessageId,
  projectId,
  footer,
  centered = false,
  children,
}: TranscriptWorkbenchShellProps): ReactNode {
  return (
    <TranscriptViewerProvider
      runs={runs}
      onSteerRun={onSteerRun}
      onStopRun={onStopRun}
      isStopping={isStopping}
      hideHitlActions={hideHitlActions}
      onHitlResume={onHitlResume}
      staticPause={staticPause}
      staticPauseMessageId={staticPauseMessageId}
      projectId={projectId}
    >
      <WorkbenchBody footer={footer} centered={centered}>{children}</WorkbenchBody>
    </TranscriptViewerProvider>
  );
}
