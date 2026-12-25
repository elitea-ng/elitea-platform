/**
 * Guards for Admin › Budgets (gap G4).
 *
 * The properties asserted here are the ones this page's specific hazards make
 * worth asserting. Every one of them is invisible to a status-code assertion:
 *
 *  1. **The dialog's validation refuses what the server refuses**, and refuses
 *     it locally so the operator gets the message beside the field. A negative
 *     ceiling and an out-of-range threshold are 400s; a BLANK limit is not, and
 *     it means "no ceiling" rather than zero.
 *  2. **An untouched fail mode is not sent as a clear.** `nats_fail_mode` has
 *     three inputs — absent, null, a mode — and a form that always sent the
 *     field would silently reset a policy on every limit edit. The recorded
 *     body is checked for the KEY, not just for its value.
 *  3. **The member payload carries neither project-scoped field.** The server
 *     answers 400 for either, so sending one turns a valid member edit into a
 *     refusal.
 *  4. **The enforcement banner warns only on a positive report.** An
 *     unreachable gateway, and a gateway too old to carry the field, must both
 *     render nothing — warning on silence turns a network fault into a claim
 *     about policy.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { formatSmallUsd } from '@/shared/lib/money';
import { server } from '@/test/setup';

import { AdminBudgetDialog } from './AdminBudgetDialog';
import { AdminBudgets } from './Budgets';
import type { BudgetFormValues } from './api/adminBudgetsApi';
import { renderAdminRoute } from './__tests__/testRouter';

/** One team project with an authored, enforced ceiling. */
const PROJECT_ROW = {
  project_id: '00000021-0000-4000-8001-000000000000',
  name: 'alpha-team',
  display_name: 'alpha-team',
  owner_name: 'Ada',
  owner_email: 'ada@example.com',
  is_personal: false,
  monthly_limit: 100,
  effective_limit: 100,
  limit_source: 'explicit',
  currency: 'USD',
  enabled: true,
  warning_pct: 80,
  spend: 12.5,
  remaining: 87.5,
  percent_used: 12.5,
  spend_available: true,
  period: '202608',
};

/** The per-project read the dialog performs, carrying the two policy columns. */
const PROJECT_BUDGET = {
  ...PROJECT_ROW,
  budget_period: 'monthly',
  nats_fail_mode: 'fail_open',
};

const MEMBER_ROW = {
  project_id: '00000021-0000-4000-8001-000000000000',
  user_id: '00000502-0000-4000-8001-000000000000',
  name: 'Bo',
  email: 'bo@example.com',
  roles: ['editor'],
  enforced: true,
  monthly_limit: 25,
  effective_limit: 25,
  limit_source: 'explicit',
  currency: 'USD',
  enabled: true,
  warning_pct: 80,
  spend: 1,
  remaining: 24,
  percent_used: 4,
  spend_available: true,
};

interface RecordedRequest {
  readonly method: string;
  readonly url: string;
  readonly body: unknown;
}

let recorded: RecordedRequest[] = [];

/** The gateway status body. `undefined` omits the field entirely. */
interface StatusOptions {
  readonly reachable?: boolean;
  readonly rateLimitsEnforceable?: boolean | undefined;
}

/** The capability document with the page's item at `level`. */
function consoleDocument(level: 'read' | 'write') {
  return {
    areas: [
      {
        id: 'models_spend',
        label_key: 'pages.admin.console.area.models_spend',
        items: [{ id: 'budgets-alerts', label_key: 'pages.admin.console.item.budgets-alerts', level }],
      },
    ],
    roles: [{ name: level === 'read' ? 'budget_reader' : 'admin', built_in: level !== 'read' }],
    elevation: null,
  };
}

function useConsoleHandler(level: 'read' | 'write'): void {
  server.use(http.get('*/admin/console', () => HttpResponse.json(consoleDocument(level))));
}

