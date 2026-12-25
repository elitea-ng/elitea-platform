/**
 * What one Ask sends beyond the question (#3971): the conversation so far and
 * the model the user chose — and what the panel says when the model is
 * refused.
 *
 * HISTORY. Before this, each question went alone: "and which of them call
 * the gateway?" reached the agent with no "them". The history is the
 * ANSWERED turns, in order, as user/assistant pairs, capped at the engine's
 * ten messages; a failed turn is left out, because its "answer" is an error
 * sentence the agent never said.
 *
 * MODEL. `llm_model` is sent only for a model the user chose. The default is
 * the toolkit's own model, which the engine already uses when the argument is
 * absent; sending its name would pin it, and a toolkit edit would no longer
 * reach the Ask panel.
 *
 * Against the old code every test of `askParams` fails: it sent the question
 * and the output format and nothing else.
 */
import { describe, expect, it } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';

import { ASK_HISTORY_LIMIT, askHistory, askParams, entityIdsField, refusalText, type AskTurn } from './askDocument';

function turn(question: string, answer: string, extra: Partial<AskTurn> = {}): AskTurn {
  return { question, answer, citations: [], ...extra };
}

/** An HTTP refusal as the generated client throws it. */
function refused(status: number, body: unknown): EliteaApiError {
  return new EliteaApiError({ kind: 'http', status, body, url: '/api/v2/inventory/tools/00000007-0000-4000-8001-000000000000/inventory_search/investigate/invoke' });
}

describe('askHistory', () => {
  it('pairs each answered turn as user then assistant, oldest first', () => {
    expect(askHistory([turn('What places orders?', 'CheckoutService.'), turn('Who calls it?', 'The cart.')])).toEqual([
      { role: 'user', content: 'What places orders?' },
      { role: 'assistant', content: 'CheckoutService.' },
      { role: 'user', content: 'Who calls it?' },
      { role: 'assistant', content: 'The cart.' },
    ]);
  });

  it('leaves out a failed turn and a turn with no answer', () => {
    const history = askHistory([
      turn('Broken?', 'The question could not be asked.', { failed: true }),
      turn('Empty?', '   '),
      turn('What places orders?', 'CheckoutService.'),
    ]);
    expect(history.map((entry) => entry.content)).toEqual(['What places orders?', 'CheckoutService.']);
  });

  it('keeps the latest messages within the engine cap', () => {
    const turns = Array.from({ length: 8 }, (_, index) => turn(`q${index}`, `a${index}`));
    const history = askHistory(turns);
    expect(history).toHaveLength(ASK_HISTORY_LIMIT);
    expect(history.at(-1)).toEqual({ role: 'assistant', content: 'a7' });
    expect(history[0]).toEqual({ role: 'user', content: 'q3' });
  });
});

describe('askParams', () => {
  it('sends the question alone on a first question with the toolkit model', () => {
    expect(askParams('What places orders?', [], '')).toEqual({ question: 'What places orders?', output_format: 'json' });
  });

  it('sends the history from the second question on', () => {
    const params = askParams('Who calls it?', [turn('What places orders?', 'CheckoutService.')], '');
    expect(params['history']).toEqual([
      { role: 'user', content: 'What places orders?' },
      { role: 'assistant', content: 'CheckoutService.' },
    ]);
    expect(params).not.toHaveProperty('llm_model');
  });

  it('sends llm_model only for a model the user chose', () => {
    expect(askParams('Q', [], 'gpt-4.1-mini')['llm_model']).toBe('gpt-4.1-mini');
    expect(askParams('Q', [], '')).not.toHaveProperty('llm_model');
  });
});

describe('refusalText', () => {
  it('names the model refusal and what to do about it', () => {
    const reason = refused(400, {
      error: "Model not available: the chosen llm_model is not in this project's model catalogue.",
    });
    expect(refusalText(reason)).toMatch(/not available in this project.*toolkit default/);
  });

  it('shows any other server sentence as it is', () => {
    expect(refusalText(refused(400, { error: 'Question is required.' }))).toBe('Question is required.');
  });

  it('never shows the client diagnostic for a refusal with no sentence', () => {
    expect(refusalText(refused(500, ''))).toBe('The question could not be asked.');
  });
});

describe('entityIdsField', () => {
  it('reads the answer entities without blanks or repeats', () => {
    expect(entityIdsField({ entities: ['code:a', '', 'code:a', 7, 'code:b'] })).toEqual({ entityIds: ['code:a', 'code:b'] });
  });

  it('adds nothing for an answer that named no entity', () => {
    expect(entityIdsField({ answer: 'x' })).toEqual({});
    expect(entityIdsField(undefined)).toEqual({});
  });
});
