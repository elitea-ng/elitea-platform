import { describe, expect, it } from 'vitest';

import type { BlockedNotice } from '@elitea/client-core/stream';

import type { RunGuardrailNotice } from '@/shared/api/generated/model';

import { answerBlockedNotices, noticesExplainFailure } from './answerBlockedNotices';

const oldBlocked = { kind: 'blocked', stage: 'input', action: 'block', guardrail: 'g', detector: 'd', labels: [], requests: 1 } as unknown as RunGuardrailNotice;
const richFrame: BlockedNotice = { kind: 'guardrail', stage: 'input', policy: 'Customer data', reported: true };
const toolDenied: BlockedNotice = { kind: 'tool_denied', reference: '0a1b2c3d4e5f60718293a4b5c6d7e8f9', reported: true };

describe('answerBlockedNotices', () => {
  it('keeps the frame notice when the route has only an old notice of its kind', () => {
    expect(answerBlockedNotices(richFrame, { blocked: [], old: [oldBlocked] })).toEqual([richFrame]);
  });

  it('replaces the frame notice with a typed route notice of its kind', () => {
    const typed: BlockedNotice = { ...richFrame, reference: '3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c' };
    expect(answerBlockedNotices(richFrame, { blocked: [typed], old: [oldBlocked] })).toEqual([typed]);
  });

  it('shows an old refusal as a guardrail notice of its stage when there is no frame', () => {
    expect(answerBlockedNotices(undefined, { blocked: [], old: [oldBlocked] })).toEqual([{ kind: 'guardrail', stage: 'input', reported: false }]);
  });

  it('leaves a tool refusal of the run at its call, not under the answer', () => {
    expect(answerBlockedNotices(undefined, { blocked: [toolDenied], old: [] })).toEqual([]);
  });
});

describe('noticesExplainFailure', () => {
  it('a notice of another refusal in the run does not explain a model failure', () => {
    expect(noticesExplainFailure(undefined, [toolDenied], 'MODEL_UNAVAILABLE')).toBe(false);
  });

  it('a notice of the kind the code means explains it', () => {
    expect(noticesExplainFailure(undefined, [{ kind: 'guardrail', stage: 'input', reported: false }], 'MODEL_UNAVAILABLE')).toBe(true);
    expect(noticesExplainFailure(undefined, [{ kind: 'budget_exceeded', reported: false }], 'MEMBER_BUDGET_EXHAUSTED')).toBe(true);
  });

  it('the frame notice explains the failure; an unmapped code with no frame does not', () => {
    expect(noticesExplainFailure(richFrame, [], undefined)).toBe(true);
    expect(noticesExplainFailure(undefined, [{ kind: 'guardrail', reported: false }], 'TOOL_FAILED')).toBe(false);
  });
});
