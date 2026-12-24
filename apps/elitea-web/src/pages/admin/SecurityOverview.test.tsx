/**
 * Admin › Security signals › Overview (ADR-0058 E5.3, issue 2405) through
 * the REAL admin router: the counts and the chart from the aggregates
 * example, one test per posture entry of the issue list from its fixture,
 * the store-disabled banner, and the access entries: none and no request
 * for a caller without `access_read`, none and no error on a 404.
 *
 * The fixtures are the `SecuritySignalPostureEntry` shape the posture route
 * (E5.18, `internal/securitysignal/posture`) writes, with its sentences.
 */
import { HttpResponse, http } from 'msw';
import { screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetAccessPostureResponseMock,
  getGetSecuritySignalPostureMockHandler,
  getGetSecuritySignalAggregatesResponseMock,
  getGetSecuritySignalPostureResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalPosture, SecuritySignalPostureEntry } from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import {
  SECURITY_SIGNAL_AGGREGATES_EXAMPLE,
  SECURITY_SIGNAL_POSTURE_EXAMPLE,
} from '../../../e2e/fixtures/securitySignalsExample';
import { mountAdmin, setActions, setUpAccess } from './__tests__/accessHarness';
import { orderedPostureEntries } from './SecurityPostureCard';

const ACCESS_POSTURE = '/admin/access/posture';

function entry(
  reason: string,
  severity: 'fail' | 'warn' | 'info',
  message: string,
  labels: string[] = [],
  id = reason,
): SecuritySignalPostureEntry {
  return {
    id,
    source: 'inspection',
    reason,
    severity,
    message_key: `admin.security_signals.posture.${reason}`,
    message,
    labels,
  };
}

/** One fixture per condition of the issue's list (and the store switch of issue 3317). */
const ENTRIES: readonly (readonly [string, SecuritySignalPostureEntry, string])[] = [
  [
    'inspection off',
    entry('inspection_disabled', 'fail', 'content inspection disabled: no guardrail row with a detector is enabled'),
    'Content inspection is off',
  ],
  [
    'no prompt-attack detector of medium confidence or above',
    entry(
      'no_prompt_attack_detector_medium',
      'warn',
      'no prompt-attack detector of medium confidence or above: the prompt-attack rules and alerts are inactive',
    ),
    'No prompt-attack detector of medium confidence or above',
  ],
  [
    'modalities not inspected',
    entry('uninspected_modalities', 'info', 'the gateway does not inspect audio, image: no content signal is raised for them', [
      'modality:audio',
      'modality:image',
    ]),
    'Modalities that are not inspected',
  ],
  [
    'a sink with signals off',
    entry('sink_signals_off', 'info', 'export sink corp_siem receives no security signals (upgrade_default)', [
      'sink:corp_siem',
      'switch:upgrade_default',
    ], 'sink_signals_off:corp_siem'),
    'An export sink receives no signals',
  ],
  [
    'a failing sink',
    entry('sink_failing', 'warn', 'export sink corp_siem is failing (timeout): its events wait', ['sink:corp_siem', 'error_class:timeout'], 'sink_failing:corp_siem'),
    'An export sink is failing',
  ],
  [
    'a sink paused for a refused credential',
    entry(
      'sink_paused',
      'fail',
      'export sink corp_siem is paused: the receiver refuses the credential; its events wait until the credential is rotated',
      ['sink:corp_siem', 'reason:credential_refused', 'since:2026-12-12T02:14:05Z'],
      'sink_paused:corp_siem',
    ),
    'An export sink is paused',
  ],
  [
    'no external checkpoint receiver',
    entry(
      'no_checkpoint_receiver',
      'warn',
      'no enabled export sink receives the signed chain checkpoints: tamper evidence against a database writer needs an external receiver',
    ),
    'No external checkpoint receiver',
  ],
  [
    'trusted proxy CIDRs missing',
    entry('client_keyed_rules_off', 'warn', 'client-keyed rules are off: no trusted proxy CIDRs', ['rule:derived.client_spread']),
    'Trusted proxy CIDRs are missing',
  ],
  [
    'a missing key',
    entry('key_missing', 'fail', 'security signal key pseudonym is missing', ['key:pseudonym'], 'key_missing:pseudonym'),
    'A signal key is missing',
  ],
  [
    'a clamped reconcile window',
    entry('reconcile_window_shortened', 'warn', 'reconcile window shortened to 24h by the retention setting', ['window:24h0m0s']),
    'The reconcile window is clamped',
  ],
  [
    'no dedicated security recipient',
    entry(
      'no_dedicated_security_recipient',
      'warn',
      'only the super_admin and admin roles hold security.signals.view: no one has security review as a separate duty; assign the Security auditor role (or a custom role with security.signals.view) to a person',
    ),
    'No dedicated security recipient',
  ],
];

