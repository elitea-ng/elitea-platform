/**
 * The pipeline editor takes its spacing from the scale and its colours from
 * the theme roles (ADR-0062 stage 4). One place of each role is here, one
 * spacing, and each text or icon that got a colour with more contrast.
 */
import type { ReactElement, ReactNode } from 'react';

import Box from '@mui/material/Box';
import { fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ReactFlow, ReactFlowProvider } from '@xyflow/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { buildFlowEditorContextValue, renderWithRouterAndProject } from '../__tests__/testUtils';
import { FlowEditorContext, NodeCardContext } from '../lib/flow-editor/flowEditorContext';
import type { YamlPipelineDocument } from '../lib/flow-editor/helpers/pipelineFlow.types';
import { AIPromptInput } from './AIPromptInput';
import { contentBackgroundSx } from './aiAssistantModal.styles';
import { CanvasControlButton } from './canvas-controls/CanvasControlButton';
import { NodeCardView } from './node-card-v2';
import { NodeCardV2StatusIcon } from './node-card-v2/NodeCardV2StatusIcon';
import { NodeYamlView } from './node-config-drawer/NodeYamlView';
import { NodeCardHeader } from './nodes/BaseNode/NodeCardHeader';
import { CustomHandle } from './nodes/CustomHandle';
import { CustomNodeInput } from './settings/CustomNodeInput';
import { NodeAdmissionIssues } from './settings/NodeAdmissionIssues';
import { TriggerTypeSelector } from './settings/TriggerTypeSelector';
import { RunStateDialog } from './state/RunStateDialog';
import { StateVariableIconButton } from './state/StateVariableIconButton';
import { StateVariableItem } from './state/StateVariableItem';
import { StateVariableTextField } from './state/StateVariableTextField';

installCodeMirrorTestPolyfills();

const PROJECT = '00000001-0000-4000-8001-000000000000';
const VERSION = '00000007-0000-4000-8001-000000000000';
const role = (name: string): string => `var(--el-palette-role-${name})`;
/** The rules of one state (`:hover`), or without a state the rules at rest. */
function ruleOf(element: Element | null | undefined, state = ''): string {
  const rules = rulesOf(element as Element).split('}');
  return rules.filter((rule) => (state === '' ? !/:(hover|focus|disabled)/.test(rule) : rule.includes(state))).join('}');
}
/** The declaration `color` itself, not `border-color` or `background-color`. */
const colour = (name: string): RegExp => new RegExp(`(^|[\\s{;])color: var\\(--el-palette-role-${name}\\)`);

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  };
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

function inEditor(yamlJsonObject: YamlPipelineDocument, ui: ReactElement): ReactElement {
  return <FlowEditorContext.Provider value={buildFlowEditorContextValue({ yamlJsonObject })}>{ui}</FlowEditorContext.Provider>;
}

describe('the colours of the canvas', () => {
  it('an active canvas control is in the readable primary', () => {
    renderWithTheme(<CanvasControlButton title="Fit view" icon={<svg />} onClick={vi.fn()} isActive testId="control" />);
    // The variant of the button has a colour too: read the one that wins. jsdom can write the name in small letters.
    expect(getComputedStyle(screen.getByTestId('control')).color).toMatch(/^var\(--el-palette-role-primaryText\)$/i);
  });

  it('a canvas control under the pointer is in the readable primary', () => {
    renderWithTheme(<CanvasControlButton title="Fit view" icon={<svg />} onClick={vi.fn()} testId="control" />);
    expect(ruleOf(screen.getByTestId('control'), ':hover')).toMatch(colour('primaryText'));
  });

  it('the plus of a source handle under the pointer is in the readable primary', () => {
    const Node = (): ReactNode => (
      <NodeCardContext.Provider value={{ isExpanded: true }}>
        <CustomHandle type="source" />
      </NodeCardContext.Provider>
    );
    const { container } = renderWithTheme(
      <ReactFlowProvider>
        <ReactFlow nodes={[{ id: 'n', type: 'testNode', position: { x: 0, y: 0 }, data: {} }]} nodeTypes={{ testNode: Node }} />
      </ReactFlowProvider>,
    );
    expect(ruleOf(container.querySelector('.react-flow__handle svg')?.parentElement, ':hover')).toMatch(colour('primaryText'));
  });

  it('the spinner of a running node is in the readable primary', () => {
    renderWithTheme(<NodeCardV2StatusIcon status="running" />);
    expect(ruleOf(screen.getByRole('progressbar'))).toMatch(colour('primaryText'));
  });

  it('the icon of a failed node is in the readable red', () => {
    renderWithTheme(<NodeCardV2StatusIcon status="error" />);
    expect(ruleOf(screen.getByTestId('pipeline-node-v2-status-error').querySelector('svg'))).toMatch(colour('danger'));
  });

  it('the entry mark of a node is in the readable primary', () => {
    const props = { name: 'Tool 1', id: 'Tool 1', type: 'tool', isExpanded: true, yamlJsonObject: { nodes: [{ id: 'Tool 1' }] } };
    const calls = { onExpand: vi.fn(), setYamlJsonObject: vi.fn(), setFlowNodes: vi.fn(), setFlowEdges: vi.fn() };
    const { container } = renderWithTheme(<NodeCardHeader {...props} {...calls} isEntrypoint />);
    expect(ruleOf(container.querySelector('svg')?.parentElement)).toMatch(colour('primaryText'));
  });

  it('the border of a node that is not configured is in the warning role', () => {
    const { container } = renderWithTheme(<NodeCardView id="n" type="llm" name="LLM 1" issues={['Pick a model']} />);
    expect(rulesOf(container.querySelector('[data-testid="pipeline-node-v2-card-n"]') as Element)).toContain(`solid ${role('warning')}`);
  });
});

