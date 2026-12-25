/**
 * Resolve in a signal's drawer (ADR-0058 E7.3, issue 2431): it shows only
 * with the re-identification console action, a reason is required (and a
 * hold for `legal_hold`), and the answer is shown in the drawer only: it is
 * not in the query cache, and it does not outlive the signal.
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetSecuritySignalResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalDetail } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { setActions } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { ADMIN_ACTION } from './adminItemIds';
import { SecuritySignalReidentify } from './SecuritySignalReidentify';
import { SIGNAL_ACTION } from './securitySignalAccess';

const ACTOR = '3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31';

const SIGNAL: SecuritySignalDetail = {
  ...getGetSecuritySignalResponseMock(),
  derived: false,
  actor: { type: 'user', id: ACTOR, role: 'subject' },
  target: { type: 'application', id: '00000031-0000-4000-8001-000000000000' },
  signal: { ...getGetSecuritySignalResponseMock().signal, provenance: undefined },
};

const PERSON = {
  signal_id: SIGNAL.signal_id,
  role: 'actor',
  outcome: 'resolved',
  person: { user_id: '00000042-0000-4000-8001-000000000000', display_name: 'Ada Lovelace', email: 'ada@example.com' },
};

interface Call {
  readonly body: unknown;
}

function serveReidentify(answer: () => Response): Call[] {
  const calls: Call[] = [];
  server.use(
    http.post('*/admin/security_signals/administration/reidentify', async ({ request }) => {
      calls.push({ body: JSON.parse(await request.text()) });
      return answer();
    }),
  );
  return calls;
}

/** What the test's client holds: the query cache, and the data of every mutation it keeps. */
let cachedKeys: () => string[] = () => [];
let mutationData: () => string[] = () => [];
function CacheProbe() {
  const client = useQueryClient();
  cachedKeys = () => client.getQueryCache().getAll().map((query) => JSON.stringify(query.queryKey) + JSON.stringify(query.state.data ?? null));
  mutationData = () => client.getMutationCache().getAll().map((mutation) => JSON.stringify(mutation.state.data ?? null));
  return null;
}

function render(detail: SecuritySignalDetail = SIGNAL) {
  return renderAdminRoute(<><CacheProbe /><SecuritySignalReidentify detail={detail} /></>);
}

async function openDialog(role = 'actor') {
  fireEvent.click(await screen.findByTestId(`security-signal-reidentify-${role}`));
  return screen.findByTestId('security-signal-reidentify-dialog');
}

