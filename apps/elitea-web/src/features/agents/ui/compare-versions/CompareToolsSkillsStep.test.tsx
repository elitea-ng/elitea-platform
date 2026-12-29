import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { AgentCompareData } from '../../lib/compareVersions';
import { renderWithProviders } from '../../__tests__/testUtils';

import { CompareToolsSkillsStep } from './CompareVersionsSteps';

const JIRA = { id: '00000004-0000-4000-8001-000000000000', name: 'jira', entityType: 'toolkit' } as const;

function version(keepReady: boolean, modules: readonly string[] = []): AgentCompareData {
  return {
    instructions: '',
    welcomeMessage: '',
    conversationStarters: [],
    tools: [{ ...JIRA, keepReady }],
    keepReadyModules: modules,
  };
}

function renderStep(left: AgentCompareData, right: AgentCompareData) {
  return renderWithProviders(<CompareToolsSkillsStep leftVersionName="v1" rightVersionName="v2" left={left} right={right} />);
}

// ADR-0073, story 4812: two versions that attach the same toolkit differ when one keeps it ready.
describe('compare of the tools of two versions and Keep ready', () => {
  it('says there is no difference when both versions keep the same ready', () => {
    renderStep(version(true, ['planner']), version(true, ['planner']));
    expect(screen.getByText('No differences in this section.')).toBeInTheDocument();
  });

  it('shows a toolkit kept ready on one side only as a difference', () => {
    renderStep(version(false), version(true));
    expect(screen.queryByText('No differences in this section.')).not.toBeInTheDocument();
    expect(screen.getAllByText('Kept ready')).toHaveLength(1);
  });

  it('shows a different set of modules kept ready as a difference', () => {
    renderStep(version(false, ['planner']), version(false, []));
    expect(screen.queryByText('No differences in this section.')).not.toBeInTheDocument();
    expect(screen.getByText(/Modules kept ready: planner/)).toBeInTheDocument();
  });
});
