/**
 * The ask panel.
 *
 * THREE OF ITS FOUR GUARANTEES ARE ABOUT A WAIT THE USER CANNOT SEE INTO, and
 * each fails as a screen that looks fine:
 *
 *  - while a question runs the composer must be UNUSABLE and the Stop control
 *    present. A panel that accepted a second question would interleave two
 *    runs' progress in one transcript.
 *  - the progress lines are the only evidence the agent is working; a panel
 *    that dropped them shows a spinner for as long as the agent takes.
 *  - a CITATION must be clickable. An answer the reader cannot check against
 *    the graph it came from is an answer they have to trust, and the click is
 *    the whole difference.
 *
 * The answer is MARKDOWN from a model and the question is the user's text,
 * in two blocks: until #3969 both were inline spans and ran together, and the
 * answer's headings, lists and code fences showed as raw `#`, `*` and
 * backticks.
 *
 * The fourth is the Clear control, which exists because the controller's
 * `clear()` had no caller — the dead-affordance shape this repository keeps
 * finding. It must appear only once there is something to clear.
 */
import { useState } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';
import type { AskTurn } from '../model/useInventoryAsk';
import { InventoryAskPanel } from './InventoryAskPanel';

const TURN: AskTurn = {
  question: 'What places orders?',
  answer: 'CheckoutService places orders.',
  citations: [
    { kind: 'entity', name: 'CheckoutService' },
    { kind: 'file', source: 'code', path: 'src/checkout/service.py' },
  ],
};

const MARKDOWN_ANSWER = [
  '## Order flow',
  '',
  '- **CheckoutService** places the order',
  '- `place_order` builds it',
  '',
  '```python',
  'def place_order(cart):',
  '    return Order(cart)',
  '```',
  '',
  'Raw <b>html</b> stays text.',
].join('\n');

function props(overrides: Partial<Parameters<typeof InventoryAskPanel>[0]> = {}) {
  return {
    turns: [],
    pendingQuestion: null,
    progress: { steps: [] },
    error: null,
    onAsk: vi.fn(),
    onStop: vi.fn(),
    onClear: vi.fn(),
    resolveEntity: vi.fn().mockResolvedValue(null),
    onOpenEntity: vi.fn(),
    ...overrides,
  } as Parameters<typeof InventoryAskPanel>[0];
}