describe('the settings of a node', () => {
  it('the error of a node in YAML is in the readable red', () => {
    renderWithTheme(<NodeYamlView code="id: a" onChangeCode={vi.fn()} error="Not valid YAML" />);
    expect(ruleOf(screen.getByRole('alert'))).toMatch(colour('danger'));
  });

  it('the error of a custom node reads the danger role', async () => {
    const user = userEvent.setup();
    const { container } = renderWithTheme(inEditor({ nodes: [{ id: 'node-1', type: 'custom' }] }, <CustomNodeInput id="node-1" />));
    const content = container.querySelector('.cm-content') as HTMLElement;
    await user.click(content);
    await user.keyboard('{Control>}a{/Control}{Backspace}');
    await user.type(content, 'not json', { skipClick: true });
    fireEvent.blur(content);
    expect(ruleOf(await screen.findByText('Invalid node format'))).toMatch(colour('danger'));
  });

  it('the issues of a node stand half a step apart', () => {
    const undeclared: YamlPipelineDocument = {
      state: { messages: 'list' },
      entry_point: 'L',
      nodes: [{ id: 'L', type: 'llm', input: ['messages'], output: ['summary'], transition: 'END' }],
    };
    renderWithTheme(inEditor(undeclared, <NodeAdmissionIssues nodeId="L" />));
    expect(getComputedStyle(screen.getByTestId('node-admission-issues').querySelector('ul') as Element).gap).toBe(spacingStep(0.5));
  });

  it('the action of a schedule under the pointer is in the readable primary', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    setBackendCapabilityForTests('pipelineTriggers', true);
    server.use(
      http.get(`/api/v2/pipeline_schedules/prompt_lib/${PROJECT}/${VERSION}`, () =>
        HttpResponse.json({ configured: true, active: true, cron: '0 9 * * *', timezone: 'UTC' }),
      ),
      http.get(`/api/v2/projects/${PROJECT}/application_versions/${VERSION}/inbound_webhooks`, () => HttpResponse.json({ items: [], truncated: false })),
    );
    renderWithRouterAndProject(<TriggerTypeSelector projectId={PROJECT} versionId={VERSION} />, PROJECT);
    const row = await screen.findByTestId('pipeline-trigger-row-schedule');
    expect(ruleOf(row.querySelector('button'), ':hover')).toMatch(colour('primaryText'));
  });
});

describe('the state of a pipeline', () => {
  it('the error of a variable name is in the readable red', () => {
    renderWithTheme(<StateVariableItem name="my_var" type="str" defaultValue="" validateName={() => 'Name already exists'} onUpdateName={vi.fn()} />);
    fireEvent.click(screen.getByText('my_var'));
    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'taken' } });
    expect(ruleOf(screen.getByText('Name already exists'))).toMatch(colour('danger'));
  });

  it.each([
    ['with an error at rest', true, '', 'dangerFill'],
    ['under the pointer', false, ':hover', 'border'],
    ['in focus', false, '.Mui-focused', 'primary'],
  ])('the outline of a name field %s reads its role', (_, hasError, state, name) => {
    const { container } = renderWithTheme(<StateVariableTextField value="x" onChange={vi.fn()} error={hasError} />);
    const rules = rulesOf(container.firstElementChild as Element).split('}').filter((rule) => rule.includes('notchedOutline'));
    const own = rules.filter((rule) => (state === '' ? !/:hover|Mui-focused/.test(rule) : rule.includes(state)));
    expect(own.join('}')).toContain(`border-color: ${role(name)}`);
  });

  it('an active icon button has the border of the pressed primary', () => {
    renderWithTheme(<StateVariableIconButton tooltip="Type" isActive><span>icon</span></StateVariableIconButton>);
    expect(ruleOf(screen.getByRole('button'))).toContain(`solid ${role('primaryPressed')}`);
  });

  it('the name of a value in the run details reads the text role', () => {
    const timeline = [{ id: 'start', status: 'Completed', created_at: '2024-01-01T00:00:00.000Z', state: { counter: 0 } }];
    const calls = { onClose: vi.fn(), onStop: vi.fn(), onDelete: vi.fn() };
    renderWithTheme(<RunStateDialog data={{ status: 'Completed', label: 'Run #1', timeline }} state={{ counter: { type: 'number' } }} open {...calls} />);
    expect(ruleOf(screen.getByText('counter'))).toMatch(colour('text'));
  });
});

describe('the AI assistant of a pipeline', () => {
  it('the prompt reads the muted text role', () => {
    renderWithTheme(<AIPromptInput />);
    const field = screen.getByRole('textbox');
    expect(`${ruleOf(field.parentElement)}${ruleOf(field)}`).toMatch(colour('textMuted'));
  });

  it('the window with one view stands on the page role', () => {
    renderWithTheme(<Box data-testid="window" sx={contentBackgroundSx(false)} />);
    expect(ruleOf(screen.getByTestId('window'))).toContain(`background: ${role('bg')}`);
  });
});
