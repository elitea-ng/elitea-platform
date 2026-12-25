import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { TranscriptViewerProvider, useTranscriptViewer } from '../../model/transcriptViewerContext';
import { ExecutionTreeRail } from './ExecutionTreeRail';

function makeRun(id: string, parentId: string | null, tier: number, status: ExecutionRunNode['status'] = 'running'): ExecutionRunNode {
  return {
    id,
    parentId,
    tier,
    name: `Run tier ${tier}`,
    kindLabel: tier === 0 ? 'Root' : 'Saved Agent',
    isTemporary: false,
    dagCacheHit: false,
    isPipeline: false,
    inPipelineSubtree: false,
    status,
    duration: '1s',
    stepsCount: 1,
    brief: '',
    messageId: 'msg-1',
    guardrailsCount: 0,
    steerable: false,
    steps: [],
  };
}

function OpenRailHarness() {
  const viewer = useTranscriptViewer();
  return (
    <>
      <button type="button" onClick={() => viewer?.openRun('r6')}>
        open-r6
      </button>
      <ExecutionTreeRail />
    </>
  );
}

describe('ExecutionTreeRail depth-6 indentation cap', () => {
  it('renders tiers 0..6 and caps visual indentation starting at depth 3', () => {
    const runs: ExecutionRunNode[] = [
      makeRun('r0', null, 0),
      makeRun('r1', 'r0', 1),
      makeRun('r2', 'r1', 2),
      makeRun('r3', 'r2', 3),
      makeRun('r4', 'r3', 4),
      makeRun('r5', 'r4', 5),
      makeRun('r6', 'r5', 6),
    ];

    renderWithTheme(
      <TranscriptViewerProvider runs={runs}>
        <OpenRailHarness />
      </TranscriptViewerProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'open-r6' }));
    fireEvent.click(screen.getByTestId('chat-execution-tree-toggle'));

    for (let tier = 0; tier <= 6; tier += 1) {
      expect(screen.getByText(`Run tier ${tier}`)).toBeInTheDocument();
    }

    const childContainers = screen.getAllByTestId('chat-execution-tree-children');
    expect(childContainers).toHaveLength(6);
    // Tiers 0, 1, 2 indent normally; tiers 3, 4, 5 cap further indentation.
    expect(childContainers.map((el) => el.getAttribute('data-indent-capped'))).toEqual([
      null,
      null,
      null,
      'true',
      'true',
      'true',
    ]);
  });
});
