import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen } from '@testing-library/react-native';
import * as Clipboard from 'expo-clipboard';
import type { ReactNode } from 'react';

import { queryKeys } from '@/api/queries/keys';
import { isPersistedStep, type PersistedToolStep } from '@/api/queries/messageTraces';
import { ToolActivity, formatDuration, groupByAgent, toolLabel, toolsSummary } from '@/features/chat/ToolCalls';
import { ToolDetailSheet } from '@/features/chat/ToolDetailSheet';
import { resetPolicy, setPolicy, STRICT_DEFAULTS } from '@/security/policy';
import { selectableTexts } from '@/test/selectable';
import type { ToolStep } from '@/features/chat/toolActivity';
import { gid } from '@/test/ids';

jest.mock('expo-clipboard', () => ({ setStringAsync: jest.fn(async () => true) }));

function step(id: string, extra: Partial<ToolStep> = {}): ToolStep {
  return {
    id,
    name: 'list_issues',
    displayName: 'GitHub',
    toolkit: 'github',
    parentAgent: null,
    status: 'done',
    startedAt: 1_000,
    endedAt: 2_500,
    inputs: '{"state":"open"}',
    inputsTruncated: false,
    output: '{"items":2}',
    outputTruncated: false,
    partial: false,
    error: null,
    chunks: null,
    ...extra,
  };
}

describe('tool summaries', () => {
  it('counts the calls and the wall time they covered', () => {
    expect(toolsSummary([step('a')])).toBe('Used 1 tool · 1.5s');
    expect(toolsSummary([step('a'), step('b', { startedAt: 2_000, endedAt: 5_200 })])).toBe('Used 2 tools · 4.2s');
    expect(toolsSummary([step('a', { startedAt: null })])).toBe('Used 1 tool');
    expect(formatDuration(450)).toBe('450ms');
    expect(formatDuration(65_000)).toBe('1m 5s');
  });

  it('groups by the sub-agent that ran the call, in first-seen order', () => {
    const groups = groupByAgent([step('a', { parentAgent: 'r' }), step('b'), step('c', { parentAgent: 'r' })]);
    expect(groups.map((g) => [g.agent, g.steps.map((s) => s.id)])).toEqual([
      ['r', ['a', 'c']],
      [null, ['b']],
    ]);
  });
});

describe('ToolActivity', () => {
  it('is collapsed when settled and opens a chip on tap', async () => {
    const onOpen = jest.fn();
    await render(<ToolActivity steps={[step('a'), step('b', { status: 'error', name: 'read_file', displayName: null, toolkit: null })]} onOpen={onOpen} />);
    expect(screen.queryByLabelText('GitHub · list_issues, done')).toBeNull();
    await fireEvent.press(screen.getByLabelText('Used 2 tools · 1.5s'));
    expect(screen.getByLabelText('GitHub · list_issues, done')).toBeTruthy();
    await fireEvent.press(screen.getByLabelText('read_file, failed'));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: 'b' }));
  });

  it("draws the image of a sub-agent's default avatar key, and the brand mark for an unknown key", async () => {
    const { rerender } = await render(
      <ToolActivity steps={[step('a', { parentAgent: 'Owl · temporary', parentAvatar: 'default:owl' })]} streaming onOpen={jest.fn()} />,
    );
    expect(screen.getByTestId('default-avatar', { includeHiddenElements: true })).toBeTruthy();
    expect(screen.queryByTestId('brand-mark-fallback', { includeHiddenElements: true })).toBeNull();
    await rerender(<ToolActivity steps={[step('a', { parentAgent: 'Owl · temporary', parentAvatar: 'default:dragon' })]} streaming onOpen={jest.fn()} />);
    expect(screen.queryByTestId('default-avatar', { includeHiddenElements: true })).toBeNull();
    expect(screen.getByTestId('brand-mark-fallback', { includeHiddenElements: true })).toBeTruthy();
    await rerender(<ToolActivity steps={[step('a', { parentAgent: 'Owl · temporary' })]} streaming onOpen={jest.fn()} />);
    expect(screen.queryByTestId('brand-mark-fallback', { includeHiddenElements: true })).toBeNull();
  });

  it('is expanded while the answer streams, with the running call labelled', async () => {
    await render(<ToolActivity steps={[step('a', { status: 'running', endedAt: null, parentAgent: 'researcher' })]} streaming onOpen={jest.fn()} />);
    expect(screen.getByLabelText('GitHub · list_issues, running')).toBeTruthy();
    expect(screen.getByText('researcher')).toBeTruthy();
  });

  it('says what a paused call waits for: an approval or an answer', async () => {
    await render(
      <ToolActivity
        steps={[
          step('a', { status: 'waiting', waitingFor: 'approval', endedAt: null }),
          step('b', { status: 'waiting', waitingFor: 'answer', endedAt: null, name: 'ask_user', displayName: null, toolkit: null }),
        ]}
        streaming
        onOpen={jest.fn()}
      />,
    );
    expect(screen.getByLabelText('GitHub · list_issues, waiting for approval')).toBeTruthy();
    expect(screen.getByLabelText('ask_user, waiting for your answer')).toBeTruthy();
  });

  it('renders nothing without calls', async () => {
    await render(<ToolActivity steps={[]} onOpen={jest.fn()} />);
    expect(screen.toJSON()).toBeNull();
  });
});

