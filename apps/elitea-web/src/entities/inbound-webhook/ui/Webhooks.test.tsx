import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { Webhooks } from './Webhooks';

/**
 * The Webhooks section (ADR-0069), driven through msw against the real
 * generated client with RAW server bodies: the list never carries a secret,
 * the secret comes once in the answer of a write, and an old trigger is
 * read only except revoke.
 */

const ADDRESS = '/api/v2/hooks/4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10';
const PROJECT = '00000009-0000-4000-8001-000000000000';
const AGENT = '00000007-0000-4000-8001-000000000000';
const VERSION = '00000012-0000-4000-8001-000000000000';
const OTHER_VERSION = '00000013-0000-4000-8001-000000000000';

function hook(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: '4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10',
    name: 'Alerts',
    description: 'Runs when the monitor fires.',
    application_id: AGENT,
    version_id: VERSION,
    target_kind: 'agent',
    state: 'active',
    owner_id: '00000041-0000-4000-8001-000000000000',
    address: ADDRESS,
    auth_mode: 'token',
    provider: 'custom',
    allow_variable_overrides: false,
    on_approval_required: 'notify_and_wait',
    created_by: '00000041-0000-4000-8001-000000000000',
    created_at: '2026-12-23T09:00:00Z',
    last_used_at: '2026-12-24T10:30:00Z',
    ...over,
  };
}

interface Served {
  readonly calls: { path: string; body: unknown }[];
}

interface Fixtures {
  readonly list?: Record<string, unknown>[];
  readonly legacy?: Record<string, unknown>;
  readonly truncated?: boolean;
  /** The list read fails with this status. */
  readonly listStatus?: number;
  /** The answer of a write: a status and a body, by the last path segment. */
  readonly answers?: Record<string, { status: number; body: unknown }>;
}

function serve(fixtures: Fixtures = {}): Served {
  const served: Served = { calls: [] };
  const answer = async (key: string, request: Request, fallback: unknown, status = 200): Promise<Response> => {
    const text = await request.text();
    served.calls.push({ path: key, body: text === '' ? undefined : JSON.parse(text) });
    const chosen = fixtures.answers?.[key];
    return HttpResponse.json((chosen?.body ?? fallback) as Record<string, unknown>, { status: chosen?.status ?? status });
  };
  server.use(
    http.get('*/projects/:projectId/application_versions/:versionId/inbound_webhooks', () =>
      fixtures.listStatus === undefined
        ? HttpResponse.json({ items: fixtures.list ?? [], truncated: fixtures.truncated ?? false })
        : HttpResponse.json({ error: 'down' }, { status: fixtures.listStatus }),
    ),
    http.post('*/projects/:projectId/application_versions/:versionId/inbound_webhooks', ({ request }) =>
      answer('create', request, hook({ secret: 'whsec_once' }), 201),
    ),
    http.post('*/projects/:projectId/inbound_webhooks/:id\\:pause', ({ request }) => answer('pause', request, hook({ state: 'paused' }))),
    http.post('*/projects/:projectId/inbound_webhooks/:id\\:resume', ({ request }) => answer('resume', request, hook())),
    http.post('*/projects/:projectId/inbound_webhooks/:id\\:rotate', ({ request }) =>
      answer('rotate', request, hook({ secret: 'whsec_rotated', previous_secret_valid_until: '2026-12-25T09:00:00Z' })),
    ),
    http.post('*/projects/:projectId/inbound_webhooks/:id\\:regenerate', ({ request }) =>
      answer('regenerate', request, hook({ secret: 'whsec_regenerated' })),
    ),
    http.post('*/projects/:projectId/inbound_webhooks/:id\\:move_to_version', ({ request }) =>
      answer('move', request, hook({ version_id: OTHER_VERSION })),
    ),
    http.delete('*/projects/:projectId/inbound_webhooks/:id', ({ request }) => answer('revoke', request, hook({ state: 'revoked' }))),
    http.get('*/pipeline_triggers/prompt_lib/:projectId/:versionId', () => HttpResponse.json(fixtures.legacy ?? { configured: false })),
    http.delete('*/pipeline_triggers/prompt_lib/:projectId/:versionId', ({ request }) =>
      answer('revoke-legacy', request, { configured: true, revoked_at: '2026-12-25T09:00:00Z' }),
    ),
    http.post('*/pipeline_triggers/prompt_lib/:projectId/:versionId', ({ request }) => answer('legacy-create', request, {}, 409)),
    http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', () =>
      HttpResponse.json({
        id: AGENT,
        name: 'Agent',
        versions: [
          { id: VERSION, name: 'base', status: 'draft', agent_type: 'openai', created_at: '2026-12-01T00:00:00Z' },
          { id: OTHER_VERSION, name: 'v2', status: 'published', agent_type: 'openai', created_at: '2026-12-02T00:00:00Z' },
        ],
      }),
    ),
  );
  return served;
}

