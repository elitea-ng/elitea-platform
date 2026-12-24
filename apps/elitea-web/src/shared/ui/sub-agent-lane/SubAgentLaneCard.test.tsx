import type { ComponentProps } from 'react';

import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';

import { SubAgentLaneCard } from '.';

type Lane = ComponentProps<typeof SubAgentLaneCard>['lane'];

const running: Lane = {
  agentId: 'child-1',
  ordinal: 1,
  displayName: 'Researcher',
  label: 'Find the owners',
  status: 'running',
  steps: 3,
  inputTokens: 1200,
  outputTokens: 340,
};

describe('SubAgentLaneCard', () => {
  it.each(['answer', 'transcript'] as const)('names the spinner of a running lane in the %s variant', (variant) => {
    renderWithTheme(<SubAgentLaneCard lane={running} variant={variant}>step</SubAgentLaneCard>);
    expect(screen.getByRole('progressbar', { name: 'Sub-agent is running' })).toBeInTheDocument();
  });

  it('has no spinner once the lane has settled', () => {
    renderWithTheme(<SubAgentLaneCard lane={{ ...running, status: 'completed' }} variant="answer">step</SubAgentLaneCard>);
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument();
  });
});
