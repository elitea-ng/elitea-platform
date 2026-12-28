/**
 * The break-glass banner (ADR-0059 decision 5, "Loud"; decision 6, the
 * failure states; R3.10b, issue 2617): a countdown from the capability
 * document, its warning state under five minutes, its ended state at the
 * expiry with the page's mutation controls disabled, and no banner after
 * "End now".
 */
import type { ReactNode } from 'react';

import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import Button from '@mui/material/Button';
import { HttpResponse, http } from 'msw';

import type { AdminConsoleDocument, AdminConsoleElevation } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminWritable } from './AdminWritable';
import { BreakGlassBanner } from './BreakGlassBanner';
import { useAdminWriteControl } from './adminWriteAccess';
import { useSealedSessionEnded } from './api/adminBreakGlassApi';
import { renderAdminRoute } from './__tests__/testRouter';

const ELEVATION_ID = '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a';

/**
 * The server's clock, on purpose days away from the browser's: a countdown
 * read from the browser's clock alone would show this elevation as long over.
 */
const SERVER_NOW = Date.parse('2026-11-25T10:00:00Z');

function elevationEndingIn(seconds: number): AdminConsoleElevation {
  return {
    id: ELEVATION_ID,
    level: 'admin',
    expires_at: new Date(SERVER_NOW + seconds * 1000).toISOString(),
    server_time: new Date(SERVER_NOW).toISOString(),
  };
}

/** The document: `configuration` at `level` (or closed), and the elevation. */
function documentOf(level: 'write' | null, elevation: AdminConsoleElevation | null): AdminConsoleDocument {
  return {
    assistant_available: false,
    areas: [
      {
        id: 'security',
        label_key: 'pages.admin.console.area.security',
        items: [{ id: 'break-glass', label_key: 'pages.admin.console.item.break-glass', level: 'write' }],
      },
      ...(level === null
        ? []
        : [
            {
              id: 'platform',
              label_key: 'pages.admin.console.area.platform',
              items: [{ id: 'configuration', label_key: 'pages.admin.console.item.configuration', level }],
            },
          ]),
    ],
    actions: [],
    roles: [{ name: 'emergency_access', display_name: 'Emergency access', built_in: true }],
    elevation,
  };
}

/**
 * Serves the document of the moment: `elevated` while the elevation runs,
 * `after` once `ended()` says so. Every read of the console answers from the
 * same state, as the server does, however many times the page reads it.
 */
function serveConsole(
  elevated: AdminConsoleDocument,
  after: AdminConsoleDocument,
  ended: () => boolean,
): { reads: number } {
  const calls = { reads: 0 };
  server.use(
    http.get('*/console/capabilities', () => {
      calls.reads += 1;
      return HttpResponse.json(ended() ? after : elevated);
    }),
  );
  return calls;
}

/** A page control under the read-only wrapper, as every admin page has. */
function SaveProbe(): ReactNode {
  const control = useAdminWriteControl();
  return (
    <Button disabled={control.disabled} data-testid="probe-save">
      Save
    </Button>
  );
}

/** What AdminLayout does with the flag: the console is replaced when the session ended. */
function SignedOutProbe(): ReactNode {
  const ended = useSealedSessionEnded();
  return <span data-testid="break-glass-signed-out-probe">{ended ? 'ended' : 'live'}</span>;
}