function renderSection(isReadOnly = false): void {
  renderWithQueryAndTheme(<Webhooks projectId={PROJECT} versionId={VERSION} kind="agent" isReadOnly={isReadOnly} />);
}

async function openRowMenu(name: string, item: string): Promise<void> {
  await userEvent.click(await screen.findByRole('button', { name: `Actions for ${name}` }));
  await userEvent.click(await screen.findByRole('menuitem', { name: item }));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Webhooks list', () => {
  it('shows the webhook, its state and its last call, and never a secret', async () => {
    serve({ list: [hook()] });
    renderSection();
    const row = await screen.findByTestId('inbound-webhook-row-4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10');
    expect(within(row).getByText('Alerts')).toBeInTheDocument();
    expect(within(row).getByText('Active')).toBeInTheDocument();
    expect(within(row).getByText(/\/api\/v2\/hooks\/4b0e0c1a/)).toBeInTheDocument();
    expect(within(row).queryByText(/whsec_/)).not.toBeInTheDocument();
  });

  it('says why a suspended webhook is suspended and what to do', async () => {
    serve({ list: [hook({ state: 'suspended', suspended_reason: 'owner_access' })] });
    renderSection();
    const note = await screen.findByTestId('inbound-webhook-note-4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10');
    expect(note).toHaveTextContent('its owner can no longer run this version');
    expect(note).toHaveTextContent('choose Resume');
  });

  it('says so when the list stopped at 500', async () => {
    serve({ list: [hook()], truncated: true });
    renderSection();
    expect(await screen.findByTestId('inbound-webhooks-truncated')).toHaveTextContent('Only the newest 500');
  });

  it('does not say the list stopped when it did not', async () => {
    serve({ list: [hook()] });
    renderSection();
    await screen.findByTestId('inbound-webhook-row-4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10');
    expect(screen.queryByTestId('inbound-webhooks-truncated')).not.toBeInTheDocument();
  });

  it('shows the load error when the list cannot be read', async () => {
    serve({ listStatus: 500 });
    renderSection();
    expect(await screen.findByTestId('inbound-webhooks-load-error')).toHaveTextContent('could not be loaded');
  });

  it('draws nothing until the version is known', () => {
    serve();
    renderWithQueryAndTheme(<Webhooks projectId={PROJECT} versionId={undefined} kind="agent" isReadOnly={false} />);
    expect(screen.queryByTestId('inbound-webhooks')).not.toBeInTheDocument();
  });

  it('names the address a copy button copies, starting with its visible text', async () => {
    serve({ list: [hook()] });
    renderSection();
    expect(await screen.findByRole('button', { name: 'Copy address of Alerts' })).toHaveTextContent('Copy address');
  });

  it('turns every control off for a person who may only read', async () => {
    serve({ list: [hook()] });
    renderSection(true);
    expect(await screen.findByTestId('inbound-webhook-create')).toBeDisabled();
    expect(await screen.findByRole('button', { name: 'Actions for Alerts' })).toBeDisabled();
  });
});