function confirmButton(dialog: HTMLElement): HTMLElement {
  return within(dialog).getByRole('button', { name: 'Resolve' });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  setActions([SIGNAL_ACTION.reidentify]);
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Resolve', () => {
  it('is not shown without the re-identification action', async () => {
    setActions([SIGNAL_ACTION.review, SIGNAL_ACTION.evidenceRead]);
    render();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('security-signal-reidentify')).not.toBeInTheDocument();
  });

  it('offers one Resolve per person the signal names', async () => {
    render({
      ...SIGNAL,
      target: { type: 'user', id: '7a1c2b3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d' },
      signal: { ...SIGNAL.signal, provenance: { kind: 'attachment', author: '8b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e' } },
    });
    expect(await screen.findByTestId('security-signal-reidentify-actor')).toBeInTheDocument();
    expect(screen.getByTestId('security-signal-reidentify-affected')).toBeInTheDocument();
    expect(screen.getByTestId('security-signal-reidentify-author')).toBeInTheDocument();
  });

  it('shows nothing for a signal that names no person', async () => {
    render({ ...SIGNAL, actor: { type: 'agent', id: '00000031-0000-4000-8001-000000000000', role: 'subject' } });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('security-signal-reidentify')).not.toBeInTheDocument();
  });

  it('requires a reason, then shows the person in the drawer only', async () => {
    const calls = serveReidentify(() => HttpResponse.json(PERSON, { headers: { 'Cache-Control': 'no-store' } }));
    render();
    const dialog = await openDialog();
    expect(confirmButton(dialog)).toBeDisabled();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'incident_investigation' } });
    await waitFor(() => expect(confirmButton(dialog)).toBeEnabled());
    fireEvent.click(confirmButton(dialog));
    const answer = await screen.findByTestId('security-signal-reidentify-answer');
    expect(answer).toHaveTextContent('Ada Lovelace');
    expect(answer).toHaveTextContent('ada@example.com');
    expect(calls).toEqual([{ body: { signal_id: SIGNAL.signal_id, role: 'actor', reason_code: 'incident_investigation' } }]);
    // Not in the query cache, not in the address.
    expect(cachedKeys().join(' ')).not.toContain('ada@example.com');
    expect(window.location.href).not.toContain('ada');
  });

  it('asks for the hold with legal_hold and sends it', async () => {
    const calls = serveReidentify(() => HttpResponse.json(PERSON));
    render();
    const dialog = await openDialog();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'legal_hold' } });
    const hold = await screen.findByTestId('security-signal-reidentify-dialog-hold');
    expect(confirmButton(dialog)).toBeDisabled();
    fireEvent.change(hold, { target: { value: 'abc' } });
    expect(confirmButton(dialog)).toBeDisabled();
    // Past 2^53 a number would be rounded to another hold: refused as typed.
    fireEvent.change(hold, { target: { value: '900719925474099312' } });
    expect(confirmButton(dialog)).toBeDisabled();
    fireEvent.change(hold, { target: { value: '17' } });
    await waitFor(() => expect(confirmButton(dialog)).toBeEnabled());
    fireEvent.click(confirmButton(dialog));
    await screen.findByTestId('security-signal-reidentify-answer');
    expect(calls[0]?.body).toEqual({ signal_id: SIGNAL.signal_id, role: 'actor', reason_code: 'legal_hold', hold_id: '00000017-0000-4000-8001-000000000000' });
  });

  it('does not ask for the hold list without the right to read it', async () => {
    let listed = 0;
    server.use(http.get('*/admin/legal_holds', () => { listed += 1; return HttpResponse.json({ holds: [] }); }));
    render();
    await openDialog();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'legal_hold' } });
    expect(await screen.findByTestId('security-signal-reidentify-dialog-hold')).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(listed).toBe(0);
  });

  it('keeps one answer per person', async () => {
    serveReidentify(() => HttpResponse.json(PERSON));
    const author = { ...PERSON, role: 'author', person: { user_id: '00000043-0000-4000-8001-000000000000', display_name: 'Grace Hopper', email: 'grace@example.com' } };
    render({ ...SIGNAL, signal: { ...SIGNAL.signal, provenance: { kind: 'attachment', author: '8b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e' } } });
    let dialog = await openDialog('actor');
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'other' } });
    fireEvent.click(confirmButton(dialog));
    await screen.findByTestId('security-signal-reidentify-answer');
    await waitFor(() => expect(screen.queryByTestId('security-signal-reidentify-dialog')).not.toBeInTheDocument());
    serveReidentify(() => HttpResponse.json(author));
    dialog = await openDialog('author');
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'other' } });
    fireEvent.click(confirmButton(dialog));
    await waitFor(() => expect(screen.getAllByTestId('security-signal-reidentify-answer')).toHaveLength(2));
    const answers = screen.getAllByTestId('security-signal-reidentify-answer');
    expect(answers.map((answer) => answer.getAttribute('data-role'))).toEqual(['actor', 'author']);
  });

  it('lists the active user holds for a caller who manages them', async () => {
    setActions([SIGNAL_ACTION.reidentify, ADMIN_ACTION.legalHoldManage]);
    const hold = { scope: 'user', project_id: null, agent_id: null, user_id: '00000042-0000-4000-8001-000000000000', reason: 'matter', created_by: '00000001-0000-4000-8001-000000000000', created_at: '2026-12-01T00:00:00Z', released_by: null, released_at: null, release_reason: null, active: true };
    server.use(
      http.get('*/admin/legal_holds', () => HttpResponse.json({ holds: [{ ...hold, id: '00000005-0000-4000-8001-000000000000' }, { ...hold, id: '00000006-0000-4000-8001-000000000000', scope: 'project', user_id: null, project_id: '00000003-0000-4000-8001-000000000000' }] })),
    );
    render();
    await openDialog();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'legal_hold' } });
    fireEvent.mouseDown(await screen.findByRole('combobox', { name: /Legal hold/ }));
    expect(await screen.findByRole('option', { name: 'Hold 5' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'Hold 6' })).not.toBeInTheDocument();
  });

  it('says an erased person names nobody', async () => {
    serveReidentify(() => HttpResponse.json({ ...PERSON, outcome: 'erased', person: null }));
    render();
    const dialog = await openDialog();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'other' } });
    fireEvent.click(confirmButton(dialog));
    expect(await screen.findByTestId('security-signal-reidentify-answer')).toHaveAttribute('data-outcome', 'erased');
  });

  it('shows a refused reason as a message and keeps nobody', async () => {
    serveReidentify(() => HttpResponse.json({ error: 'the stated reason does not allow this person to be resolved' }, { status: 403 }));
    render();
    const dialog = await openDialog();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'routine_review' } });
    fireEvent.click(confirmButton(dialog));
    expect(await screen.findByTestId('security-signal-reidentify-dialog-error')).toHaveTextContent('does not allow');
    expect(screen.queryByTestId('security-signal-reidentify-answer')).not.toBeInTheDocument();
  });

  it('forgets the answer when the drawer moves to another signal', async () => {
    serveReidentify(() => HttpResponse.json(PERSON));
    function Switching() {
      const [detail, setDetail] = useState(SIGNAL);
      return (
        <>
          <CacheProbe />
          <button type="button" onClick={() => setDetail({ ...SIGNAL, signal_id: '9c1b7c52-4c1e-4f7a-9d55-2f1c8a6e7b10' })}>next</button>
          <SecuritySignalReidentify detail={detail} />
        </>
      );
    }
    renderAdminRoute(<Switching />);
    const dialog = await openDialog();
    fireEvent.change(screen.getByTestId('security-signal-reidentify-dialog-reason'), { target: { value: 'other' } });
    fireEvent.click(confirmButton(dialog));
    await screen.findByTestId('security-signal-reidentify-answer');
    await waitFor(() => expect(screen.queryByTestId('security-signal-reidentify-dialog')).not.toBeInTheDocument());
    fireEvent.click(screen.getByRole('button', { name: 'next', hidden: true }));
    await waitFor(() => expect(screen.queryByTestId('security-signal-reidentify-answer')).not.toBeInTheDocument());
    // Not kept in the mutation cache either once nothing shows it.
    await waitFor(() => expect(mutationData().join(' ')).not.toContain('ada@example.com'));
  });
});
