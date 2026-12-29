/**
 * The lists of the project settings take their spacing from the scale and
 * their colours from the theme roles (ADR-0062 stage 4): the HTTP and DB
 * action rules, Webhooks, Secrets, Users.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, delay, http } from 'msw';
import { afterEach, beforeEach, describe, it, vi } from 'vitest';

import type { SecretRow } from '@/entities/secret';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { PROJECT, expectBox, renderSettings, role } from '../__tests__/settingsRules';
import { DbActionRuleFormDialog } from './db-actions/DbActionRuleFormDialog';
import { DbActionRulesTable } from './db-actions/DbActionRulesTable';
import { HttpActionRuleFormDialog } from './http-actions/HttpActionRuleFormDialog';
import { HttpActionRulesTable } from './http-actions/HttpActionRulesTable';
import { SecretValueCell } from './secrets/SecretValueCell';
import { SecretsLoadError } from './secrets/SecretsLoadError';
import { SECRETS_SKELETON_TESTID, SecretsTable, type SecretsTableProps } from './secrets/SecretsTable';
import { UsersTable } from './users/UsersTable';
import { WebhookDeliveriesPanel } from './webhooks/WebhookDeliveriesPanel';
import { WebhookFormDialog } from './webhooks/WebhookFormDialog';
import { WebhookSecretDialog } from './webhooks/WebhookSecretDialog';
import { WebhooksTable, type WebhookViewRow } from './webhooks/WebhooksTable';

const EMPTY_LIST = { padding: 3, color: role('text') };
const DELIVERIES = '*/webhooks/prompt_lib/:p/:w/deliveries';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(http.get('*/configurations/configurations/:p', () => HttpResponse.json({ total: 0, items: [] })));
});
afterEach(() => resetGeneratedClient());

describe('the action rules', () => {
  it('has the scale and the text role in an empty list of DB rules', () => {
    renderSettings(<DbActionRulesTable isLoading={false} rules={[]} />);
    expectBox(screen.getByTestId('db-action-rules-empty'), EMPTY_LIST);
  });

  it('has the scale and the text role in an empty list of HTTP rules', () => {
    renderSettings(<HttpActionRulesTable isLoading={false} rules={[]} />);
    expectBox(screen.getByTestId('http-action-rules-empty'), EMPTY_LIST);
  });

  it('has the text role in the help of a DB rule, and the danger role when no credential is chosen', async () => {
    renderSettings(<DbActionRuleFormDialog open projectId={PROJECT} isSaving={false} onClose={vi.fn()} onSubmit={vi.fn()} />);
    expectBox(screen.getByText(/Read-only rules run inside/), { color: role('text'), marginTop: 0.5 });
    await userEvent.click(screen.getByRole('button', { name: 'Create' }));
    expectBox(await screen.findByText('Select a SQL configuration', { selector: 'p' }), { color: role('danger'), marginTop: 0.5 });
  });

  it('has the scale and the text role in the help of an HTTP rule', () => {
    renderSettings(<HttpActionRuleFormDialog open projectId={PROJECT} isSaving={false} onClose={vi.fn()} onSubmit={vi.fn()} />);
    expectBox(screen.getByText(/Choose Idempotency key only if/), { color: role('text'), marginTop: 0.5 });
  });
});

describe('Webhooks', () => {
  const webhook: WebhookViewRow = { id: 'wh-1', url: 'https://hooks.example/a', events: [], hasSecret: false, active: true };
  const table = (rows: readonly WebhookViewRow[]): void => {
    renderSettings(
      <WebhooksTable
        projectId={PROJECT}
        rows={rows}
        isLoading={false}
        permissions={{ canCreate: true, canUpdate: true, canDelete: true }}
        onEdit={vi.fn()}
        onRotate={vi.fn()}
        onToggleActive={vi.fn()}
        onDelete={vi.fn()}
      />,
    );
  };

  it('has the scale and the text role in an empty list', () => {
    table([]);
    expectBox(screen.getByTestId('webhooks-empty'), EMPTY_LIST);
  });

  it('has the scale in the cells of a webhook', () => {
    table([webhook]);
    expectBox(screen.getByText(webhook.url), { gap: 0.5 });
    expectBox(screen.getByText('All events'), { gap: 0.5 });
    expectBox(screen.getByTestId('webhook-secret-wh-1'), { gap: 0.5 });
  });

  it('has the text role in the description of a new webhook', () => {
    renderSettings(<WebhookFormDialog open isSaving={false} onClose={vi.fn()} onSubmit={vi.fn()} />);
    expectBox(screen.getByText(/POSTs a signed request to this URL/), { color: role('text') });
  });

  it('has the scale in the dialog of a new secret', () => {
    renderSettings(<WebhookSecretDialog open secret="s3cret" onClose={vi.fn()} />);
    expectBox(screen.getByText(/Copy this value now/), { gap: 2 });
  });

  it('has the scale round the deliveries that load', () => {
    server.use(http.get(DELIVERIES, async () => { await delay('infinite'); }));
    renderSettings(<WebhookDeliveriesPanel projectId={PROJECT} webhookId="wh-1" canRedeliver />);
    expectBox(screen.getByRole('progressbar'), { padding: 2 });
  });

  it('has the scale and the text role while there are no deliveries', async () => {
    server.use(http.get(DELIVERIES, () => HttpResponse.json({ items: [] })));
    renderSettings(<WebhookDeliveriesPanel projectId={PROJECT} webhookId="wh-1" canRedeliver />);
    const empty = expectBox(await screen.findByText(/No deliveries yet/), { color: role('text'), paddingY: 1, paddingX: 0 });
    expectBox(empty.parentElement, { paddingTop: 1.5, paddingX: 2, paddingBottom: 2 });
  });
});