describe('create', () => {
  it('sends the chosen name and mode to the new route, then shows the secret once', async () => {
    const served = serve();
    renderSection();
    await userEvent.click(await screen.findByTestId('inbound-webhook-create'));
    const dialog = await screen.findByTestId('inbound-webhook-create-dialog');
    await userEvent.type(within(dialog).getByTestId('inbound-webhook-name'), 'Alerts');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Create webhook' }));

    const secretDialog = await screen.findByTestId('inbound-webhook-secret-dialog');
    expect(within(secretDialog).getByTestId('inbound-webhook-secret-value')).toHaveTextContent('whsec_once');
    expect(within(secretDialog).getByTestId('inbound-webhook-secret-once')).toBeInTheDocument();
    // Each copy button names what it copies, and starts with its visible word.
    expect(within(secretDialog).getByRole('button', { name: 'Copy secret' })).toBeInTheDocument();
    expect(within(secretDialog).getByRole('button', { name: 'Copy address' })).toBeInTheDocument();
    expect(served.calls.find((call) => call.path === 'create')?.body).toMatchObject({
      name: 'Alerts',
      target_kind: 'agent',
      type: 'custom',
      auth_mode: 'token',
      on_approval_required: 'notify_and_wait',
      allow_variable_overrides: false,
    });
    expect(served.calls.some((call) => call.path === 'legacy-create')).toBe(false);

    await userEvent.click(within(secretDialog).getByTestId('inbound-webhook-secret-done'));
    await waitFor(() => expect(screen.queryByTestId('inbound-webhook-secret-dialog')).not.toBeInTheDocument());
    expect(screen.queryByText('whsec_once')).not.toBeInTheDocument();
  });

  it('cannot be sent without a name', async () => {
    serve();
    renderSection();
    await userEvent.click(await screen.findByTestId('inbound-webhook-create'));
    const dialog = await screen.findByTestId('inbound-webhook-create-dialog');
    expect(within(dialog).getByRole('button', { name: 'Create webhook' })).toBeDisabled();
  });

  it('lists the connections a run with nobody to sign in cannot use, and stays open', async () => {
    serve({
      answers: {
        create: {
          status: 422,
          body: {
            error: 'connections refused',
            code: 'webhook_connections_refused',
            connections: [{ tool_id: '00000005-0000-4000-8001-000000000000', toolkit_type: 'github', reason: 'sign_in_needed', message: 'x' }],
          },
        },
      },
    });
    renderSection();
    await userEvent.click(await screen.findByTestId('inbound-webhook-create'));
    const dialog = await screen.findByTestId('inbound-webhook-create-dialog');
    await userEvent.type(within(dialog).getByTestId('inbound-webhook-name'), 'Alerts');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Create webhook' }));
    expect(await within(dialog).findByTestId('inbound-webhook-connections')).toHaveTextContent('github (tool 00000005…): A person must sign in to use it');
    expect(screen.queryByTestId('inbound-webhook-secret-dialog')).not.toBeInTheDocument();
  });

  it.each([
    [409, 'webhook_name_taken', 'Another webhook of this version has this name'],
    [403, 'webhook_run_permission_required', 'you may not run this version'],
  ])('shows the text for %s %s inside the dialog', async (status, code, text) => {
    serve({ answers: { create: { status, body: { error: 'x', code } } } });
    renderSection();
    await userEvent.click(await screen.findByTestId('inbound-webhook-create'));
    const dialog = await screen.findByTestId('inbound-webhook-create-dialog');
    await userEvent.type(within(dialog).getByTestId('inbound-webhook-name'), 'Alerts');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Create webhook' }));
    expect(await within(dialog).findByTestId('inbound-webhook-error')).toHaveTextContent(text);
  });

  it('asks for the GitLab signing token before it can be sent', async () => {
    const served = serve();
    renderSection();
    await userEvent.click(await screen.findByTestId('inbound-webhook-create'));
    const dialog = await screen.findByTestId('inbound-webhook-create-dialog');
    await userEvent.type(within(dialog).getByTestId('inbound-webhook-name'), 'Repo');
    await userEvent.click(within(dialog).getByRole('combobox', { name: 'Sender' }));
    await userEvent.click(await screen.findByRole('option', { name: 'GitLab' }));
    await userEvent.click(within(dialog).getByRole('combobox', { name: 'Authentication' }));
    await userEvent.click(await screen.findByRole('option', { name: 'Signed body (Standard Webhooks)' }));
    expect(within(dialog).getByRole('button', { name: 'Create webhook' })).toBeDisabled();
    await userEvent.type(within(dialog).getByTestId('inbound-webhook-signing-token'), 'whsec_gitlab');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Create webhook' }));
    await screen.findByTestId('inbound-webhook-secret-dialog');
    expect(served.calls.find((call) => call.path === 'create')?.body).toMatchObject({
      type: 'gitlab',
      auth_mode: 'standard_webhooks_hmac',
      secret: 'whsec_gitlab',
    });
  });
});

