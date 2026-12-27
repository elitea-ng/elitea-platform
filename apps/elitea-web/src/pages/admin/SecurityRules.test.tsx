/**
 * Console › Security signals › Rules (ADR-0058 E5.13c, issue 2675) through the
 * REAL admin router, from the `v2.yaml` examples: the table (with the
 * `derived.admin_membership_spread` row), an edit and a reset sending the
 * right request, no delete control anywhere, a view-only caller without an
 * edit control, and the weakening warning; and the editor's Dry run (E5.15,
 * issue 2417) showing the count and the matches, with the lower-bound
 * wording when coalesced signals are in the range.
 */
import { HttpResponse, http } from 'msw';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getDryRunSecuritySignalRuleResponseMock,
  getListSecuritySignalRulesResponseMock,
  getUpdateSecuritySignalRuleResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalRule } from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { SECURITY_RULE_SPREAD_EXAMPLE, SECURITY_RULE_TUNED_EXAMPLE } from '../../../e2e/fixtures/securityRulesExample';
import { mountAdmin, setActions, setUpAccess } from './__tests__/accessHarness';

const RULES = '*/console/security_signal_rules';
const [SPREAD] = getListSecuritySignalRulesResponseMock().rules as [SecuritySignalRule];
const TUNED = getUpdateSecuritySignalRuleResponseMock();
const DRY_RUN = getDryRunSecuritySignalRuleResponseMock();

/**
 * Picks `name` in the MUI select whose hidden input carries the test id: a
 * change event on that input does not reach a select with a numeric value,
 * so the test opens the list and clicks the option, as a person does.
 */
async function pickOption(input: HTMLElement, name: string): Promise<void> {
  fireEvent.mouseDown(within(input.parentElement!).getByRole('combobox'));
  fireEvent.click(await screen.findByRole('option', { name }));
}

interface Sent {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

/** Serves the list and records every write; a write answers the rule as sent. */
function serveRules(rules: readonly SecuritySignalRule[]): Sent[] {
  const sent: Sent[] = [];
  const record = async (request: Request): Promise<void> => {
    const text = await request.text();
    sent.push({ method: request.method, path: new URL(request.url).pathname, body: text === '' ? undefined : JSON.parse(text) });
  };
  server.use(
    http.get(RULES, () => HttpResponse.json({ rules })),
    http.put(`${RULES}/:ruleId`, async ({ request, params }) => {
      await record(request);
      return HttpResponse.json(rules.find((rule) => rule.rule_id === params.ruleId));
    }),
    http.post(`${RULES}/:ruleId/reset`, async ({ request, params }) => {
      await record(request);
      return HttpResponse.json(rules.find((rule) => rule.rule_id === params.ruleId));
    }),
    http.delete(`${RULES}/:ruleId`, async ({ request }) => {
      await record(request);
      return HttpResponse.json({}, { status: 405 });
    }),
  );
  return sent;
}

async function openRules(): Promise<void> {
  await mountAdmin('/security/signals/rules', 0, 'security-rules');
  await screen.findByTestId('security-rules-table', undefined, { timeout: 15_000 });
}

async function openRule(ruleId: string): Promise<HTMLElement> {
  fireEvent.click(screen.getByTestId(`security-rule-row-${ruleId}`));
  return screen.findByTestId('security-rule-drawer');
}

beforeEach(() => {
  setUpAccess();
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the Security signals rules tab', () => {
  it('serves the visual spec fixtures that match the contract examples', () => {
    expect(SECURITY_RULE_SPREAD_EXAMPLE).toEqual(SPREAD);
    expect(SECURITY_RULE_TUNED_EXAMPLE).toEqual(TUNED);
  });

  it('lists the rules, the membership spread rule among them', async () => {
    serveRules([SPREAD, TUNED]);
    await openRules();
    expect(screen.getByTestId('admin-security-signals-tab-rules')).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');
    const spread = screen.getByTestId('security-rule-row-derived.admin_membership_spread');
    expect(spread).toHaveTextContent('derived.admin_membership_spread');
    expect(spread).toHaveTextContent('Actor of the change');
    expect(spread).toHaveTextContent('access.admin_membership_granted');
    expect(spread).toHaveTextContent('1 d');
    expect(spread).toHaveTextContent('High');
    expect(spread).toHaveTextContent('Not in 7 days');
    expect(screen.getByTestId('security-rule-row-derived.repeated_prompt_attack')).toHaveTextContent('8');
  }, testTimeout(30_000));

  it('has no delete control for any rule, in the table or the drawer', async () => {
    const sent = serveRules([SPREAD, TUNED]);
    await openRules();
    const drawer = await openRule(SPREAD.rule_id);
    expect(within(drawer).getByTestId('security-rule-editor')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /delete|remove/i })).toBeNull();
    expect(sent.filter((call) => call.method === 'DELETE')).toEqual([]);
  }, testTimeout(30_000));

