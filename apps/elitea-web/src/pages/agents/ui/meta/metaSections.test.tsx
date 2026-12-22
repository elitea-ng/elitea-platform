// The Memory, Heartbeat and Workforce settings sections (issue 3137) on the shared
// FormSection: each is a region named by its h3 heading, with its description,
// its field groups named by their legends, and fields that still write the block.
import { useMemo, useState, type ComponentType, type ReactNode } from 'react';

import { describe, expect, it } from 'vitest';

import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { metaBlockProblems, readMetaBlocks, type MetaBlocks } from '../../lib/agentMetaBlocks';
import type { EditApplicationVersionFields } from '../../lib/useEditApplicationVersionFields';
import { HeartbeatScheduleSection } from './HeartbeatScheduleSection';
import type { MetaSectionProps } from './metaControls';
import { MemorySettingsSection } from './MemorySettingsSection';
import { WorkforceControlsSection } from './WorkforceControlsSection';

function Harness({ Section }: { readonly Section: ComponentType<MetaSectionProps> }): ReactNode {
  const [blocks, setBlocks] = useState<MetaBlocks>(readMetaBlocks(undefined));
  const metaProblems = useMemo(() => metaBlockProblems(blocks, {}), [blocks]);
  const versionFields = {
    fields: { metaBlocks: blocks } as unknown as EditApplicationVersionFields,
    setMetaBlock: (key: keyof MetaBlocks, block: MetaBlocks[keyof MetaBlocks]) => setBlocks((prev) => ({ ...prev, [key]: block })),
    metaProblems,
  };
  return (
    <>
      <Section versionFields={versionFields} />
      <output data-testid="blocks">{JSON.stringify(blocks)}</output>
    </>
  );
}

describe('agent settings sections', () => {
  it.each([
    ['Memory settings', MemorySettingsSection, 'agent-meta-memory', /Without settings the agent has no memory/],
    ['Heartbeat schedule', HeartbeatScheduleSection, 'agent-meta-heartbeat', /the heartbeat reads the published release/],
    ['Capabilities and tool envelope', WorkforceControlsSection, 'agent-meta-workforce', /^Saved with the version\.$/],
  ] as const)('%s is a region named by its h3 heading, with its description', (title, Section, testId, description) => {
    renderWithQueryAndTheme(<Harness Section={Section} />);
    const region = screen.getByRole('region', { name: title });
    expect(region).toBe(screen.getByTestId(testId));
    expect(within(region).getByRole('heading', { name: title, level: 3 })).toBeInTheDocument();
    expect(region).toHaveAccessibleDescription(description);
  });

  it('names the three heartbeat field groups by their legends', () => {
    renderWithQueryAndTheme(<Harness Section={HeartbeatScheduleSection} />);
    const region = screen.getByRole('region', { name: 'Heartbeat schedule' });
    expect(within(region).getByRole('group', { name: 'Quiet hours' })).toBeInTheDocument();
    expect(within(region).getByRole('group', { name: 'A wake reads' })).toBeInTheDocument();
    expect(within(region).getByRole('group', { name: 'Daily limits' })).toBeInTheDocument();
    // The section's own heading is the only one: «Daily limits» is a group like the other two, not a heading as well.
    expect(within(region).getAllByRole('heading')).toHaveLength(1);
  });

  it('a field inside the section still writes its block', async () => {
    renderWithQueryAndTheme(<Harness Section={MemorySettingsSection} />);
    await userEvent.type(screen.getByTestId('agent-meta-memory-max-entries'), '12');
    expect(screen.getByTestId('blocks')).toHaveTextContent('"max_entries":12');
  });
});