describe('actions', () => {
  it('pauses an active webhook and resumes a paused one without a question', async () => {
    const served = serve({ list: [hook()] });
    renderSection();
    await openRowMenu('Alerts', 'Pause');
    await waitFor(() => expect(served.calls.some((call) => call.path === 'pause')).toBe(true));
  });

  it('resumes a paused webhook straight away', async () => {
    const served = serve({ list: [hook({ state: 'paused' })] });
    renderSection();
    expect(await screen.findByTestId('inbound-webhook-note-4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10')).toHaveTextContent('Paused');
    await openRowMenu('Alerts', 'Resume');
    await waitFor(() => expect(served.calls.some((call) => call.path === 'resume')).toBe(true));
    expect(screen.queryByTestId('inbound-webhook-resume-dialog')).not.toBeInTheDocument();
  });

  it('resumes a suspended webhook with a new secret, after saying so', async () => {
    const served = serve({
      list: [hook({ state: 'suspended', suspended_reason: 'owner_access' })],
      answers: { resume: { status: 200, body: hook({ secret: 'whsec_new' }) } },
    });
    renderSection();
    await openRowMenu('Alerts', 'Resume with a new secret');
    const dialog = await screen.findByTestId('inbound-webhook-resume-dialog');
    expect(dialog).toHaveTextContent('the old secret stops working');
    expect(served.calls.some((call) => call.path === 'resume')).toBe(false);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Resume with a new secret' }));
    expect(await screen.findByTestId('inbound-webhook-secret-value')).toHaveTextContent('whsec_new');
  });

  it('rotates with an overlap of 24 hours by default and shows the end of the overlap', async () => {
    const served = serve({ list: [hook()] });
    renderSection();
    await openRowMenu('Alerts', 'Rotate secret');
    const dialog = await screen.findByTestId('inbound-webhook-rotate-dialog');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Rotate secret' }));
    expect(await screen.findByTestId('inbound-webhook-secret-value')).toHaveTextContent('whsec_rotated');
    expect(screen.getByTestId('inbound-webhook-secret-overlap')).toBeInTheDocument();
    expect(served.calls.find((call) => call.path === 'rotate')?.body).toEqual({ overlap_hours: 24 });
  });

  it('refuses an overlap above 168 hours before it is sent', async () => {
    serve({ list: [hook()] });
    renderSection();
    await openRowMenu('Alerts', 'Rotate secret');
    const dialog = await screen.findByTestId('inbound-webhook-rotate-dialog');
    await userEvent.clear(within(dialog).getByTestId('inbound-webhook-overlap'));
    await userEvent.type(within(dialog).getByTestId('inbound-webhook-overlap'), '169');
    expect(within(dialog).getByRole('button', { name: 'Rotate secret' })).toBeDisabled();
  });

  it('shows the rotation-in-progress text and keeps the dialog open', async () => {
    serve({
      list: [hook()],
      answers: { rotate: { status: 409, body: { error: 'x', code: 'webhook_rotation_in_progress' } } },
    });
    renderSection();
    await openRowMenu('Alerts', 'Rotate secret');
    const dialog = await screen.findByTestId('inbound-webhook-rotate-dialog');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Rotate secret' }));
    expect(await within(dialog).findByTestId('inbound-webhook-error')).toHaveTextContent('A rotation is already running');
  });

  it('regenerates only after saying that the old secret stops at once', async () => {
    const served = serve({ list: [hook()] });
    renderSection();
    await openRowMenu('Alerts', 'Regenerate secret');
    const dialog = await screen.findByTestId('inbound-webhook-regenerate-dialog');
    expect(dialog).toHaveTextContent('stops working at once');
    expect(served.calls.some((call) => call.path === 'regenerate')).toBe(false);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Regenerate secret' }));
    expect(await screen.findByTestId('inbound-webhook-secret-value')).toHaveTextContent('whsec_regenerated');
  });

  it('moves the webhook to another version of the same agent', async () => {
    const served = serve({ list: [hook()] });
    renderSection();
    await openRowMenu('Alerts', 'Move to version');
    const dialog = await screen.findByTestId('inbound-webhook-move-dialog');
    await userEvent.click(await within(dialog).findByRole('combobox', { name: 'Version' }));
    // The version it is on is not offered.
    expect(screen.queryByRole('option', { name: 'base' })).not.toBeInTheDocument();
    await userEvent.click(await screen.findByRole('option', { name: 'v2' }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Move' }));
    await waitFor(() => expect(served.calls.find((call) => call.path === 'move')?.body).toEqual({ version_id: OTHER_VERSION }));
  });

  it('revokes only after the person confirms', async () => {
    const served = serve({ list: [hook()] });
    renderSection();
    await openRowMenu('Alerts', 'Revoke');
    const dialog = await screen.findByTestId('inbound-webhook-revoke-dialog');
    expect(served.calls.some((call) => call.path === 'revoke')).toBe(false);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(served.calls.some((call) => call.path === 'revoke')).toBe(false);
    await openRowMenu('Alerts', 'Revoke');
    await userEvent.click(within(await screen.findByTestId('inbound-webhook-revoke-dialog')).getByRole('button', { name: 'Revoke' }));
    await waitFor(() => expect(served.calls.some((call) => call.path === 'revoke')).toBe(true));
  });

  it('says that only the owner may change a webhook when the server answers 403', async () => {
    serve({ list: [hook()], answers: { pause: { status: 403, body: { error: 'x', code: 'webhook_not_owner' } } } });
    renderSection();
    await openRowMenu('Alerts', 'Pause');
    expect(await screen.findByTestId('inbound-webhook-error')).toHaveTextContent('Only the owner of a webhook can change it');
  });
});

describe('the old trigger', () => {
  const LEGACY = {
    configured: true,
    url: `/api/v2/pipeline_trigger/${PROJECT}/ab12cd34`,
    auth_mode: 'token',
    provider: 'custom',
    created_at: '2026-02-01T10:00:00Z',
    last_used_at: '2026-02-02T11:30:00Z',
  };

  it('is marked as ending at the switch, shows its last call, and offers revoke only', async () => {
    serve({ legacy: LEGACY });
    renderSection();
    const legacy = await screen.findByTestId('inbound-webhook-legacy');
    expect(within(legacy).getByTestId('inbound-webhook-legacy-ends')).toHaveTextContent('Ends at the switch');
    expect(within(legacy).getByTestId('inbound-webhook-legacy-last')).not.toHaveTextContent('Never');
    expect(within(legacy).getAllByRole('button')).toHaveLength(1);
    expect(within(legacy).getByRole('button', { name: 'Revoke old trigger' })).toBeEnabled();
  });

  it('is revoked after a confirmation, on the old route', async () => {
    const served = serve({ legacy: LEGACY });
    renderSection();
    await userEvent.click(await screen.findByTestId('inbound-webhook-legacy-revoke'));
    const dialog = await screen.findByTestId('inbound-webhook-legacy-revoke-dialog');
    expect(served.calls.some((call) => call.path === 'revoke-legacy')).toBe(false);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Revoke' }));
    await waitFor(() => expect(served.calls.some((call) => call.path === 'revoke-legacy')).toBe(true));
  });

  it('is not shown once it is revoked', async () => {
    serve({ legacy: { ...LEGACY, revoked_at: '2026-02-03T09:00:00Z' } });
    renderSection();
    await screen.findByTestId('inbound-webhooks');
    expect(screen.queryByTestId('inbound-webhook-legacy')).not.toBeInTheDocument();
  });
});
