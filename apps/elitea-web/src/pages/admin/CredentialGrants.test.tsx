/** Console › Agent registry › Grants (ADR-0039, issue 4133). */
import type { QueryClient } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { AdminCredentialGrants } from './CredentialGrants';
import {
  BINDING,
  BINDING_ID,
  GRANT,
  GRANT_ID,
  REFERENCE_ID,
  TARGET_ID,
  pick,
  recordWrites,
  refuseList,
  serveChoices,
  serveList,
  setField,
  signInAs,
  tomorrow,
} from './__tests__/agentGovernance';
import { renderAdminRoute } from './__tests__/testRouter';
import { enabledWriteControls, findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

const LIST = '*/projects/00000007-0000-4000-8001-000000000000/credential_grants';
const REFERENCE = {
  id: REFERENCE_ID,
  provider_type: 'jira',
  target_identity: 'https://jira.example.com',
  target_binding_id: TARGET_ID,
  locator: 'vault-path-never-shown',
  state: 'active',
};
const button = (action: string): HTMLElement => screen.getByTestId(`credential-grants-${action}-${GRANT_ID}`);

/** Opens the page and asks for project 7. */
async function openProject(): Promise<QueryClient> {
  const { queryClient } = renderAdminRoute(<AdminCredentialGrants />);
  setField('credential-grants-filter-project', '00000007-0000-4000-8001-000000000000');
  await userEvent.click(screen.getByTestId('credential-grants-filter-show'));
  return queryClient;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example/api/v2' });
  serveConsoleLevel('write', 'agent-registry');
  signInAs('99');
});

afterEach(() => {
  resetGeneratedClient();
  signInAs(undefined);
});