describe('ToolDetailSheet', () => {
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={queries}>{children}</QueryClientProvider>;

  it('shows the input pretty-printed, the output on its tab, and copies the shown text', async () => {
    await render(<ToolDetailSheet step={step('a')} projectId={gid(7)} onClose={jest.fn()} />, { wrapper });
    expect(screen.getByText('{\n  "state": "open"\n}')).toBeTruthy();
    await fireEvent.press(screen.getByRole('radio', { name: 'Output' }));
    expect(screen.getByText('{\n  "items": 2\n}')).toBeTruthy();
    await fireEvent.press(screen.getByLabelText('Copy output'));
    expect(Clipboard.setStringAsync).toHaveBeenCalledWith('{\n  "items": 2\n}');
  });

  it('reads the input and output of a call that comes from the stored conversation', async () => {
    const stored: PersistedToolStep = { ...step('trace'), inputs: null, output: null, traceId: gid(31), messageGroupId: gid(11) };
    expect(isPersistedStep(stored)).toBe(true);
    expect(isPersistedStep(step('live'))).toBe(false);
    const seeded = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    seeded.setQueryData([...queryKeys.projectRoot(gid(7)), 'trace', gid(31)], { inputs: '{"query":"news"}', inputsTruncated: false, output: 'Three results', outputTruncated: false });
    await render(<ToolDetailSheet step={stored} projectId={gid(7)} onClose={jest.fn()} />, {
      wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={seeded}>{children}</QueryClientProvider>,
    });
    expect(screen.getByText('{\n  "query": "news"\n}')).toBeTruthy();
    await fireEvent.press(screen.getByRole('radio', { name: 'Output' }));
    expect(screen.getByText('Three results')).toBeTruthy();
  });

  it('allow_share_out off: no Copy, and the text is not selectable', async () => {
    setPolicy({ ...STRICT_DEFAULTS, allow_share_out: false }, 'server');
    try {
      await render(<ToolDetailSheet step={step('a')} projectId={gid(7)} onClose={jest.fn()} />, { wrapper });
      expect(screen.getByText('{\n  "state": "open"\n}')).toBeTruthy();
      expect(screen.queryByLabelText('Copy input')).toBeNull();
      expect(selectableTexts(screen.toJSON())).toEqual([]);
    } finally {
      screen.unmount();
      resetPolicy();
    }
  });

  it('says when the output was cut or did not all arrive', async () => {
    await render(<ToolDetailSheet step={step('a', { outputTruncated: true, partial: true })} projectId={gid(7)} onClose={jest.fn()} />, { wrapper });
    await fireEvent.press(screen.getByRole('radio', { name: 'Output' }));
    expect(screen.getByText('Only the first 8 KB is shown.')).toBeTruthy();
    expect(screen.getByText('Part of this output did not arrive.')).toBeTruthy();
  });

  it('opens a failed call on its error', async () => {
    await render(<ToolDetailSheet step={step('a', { status: 'error', error: 'file not found', output: null })} projectId={gid(7)} onClose={jest.fn()} />, {
      wrapper,
    });
    expect(screen.getByText('file not found')).toBeTruthy();
  });
});

