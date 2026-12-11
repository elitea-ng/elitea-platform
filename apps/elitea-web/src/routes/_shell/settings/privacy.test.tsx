/**
 * Settings › Privacy (ADR-0058 E9.6, issue 2463), in the browser and in the
 * desktop build:
 *
 * - the control is hidden, with the reason in its place, when the policy is
 *   `required` or `forbidden` (and, on the desktop, when the device
 *   management set the level);
 * - at the web default (`default_on`, `errors`) it shows `errors`, offers
 *   only the levels the policy allows, and a change is stored as the
 *   person's choice;
 * - in the desktop build the host answers the level and a change goes to
 *   `telemetry_set_level`;
 * - the statement names the destination, what is sent and never sent, and
 *   says the device signals are not reports;
 * - the first-run notice is shown once.
 *
 * Mounted through a minimal router (see `notifications.test.tsx` for why not
 * the generated tree).
 */
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import type { AuthContext, RouterContext } from '@/app/router-context';
import { TelemetryFirstRunNotice } from '@/features/client-telemetry';
import { PrivacyContent } from '@/pages/settings/Privacy';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { readTelemetryChoice, setTelemetryHost } from '@/shared/telemetry';

import { server } from '../../../test/setup';

const SETTINGS = '*/api/v2/elitea_core/platform_settings/prompt_lib';

const auth = { user: undefined, permissions: [] } as unknown as AuthContext;

function mount(element: React.JSX.Element) {
  const rootRoute = createRootRoute();
  const page = createRoute({ getParentRoute: () => rootRoute, path: '/settings/privacy', component: () => element });
  const router = createRouter({
    routeTree: rootRoute.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ['/settings/privacy'] }),
    context: { auth } satisfies RouterContext,
  });
  render(
    <AppProviders>
      <RouterProvider router={router} />
    </AppProviders>,
  );
}

function webPolicy(policy: string, level = 'errors'): void {
  server.use(http.get(SETTINGS, () => HttpResponse.json({ client_telemetry: { policy, level } })));
}

/** A fake desktop host: answers `telemetry_level` with `answer` and records every call. */
function fakeHost(answer: Record<string, unknown>): { calls: Array<[string, Record<string, unknown> | undefined]> } {
  const calls: Array<[string, Record<string, unknown> | undefined]> = [];
  let current = answer;
  const invoke: HostInvoke = <T,>(command: string, args?: Record<string, unknown>): Promise<T> => {
    calls.push([command, args]);
    if (command === 'telemetry_set_level') current = { ...current, level: args?.['level'] };
    return Promise.resolve(current as T);
  };
  setTelemetryHost(invoke);
  return { calls };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
  setTelemetryHost(undefined);
  vi.unstubAllEnvs();
  window.localStorage.clear();
});

describe('Settings › Privacy in the browser', () => {
  for (const [policy, reason] of [
    ['required', /requires error reports/],
    ['forbidden', /turned error reports off/],
  ] as const) {
    it(`hides the control with the reason under ${policy}`, async () => {
      webPolicy(policy);
      mount(<PrivacyContent />);
      expect((await screen.findByTestId('privacy-hidden-reason')).textContent).toMatch(reason);
      expect(screen.queryByTestId('privacy-control')).toBeNull();
      expect(screen.queryByRole('radio')).toBeNull();
    });
  }

  it('shows errors at the web default and stores a change as the person’s choice', async () => {
    webPolicy('default_on', 'errors');
    mount(<PrivacyContent />);
    const errors = await screen.findByRole('radio', { name: 'Errors' });
    expect(errors).toBeChecked();
    // The policy allows errors only: the higher level is not offered.
    expect(screen.queryByRole('radio', { name: 'Errors and performance' })).toBeNull();
    await userEvent.click(screen.getByRole('radio', { name: 'Off' }));
    await waitFor(() => expect(readTelemetryChoice()).toBe('off'));
    expect(screen.getByRole('radio', { name: 'Off' })).toBeChecked();
  });

  it('names the destination, what is sent and never sent, and the device signals', async () => {
    webPolicy('default_on');
    mount(<PrivacyContent />);
    expect((await screen.findByTestId('telemetry-destination')).textContent).toMatch(/your organization’s server/);
    expect(screen.getByTestId('telemetry-sent').textContent).toMatch(/support reference/);
    const never = screen.getByTestId('telemetry-never-sent').textContent ?? '';
    expect(never).toMatch(/Conversation content/);
    expect(never).toMatch(/home folder/);
    expect(never).toMatch(/Screenshots/);
    expect(screen.getByTestId('telemetry-device-signals').textContent).toMatch(/security event/);
    expect(document.body.textContent ?? '').not.toMatch(/analytics/i);
  });
});

