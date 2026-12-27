/**
 * The memory of an agent takes its spacing from the scale (ADR-0062 stage
 * 4): the Memory tab with its toolbar, filters, rows and pager, its edit and
 * history dialogs, and the chip under an answer in the chat.
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { memoryEntry } from '../__tests__/fixtures';
import { renderWithMemoryProviders } from '../__tests__/testUtils';
import { MEMORY_PAGE_SIZE } from '../lib/memoryFilters';
import { MemoryPanel } from './MemoryPanel';
import { RememberedChips } from './RememberedChips';

const BASE = '/api/v2';
const LIST = `${BASE}/elitea_core/agent_memory/prompt_lib/:projectId/:applicationId`;
const PROJECT = '00000001-0000-4000-8001-000000000000';
const AGENT = '00000041-0000-4000-8001-000000000000';
const ENTRY_ID = '00000007-0000-4000-8001-000000000000';

const parentOf = (element: HTMLElement): HTMLElement => element.parentElement as HTMLElement;
/** The text field around its input: the input stands in its frame, the frame in the field. */
const fieldOf = (input: HTMLElement): HTMLElement => parentOf(parentOf(input));
const gapOf = (element: HTMLElement): string => getComputedStyle(element).gap;

async function renderPanel(): Promise<HTMLElement> {
  renderWithMemoryProviders(<MemoryPanel projectId={PROJECT} applicationId={AGENT} />);
  return screen.findByTestId(`agent-memory-row-${ENTRY_ID}`);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/social/author`, () =>
      HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'Ann' }),
    ),
    http.get(LIST, () =>
      HttpResponse.json({
        rows: [memoryEntry()],
        total: MEMORY_PAGE_SIZE + 1,
        people: [],
        can_manage: true,
        can_delete: true,
        can_approve: true,
        opted_out: false,
      }),
    ),
    http.get(`${LIST}/:entryId`, () =>
      HttpResponse.json({
        ...memoryEntry(),
        history: [
          {
            version: 1,
            kind: 'preference',
            status: 'active',
            pinned: false,
            content: 'Prefers short answers',
            written_by_kind: 'agent',
            written_by_user_id: null,
            created_at: '2026-11-01T10:00:00Z',
          },
        ],
      }),
    ),
  );
});
afterEach(() => resetGeneratedClient());

describe('the Memory tab', () => {
  it('has two steps between its parts and a step and a half in the toolbar and the filters', async () => {
    await renderPanel();
    expect(gapOf(screen.getByTestId('agent-memory-panel'))).toBe(spacingStep(2));
    expect(gapOf(screen.getByTestId('agent-memory-filters'))).toBe(spacingStep(1.5));
    const buttons = parentOf(screen.getByTestId('agent-memory-export'));
    expect(gapOf(buttons)).toBe(spacingStep(1));
    expect(gapOf(parentOf(buttons))).toBe(spacingStep(1.5));
  });

  it('has one step between the parts of the pager', async () => {
    await renderPanel();
    expect(gapOf(parentOf(screen.getByRole('button', { name: 'Next' })))).toBe(spacingStep(1));
  });

  it('gives a row a step and a half above and below, none beside, and half a step between its lines', async () => {
    const row = await renderPanel();
    expect(gapOf(row)).toBe(spacingStep(2));
    expect(rulesOf(row)).toContain(`padding: ${spacingStep(1.5)} 0px`);
    const content = screen.getByTestId(`agent-memory-content-${ENTRY_ID}`);
    expect(gapOf(parentOf(content))).toBe(spacingStep(0.5));
    expect(gapOf(content.nextElementSibling as HTMLElement)).toBe(spacingStep(0.5));
  });

  it('has two steps between the fields of the edit dialog', async () => {
    await renderPanel();
    await userEvent.click(screen.getByTestId(`agent-memory-edit-${ENTRY_ID}`));
    const field = fieldOf(await screen.findByTestId('agent-memory-edit-content'));
    expect(gapOf(parentOf(field))).toBe(spacingStep(2));
  });

  it('has a step and a half between the versions of the history and one step above their line', async () => {
    await renderPanel();
    await userEvent.click(screen.getByTestId(`agent-memory-history-${ENTRY_ID}`));
    const version = await screen.findByTestId('agent-memory-history-version-1');
    expect(getComputedStyle(version).paddingBottom).toBe(spacingStep(1));
    expect(gapOf(parentOf(version))).toBe(spacingStep(1.5));
  });
});

describe('the chip of a remembered note', () => {
  it('has one step above, below and between its parts, and a step and a half beside and after it', () => {
    const call = {
      id: 'call-1',
      name: 'remember',
      status: 'complete',
      toolInputs: { kind: 'preference', content: 'Prefers short answers' },
      toolOutputs: JSON.stringify({ status: 'active', entry_id: ENTRY_ID, note: '' }),
    };
    renderWithMemoryProviders(
      <RememberedChips
        toolActions={[call]}
        projectId={PROJECT}
        applicationId={AGENT}
        agentName="Mira"
        useStepBody={() => undefined}
      />,
    );
    const chip = getComputedStyle(screen.getByTestId(`agent-memory-chip-${ENTRY_ID}`));
    expect(chip.gap).toBe(spacingStep(1));
    expect([chip.paddingTop, chip.paddingBottom]).toEqual([spacingStep(1), spacingStep(1)]);
    expect([chip.paddingLeft, chip.paddingRight]).toEqual([spacingStep(1.5), spacingStep(1.5)]);
    expect(chip.marginBottom).toBe(spacingStep(1.5));
  });
});