function useBudgetHandlers(status: StatusOptions = {}, level: 'read' | 'write' = 'write'): void {
  useConsoleHandler(level);
  server.use(
    http.get('*/elitea_core/project_budgets/administration*', () =>
      HttpResponse.json({ rows: [PROJECT_ROW], total: 1, counts: { team: 1, personal: 0 } }),
    ),
    http.get('*/elitea_core/project_budget/administration/*', () =>
      HttpResponse.json(PROJECT_BUDGET),
    ),
    http.put('*/elitea_core/project_budget/administration/*', async ({ request }) => {
      recorded.push({ method: 'PUT', url: request.url, body: await request.json() });
      return HttpResponse.json(PROJECT_BUDGET);
    }),
    http.delete('*/elitea_core/project_budget/administration/*', ({ request }) => {
      recorded.push({ method: 'DELETE', url: request.url, body: null });
      return HttpResponse.json({ ...PROJECT_BUDGET, monthly_limit: null });
    }),
    http.get('*/elitea_core/user_budgets/administration/*', () =>
      HttpResponse.json({ rows: [MEMBER_ROW], total: 1, warning_pct: 80 }),
    ),
    http.put('*/elitea_core/user_budget/administration/*', async ({ request }) => {
      recorded.push({ method: 'PUT', url: request.url, body: await request.json() });
      return HttpResponse.json(MEMBER_ROW);
    }),
    http.get('*/admin/gateway/status', () => {
      const gateway: Record<string, unknown> = {};
      if (status.rateLimitsEnforceable !== undefined) {
        gateway['rate_limits_enforceable'] = status.rateLimitsEnforceable;
      }
      return HttpResponse.json({ reachable: status.reachable ?? true, gateway });
    }),
  );
}

beforeEach(() => {
  recorded = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

/** Opens the project edit dialog and waits for the per-project read to land. */
async function openProjectDialog(): Promise<void> {
  await screen.findByText('alpha-team');
  await userEvent.click(await screen.findByTestId('admin-budgets-edit-00000021-0000-4000-8001-000000000000'));
  // The dialog opens BEFORE the policy read resolves. Waiting for the seeded
  // value is what proves the form is not still showing its blanks.
  await waitFor(() => {
    expect(screen.getByTestId('admin-budget-limit')).toHaveValue('100');
  });
}

function lastBody(): Record<string, unknown> {
  const write = recorded.at(-1);
  expect(write).toBeDefined();
  return write?.body as Record<string, unknown>;
}

/**
 * The validation cases render the DIALOG alone rather than the page.
 *
 * They are properties of the form, and mounting a DataGrid and four queries to
 * reach it made each case spend most of its time on machinery it does not
 * assert about — which is also how they came to sit on the edge of the default
 * timeout. The payload-shape cases below still go through the whole page,
 * because "what reaches the wire" is exactly the part a dialog rendered in
 * isolation cannot answer.
 */
describe('the edit dialog validation', () => {
  const PROJECT_SEED = {
    monthlyLimit: 100,
    enabled: true,
    softAlertPct: 80,
    budgetPeriod: 'monthly',
    natsFailMode: 'fail_open',
  };

  function renderDialog(): { readonly submitted: BudgetFormValues[] } {
    const submitted: BudgetFormValues[] = [];
    renderAdminRoute(
      <AdminBudgetDialog
        open
        scope="project"
        subjectName="alpha-team"
        initial={PROJECT_SEED}
        isLoading={false}
        isSaving={false}
        serverError={undefined}
        onClose={() => {}}
        onSubmit={(values) => submitted.push(values)}
      />,
    );
    return { submitted };
  }

  it('refuses a negative ceiling without submitting', async () => {
    const { submitted } = renderDialog();

    await userEvent.clear(screen.getByTestId('admin-budget-limit'));
    await userEvent.type(screen.getByTestId('admin-budget-limit'), '-5');
    await userEvent.click(screen.getByTestId('admin-budget-save'));

    expect(await screen.findByTestId('admin-budget-dialog-error')).toHaveTextContent(/negative/i);
    expect(submitted).toHaveLength(0);
  });

  it('refuses a non-numeric ceiling without submitting', async () => {
    const { submitted } = renderDialog();

    await userEvent.clear(screen.getByTestId('admin-budget-limit'));
    await userEvent.type(screen.getByTestId('admin-budget-limit'), 'ten');
    await userEvent.click(screen.getByTestId('admin-budget-save'));

    expect(await screen.findByTestId('admin-budget-dialog-error')).toHaveTextContent(/number/i);
    expect(submitted).toHaveLength(0);
  });

  it('refuses a threshold outside 1..100 without submitting', async () => {
    const { submitted } = renderDialog();

    await userEvent.clear(screen.getByTestId('admin-budget-threshold'));
    await userEvent.type(screen.getByTestId('admin-budget-threshold'), '101');
    await userEvent.click(screen.getByTestId('admin-budget-save'));

    expect(await screen.findByTestId('admin-budget-dialog-error')).toHaveTextContent(/1 to 100/i);
    expect(submitted).toHaveLength(0);
  });

  // A blank limit is NOT an error. It means "no ceiling", which is a different
  // and legitimate state from the zero a required field would force.
  it('accepts a blank ceiling as "no ceiling" rather than refusing it', async () => {
    const { submitted } = renderDialog();

    await userEvent.clear(screen.getByTestId('admin-budget-limit'));
    await userEvent.click(screen.getByTestId('admin-budget-save'));

    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0]?.monthlyLimit).toBeNull();
  });

  // A blank threshold means "inherit the platform value", which the server
  // reads from an OMITTED field — so it must not become a number here.
  it('accepts a blank threshold as "inherit"', async () => {
    const { submitted } = renderDialog();

    await userEvent.clear(screen.getByTestId('admin-budget-threshold'));
    await userEvent.click(screen.getByTestId('admin-budget-save'));

    await waitFor(() => expect(submitted).toHaveLength(1));
    expect(submitted[0]?.softAlertPct).toBeNull();
  });
});

