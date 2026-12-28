/**
 * Console › Security › Break-glass › one review (ADR-0059 decision 5, "Review
 * after use"; R3.11, issue 2542), through the real admin router at
 * `/break-glass/reviews/$elevationId`, from the `v2.yaml` examples of
 * `getElevationReview` and `reviewElevation`.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import {
  getGetElevationReviewResponseMock,
  getReviewElevationResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { ElevationReview, ElevationReviewChange } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { ELEVATION_REVIEW_EXAMPLE } from '../../../e2e/fixtures/elevationReviewExample';

import { serveConsoleLevel, serveConsoleLevelActions } from './__tests__/viewOnly';
import { createAdminRouter } from './router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const EXAMPLE = getGetElevationReviewResponseMock();

it('serves the visual spec the contract example', () => {
  // The pinned visual container mounts only this app, so the spec carries a copy.
  expect(ELEVATION_REVIEW_EXAMPLE).toEqual(EXAMPLE);
});
const ID = EXAMPLE.elevation.id;
const REVIEW_URL = `*/console/access/elevations/${ID}/review`;

function serveReview(review: ElevationReview): void {
  server.use(http.get(REVIEW_URL, () => HttpResponse.json(review)));
}

function change(overrides: Partial<ElevationReviewChange>): ElevationReviewChange {
  return {
    id: 1,
    at: '2026-11-25T10:10:00Z',
    user_id: '00000012-0000-4000-8001-000000000000',
    action: 'projects.project.update',
    method: 'PUT',
    route: '/api/v2/console/projects/console/{projectID}',
    status: 200,
    entity_type: null,
    entity_id: null,
    entity_name: null,
    flagged: false,
    ...overrides,
  };
}

async function mountReview(): Promise<void> {
  window.history.replaceState(null, '', `/console/break-glass/reviews/${ID}`);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  // The page mounts again under the console outlet once the capability
  // document answers (`AdminLayout`): wait for the document first.
  await screen.findByTestId('admin-nav', undefined, { timeout: 10_000 });
  await screen.findByRole('heading', { level: 1, name: 'Break-glass review' }, { timeout: 10_000 });
}

/** The actions of the change rows, in the order the page shows them. */
function shownActions(): string[] {
  return screen
    .getAllByTestId('break-glass-review-change')
    .map((row) => within(row).getByTestId('break-glass-review-change-action').textContent);
}

function outcomeRadios(): HTMLInputElement[] {
  return within(screen.getByTestId('break-glass-review-outcome')).getAllByRole('radio') as HTMLInputElement[];
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  serveConsoleLevel('write', 'break-glass');
});

afterEach(() => {
  resetGeneratedClient();
  server.events.removeAllListeners();
});

describe('the review screen', () => {
  it('renders the review of the contract example, flagged changes first', async () => {
    serveReview(EXAMPLE);
    await mountReview();
    expect(await screen.findByTestId('break-glass-review-elevation')).toHaveTextContent('Rui Responder');
    expect(screen.getByTestId('break-glass-review-state')).toHaveTextContent('Waiting for review');
    expect(screen.getByTestId('break-glass-review-reviewers')).toHaveTextContent('Sam Auditor');
    // The example's flagged change is first, its unflagged one after it, and
    // only the flagged one carries the mark.
    expect(shownActions()).toEqual(['gateway.provider.update', 'platform.setting.update']);
    const [first, second] = screen.getAllByTestId('break-glass-review-change');
    expect(within(first!).getByTestId('break-glass-review-change-flagged')).toBeInTheDocument();
    expect(within(second!).queryByTestId('break-glass-review-change-flagged')).not.toBeInTheDocument();
    // The provisional grant of the example, with its confirm control.
    const grant = screen.getByTestId('break-glass-review-grant');
    expect(grant).toHaveTextContent('Pat Partner: the admin role, given by Rui Responder');
    expect(within(grant).getByRole('checkbox')).toBeEnabled();
    expect(outcomeRadios().every((radio) => !radio.disabled)).toBe(true);
  });

  it('orders a page that came unordered: flagged first, each by time', async () => {
    serveReview({
      ...EXAMPLE,
      changes: {
        total: 3,
        rows: [
          change({ id: 3, action: 'late.unflagged', at: '2026-11-25T10:30:00Z' }),
          change({ id: 2, action: 'late.flagged', at: '2026-11-25T10:20:00Z', flagged: true }),
          change({ id: 1, action: 'early.flagged', at: '2026-11-25T10:07:00Z', flagged: true }),
        ],
      },
    });
    await mountReview();
    await screen.findByTestId('break-glass-review-changes');
    expect(shownActions()).toEqual(['early.flagged', 'late.flagged', 'late.unflagged']);
  });

  // A review may be about an elevation written before the address changed: both spellings of the route count.
  it.each([
    ['console', '/api/v2/console/identity_providers/console/{key}'],
    ['previous', '/api/v2/admin/identity_providers/administration/{key}'], // Until 9.x: a row written before the address changed
  ])('shows identity trust repaired on the sealed path first of all (%s route), and asks about the replacement', async (_spelling, route) => {
    serveReview({
      ...EXAMPLE,
      elevation: { ...EXAMPLE.elevation, path: 'sealed', approver: null, level: 'super_admin' },
      changes: {
        total: 2,
        rows: [
          change({ id: 2, action: 'gateway.provider.update', at: '2026-11-25T10:07:00Z', flagged: true }),
          change({
            id: 1,
            action: 'identity_provider.update',
            at: '2026-11-25T10:20:00Z',
            route,
            flagged: true,
          }),
        ],
      },
    });
    await mountReview();
    await screen.findByTestId('break-glass-review-changes');
    expect(shownActions()).toEqual(['identity_provider.update', 'gateway.provider.update']);
    expect(screen.getByTestId('break-glass-review-change-trust')).toBeInTheDocument();
    expect(screen.getByTestId('break-glass-review-path')).toHaveTextContent('Sealed sign-in');
    expect(screen.getByText('Was a replacement sealed credential issued?')).toBeInTheDocument();
  });
});

describe('who records the outcome', () => {
  for (const who of ['holder', 'approver']) {
    it(`disables the outcome control for the ${who}`, async () => {
      // The route refuses the holder, the requester and the approver the review itself.
      server.use(
        http.get(REVIEW_URL, () =>
          HttpResponse.json(
            {
              error: 'the holder, the requester and the approver of an elevation do not review it',
              code: 'elevation_reviewer_involved',
            },
            { status: 403 },
          ),
        ),
      );
      await mountReview();
      expect(await screen.findByTestId('break-glass-review-blocked')).toHaveTextContent(
        'You held, asked for or approved this elevation, so someone else reviews it.',
      );
      expect(outcomeRadios().every((radio) => radio.disabled)).toBe(true);
      expect(screen.getByTestId('break-glass-review-note')).toBeDisabled();
      expect(screen.getByTestId('break-glass-review-submit')).toBeDisabled();
      // No review was read, so the page claims nothing about the grants.
      expect(screen.queryByTestId('break-glass-review-grants')).not.toBeInTheDocument();
    });
  }

  it('disables it for a reader the review does not name as a reviewer', async () => {
    serveReview({ ...EXAMPLE, can_review: false });
    await mountReview();
    expect(await screen.findByTestId('break-glass-review-blocked')).toHaveTextContent(
      'You were not among the reviewers recorded when the elevation ended',
    );
    expect(outcomeRadios().every((radio) => radio.disabled)).toBe(true);
    expect(within(screen.getByTestId('break-glass-review-grant')).getByRole('checkbox')).toBeDisabled();
  });

  it('lets the security auditor record a justified outcome that confirms a grant', async () => {
    const user = userEvent.setup();
    serveConsoleLevelActions('write', ['break-glass'], ['break_glass_review', 'access_read']);
    let reviewed = false;
    const bodies: unknown[] = [];
    server.use(
      http.get(REVIEW_URL, () => HttpResponse.json(reviewed ? getReviewElevationResponseMock() : EXAMPLE)),
      http.post(REVIEW_URL, async ({ request }) => {
        bodies.push(await request.json());
        reviewed = true;
        return HttpResponse.json(getReviewElevationResponseMock());
      }),
    );
    await mountReview();
    const submit = await screen.findByTestId('break-glass-review-submit');
    expect(submit).toBeDisabled();
    await user.click(within(screen.getByTestId('break-glass-review-grant')).getByRole('checkbox'));
    await user.click(screen.getByRole('radio', { name: 'Justified' }));
    await user.type(screen.getByTestId('break-glass-review-note'), 'The routing change matches the incident ticket.');
    await user.click(submit);

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      outcome: 'justified',
      note: 'The routing change matches the incident ticket.',
      confirm_grant_ids: [EXAMPLE.provisional_grants[0]!.id],
    });
    const attestation = await screen.findByTestId('break-glass-review-attestation');
    expect(attestation).toHaveAttribute('data-outcome', 'justified');
    expect(attestation).toHaveTextContent('Justified, recorded by Sam Auditor');
    expect(screen.getByTestId('break-glass-review-grant-confirmed')).toHaveTextContent('Confirmed by Sam Auditor.');
    // Recorded: the form does not open again.
    expect(screen.getByTestId('break-glass-review-blocked')).toHaveTextContent('This elevation is reviewed.');
    expect(screen.getByTestId('break-glass-review-submit')).toBeDisabled();
  });
});

describe('an unauthorized outcome', () => {
  it('confirms nothing: the confirm controls turn off and the revert list is shown', async () => {
    const user = userEvent.setup();
    serveConsoleLevelActions('write', ['break-glass'], ['break_glass_review']);
    const flagged = EXAMPLE.changes.rows[0]!;
    const unauthorized: ElevationReview = {
      ...getReviewElevationResponseMock(),
      review: { ...getReviewElevationResponseMock().review!, outcome: 'unauthorized', note: 'No ticket covers it.' },
      provisional_grants: EXAMPLE.provisional_grants,
      reverts: [
        {
          id: '5f0c2a7e-2f7b-4a8e-9a1d-6d3e2b9c1f00',
          elevation_id: ID,
          holder: EXAMPLE.elevation.person,
          change: flagged,
          opened_at: '2026-11-25T12:00:00Z',
          handled_at: null,
          handled_by: null,
        },
      ],
    };
    const bodies: unknown[] = [];
    let reviewed = false;
    server.use(
      http.get(REVIEW_URL, () => HttpResponse.json(reviewed ? unauthorized : EXAMPLE)),
      http.post(REVIEW_URL, async ({ request }) => {
        bodies.push(await request.json());
        reviewed = true;
        return HttpResponse.json(unauthorized);
      }),
    );
    await mountReview();
    const confirm = within(await screen.findByTestId('break-glass-review-grant')).getByRole('checkbox');
    await user.click(confirm);
    expect(confirm).toBeChecked();

    // Choosing unauthorized clears and disables every confirm control.
    await user.click(screen.getByRole('radio', { name: 'Unauthorized' }));
    expect(confirm).not.toBeChecked();
    expect(confirm).toBeDisabled();
    expect(screen.queryByTestId('break-glass-review-reverts')).not.toBeInTheDocument();
    await user.click(screen.getByTestId('break-glass-review-submit'));

    await waitFor(() => expect(bodies).toEqual([{ outcome: 'unauthorized' }]));
    expect(await screen.findByTestId('break-glass-review-attestation')).toHaveAttribute('data-outcome', 'unauthorized');
    const reverts = screen.getByTestId('break-glass-review-reverts');
    expect(within(reverts).getByTestId('break-glass-revert')).toHaveTextContent('gateway.provider.update');
    // After the review the grant stays unconfirmed and cannot be confirmed here.
    expect(within(screen.getByTestId('break-glass-review-grant')).getByRole('checkbox')).toBeDisabled();
    // A reviewer without access.breakglass.manage reads the list; marking it is the administrators'.
    expect(screen.queryByTestId('break-glass-revert-mark')).not.toBeInTheDocument();
  });
});