describe('AdminCredentialGrants', () => {
  it('asks for a project before it reads anything', () => {
    const reads = serveList('*/projects/:id/credential_grants', []);
    renderAdminRoute(<AdminCredentialGrants />);
    expect(screen.getByTestId('credential-grants-choose-project')).toBeInTheDocument();
    expect(screen.getByTestId('credential-grants-create')).toBeDisabled();
    expect(screen.queryByTestId('credential-grants-empty')).toBeNull();
    expect(reads).toEqual([]);
  });

  it('lists the grants of the project with what each one allows', async () => {
    serveList(LIST, [{ ...GRANT, obligations: ['require.approval'] }]);
    await openProject();
    const line = await screen.findByTestId(`credential-grants-row-${GRANT_ID}`);
    expect(line).toHaveTextContent('Toolkit 00000055…');
    expect(line).toHaveTextContent('jira.issue.read');
    expect(line).toHaveTextContent('Every resource of the target');
    expect(line).toHaveTextContent('No end date');
    // The credential broker denies a grant that asks for an approval: the row says so.
    expect(line).toHaveTextContent('each use is refused in this release');
  });

  it('shows an empty project as empty', async () => {
    serveList(LIST, []);
    await openProject();
    expect(await screen.findByTestId('credential-grants-empty')).toHaveTextContent('No grants match');
  });

  it.each([
    ['proposed', 'approve', 'Approve', 'can use the credential'],
    ['active', 'suspend', 'Suspend', 'A new approval starts the grant again'],
    ['active', 'revoke', 'Revoke', 'This is final.'],
  ])('changes a %s grant with %s after a confirmation', async (state, action, name, text) => {
    serveList(LIST, [{ ...GRANT, state }]);
    const writes = recordWrites('*/projects/00000007-0000-4000-8001-000000000000/credential_grants/*');
    await openProject();
    await screen.findByTestId(`credential-grants-row-${GRANT_ID}`);
    await userEvent.click(button(action));
    const dialog = await screen.findByTestId('credential-grants-confirm');
    expect(dialog).toHaveTextContent(text);
    expect(writes).toEqual([]);
    await userEvent.click(within(dialog).getByRole('button', { name }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.path.endsWith(`/projects/00000007-0000-4000-8001-000000000000/credential_grants/${GRANT_ID}:${action}`)).toBe(true);
  });

  it('keeps the confirmation open with the reason when the server refuses', async () => {
    serveList(LIST, [GRANT]);
    recordWrites('*/projects/00000007-0000-4000-8001-000000000000/credential_grants/*', { error: 'permission denied' }, 403);
    await openProject();
    await screen.findByTestId(`credential-grants-row-${GRANT_ID}`);
    await userEvent.click(button('approve'));
    await userEvent.click(within(await screen.findByTestId('credential-grants-confirm')).getByRole('button', { name: 'Approve' }));
    expect(await screen.findByTestId('credential-grants-confirm-error')).toHaveTextContent('permission denied');
  });

  it('does not offer Approve to the person who proposed the grant', async () => {
    signInAs('12');
    serveList(LIST, [GRANT]);
    await openProject();
    await screen.findByTestId(`credential-grants-row-${GRANT_ID}`);
    expect(button('approve')).toBeDisabled();
  });

  it('proposes a grant on the target of the chosen credential, and never shows the locator', async () => {
    serveList(LIST, []);
    serveList('*/console/agent_identities', [BINDING, { ...BINDING, id: `${BINDING_ID}-x`, state: 'revoked' }]);
    serveList('*/console/credential_references', [REFERENCE]);
    const toolkits = serveChoices('*/projects/:id/credential_grants/toolkits', [{ id: '00000055-0000-4000-8001-000000000000', name: 'Jira prod', detail: 'jira' }]);
    const writes = recordWrites(LIST, GRANT as never, 201);
    const queryClient = await openProject();
    await screen.findByTestId('credential-grants-empty');
    await userEvent.click(screen.getByTestId('credential-grants-create'));
    const dialog = await screen.findByTestId('credential-grant-create');
    const send = within(dialog).getByRole('button', { name: 'Send for approval' });
    await waitFor(() => expect(within(dialog).queryByText(/has no agent identity/)).toBeNull());
    await waitFor(() => expect(within(dialog).queryByText(/has no governed credential/)).toBeNull());
    await userEvent.click(within(dialog).getByRole('combobox', { name: /Agent identity/ }));
    expect(screen.getAllByRole('option')).toHaveLength(1);
    await userEvent.click(screen.getByRole('option', { name: /Agent 00000031-0000-4000-8001-000000000000/ }));
    await userEvent.click(within(dialog).getByRole('combobox', { name: /Credential/ }));
    await userEvent.click(await screen.findByRole('option', { name: /jira\.example\.com/ }));
    expect(document.body.textContent).not.toContain('vault-path-never-shown');
    const cached = JSON.stringify(queryClient.getQueryCache().getAll().map((query) => query.state.data));
    expect(cached).toContain('jira.example.com');
    expect(cached).not.toContain('vault-path-never-shown');
    expect(screen.getByTestId('credential-grant-project')).toHaveTextContent('Project 00000007…');
    await userEvent.click(screen.getByTestId('credential-grant-capability-reveal'));
    expect(screen.getByTestId('credential-grant-strong')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('credential-grant-capability-reveal'));
    expect(screen.queryByTestId('credential-grant-strong')).toBeNull();
    await pick('credential-grant-toolkit', 'Jira prod (jira)');
    expect(toolkits[0]?.get('limit')).toBe('25');
    setField('credential-grant-operations', 'read issues');
    expect(send).toBeDisabled();
    setField('credential-grant-operations', 'jira.issue.read\njira.issue.search');
    setField('credential-grant-expires', '2020-01-01T00:00');
    expect(send).toBeDisabled();
    const until = tomorrow();
    setField('credential-grant-expires', until);
    await userEvent.click(screen.getByTestId('credential-grant-audit'));
    await userEvent.click(send);
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.body).toEqual({
      agent_binding_id: BINDING_ID,
      toolkit_id: '00000055-0000-4000-8001-000000000000',
      credential_reference_id: REFERENCE_ID,
      target_binding_id: TARGET_ID,
      capabilities: ['use'],
      operation_scopes: ['jira.issue.read', 'jira.issue.search'],
      obligations: ['audit.sync'],
      expires_at: new Date(until).toISOString(),
    });
  }, 30_000);

  it('says when the choices of the form cannot be read', async () => {
    serveList(LIST, []);
    refuseList('*/console/agent_identities', 403, 'permission denied');
    serveList('*/console/credential_references', []);
    await openProject();
    await screen.findByTestId('credential-grants-empty');
    await userEvent.click(screen.getByTestId('credential-grants-create'));
    expect(await screen.findByTestId('credential-grant-choices-error')).toBeInTheDocument();
  });

  it('is view only at the read level', async () => {
    serveConsoleLevel('read', 'agent-registry');
    serveList(LIST, [{ ...GRANT, state: 'active' }]);
    await openProject();
    await screen.findByTestId(`credential-grants-row-${GRANT_ID}`);
    await findViewOnlyNotice();
    expect(enabledWriteControls()).toEqual([]);
  });

  it.each([
    [404, 'off', 'not enabled on this deployment'],
    [403, 'forbidden', 'No role has it by default'],
    [500, 'error', 'could not be loaded'],
  ])('tells a %s answer apart', async (status, state, text) => {
    refuseList(LIST, status, status === 500 ? '' : 'refused');
    await openProject();
    expect(await screen.findByTestId(`credential-grants-${state}`)).toHaveTextContent(text);
    expect(screen.getByTestId('credential-grants-create')).toBeDisabled();
  });
});