/* Issue 4159: the dialog compares the limit with the spend BEFORE Save. */
describe('the spend note in the edit dialog', () => {
  // The host's locale may write US$12.50.
  const SPENT = formatSmallUsd(12.5);

  beforeEach(() => useBudgetHandlers());

  const typeLimit = async (value: string): Promise<void> => {
    await userEvent.clear(screen.getByTestId('admin-budget-limit'));
    if (value !== '') await userEvent.type(screen.getByTestId('admin-budget-limit'), value);
  };

  function renderNote(spend: number | undefined): BudgetFormValues[] {
    const submitted: BudgetFormValues[] = [];
    // One object, as the page's stored values are: a new one would reseed the form.
    const initial = { monthlyLimit: 100, enabled: true, softAlertPct: 80, spend };
    renderAdminRoute(
      <AdminBudgetDialog
        open
        scope="project"
        subjectName="alpha-team"
        initial={initial}
        isLoading={false}
        isSaving={false}
        serverError={undefined}
        onClose={() => {}}
        onSubmit={(values) => submitted.push(values)}
      />,
    );
    return submitted;
  }

  it('warns for a limit below the spend and still saves it', async () => {
    const submitted = renderNote(12.5);
    expect(screen.getByTestId('admin-budget-spend')).toHaveTextContent(`Spent this month: ${SPENT}`);
    expect(screen.queryByTestId('admin-budget-below-spend')).toBeNull();

    await typeLimit('5');
    expect(screen.getByTestId('admin-budget-below-spend')).toHaveTextContent(
      `This limit is below the ${SPENT} already spent, so shared-model calls will be blocked immediately.`,
    );
    await userEvent.click(screen.getByTestId('admin-budget-save'));
    await waitFor(() => expect(submitted[0]?.monthlyLimit).toBe(5));
  });

  // The gateway refuses at spend >= limit.
  it('warns for a limit equal to the spend', async () => {
    renderNote(12.5);
    await typeLimit('12.5');
    expect(screen.getByTestId('admin-budget-below-spend')).toHaveTextContent(`equals the ${SPENT}`);
  });

  it('does not warn for no limit, for a limit above the spend or for text that is no limit', async () => {
    renderNote(12.5);
    for (const value of ['', '12.51', '-5', 'ten']) {
      await typeLimit(value);
      expect(screen.queryByTestId('admin-budget-below-spend')).toBeNull();
    }
  });

  it('says an unrecorded spend is unknown, and warns only for a limit of 0', async () => {
    renderNote(undefined);
    expect(screen.getByTestId('admin-budget-spend')).toHaveTextContent('Unknown');
    await typeLimit('1');
    expect(screen.queryByTestId('admin-budget-below-spend')).toBeNull();
    await typeLimit('0');
    expect(screen.getByTestId('admin-budget-below-spend')).toHaveTextContent('A limit of 0 blocks');
  });

  it('does not say calls will be blocked when the budget is not enforced', async () => {
    renderNote(12.5);
    await typeLimit('5');
    await userEvent.click(screen.getByRole('switch', { name: 'Enforce this budget' }));
    expect(screen.queryByTestId('admin-budget-below-spend')).toBeNull();
    expect(screen.getByTestId('admin-budget-below-spend-unenforced')).toHaveTextContent('blocks no calls');
  });

  it('does not say calls will be blocked when the gateway reports it cannot enforce', async () => {
    useBudgetHandlers({ rateLimitsEnforceable: false });
    renderNote(12.5);
    await typeLimit('5');
    expect(await screen.findByTestId('admin-budget-below-spend-unenforced')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-budget-below-spend')).toBeNull();
  });

  it('shows the spend of the row in the page dialog', async () => {
    renderAdminRoute(<AdminBudgets />);
    await openProjectDialog();
    expect(screen.getByTestId('admin-budget-spend')).toHaveTextContent(SPENT);
  });

  it('does not show an unrecorded spend as zero in the page dialog', async () => {
    server.use(
      http.get('*/elitea_core/project_budget/administration/*', () =>
        HttpResponse.json({ ...PROJECT_BUDGET, spend: 0, spend_available: false }),
      ),
    );
    renderAdminRoute(<AdminBudgets />);
    await openProjectDialog();
    expect(screen.getByTestId('admin-budget-spend')).toHaveTextContent('Unknown');
  });
});

describe('what reaches the wire', () => {
  // The tri-state. The dialog seeds the stored mode and sends it back
  // unchanged; it must never send `null` for a field the operator did not
  // touch, because `null` is the instruction to clear the override.
  it('round-trips the stored fail mode instead of clearing it', async () => {
    useBudgetHandlers();
    renderAdminRoute(<AdminBudgets />);
    await openProjectDialog();

    await userEvent.click(screen.getByTestId('admin-budget-save'));

    await waitFor(() => expect(recorded).toHaveLength(1));
    const body = lastBody();
    expect(body['nats_fail_mode']).toBe('fail_open');
    expect(body['budget_period']).toBe('monthly');
    expect(body['monthly_limit']).toBe(100);
  });

  // The server answers 400 for either field at member scope, so the payload
  // must not carry the KEY at all — an explicit `undefined` would still
  // serialise away, but a `null` would not.
  it('omits both project-scoped fields from a member write', async () => {
    useBudgetHandlers();
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    await userEvent.click(await screen.findByTestId('admin-budgets-members-00000021-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByTestId('admin-budgets-member-edit-00000502-0000-4000-8001-000000000000'));

    await waitFor(() => {
      expect(screen.getByTestId('admin-budget-limit')).toHaveValue('25');
    });
    await userEvent.clear(screen.getByTestId('admin-budget-limit'));
    await userEvent.type(screen.getByTestId('admin-budget-limit'), '40');
    await userEvent.click(screen.getByTestId('admin-budget-save'));

    await waitFor(() => expect(recorded).toHaveLength(1));
    const body = lastBody();
    expect(body).not.toHaveProperty('nats_fail_mode');
    expect(body).not.toHaveProperty('budget_period');
    expect(body['monthly_limit']).toBe(40);
  });

  // The policy fields do not exist at member scope, so the controls that write
  // them must not be on screen either.
  it('hides the policy controls in the member dialog', async () => {
    useBudgetHandlers();
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    await userEvent.click(await screen.findByTestId('admin-budgets-members-00000021-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByTestId('admin-budgets-member-edit-00000502-0000-4000-8001-000000000000'));

    await screen.findByTestId('admin-budget-limit');
    expect(screen.queryByTestId('admin-budget-fail-mode')).toBeNull();
    expect(screen.queryByTestId('admin-budget-period')).toBeNull();
  });
});

/* elitea_issues: issue 6079, issue 6008 — a personal project's sole member cannot be
 * given a separate per-member budget: the project budget already IS that
 * member's budget, and a second limit here can only duplicate or silently
 * override it (issue 6079 traced a live block caused by exactly this — an
 * inherited platform-default member limit the Usage page never showed). */
describe('personal projects have no member-budget action (issue 6079, issue 6008)', () => {
  it('does not offer "Member budgets" for a personal project row', async () => {
    useConsoleHandler('write');
    server.use(
      http.get('*/elitea_core/project_budgets/administration*', () =>
        HttpResponse.json({
          rows: [
            {
              ...PROJECT_ROW,
              project_id: '00000022-0000-4000-8001-000000000000',
              name: 'ada-personal',
              display_name: 'ada-personal',
              is_personal: true,
            },
          ],
          total: 1,
          counts: { team: 0, personal: 1 },
        }),
      ),
      http.get('*/admin/gateway/status', () =>
        HttpResponse.json({ reachable: true, gateway: {} }),
      ),
    );
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('ada-personal');
    expect(screen.getByTestId('admin-budgets-edit-00000022-0000-4000-8001-000000000000')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-budgets-members-00000022-0000-4000-8001-000000000000')).toBeNull();
  });

  it('still offers "Member budgets" for a team project row', async () => {
    useBudgetHandlers();
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    expect(screen.getByTestId('admin-budgets-members-00000021-0000-4000-8001-000000000000')).toBeInTheDocument();
  });
});

describe('the enforcement warning (G12)', () => {
  it('warns when a reachable gateway reports it cannot enforce', async () => {
    useBudgetHandlers({ reachable: true, rateLimitsEnforceable: false });
    renderAdminRoute(<AdminBudgets />);

    expect(await screen.findByTestId('admin-budgets-enforcement-off')).toHaveTextContent(
      /GATEWAY_NATS_URL/,
    );
  });

  it('stays silent when the gateway is enforcing', async () => {
    useBudgetHandlers({ reachable: true, rateLimitsEnforceable: true });
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    expect(screen.queryByTestId('admin-budgets-enforcement-off')).toBeNull();
  });

  // An unreachable hop is not evidence about policy. Warning here would turn a
  // transient network fault into "your budgets do nothing".
  it('stays silent when the gateway did not answer', async () => {
    useBudgetHandlers({ reachable: false, rateLimitsEnforceable: false });
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    expect(screen.queryByTestId('admin-budgets-enforcement-off')).toBeNull();
  });

  // Absent is not false — the same rule `SharedScopeWarning` applies to
  // `shared_project_id`.
  it('stays silent when the gateway is too old to report the field', async () => {
    useBudgetHandlers({ reachable: true, rateLimitsEnforceable: undefined });
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    expect(screen.queryByTestId('admin-budgets-enforcement-off')).toBeNull();
  });
});

describe('the clear action', () => {
  it('sends a DELETE rather than an enabled:false write', async () => {
    useBudgetHandlers();
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    await userEvent.click(await screen.findByTestId('admin-budgets-clear-00000021-0000-4000-8001-000000000000'));

    await waitFor(() => expect(recorded).toHaveLength(1));
    expect(recorded[0]?.method).toBe('DELETE');
    expect(recorded[0]?.url).toContain('/project_budget/administration/00000021-0000-4000-8001-000000000000/budget');
  });
});

/*
 * Read-only mode (ADR-0059 decision 6; R3.4a, issue 2534). At the `read`
 * level of the page's console item, every write control is disabled (not
 * hidden: the person sees what a writer can do) and the "View only" notice
 * names the roles that can change the page, from the server's item read.
 */
describe('view only (R3.4a, issue 2534)', () => {
  const WRITE_CONTROL = /edit budget|clear back to default|save|create|delete/i;

  function useItemRoles(): void {
    server.use(
      http.get('*/admin/console/items/budgets-alerts', () =>
        HttpResponse.json({
          id: 'budgets-alerts',
          area: 'models_spend',
          label_key: 'pages.admin.console.item.budgets-alerts',
          area_label_key: 'pages.admin.console.area.models_spend',
          available: true,
          granting_roles: [
            { name: 'admin', display_name: 'Platform administrator', built_in: true, level: 'write' },
            { name: 'llm_manager', display_name: 'LLM manager', built_in: true, level: 'write' },
            { name: 'budget_reader', built_in: false, level: 'read' },
          ],
        }),
      ),
    );
  }

  function enabledWriteControls(): HTMLElement[] {
    return screen
      .queryAllByRole('button')
      .filter((button) => WRITE_CONTROL.test(button.getAttribute('aria-label') ?? button.textContent))
      .filter((button) => !(button as HTMLButtonElement).disabled);
  }

  it('disables every save, create and delete control and names the roles that can change the page', async () => {
    useBudgetHandlers({}, 'read');
    useItemRoles();
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    const notice = await screen.findByTestId('admin-view-only');
    expect(notice).toHaveTextContent('View only');
    const roles = await screen.findByTestId('admin-view-only-roles');
    expect(roles).toHaveTextContent('Platform administrator, LLM manager');
    // A role that only reads the page is not one that can change it.
    expect(roles).not.toHaveTextContent('budget_reader');

    await waitFor(() => expect(screen.getByTestId('admin-budgets-edit-00000021-0000-4000-8001-000000000000')).toBeDisabled());
    expect(screen.getByTestId('admin-budgets-clear-00000021-0000-4000-8001-000000000000')).toBeDisabled();
    expect(enabledWriteControls()).toEqual([]);

    // Reading is still reading: the member drawer opens, and its writes are disabled too.
    await userEvent.click(screen.getByTestId('admin-budgets-members-00000021-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('admin-budgets-member-edit-00000502-0000-4000-8001-000000000000')).toBeDisabled();
    expect(screen.getByTestId('admin-budgets-member-clear-00000502-0000-4000-8001-000000000000')).toBeDisabled();
    expect(enabledWriteControls()).toEqual([]);
    expect(recorded).toHaveLength(0);
  });

  it('says the page is view only without naming a role when the roles cannot be read', async () => {
    useBudgetHandlers({}, 'read');
    server.use(http.get('*/admin/console/items/budgets-alerts', () => new HttpResponse(null, { status: 500 })));
    renderAdminRoute(<AdminBudgets />);

    const notice = await screen.findByTestId('admin-view-only');
    await waitFor(() => expect(notice).toHaveTextContent('You can see this page but not change it.'));
    expect(screen.queryByTestId('admin-view-only-roles')).toBeNull();
    expect(notice).not.toHaveTextContent('No role');
  });

  it('shows no notice and keeps the controls enabled at write', async () => {
    useBudgetHandlers();
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    await waitFor(() => expect(screen.getByTestId('admin-budgets-edit-00000021-0000-4000-8001-000000000000')).toBeEnabled());
    expect(screen.queryByTestId('admin-view-only')).toBeNull();
  });

  // A failed read is not an answer about access: the page keeps its controls
  // and the server answers each write for itself.
  it('keeps the controls enabled when the capability document cannot be read', async () => {
    useBudgetHandlers();
    server.use(http.get('*/admin/console', () => new HttpResponse(null, { status: 503 })));
    renderAdminRoute(<AdminBudgets />);

    await screen.findByText('alpha-team');
    expect(screen.getByTestId('admin-budgets-edit-00000021-0000-4000-8001-000000000000')).toBeEnabled();
    expect(screen.queryByTestId('admin-view-only')).toBeNull();
  });
});
