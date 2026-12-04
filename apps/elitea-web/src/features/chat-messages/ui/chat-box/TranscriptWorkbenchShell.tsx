import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { TranscriptViewerProvider, useTranscriptViewer } from '../../model/transcriptViewerContext';
import { ExecutionTreeRail } from './ExecutionTreeRail';
import { RunsStatusPill } from './RunsStatusPill';
import { TranscriptViewerPane } from './TranscriptViewerPane';

function WorkbenchBody({ children }: { readonly children: ReactNode }): ReactNode {
  const viewer = useTranscriptViewer();
  const isOpen = Boolean(viewer && viewer.viewerMode !== 'closed' && viewer.activeRun);
  const isFull = Boolean(viewer && viewer.viewerMode === 'full' && viewer.activeRun);

  return (
    <Box
      sx={{
        flex: 1,
        minHeight: 0,
        minWidth: 0,
        width: '100%',
        display: 'flex',
        flexDirection: 'column',
        overflow: 'hidden',
      }}
    >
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
            flex: 1,
            minHeight: 0,
            minWidth: 0,
            display: isFull ? 'none' : isOpen ? { xs: 'none', md: 'flex' } : 'flex',
            flexDirection: 'column',
            overflow: 'hidden',
          }}
        >
          {children}
        </Box>
        {isOpen && (
          <>
            <TranscriptViewerPane />
            <ExecutionTreeRail />
          </>
        )}
      </Box>
      <RunsStatusPill />
    </Box>
  );
}

export interface TranscriptWorkbenchShellProps {
  readonly runs: readonly ExecutionRunNode[];
  readonly onSteerRun?: ((runId: string, text: string) => Promise<void> | void) | undefined;
  readonly children: ReactNode;
}

export function TranscriptWorkbenchShell({ runs, onSteerRun, children }: TranscriptWorkbenchShellProps): ReactNode {
  return (
    <TranscriptViewerProvider runs={runs} onSteerRun={onSteerRun}>
      <WorkbenchBody>{children}</WorkbenchBody>
    </TranscriptViewerProvider>
  );
}