describe('toolLabel', () => {
  // `metadata.display_name` is the TOOLKIT's display name in the SDK
  // (elitea_sdk sets it per toolkit: "Skills", "Smart Tools Selection"), as a
  // real openapi call on the 4.2.0 stack shows: toolkit_name "MockTools",
  // display_name "Mock Tools", tool_name "mock_tool_status".
  it('names the tool itself, under its toolkit', () => {
    expect(toolLabel({ name: 'mock_tool_status', displayName: 'Mock Tools', toolkit: 'MockTools' })).toBe('Mock Tools · mock_tool_status');
    expect(toolLabel({ name: 'mock_tool_status', displayName: null, toolkit: 'MockTools' })).toBe('MockTools · mock_tool_status');
    expect(toolLabel({ name: 'read_file', displayName: null, toolkit: null })).toBe('read_file');
    // The web toolkit in words; another toolkit's tool of that name keeps its toolkit.
    expect(toolLabel({ name: 'web_search', displayName: 'Websearch', toolkit: null })).toBe('Web search');
    expect(toolLabel({ name: 'web_fetch', displayName: 'Web search', toolkit: null })).toBe('Read a web page');
    expect(toolLabel({ name: 'web_search', displayName: 'Brave', toolkit: null })).toBe('Brave · Web search');
  });

  // #4019: the selector a parent calls a saved child by is an internal id.
  it('names a saved child agent, not its internal tool name', () => {
    expect(toolLabel({ name: 'elitea_agent_51a94c5a8a50dbba37972889', displayName: 'QA5-Plain', toolkit: null })).toBe('Agent: QA5-Plain');
    expect(toolLabel({ name: 'elitea_agent_79_v_144', displayName: null, toolkit: null })).toBe('Agent: saved agent');
  });
});

// ADR-0050 amendment 3, decision 7: a skill the model loaded from the catalogue says so.
describe('toolLabel — a skill used by the model', () => {
  it('names a catalogue load as used by the model', () => {
    expect(
      toolLabel({ name: 'load_skill', displayName: null, toolkit: null, inputs: '{"skill":"DeployCheck"}', output: '{"loaded_by_model":true,"skill_version_id":107}' }),
    ).toBe('Skill: DeployCheck, used by the model');
  });

  it('keeps the plain label for a skill a person or the agent applied', () => {
    expect(toolLabel({ name: 'load_skill', displayName: null, toolkit: null, inputs: '{"skill":"DeployCheck"}', output: '{"id":"skill:7:version:107"}' })).toBe('load_skill');
  });
});

// #4103: "nothing to load" is an expected answer, so the row says what was not found.
describe('toolLabel — instructions that do not exist', () => {
  const output = '{"status":"not_found","message":"Continue without it."}';
  it('names the skill or the project context that was not found', () => {
    expect(toolLabel({ name: 'load_skill', displayName: null, toolkit: null, inputs: '{"skill":"trip-planning"}', output })).toBe('Skill not found: trip-planning');
    expect(toolLabel({ name: 'read_project_context', displayName: null, toolkit: null, inputs: '{}', output })).toBe('Project context: not configured');
  });
  it('leaves the same status of another tool alone', () => {
    expect(toolLabel({ name: 'read_file', displayName: null, toolkit: null, inputs: '{}', output })).toBe('read_file');
  });
});