describe('Secrets', () => {
  const noop = () => () => {};
  const noopAsync = () => async () => {};
  const secret: SecretRow = {
    id: 'existing-API_KEY', name: 'API_KEY', secretName: '{{secret.API_KEY}}', isDefault: false, secretValue: '{{secret.API_KEY}}', isNew: false, allowedHosts: [], hostsText: '',
  };
  const table = (overrides: Partial<SecretsTableProps>): void => {
    renderSettings(
      <SecretsTable
        rows={[]}
        setRows={vi.fn()}
        rowModesModel={{}}
        setRowModesModel={vi.fn()}
        isFetching={false}
        isShowSecretMap={{}}
        permissions={{ canUnsecret: true, canCreate: true, canEdit: true, canDelete: true, canHide: true }}
        validationErrors={{}}
        onValidationChange={vi.fn()}
        actions={{
          onSave: noopAsync, onCancel: noop, onShowSecret: noopAsync, onHideSecret: () => {}, onCopySecretValue: noopAsync, onActionsMenuClick: noop,
          onEdit: noopAsync, onHide: noop, onDelete: noop, onCloseAlert: noop, onConfirmAlert: noop,
        }}
        menu={{ anchorEl: null, anchorRowId: null, onCloseMenu: vi.fn() }}
        dialog={{ openAlert: null, openAlertType: '' }}
        {...overrides}
      />,
    );
  };

  it('has the scale while the list loads', () => {
    table({ isFetching: true });
    const skeleton = expectBox(screen.getAllByTestId(SECRETS_SKELETON_TESTID)[0], { marginBottom: 0.5 });
    expectBox(skeleton.parentElement, { padding: 1 });
  });

  it('has the scale and the text role in the pages of the list', () => {
    table({});
    const size = expectBox(screen.getByText('Rows per page'), { gap: 1, color: role('text') });
    expectBox(size.parentElement, { gap: 2, paddingY: 1.5, paddingX: 0 });
    expectBox(within(size as HTMLElement).getByRole('combobox'), { marginLeft: 1 });
    expectBox(screen.getByText('Page 1 of 1').parentElement, { color: role('text') });
  });

  it('has the scale after an icon of the menu', () => {
    table({ rows: [secret], menu: { anchorEl: document.body, anchorRowId: secret.id, onCloseMenu: vi.fn() } });
    expectBox(screen.getByRole('menuitem', { name: 'Edit value' }).querySelector('svg'), { marginRight: 1.5 });
  });

  it('has the scale in the cell of a value', () => {
    renderSettings(<SecretValueCell label="••••" value="s3cret" isVisible={false} onCopy={async () => {}} onToggleVisibility={vi.fn()} canToggleVisibility canCopy />);
    expectBox(screen.getByText('••••'), { gap: 0.5 });
    expectBox(screen.getAllByRole('button')[0], { padding: 0.5 });
  });

  it('has the scale and the danger role when the list does not load', () => {
    renderSettings(<SecretsLoadError forbidden={false} onRetry={vi.fn()} />);
    expectBox(screen.getByText('Failed to load secrets'), { color: role('danger') });
    expectBox(screen.getByText('Failed to load secrets'), { gap: 2 });
  });
});

describe('Users', () => {
  const table = (users: { id: string; email: string; name: string; roles: string[] }[]): void => {
    renderSettings(<UsersTable users={users} selectedUsers={[]} actions={null} canEdit={false} />);
  };

  it('has the scale and the text role while there are no members', () => {
    table([]);
    expectBox(screen.getByText('No members'), { color: role('text') });
    expectBox(screen.getByText('No members'), { gap: 1 });
  });

  it('has the muted role in a name, and the text role in an e-mail and in the roles', () => {
    table([{ id: '7', name: 'Dana Owner', email: 'dana@example.com', roles: ['admin'] }]);
    expectBox(screen.getByText('Dana Owner'), { color: role('textMuted') });
    expectBox(screen.getByText('dana@example.com'), { color: role('text') });
    expectBox(screen.getByText('admin'), { color: role('text') });
  });
});
