import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';

import type { PipelineDraftResult } from '../model/pipelineDraft';
import { useAcknowledgements } from '../model/useAcknowledgements';
import { AGENT_REACH, CODE_REACH, SAVED_YAML, pipelineDraft } from '../test/pipelineDraftFixtures';
import { PipelineDraftReview } from './PipelineDraftReview';

/*
 * The review of a pipeline draft (ADR-0037 amendment 1): what the model saw,
 * what the draft adds to the pipeline's reach (one acknowledgement each, none
 * ticked), the structural diff and then the YAML diff. The data is props.
 */
const HOSTILE = '<img src=x onerror=alert(1)> [open the settings](https://example.invalid/phish)';

const DRAFTS = {
  reach: pipelineDraft({
    reach: [CODE_REACH, AGENT_REACH, { id: 'node:ask:edge', kind: 'edge', change: 'added', node_id: 'ask', summary: 'New connection', edge: { from: 'start', to: 'ask', label: 'ok' } }],
    diff: { ...pipelineDraft().diff, nodes_added: ['ask'], edges_added: [{ from: 'start', to: 'ask', label: 'ok' }], attachments_added: [{ kind: 'agent', name: 'Researcher' }] },
  }),
  skeleton: pipelineDraft({
    scope: { mode: 'skeleton', sent_nodes: 4, total_nodes: 60, node_ids: ['load', 'clean', 'score', 'report'], summary: 'A skeleton was sent.' },
    reach: [CODE_REACH],
  }),
  hostile: pipelineDraft({ reach: [{ ...CODE_REACH, detail: HOSTILE }], warnings: [{ code: 'W_TEXT', message: HOSTILE }] }),
} satisfies Record<string, PipelineDraftResult>;

type DraftName = keyof typeof DRAFTS;
type VariantName = keyof typeof STORY_VARIANTS;

function Review({ draft }: { readonly draft: PipelineDraftResult }): ReactNode {
  const acknowledgements = useAcknowledgements();
  return (
    <Box sx={{ maxWidth: '48rem', padding: 2 }}>
      <PipelineDraftReview draft={draft} baseInstructions={SAVED_YAML} acknowledgements={acknowledgements} />
    </Box>
  );
}

const meta = {
  title: 'widgets/pipeline-ai-draft/PipelineDraftReview',
  component: Review,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof Review>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(name: DraftName, variant: VariantName): Story {
  return {
    args: { draft: DRAFTS[name] },
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      await expect(canvas.getByTestId('draft-scope')).toBeInTheDocument();
      await expect(canvas.getByTestId('draft-yaml-diff')).toBeInTheDocument();
      if (name === 'reach') {
        // Nothing is ticked to begin with; ticking one counts it.
        for (const box of canvas.getAllByRole('checkbox')) await expect(box).not.toBeChecked();
        await userEvent.click(canvas.getAllByRole('checkbox')[0] as HTMLElement);
        await expect(canvas.getByTestId('reach-progress')).toHaveTextContent('1 of 3');
      }
      if (name === 'hostile') {
        // The model's words are text: no image and no link was made from them.
        await expect(canvasElement.querySelector('img, a[href]')).toBeNull();
      }
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const ReachDark = story('reach', 'dark');
export const ReachLight = story('reach', 'light');
export const ReachRightToLeft = story('reach', 'rtl');

export const SkeletonDark = story('skeleton', 'dark');
export const SkeletonLight = story('skeleton', 'light');
export const SkeletonRightToLeft = story('skeleton', 'rtl');

export const ModelTextAsTextDark = story('hostile', 'dark');
export const ModelTextAsTextLight = story('hostile', 'light');