/** The access posture requests MSW saw. */
function countAccessPostureRequests(): { readonly count: () => number } {
  let seen = 0;
  server.events.on('request:start', ({ request }) => {
    if (new URL(request.url).pathname.endsWith(ACCESS_POSTURE)) seen += 1;
  });
  return { count: () => seen };
}

async function openOverview(): Promise<void> {
  await mountAdmin('/security/signals');
  await screen.findByTestId('security-overview', undefined, { timeout: 15_000 });
}

/** Serves `posture` on the posture route (the default registry serves the contract examples). */
function servePosture(posture: SecuritySignalPosture): void {
  server.use(getGetSecuritySignalPostureMockHandler(posture));
}

beforeEach(() => {
  setUpAccess();
});

afterEach(() => {
  server.events.removeAllListeners();
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the Security signals overview', () => {
  it('serves the visual spec the contract examples', () => {
    expect(SECURITY_SIGNAL_AGGREGATES_EXAMPLE).toEqual(getGetSecuritySignalAggregatesResponseMock());
    expect(SECURITY_SIGNAL_POSTURE_EXAMPLE).toEqual(getGetSecuritySignalPostureResponseMock());
  });

  it('opens as the index tab and shows the counts, the chart and the top lists', async () => {
    await openOverview();
    expect(screen.getByRole('heading', { level: 1, name: 'Security signals' })).toBeInTheDocument();
    expect(screen.getByTestId('admin-security-signals-tab-overview')).toHaveAttribute('aria-selected', 'true');
    expect(await screen.findByTestId('security-count-open-high')).toHaveAttribute('data-count', '4');
    expect(screen.getByTestId('security-count-total')).toHaveAttribute('data-count', '6');
    expect(screen.getByTestId('security-count-high')).toHaveAttribute('data-count', '4');
    expect(screen.getByTestId('security-count-medium')).toHaveAttribute('data-count', '2');
    expect(screen.getByTestId('security-chart-legend-prompt')).toHaveTextContent('prompt 4');
    expect(screen.getByTestId('security-chart-legend-access')).toHaveTextContent('access 2');
    // No project list is mocked: the projects fall back to the short id, the full id stays the label.
    const projects = within(screen.getByTestId('security-top-projects'));
    expect(await projects.findByText('254d24d7…')).toHaveAttribute('aria-label', '254d24d7-d582-43db-8eba-218657890e39');
    expect(projects.getByText('d5397d9d…')).toHaveAttribute('aria-label', 'd5397d9d-f2cd-4809-9f6a-aae5a39dfb61');
    expect(within(screen.getByTestId('security-top-agents')).getByText('66c32f2a…')).toHaveAttribute(
      'aria-label',
      '66c32f2a-cf41-4b52-9e60-419965a1015e',
    );
    expect(within(screen.getByTestId('security-top-sources')).getByText('elitea-llm-gateway')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('names the platform partition, a null project, as Platform', async () => {
    server.use(
      http.get('*/admin/security_signals/aggregates', () =>
        HttpResponse.json({
          ...SECURITY_SIGNAL_AGGREGATES_EXAMPLE,
          top_projects: [{ project_id: null, count: 1 }],
        }),
      ),
    );
    await openOverview();
    expect(await within(await screen.findByTestId('security-top-projects')).findByText('Platform')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('renders the posture example, most severe first', async () => {
    await openOverview();
    const list = await screen.findByTestId('security-posture-entries');
    const ids = within(list)
      .getAllByRole('listitem')
      .map((item) => item.getAttribute('data-testid'));
    expect(ids).toEqual([
      'security-posture-entry-sink_paused:corp_siem',
      'security-posture-entry-no_prompt_attack_detector_medium',
      'security-posture-entry-no_dedicated_security_recipient',
    ]);
  }, testTimeout(30_000));

  for (const [condition, fixture, title] of ENTRIES) {
    it(`renders the posture entry: ${condition}`, async () => {
      servePosture({ entries: [fixture] });
      await openOverview();
      const row = await screen.findByTestId(`security-posture-entry-${fixture.id}`);
      expect(row).toHaveAttribute('data-reason', fixture.reason);
      expect(row).toHaveAttribute('data-severity', fixture.severity);
      expect(within(row).getByText(title)).toBeInTheDocument();
      expect(within(row).getByTestId('security-posture-message')).toHaveTextContent(fixture.message);
      if (fixture.labels.length > 0) {
        expect(within(row).getByTestId('security-posture-labels')).toHaveTextContent(fixture.labels.join(' · '));
      }
    }, testTimeout(30_000));
  }

  it('shows a reason this build does not know by the reason, as worth knowing', async () => {
    servePosture({ entries: [entry('a_later_reason', 'notice' as 'info', 'a later sentence')] });
    await openOverview();
    const row = await screen.findByTestId('security-posture-entry-a_later_reason');
    expect(row).toHaveAttribute('data-severity', 'info');
    expect(within(row).getByText('a_later_reason')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows the banner while the signal store is off', async () => {
    servePosture({
      entries: [entry('store_disabled', 'fail', 'the security signal store is switched off (main.securitySignals.enabled: false)')],
    });
    await openOverview();
    expect(await screen.findByTestId('security-store-disabled')).toHaveTextContent('only floor-type signals are recorded');
  }, testTimeout(30_000));

  it('says the posture could not be read, never that it is clean', async () => {
    server.use(http.get('*/admin/security_signals/posture', () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    await openOverview();
    expect(await screen.findByTestId('security-posture-error')).toBeInTheDocument();
    expect(screen.queryByTestId('security-posture-empty')).toBeNull();
  }, testTimeout(30_000));
});

describe('the access entries of the posture card', () => {
  it('shows the access checks that need attention for a holder of access_read', async () => {
    const requests = countAccessPostureRequests();
    await openOverview();
    const access = await screen.findByTestId('security-posture-access');
    const attention = getGetAccessPostureResponseMock().checks.filter((check) => check.state !== 'pass');
    expect(attention.length).toBeGreaterThan(0);
    for (const check of attention) {
      expect(within(access).getByTestId(`admin-access-posture-check-${check.id}`)).toBeInTheDocument();
    }
    expect(within(access).queryByTestId('admin-access-posture-check-no_emergency_path')).toBeNull();
    expect(requests.count()).toBe(1);
  }, testTimeout(30_000));

  it('sends no request to the access posture route without access_read, and renders the card', async () => {
    const requests = countAccessPostureRequests();
    // The global administrator's document without the access_read action.
    setActions(['audit_trail_view']);
    await openOverview();
    expect(await screen.findByTestId('security-posture-entries')).toBeInTheDocument();
    expect(screen.queryByTestId('security-posture-access')).toBeNull();
    expect(screen.queryByTestId('security-posture-access-error')).toBeNull();
    expect(requests.count()).toBe(0);
  }, testTimeout(30_000));

  it('renders the card with no access entries and no error when the route answers 404', async () => {
    const requests = countAccessPostureRequests();
    server.use(http.get(`*${ACCESS_POSTURE}`, () => HttpResponse.json({ error: 'not found' }, { status: 404 })));
    await openOverview();
    expect(await screen.findByTestId('security-posture-entries')).toBeInTheDocument();
    await expect.poll(() => requests.count()).toBe(1);
    expect(screen.queryByTestId('security-posture-access')).toBeNull();
    expect(screen.queryByTestId('security-posture-access-error')).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
  }, testTimeout(30_000));
});

describe('orderedPostureEntries', () => {
  it('orders by severity and keeps the server order within one', () => {
    const entries = [
      entry('a', 'info', ''),
      entry('b', 'warn', ''),
      entry('c', 'fail', ''),
      entry('d', 'warn', ''),
    ];
    expect(orderedPostureEntries(entries).map((item) => item.id)).toEqual(['c', 'b', 'd', 'a']);
  });
});