describe('InventoryAskPanel', () => {
  it('invites a question, and offers nothing to clear yet', () => {
    renderWithProviders(<InventoryAskPanel {...props()} />);
    expect(screen.getByTestId('inventory-ask-empty')).toBeVisible();
    // The Clear control would clear nothing. An affordance that does nothing
    // is worse than none: it reads as a broken button.
    expect(screen.queryByTestId('inventory-ask-clear')).toBeNull();
  });

  it('sends a typed question once and empties the composer', async () => {
    const onAsk = vi.fn();
    renderWithProviders(<InventoryAskPanel {...props({ onAsk })} />);

    const input = screen.getByTestId('inventory-ask-input');
    await userEvent.type(input, 'What places orders?');
    await userEvent.click(screen.getByTestId('inventory-ask-send'));

    expect(onAsk).toHaveBeenCalledExactlyOnceWith('What places orders?');
    expect(input).toHaveValue('');
  });

  it('refuses an empty question rather than asking one', async () => {
    const onAsk = vi.fn();
    renderWithProviders(<InventoryAskPanel {...props({ onAsk })} />);
    await userEvent.type(screen.getByTestId('inventory-ask-input'), '   ');
    await userEvent.click(screen.getByTestId('inventory-ask-send'));
    expect(onAsk).not.toHaveBeenCalled();
  });

  it('shows what the agent is doing, and offers Stop instead of Ask', async () => {
    const onStop = vi.fn();
    renderWithProviders(
      <InventoryAskPanel
        {...props({
          pendingQuestion: 'What places orders?',
          progress: { steps: ['Planning the investigation', 'Reading the graph'] },
          onStop,
        })}
      />,
    );

    const steps = screen.getByTestId('inventory-ask-steps');
    expect(steps).toHaveTextContent('Planning the investigation');
    expect(steps).toHaveTextContent('Reading the graph');
    expect(screen.getByTestId('inventory-ask-input')).toBeDisabled();
    expect(screen.queryByTestId('inventory-ask-send')).toBeNull();

    await userEvent.click(screen.getByTestId('inventory-ask-stop'));
    expect(onStop).toHaveBeenCalledTimes(1);
  });

  it('renders the answer as it is written as Markdown, safe on a half-written fence (issue 3975)', () => {
    const partial = ['**CheckoutService** places orders:', '', '```python', 'def place_order(ca'].join('\n');
    const { unmount } = renderWithProviders(
      <InventoryAskPanel {...props({ pendingQuestion: 'What places orders?', progress: { steps: ['Searching'], answer: partial } })} />,
    );
    const streaming = screen.getByTestId('inventory-ask-streaming');
    expect(within(streaming).getByText('CheckoutService').tagName).toBe('STRONG');
    expect(streaming).toHaveTextContent('def place_order(ca');
    expect(screen.getByTestId('inventory-ask-steps')).toHaveTextContent('Searching');
    // Nothing written yet: no empty answer block.
    unmount();
    renderWithProviders(<InventoryAskPanel {...props({ pendingQuestion: 'What places orders?', progress: { steps: [], answer: '' } })} />);
    expect(screen.queryByTestId('inventory-ask-streaming')).toBeNull();
  });

  it('says the graph is being read when the agent has not spoken yet', () => {
    renderWithProviders(<InventoryAskPanel {...props({ pendingQuestion: 'anything', progress: { steps: [] } })} />);
    expect(screen.getByTestId('inventory-ask-steps')).toHaveTextContent(/Reading the graph/);
  });

  it('renders the question and the answer as two separate blocks', () => {
    renderWithProviders(<InventoryAskPanel {...props({ turns: [TURN] })} />);

    const question = screen.getByTestId('inventory-ask-question');
    const answer = screen.getByTestId('inventory-ask-answer');
    expect(question).toHaveTextContent('What places orders?');
    expect(answer).toHaveTextContent('CheckoutService places orders.');
    // Neither contains the other, and neither is an inline span: the defect was
    // two Typography spans that ran into one line.
    expect(question.contains(answer) || answer.contains(question)).toBe(false);
    for (const block of [question, answer]) {
      expect(block.tagName).not.toBe('SPAN');
      expect(getComputedStyle(block).display).not.toBe('inline');
    }
    const questionText = within(question).getByText('What places orders?');
    expect(questionText.tagName).not.toBe('SPAN');
  });

  it('renders the answer as Markdown, with literal HTML kept out', () => {
    renderWithProviders(
      <InventoryAskPanel {...props({ turns: [{ ...TURN, answer: MARKDOWN_ANSWER }] })} />,
    );
    const answer = screen.getByTestId('inventory-ask-answer');
    expect(within(answer).getByRole('heading', { name: 'Order flow' })).toBeVisible();
    expect(within(answer).getAllByRole('listitem')).toHaveLength(2);
    expect(answer.querySelector('strong')?.textContent).toBe('CheckoutService');
    expect(answer.querySelector('pre code')?.textContent).toBe('def place_order(cart):\n    return Order(cart)');
    // A model's answer is not trusted markup.
    expect(answer.querySelector('b')).toBeNull();
    expect(answer).not.toHaveTextContent('## Order flow');
  });

  it('copies a code block, exactly, from a keyboard-reachable button', async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    renderWithProviders(
      <InventoryAskPanel {...props({ turns: [{ ...TURN, answer: MARKDOWN_ANSWER }] })} />,
    );

    const copy = within(screen.getByTestId('inventory-ask-answer')).getByRole('button', { name: 'Copy code' });
    copy.focus();
    expect(copy).toHaveFocus();
    await user.keyboard('{Enter}');

    expect(writeText).toHaveBeenCalledExactlyOnceWith('def place_order(cart):\n    return Order(cart)');
    await waitFor(() => {
      expect(copy).toHaveAccessibleName('Copied');
    });
  });

  it('renders an entity chip that opens the entity by its id, and a file chip that does not', async () => {
    const onOpenEntity = vi.fn();
    const resolveEntity = vi.fn().mockResolvedValue('code:checkout-service');
    renderWithProviders(<InventoryAskPanel {...props({ turns: [TURN], resolveEntity, onOpenEntity })} />);

    const chips = screen.getAllByTestId('inventory-ask-citation');
    expect(chips).toHaveLength(2);
    const [entity, file] = chips;
    expect(entity).toHaveAttribute('data-entity-name', 'CheckoutService');
    expect(entity).toHaveTextContent('CheckoutService');
    expect(file).toHaveAttribute('data-citation-kind', 'file');
    expect(file).toHaveTextContent('code › src/checkout/service.py');
    expect(file).not.toHaveAttribute('role', 'button');
    // Focusable, so a keyboard user can reach the full-path tooltip.
    expect(file).toHaveAttribute('tabindex', '0');

    await userEvent.click(entity as HTMLElement);
    expect(resolveEntity).toHaveBeenCalledExactlyOnceWith('CheckoutService');
    await waitFor(() => {
      expect(onOpenEntity).toHaveBeenCalledExactlyOnceWith('code:checkout-service');
    });
    await userEvent.click(file as HTMLElement);
    expect(onOpenEntity).toHaveBeenCalledTimes(1);
  });

  it('marks a cited name the graph does not hold, instead of opening it', async () => {
    const onOpenEntity = vi.fn();
    const resolveEntity = vi.fn().mockResolvedValue(null);
    renderWithProviders(
      <InventoryAskPanel
        {...props({
          turns: [{ ...TURN, citations: [{ kind: 'entity', name: 'npm install' }] }],
          resolveEntity,
          onOpenEntity,
        })}
      />,
    );
    await userEvent.click(screen.getByTestId('inventory-ask-citation'));
    await waitFor(() => {
      expect(screen.getByTestId('inventory-ask-citation')).toHaveAttribute('data-citation-state', 'missing');
    });
    expect(screen.getByTestId('inventory-ask-citation')).toHaveClass('Mui-disabled');
    expect(onOpenEntity).not.toHaveBeenCalled();
  });

  it('omits the citation row for an answer that named nothing', () => {
    renderWithProviders(
      <InventoryAskPanel {...props({ turns: [{ ...TURN, citations: [] }] })} />,
    );
    expect(screen.queryByTestId('inventory-ask-citations')).toBeNull();
  });

  it('offers Clear once there is a transcript, and reports the press', async () => {
    const onClear = vi.fn();
    renderWithProviders(<InventoryAskPanel {...props({ turns: [TURN], onClear })} />);
    await userEvent.click(screen.getByTestId('inventory-ask-clear'));
    expect(onClear).toHaveBeenCalledTimes(1);
  });

  it('reports a refusal instead of an empty answer', () => {
    renderWithProviders(<InventoryAskPanel {...props({ error: 'No graph is loaded.' })} />);
    expect(screen.getByText('No graph is loaded.')).toBeVisible();
  });

  it('shows a resumed failed turn as an error, and disables Clear while a question runs', () => {
    renderWithProviders(
      <InventoryAskPanel
        {...props({
          turns: [{ question: 'Who refunds?', answer: 'The model refused.', citations: [], failed: true }],
          pendingQuestion: 'And approvals?',
        })}
      />,
    );
    expect(screen.getByText('The model refused.')).toBeVisible();
    expect(screen.queryByTestId('inventory-ask-answer')).toBeNull();
    expect(screen.getByTestId('inventory-ask-clear')).toBeDisabled();
  });
  it('shows the sessions menu before there is a transcript, still without Clear', () => {
    renderWithProviders(
      <InventoryAskPanel {...props({ sessions: <span data-testid="sessions-slot">Earlier</span> })} />,
    );
    expect(screen.getByTestId('sessions-slot')).toBeVisible();
    expect(screen.queryByTestId('inventory-ask-clear')).toBeNull();
  });

  it('shows the model picker the page composed (issue 3971)', () => {
    renderWithProviders(
      <InventoryAskPanel {...props({ modelPicker: <button type="button">Default (gpt-4.1)</button> })} />,
    );
    expect(within(screen.getByTestId('inventory-ask-model')).getByRole('button')).toHaveTextContent(
      'Default (gpt-4.1)',
    );
  });

  it('puts an "Ask about this" question in the composer, once per request', async () => {
    const user = userEvent.setup();
    /** A parent that re-renders with an equal request, then asks again. */
    function Host() {
      const [prefill, setPrefill] = useState({ text: 'What is CheckoutService?', nonce: 1 });
      return (
        <>
          <button type="button" onClick={() => { setPrefill({ ...prefill }); }}>same</button>
          <button type="button" onClick={() => { setPrefill({ text: 'What is placeOrder?', nonce: 2 }); }}>next</button>
          <InventoryAskPanel {...props({ prefill })} />
        </>
      );
    }
    renderWithProviders(<Host />);
    const input = screen.getByTestId('inventory-ask-input');
    expect(input).toHaveValue('What is CheckoutService?');
    await user.clear(input);
    await user.click(screen.getByRole('button', { name: 'same' }));
    expect(input).toHaveValue('');
    await user.click(screen.getByRole('button', { name: 'next' }));
    expect(input).toHaveValue('What is placeOrder?');
  });
});
