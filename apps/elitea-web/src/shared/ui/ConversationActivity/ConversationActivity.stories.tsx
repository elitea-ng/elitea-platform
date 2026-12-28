import { useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import type { ActivityGlyphKind, ActivityRowFields } from '@/shared/lib/conversationActivity';

import { ActivityGroupSummary, ConversationActivityGlyph, GroupActivitySummary, NeedsYouButton } from '.';

const kinds: readonly (readonly [ActivityGlyphKind, string, string])[] = [
  ['running', 'Running', 'Weekly report'],
  ['needs_you', 'Needs your input', 'Access to the billing data'],
  ['unread', 'Finished, unread', 'Notes from the review'],
  ['done', 'Finished', 'Translation of the guide'],
];

const meta = {
  title: 'shared/ui/ConversationActivity',
  component: ConversationActivityGlyph,
  parameters: { a11y: { test: 'error' } },
  args: { kind: 'running' },
} satisfies Meta<typeof ConversationActivityGlyph>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The four signs of a chat in the list. The name of a sign is for a screen reader and the hover. */
export const AllKinds: Story = {
  render: () => (
    <Box sx={{ display: 'grid', gap: 1, maxWidth: '18rem' }}>
      {kinds.map(([kind, , title]) => (
        <Box key={kind} sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
          <Typography variant="bodyMedium">{title}</Typography>
          <ConversationActivityGlyph kind={kind} />
        </Box>
      ))}
    </Box>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    for (const [kind, name] of kinds) {
      const glyph = canvas.getByTitle(name);
      await expect(glyph).toHaveAttribute('data-kind', kind);
      await expect(glyph).toHaveTextContent(name);
      await expect(glyph.querySelector('svg')).toBeVisible();
    }
  },
};

/** A person who asks for less motion sees the same ring, still. */
export const ReducedMotion: Story = {
  beforeEach: () => {
    const original = window.matchMedia;
    window.matchMedia = (query) =>
      query.includes('prefers-reduced-motion')
        ? Object.defineProperty(original.call(window, query), 'matches', { value: true })
        : original.call(window, query);
    return () => {
      window.matchMedia = original;
    };
  },
  play: async ({ canvasElement }) => {
    const glyph = within(canvasElement).getByTitle('Running');
    await expect(glyph).toHaveAttribute('data-motion', 'static');
    const ring = glyph.querySelector('svg');
    if (ring === null) throw new Error('the sign has no picture');
    await expect(getComputedStyle(ring).animationName).toBe('none');
  },
};

/** The end of a group header: the chats that wait for the person, then all of them. */
export const GroupSummary: Story = {
  render: () => <ActivityGroupSummary count={12} needsYou={2} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('2 needs you')).toBeVisible();
    await expect(canvas.getByText('12')).toBeVisible();
  },
};

export const GroupWithNobodyWaiting: Story = {
  render: () => <ActivityGroupSummary count={12} needsYou={0} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('12')).toBeVisible();
    await expect(canvas.queryByTestId('activity-needs-you')).not.toBeInTheDocument();
  },
};

const rows: readonly ActivityRowFields[] = [
  { id: '00000001-0000-4000-8001-000000000000', activity: { state: 'needs_you' }, lastActivityAt: '2026-12-21T09:00:00Z' },
  { id: '00000002-0000-4000-8001-000000000000', activity: { state: 'running' }, lastActivityAt: '2026-12-21T09:05:00Z' },
  { id: '00000003-0000-4000-8001-000000000000', activity: { state: 'idle' }, lastActivityAt: '2026-12-20T15:00:00Z' },
];

/** The same line, counted from the chats of the group. */
export const GroupCountedFromItsChats: Story = {
  render: () => <GroupActivitySummary rows={rows} count={rows.length} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('1 needs you')).toBeVisible();
    await expect(canvas.getByText('3')).toBeVisible();
  },
};

function NeedsYouFilter() {
  const [pressed, setPressed] = useState(false);
  return (
    <NeedsYouButton
      count={2}
      pressed={pressed}
      onClick={() => {
        setPressed((value) => !value);
      }}
    />
  );
}

/** The same text as a filter: it shows only the chats that wait, and is underlined while it is on. */
export const NeedsYouFilterByKeyboard: Story = {
  render: () => <NeedsYouFilter />,
  play: async ({ canvasElement }) => {
    const filter = within(canvasElement).getByRole('button', { name: '2 needs you' });
    await expect(filter).toHaveAttribute('aria-pressed', 'false');
    await userEvent.tab();
    await expect(filter).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(filter).toHaveAttribute('aria-pressed', 'true');
    await expect(getComputedStyle(filter).textDecorationLine).toBe('underline');
  },
};
