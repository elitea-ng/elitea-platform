/**
 * #6732: a budget refusal offers the way to Usage, labelled for whose budget
 * ran out; any other failure offers nothing.
 */
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { parseBlockedNotice } from '@elitea/client-core/stream';

import { blockedNoticeExampleValues } from '@/test/blockedNoticeExamples';

import { AnswerGuardrails } from '../chat-box/AnswerGuardrails';
import {
  BudgetUsageLink,
  budgetUsageHref,
  isBudgetFailureCode,
  toolResultBudgetCode,
  usageSettingsHref,
} from './BudgetUsageLink';

describe('BudgetUsageLink (#6732)', () => {
  it('stays beside the budget_exceeded blocked notice (ADR-0058 E6.3)', () => {
    const notice = parseBlockedNotice(blockedNoticeExampleValues().BlockedNoticeBudgetExceeded);
    const answer = { taskId: 'run-1', exception: 'Budget used up.', failureCode: 'PROJECT_BUDGET_EXHAUSTED', blockedNotice: notice };
    render(
      <>
        <AnswerGuardrails answer={answer} projectId={undefined} settled><p>generic runtime error</p></AnswerGuardrails>
        <BudgetUsageLink code="PROJECT_BUDGET_EXHAUSTED" />
      </>,
    );
    expect(screen.getByTestId('blocked-notice')).toHaveTextContent('The usage budget for this work is used up.');
    expect(screen.getByTestId('budget-usage-link')).toHaveTextContent('View project usage');
  });

  it('names the member scope', () => {
    render(<BudgetUsageLink code="MEMBER_BUDGET_EXHAUSTED" />);
    const link = screen.getByTestId('budget-usage-link');
    expect(link).toHaveTextContent('View my usage');
    // The member view reads the caller's own budget, not the project's.
    expect(link.getAttribute('href')).toMatch(/\/settings\/analytics\?tab=spend&scope=user$/);
  });

  it.each(['PROJECT_BUDGET_EXHAUSTED', 'MODEL_BUDGET_EXHAUSTED'])('names the project scope for %s', (code) => {
    render(<BudgetUsageLink code={code} />);
    const link = screen.getByTestId('budget-usage-link');
    expect(link).toHaveTextContent('View project usage');
    expect(link.getAttribute('href')).toMatch(/\/settings\/analytics\?tab=spend$/);
  });

  it('builds the member view under the configured app base', () => {
    expect(budgetUsageHref('/app/', 'MEMBER_BUDGET_EXHAUSTED')).toBe('/app/settings/analytics?tab=spend&scope=user');
    expect(budgetUsageHref('/app/', 'PROJECT_BUDGET_EXHAUSTED')).toBe('/app/settings/analytics?tab=spend');
  });

  it('offers no usage view for a refusal by the model provider (#4904)', () => {
    const { container } = render(<BudgetUsageLink code="MODEL_PROVIDER_QUOTA_REFUSED" />);
    expect(container).toBeEmptyDOMElement();
    expect(isBudgetFailureCode('MODEL_PROVIDER_QUOTA_REFUSED')).toBe(false);
    const output = JSON.stringify({ error: { code: 'model_gateway.provider_quota_refused', public_code: 'MODEL_PROVIDER_QUOTA_REFUSED' } });
    expect(toolResultBudgetCode(output)).toBeUndefined();
  });

  it('renders nothing for another failure', () => {
    const { container } = render(<BudgetUsageLink code="MODEL_TIMEOUT" />);
    expect(container).toBeEmptyDOMElement();
    expect(isBudgetFailureCode(undefined)).toBe(false);
  });

  it('joins the configured app base without a double slash', () => {
    expect(usageSettingsHref('/app/')).toBe('/app/settings/analytics?tab=spend');
    expect(usageSettingsHref('')).toBe('/settings/analytics?tab=spend');
  });

  // #1238: a metered tool refused by the budget returns an error result with
  // the same public code a refused model call fails the turn with.
  it('reads the budget code of a refused tool result', () => {
    const refused = JSON.stringify({
      error: {
        code: 'model_gateway.member_budget_exhausted',
        public_code: 'MEMBER_BUDGET_EXHAUSTED',
        message: 'web_search was refused: your budget for this billing period is exhausted. The provider was not called.',
      },
    });
    const code = toolResultBudgetCode(refused);
    expect(code).toBe('MEMBER_BUDGET_EXHAUSTED');
    render(<BudgetUsageLink code={code} />);
    expect(screen.getByTestId('budget-usage-link').getAttribute('href')).toMatch(/\/settings\/analytics\?tab=spend&scope=user$/);
  });

  it('reads no budget code from another tool error', () => {
    expect(toolResultBudgetCode(JSON.stringify({ error: { code: 'web_provider_unpriced', public_code: 'TOOL_ERROR' } }))).toBeUndefined();
    expect(toolResultBudgetCode('plain text failure')).toBeUndefined();
    expect(toolResultBudgetCode(undefined)).toBeUndefined();
  });
});
