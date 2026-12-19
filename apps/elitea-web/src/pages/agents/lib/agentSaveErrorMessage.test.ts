import { describe, expect, it } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';

import { agentSaveErrorMessage, runCapRefusal } from './agentSaveErrorMessage';

describe('agentSaveErrorMessage', () => {
  function httpError(status: number, body: unknown): EliteaApiError {
    return new EliteaApiError({ kind: 'http', status, url: '/x', body });
  }

  it('shows the error text of a 422 refusal', () => {
    const refusal = {
      error: 'output_contract: the pattern is not valid RE2',
      code: 'OUTPUT_CONTRACT_INVALID',
      reason: 'pattern_invalid',
    };
    expect(agentSaveErrorMessage(httpError(422, refusal), 'Failed.')).toBe(
      'output_contract: the pattern is not valid RE2',
    );
  });

  it('shows the error text of a 400 soul refusal (ADR-0050)', () => {
    const refusal = { error: 'the soul does not match AgentSoulV1: voice', code: 'soul_invalid' };
    expect(agentSaveErrorMessage(httpError(400, refusal), 'Failed.')).toBe(
      'the soul does not match AgentSoulV1: voice',
    );
  });

  it('shows the error text of an avatar pack refusal and of any other coded 400 (issue 4110)', () => {
    const refusal = { error: 'the avatar pack needs a still', code: 'avatar_pack_invalid' };
    expect(agentSaveErrorMessage(httpError(400, refusal), 'Failed.')).toBe('the avatar pack needs a still');
    expect(agentSaveErrorMessage(httpError(400, { error: 'other', code: 'bad' }), 'Failed.')).toBe('other');
  });

  it('keeps the fallback for an uncoded 400 and for a 401, 403 or 429', () => {
    expect(agentSaveErrorMessage(httpError(400, { error: 'invalid character x' }), 'Failed.')).toBe('Failed.');
    expect(agentSaveErrorMessage(httpError(401, { error: 'token expired', code: 'x' }), 'Failed.')).toBe('Failed.');
    expect(agentSaveErrorMessage(httpError(403, { error: 'not allowed here' }), 'Failed.')).toBe('Failed.');
    expect(agentSaveErrorMessage(httpError(429, { error: 'slow down' }), 'Failed.')).toBe('Failed.');
  });

  it('keeps the fallback for any other failure', () => {
    expect(agentSaveErrorMessage(httpError(500, { error: 'boom' }), 'Failed.')).toBe('Failed.');
    expect(agentSaveErrorMessage(new Error('x'), 'Failed.')).toBe('Failed.');
  });

  it('names the refused run cap of a 422 (issue 4110)', () => {
    const body = { error: 'max_tool_calls is 400, above 200', code: 'RUN_CAP_ABOVE_TIER', cap: 'max_tool_calls' };
    expect(runCapRefusal(httpError(422, { ...body, requested: 400 }))).toEqual({
      cap: 'max_tool_calls',
      message: 'max_tool_calls is 400, above 200',
      requested: 400,
    });
    expect(runCapRefusal(httpError(422, { code: 'RUN_CAP_INVALID', cap: 'max_spend' }))).toEqual({
      cap: 'max_spend',
      message: 'RUN_CAP_INVALID',
      requested: undefined,
    });
    expect(runCapRefusal(httpError(422, { error: 'x', code: 'OUTPUT_CONTRACT_INVALID' }))).toBeUndefined();
    expect(runCapRefusal(httpError(400, body))).toBeUndefined();
    expect(runCapRefusal(new Error('x'))).toBeUndefined();
  });
});