  it('saves an edit as the whole override, keeping what the tab does not edit', async () => {
    const bound: SecuritySignalRule = {
      ...TUNED,
      override: { ...TUNED.override!, notify_route_id: '00000004-0000-4000-8001-000000000000', responses: { throttle_user: { duration_seconds: 3600, requests_per_min: 5 } } },
    };
    const sent = serveRules([SPREAD, bound]);
    await openRules();
    const drawer = await openRule(bound.rule_id);
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '6' } });
    fireEvent.change(within(drawer).getByTestId('security-rule-window'), { target: { value: '120' } });
    fireEvent.click(within(drawer).getByTestId('security-rule-save'));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      method: 'PUT',
      path: '/console/security_signal_rules/derived.repeated_prompt_attack',
      body: {
        enabled: true,
        threshold: 6,
        window_seconds: 7200,
        min_confidence: null,
        params: null,
        notify_route_id: '00000004-0000-4000-8001-000000000000',
        responses: { throttle_user: { duration_seconds: 3600, requests_per_min: 5 } },
      },
    });
  }, testTimeout(30_000));

  it('offers no save until the form changes, and confirms a save', async () => {
    const sent = serveRules([SPREAD, TUNED]);
    // After the save the list answers the rule as changed, with a new updated_at.
    const changed: SecuritySignalRule = {
      ...TUNED,
      effective: { ...TUNED.effective, threshold: 7 },
      override: { ...TUNED.override!, threshold: 7, updated_at: '2026-12-13T10:00:00Z' },
    };
    server.use(http.get(RULES, () => HttpResponse.json({ rules: sent.length === 0 ? [SPREAD, TUNED] : [SPREAD, changed] })));
    await openRules();
    const drawer = await openRule(TUNED.rule_id);
    expect(within(drawer).getByTestId('security-rule-save')).toBeDisabled();
    fireEvent.submit(within(drawer).getByTestId('security-rule-form'));
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '7' } });
    fireEvent.click(within(drawer).getByTestId('security-rule-save'));
    // The list is read again after the save; the editor stays and says so.
    expect(await within(screen.getByTestId('security-rule-drawer')).findByTestId('security-rule-saved')).toBeVisible();
    expect(sent).toHaveLength(1);
    // The form now equals what the server holds: nothing more to save.
    await waitFor(() => expect(within(screen.getByTestId('security-rule-drawer')).getByTestId('security-rule-save')).toBeDisabled());
  }, testTimeout(30_000));

  it('sends a stored window that is not whole minutes as stored when another field changes', async () => {
    const odd: SecuritySignalRule = {
      ...TUNED,
      effective: { ...TUNED.effective, window_seconds: 90 },
      override: { ...TUNED.override!, window_seconds: 90 },
    };
    const sent = serveRules([SPREAD, odd]);
    await openRules();
    const drawer = await openRule(odd.rule_id);
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '9' } });
    expect(within(drawer).queryByText(/Whole minutes from/)).toBeNull();
    fireEvent.click(within(drawer).getByTestId('security-rule-save'));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toMatchObject({ threshold: 9, window_seconds: 90 });
  }, testTimeout(30_000));

  it('resets a tuned rule through the reset route, and offers no reset for one on its defaults', async () => {
    const sent = serveRules([SPREAD, TUNED]);
    await openRules();
    let drawer = await openRule(SPREAD.rule_id);
    expect(within(drawer).getByTestId('security-rule-reset')).toBeDisabled();
    fireEvent.keyDown(drawer, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByTestId('security-rule-drawer')).toBeNull());
    drawer = await openRule(TUNED.rule_id);
    fireEvent.click(within(drawer).getByTestId('security-rule-reset'));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ method: 'POST', path: '/console/security_signal_rules/derived.repeated_prompt_attack/reset' });
  }, testTimeout(30_000));

  it('warns before a change that weakens detection, and not before one that strengthens it', async () => {
    serveRules([SPREAD, TUNED]);
    await openRules();
    const drawer = await openRule(SPREAD.rule_id);
    expect(within(drawer).queryByTestId('security-rule-weakening')).toBeNull();
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '3' } });
    expect(within(drawer).queryByTestId('security-rule-weakening')).toBeNull();

    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '9' } });
    fireEvent.click(within(drawer).getByTestId('security-rule-enabled'));
    fireEvent.change(within(drawer).getByTestId('security-rule-confidence'), { target: { value: 'high' } });
    const warning = within(drawer).getByTestId('security-rule-weakening');
    expect(warning).toHaveTextContent('platform.control_disabled');
    expect([...warning.querySelectorAll('li')].map((item) => item.dataset.kind)).toEqual([
      'rule_disabled',
      'rule_threshold_raised',
      'rule_confidence_raised',
    ]);
  }, testTimeout(30_000));

  it('warns that a reset weakens detection when the override was stricter than the defaults', async () => {
    serveRules([{ ...TUNED, effective: { ...TUNED.effective, threshold: 3 }, override: { ...TUNED.override!, threshold: 3 } }]);
    await openRules();
    const drawer = await openRule(TUNED.rule_id);
    expect(within(drawer).getByTestId('security-rule-reset-warning')).toHaveTextContent('platform.control_disabled');
  }, testTimeout(30_000));

  it('blocks a value outside the rule bounds before sending it', async () => {
    const sent = serveRules([SPREAD]);
    await openRules();
    const drawer = await openRule(SPREAD.rule_id);
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '20000' } });
    expect(within(drawer).getByTestId('security-rule-save')).toBeDisabled();
    fireEvent.submit(within(drawer).getByTestId('security-rule-form'));
    expect(sent).toEqual([]);
  }, testTimeout(30_000));

  it('shows a view-only caller the table and the drawer without an edit control', async () => {
    setActions(['audit_trail_view']);
    serveRules([SPREAD, TUNED]);
    await openRules();
    expect(screen.getByTestId('security-rules')).toHaveAttribute('data-writable', 'false');
    const drawer = await openRule(TUNED.rule_id);
    expect(within(drawer).getByTestId('security-rule-view-only')).toBeInTheDocument();
    expect(within(drawer).queryByTestId('security-rule-editor')).toBeNull();
    expect(within(drawer).queryByTestId('security-rule-save')).toBeNull();
    expect(within(drawer).queryByTestId('security-rule-reset')).toBeNull();
  }, testTimeout(30_000));

  it('dry-runs the editor values and shows the count and the matches', async () => {
    serveRules([SPREAD]);
    const sent: unknown[] = [];
    server.use(
      http.post(`${RULES}/:dryRun`, async ({ request }) => {
        sent.push(await request.json());
        return HttpResponse.json(DRY_RUN);
      }),
    );
    await openRules();
    const drawer = await openRule(SPREAD.rule_id);
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '4' } });
    await pickOption(within(drawer).getByTestId('security-rule-dry-run-range'), '14 days');
    fireEvent.click(within(drawer).getByTestId('security-rule-dry-run-start'));
    const result = await within(drawer).findByTestId('security-rule-dry-run-result');
    expect(sent).toHaveLength(1);
    const body = sent[0] as { threshold: number; enabled: boolean; since: string; until: string };
    expect(body).toMatchObject({ enabled: true, threshold: 4, window_seconds: null, min_confidence: null, params: null });
    expect(Date.parse(body.until) - Date.parse(body.since)).toBe(14 * 86_400_000);
    expect(within(result).getByTestId('security-rule-dry-run-count')).toHaveTextContent(`Would have fired ${DRY_RUN.fires} times`);
    expect(within(result).getAllByTestId('security-rule-dry-run-match')).toHaveLength(DRY_RUN.matches.length);
    expect(within(result).getAllByTestId('security-rule-dry-run-match')[0]).toHaveTextContent(DRY_RUN.matches[0]!.contributing_signal_ids[0]!);
    expect(within(result).queryByTestId('security-rule-dry-run-lower-bound')).toBeNull();
    expect(sent.some((call) => (call as { notify_route_id?: unknown }).notify_route_id !== undefined)).toBe(false);
    // A changed value hides the result: it was computed for threshold 4.
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '5' } });
    await waitFor(() => expect(within(drawer).queryByTestId('security-rule-dry-run-result')).toBeNull());
  }, testTimeout(30_000));

  it('says the dry run count is a lower bound when coalesced signals are in the range, and when the bound cut it short', async () => {
    serveRules([SPREAD]);
    server.use(
      http.post(`${RULES}/:dryRun`, () =>
        HttpResponse.json({ ...DRY_RUN, coalesced: 5, lower_bound: true, truncated: true, truncated_by: 'rows' }),
      ),
    );
    await openRules();
    const drawer = await openRule(SPREAD.rule_id);
    fireEvent.click(within(drawer).getByTestId('security-rule-dry-run-start'));
    const result = await within(drawer).findByTestId('security-rule-dry-run-result');
    expect(within(result).getByTestId('security-rule-dry-run-count')).toHaveTextContent('at least');
    expect(within(result).getByTestId('security-rule-dry-run-lower-bound')).toHaveTextContent('5 repeated signals');
    expect(within(result).getByTestId('security-rule-dry-run-truncated')).toHaveAttribute('data-by', 'rows');
  }, testTimeout(30_000));

  it('offers no dry run for a value the server would refuse', async () => {
    serveRules([SPREAD]);
    await openRules();
    const drawer = await openRule(SPREAD.rule_id);
    fireEvent.change(within(drawer).getByTestId('security-rule-threshold'), { target: { value: '0' } });
    expect(within(drawer).getByTestId('security-rule-dry-run-start')).toBeDisabled();
  }, testTimeout(30_000));

  it('says the rules could not be read, never that there are none', async () => {
    server.use(http.get(RULES, () => HttpResponse.json({ error: 'down' }, { status: 500 })));
    await mountAdmin('/security/signals/rules', 0, 'security-rules');
    await waitFor(() => expect(screen.getByTestId('security-rules-error')).toBeInTheDocument(), { timeout: 15_000 });
    expect(screen.queryByTestId('security-rules-table')).toBeNull();
  }, testTimeout(30_000));
});