function renderConsole(): void {
  renderAdminRoute(
    <>
      <SignedOutProbe />
      <BreakGlassBanner />
      <AdminWritable itemId="configuration">
        <SaveProbe />
      </AdminWritable>
    </>,
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the break-glass banner', () => {
  it('counts down from the expiry of the document against the server time in it', async () => {
    serveConsole(documentOf('write', elevationEndingIn(3600)), documentOf(null, null), () => false);
    renderConsole();
    const banner = await screen.findByTestId('break-glass-banner');
    expect(banner).toHaveAttribute('data-state', 'active');
    expect(screen.getByTestId('break-glass-banner-text')).toHaveTextContent(
      /Break-glass elevation at the Platform administrator level: (1 h 00 min|59 min \d\d s) left\./,
    );
    expect(screen.getByTestId('break-glass-banner-end')).toBeEnabled();
  });

  it('changes state under five minutes', async () => {
    serveConsole(documentOf('write', elevationEndingIn(4 * 60)), documentOf(null, null), () => false);
    renderConsole();
    const banner = await screen.findByTestId('break-glass-banner');
    expect(banner).toHaveAttribute('data-state', 'expiring');
    expect(screen.getByTestId('break-glass-banner-text')).toHaveTextContent(/ends in [34] min \d\d s/);
  });

  it('says the elevation ended at the expiry, and the page turns read-only without a reload', async () => {
    // Elevated with two seconds left; after the expiry, the document opens
    // the page no more.
    const expiry = Date.now() + 2000;
    serveConsole(documentOf('write', elevationEndingIn(2)), documentOf(null, null), () => Date.now() >= expiry);
    renderConsole();
    expect(await screen.findByTestId('break-glass-banner')).toHaveAttribute('data-state', 'expiring');
    await waitFor(() => expect(screen.getByTestId('probe-save')).toBeEnabled());

    await waitFor(() => expect(screen.getByTestId('break-glass-banner')).toHaveAttribute('data-state', 'ended'), {
      timeout: 5000,
    });
    await waitFor(() => expect(screen.getByTestId('probe-save')).toBeDisabled());
    expect(screen.getByTestId('break-glass-banner')).toHaveTextContent('The break-glass elevation ended.');
  });

  it('is gone after End now', async () => {
    const user = userEvent.setup();
    const ends: string[] = [];
    serveConsole(documentOf('write', elevationEndingIn(3600)), documentOf(null, null), () => ends.length > 0);
    server.use(
      http.post('*/console/access/elevations/:id/end', ({ params }) => {
        ends.push(String(params.id));
        return HttpResponse.json({ id: ELEVATION_ID, state: 'review_pending' });
      }),
    );
    renderConsole();
    await user.click(await screen.findByTestId('break-glass-banner-end'));
    await waitFor(() => expect(ends).toEqual([ELEVATION_ID]));
    await waitFor(() => expect(screen.queryByTestId('break-glass-banner')).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByTestId('probe-save')).toBeDisabled());
  });

  it('leaves no ended notice after End now of an elevation that followed one that ran out', async () => {
    const user = userEvent.setup();
    const ends: string[] = [];
    const next: AdminConsoleElevation = { ...elevationEndingIn(3600), id: '0193a1c4-7a5e-7cc1-9a51-00000000000b' };
    const expiry = Date.now() + 2000;
    server.use(
      http.get('*/console/capabilities', () => {
        if (ends.length > 0) return HttpResponse.json(documentOf(null, null));
        return HttpResponse.json(documentOf('write', Date.now() >= expiry ? next : elevationEndingIn(2)));
      }),
      http.post('*/console/access/elevations/:id/end', ({ params }) => {
        ends.push(String(params.id));
        return HttpResponse.json({ id: String(params.id), state: 'review_pending' });
      }),
    );
    renderConsole();
    // The first runs out; the document read at its expiry holds the next one.
    await waitFor(() => expect(screen.getByTestId('break-glass-banner-text')).toHaveTextContent('left.'), {
      timeout: 5000,
    });
    await user.click(screen.getByTestId('break-glass-banner-end'));
    await waitFor(() => expect(ends).toEqual([next.id]));
    await waitFor(() => expect(screen.queryByTestId('break-glass-banner')).not.toBeInTheDocument());
  });

  it('shows nothing without an elevation', async () => {
    const calls = serveConsole(documentOf('write', null), documentOf('write', null), () => false);
    renderConsole();
    await waitFor(() => expect(calls.reads).toBe(1));
    await waitFor(() => expect(screen.getByTestId('probe-save')).toBeEnabled());
    expect(screen.queryByTestId('break-glass-banner')).not.toBeInTheDocument();
  });

  it('keeps the reason on screen when End now is refused, although the document is read again', async () => {
    const user = userEvent.setup();
    let reads = 0;
    server.use(
      // Every read answers a new server time, as the server's clock moves:
      // the banner is rebuilt from each new document.
      http.get('*/console/capabilities', () => {
        reads += 1;
        const elevation = { ...elevationEndingIn(3600), server_time: new Date(SERVER_NOW + reads * 1000).toISOString() };
        return HttpResponse.json(documentOf('write', elevation));
      }),
      http.post('*/console/access/elevations/:id/end', () =>
        HttpResponse.json({ error: { code: 'unauthenticated', message: 'authentication required' } }, { status: 401 }),
      ),
    );
    renderConsole();
    const end = await screen.findByTestId('break-glass-banner-end');
    const readsAtClick = reads;
    await user.click(end);
    // The document is read again after the refusal, and the banner is rebuilt.
    await waitFor(() => expect(reads).toBeGreaterThan(readsAtClick));
    const reason = await screen.findByTestId('break-glass-banner-end-error');
    expect(reason).toHaveTextContent('Your sign-in has ended');
    expect(reason).toHaveAttribute('role', 'alert');
    // The banner stays, with its button, so the person can try again.
    expect(screen.getByTestId('break-glass-banner-end')).toBeEnabled();
  });

  it('says in words why the server refused the end', async () => {
    const user = userEvent.setup();
    serveConsole(documentOf('write', elevationEndingIn(3600)), documentOf('write', elevationEndingIn(3600)), () => false);
    server.use(
      http.post('*/console/access/elevations/:id/end', () =>
        HttpResponse.json({ code: 'elevation_end_forbidden', error: 'refused' }, { status: 403 }),
      ),
    );
    renderConsole();
    await user.click(await screen.findByTestId('break-glass-banner-end'));
    expect(await screen.findByTestId('break-glass-banner-end-error')).toHaveTextContent(
      'Only the holder or an approver can end this elevation.',
    );
  });

  it('marks a break-glass session as ended after End now, and reads the document no more', async () => {
    const user = userEvent.setup();
    const calls = serveConsole(
      documentOf('write', elevationEndingIn(3600)),
      documentOf('write', elevationEndingIn(3600)),
      () => false,
    );
    server.use(
      http.post('*/console/access/elevations/:id/end', ({ params }) =>
        HttpResponse.json({ id: String(params.id), state: 'review_pending', path: 'sealed' }),
      ),
    );
    renderConsole();
    await screen.findByTestId('break-glass-banner');
    const readsBefore = calls.reads;
    await user.click(screen.getByTestId('break-glass-banner-end'));
    await waitFor(() => expect(screen.getByTestId('break-glass-signed-out-probe')).toHaveTextContent('ended'));
    // The cookie is gone: another read of the document would be refused.
    expect(calls.reads).toBe(readsBefore);
  });
});