describe('Settings › Privacy in the desktop build', () => {
  beforeEach(() => {
    vi.stubEnv('MODE', 'desktop');
  });

  for (const locked of ['required', 'forbidden', 'managed'] as const) {
    it(`hides the control with the reason when the host says ${locked}`, async () => {
      const host = fakeHost({ level: locked === 'forbidden' ? 'off' : 'errors', locked, ceiling: 'errors' });
      mount(<PrivacyContent />);
      expect(await screen.findByTestId('privacy-hidden-reason')).toBeTruthy();
      expect(screen.queryByRole('radio')).toBeNull();
      expect(host.calls.map(([command]) => command)).not.toContain('telemetry_set_level');
    });
  }

  it('shows a managed level read only with "Managed by your organization"', async () => {
    const host = fakeHost({ level: 'errors', locked: 'managed', ceiling: 'errors_and_performance' });
    mount(<PrivacyContent />);
    expect((await screen.findByTestId('privacy-managed-level')).textContent).toBe('Send error reports: Errors');
    expect(screen.getByTestId('privacy-hidden-reason').textContent).toBe('Managed by your organization.');
    expect(screen.queryByRole('radio')).toBeNull();
    expect(host.calls.map(([command]) => command)).not.toContain('telemetry_set_level');
  });

  it('shows no managed level when the policy forbids reports', async () => {
    fakeHost({ level: 'off', locked: 'forbidden', ceiling: 'off' });
    mount(<PrivacyContent />);
    await screen.findByTestId('privacy-hidden-reason');
    expect(screen.queryByTestId('privacy-managed-level')).toBeNull();
  });

  it('shows off at the desktop default and sends a change to the host', async () => {
    const host = fakeHost({ level: 'off', locked: null, ceiling: 'errors' });
    mount(<PrivacyContent />);
    const off = await screen.findByRole('radio', { name: 'Off' });
    expect(off).toBeChecked();
    await userEvent.click(screen.getByRole('radio', { name: 'Errors' }));
    await waitFor(() => expect(host.calls).toContainEqual(['telemetry_set_level', { level: 'errors' }]));
    await waitFor(() => expect(screen.getByRole('radio', { name: 'Errors' })).toBeChecked());
    // The web store is not the desktop's: the host keeps the choice.
    expect(readTelemetryChoice()).toBeNull();
  });
});

describe('the first-run notice', () => {
  it('is shown once, names the destination and says device signals are not reports', async () => {
    webPolicy('default_on');
    const openSettings = vi.fn();
    mount(<TelemetryFirstRunNotice onOpenSettings={openSettings} />);
    const notice = await screen.findByTestId('telemetry-first-run-notice');
    expect(notice.textContent).toMatch(/your organization’s server/);
    expect(notice.textContent).toMatch(/security event/);
    expect(screen.getByTestId('telemetry-first-run-state').textContent).toMatch(/Error reports are on/);
    // On screen is not acknowledged: a reload before the person acts shows it again.
    expect(window.localStorage.getItem('el.telemetry.noticeShown')).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Open Settings › Privacy' }));
    expect(openSettings).toHaveBeenCalledOnce();
    await waitFor(() => expect(screen.queryByTestId('telemetry-first-run-notice')).toBeNull());
    expect(window.localStorage.getItem('el.telemetry.noticeShown')).not.toBeNull();
  });

  it('counts "Got it" as seen', async () => {
    webPolicy('default_on');
    mount(<TelemetryFirstRunNotice onOpenSettings={() => undefined} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Got it' }));
    await waitFor(() => expect(screen.queryByTestId('telemetry-first-run-notice')).toBeNull());
    expect(window.localStorage.getItem('el.telemetry.noticeShown')).not.toBeNull();
  });

  it('is not shown a second time', async () => {
    webPolicy('default_on');
    window.localStorage.setItem('el.telemetry.noticeShown', '1');
    mount(
      <>
        <TelemetryFirstRunNotice onOpenSettings={() => undefined} />
        <PrivacyContent />
      </>,
    );
    await screen.findByTestId('privacy-control');
    expect(screen.queryByTestId('telemetry-first-run-notice')).toBeNull();
  });

  it('says reports are off on the desktop until the person turns them on', async () => {
    vi.stubEnv('MODE', 'desktop');
    fakeHost({ level: 'off', locked: null, ceiling: 'errors' });
    mount(<TelemetryFirstRunNotice onOpenSettings={() => undefined} />);
    expect((await screen.findByTestId('telemetry-first-run-state')).textContent).toMatch(/Error reports are off/);
  });

  it('is not shown when the organization forbids reports', async () => {
    webPolicy('forbidden');
    mount(
      <>
        <TelemetryFirstRunNotice onOpenSettings={() => undefined} />
        <PrivacyContent />
      </>,
    );
    await screen.findByTestId('privacy-hidden-reason');
    expect(screen.queryByTestId('telemetry-first-run-notice')).toBeNull();
    expect(window.localStorage.getItem('el.telemetry.noticeShown')).toBeNull();
  });
});
