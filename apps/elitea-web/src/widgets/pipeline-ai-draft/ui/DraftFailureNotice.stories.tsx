import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';

import { DraftFailureNotice } from './DraftFailureNotice';

/*
 * One clear state for each way a click can fail (ADR-0037 amendment 1): the
 * base moved, the version is published, the rules that failed per node, the
 * budget, a cut-off answer, and a large pipeline with no node selected.
 */
const FAILURES = [
  { code: 'pipeline_draft_base_moved', status: 409, message: 'moved' },
  { code: 'pipeline_version_published', status: 409, message: 'published' },
  {
    code: 'pipeline_draft_invalid',
    status: 422,
    message: 'invalid',
    issues: [
      { code: 'R_NODE_TYPE', node_id: 'fetch', message: 'Unknown node type' },
      { code: 'R_EDGE', node_id: 'end', message: 'No way out' },
    ],
  },
  { code: 'pipeline_draft_budget', status: 402, message: 'budget' },
  { code: 'pipeline_draft_cut_off', status: 422, message: 'cut' },
  { code: 'pipeline_draft_out_of_scope', status: 422, message: 'scope' },
] as const;

function Notices(): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5, maxWidth: '40rem', padding: 2 }}>
      {FAILURES.map((failure) => (
        <DraftFailureNotice key={failure.code} failure={failure} />
      ))}
    </Box>
  );
}

const meta = {
  title: 'widgets/pipeline-ai-draft/DraftFailureNotice',
  component: Notices,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof Notices>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(variant: keyof typeof STORY_VARIANTS): Story {
  return {
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      await expect(canvas.getAllByTestId('draft-failure')).toHaveLength(FAILURES.length);
      await expect(canvas.getByTestId('draft-failure-issues')).toHaveTextContent('Node fetch');
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const AllFailuresDark = story('dark');
export const AllFailuresLight = story('light');
export const AllFailuresRightToLeft = story('rtl');
