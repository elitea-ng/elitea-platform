/**
 * The Auto-discovery switch of one version and of one toolkit (ADR-0080).
 *
 * What has to hold: the switch shows the stored value (absent means on); a
 * click writes only `{discovery_off}` to the item's own route and shows the
 * stored answer; a published version is read-only and says why; the
 * weak-description line shows when the server says so, also when the switch is
 * on; a refused write shows its reason.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '@/test/setup';

import { ItemDiscoverySwitch, type ItemDiscoverySwitchProps } from './ItemDiscoverySwitch';
import { VersionDiscoverySwitch } from './VersionDiscoverySwitch';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const APP = '00000007-0000-4000-8001-0000000000a1';
const VERSION = '00000007-0000-4000-8001-0000000000b1';
const TOOLKIT = '00000007-0000-4000-8001-0000000000c1';

const versionTarget = { kind: 'version', projectId: PROJECT, applicationId: APP, versionId: VERSION } as const;
const toolkitTarget = { kind: 'toolkit', projectId: PROJECT, toolkitId: TOOLKIT } as const;

let writes: { readonly route: string; readonly body: unknown }[];
let refusal: number | undefined;

function mount(props: ItemDiscoverySwitchProps) {
  renderWithTheme(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ItemDiscoverySwitch {...props} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  writes = [];
  refusal = undefined;
  configureGeneratedClient({ baseUrl: BASE });
  const answer = (route: string) => async ({ request }: { readonly request: Request }) => {
    const body = (await request.json()) as { discovery_off: boolean };
    writes.push({ route, body });
    if (refusal !== undefined) return HttpResponse.json({ error: 'refused' }, { status: refusal });
    return HttpResponse.json({ discovery_off: body.discovery_off });
  };
  server.use(
    http.put(`${BASE}/elitea_core/version_discovery/prompt_lib/:projectId/:applicationId/:versionId`, answer('version')),
    http.put(`${BASE}/elitea_core/tool_discovery/prompt_lib/:projectId/:toolId`, answer('toolkit')),
  );
});

afterEach(() => resetGeneratedClient());

describe('ItemDiscoverySwitch', () => {
  it('is on for an item that has no stored value, and writes only its own key when switched off', async () => {
    const user = userEvent.setup();
    mount({ target: versionTarget, off: false });
    const toggle = screen.getByRole('switch', { name: 'Auto-discovery' });
    expect(toggle).toBeChecked();

    await user.click(toggle);
    await waitFor(() => expect(writes).toEqual([{ route: 'version', body: { discovery_off: true } }]));
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Auto-discovery' })).not.toBeChecked());
  });

  it('shows an item that is off as off, and switches it on again through the toolkit route', async () => {
    const user = userEvent.setup();
    mount({ target: toolkitTarget, off: true });
    const toggle = screen.getByRole('switch', { name: 'Auto-discovery' });
    expect(toggle).not.toBeChecked();

    await user.click(toggle);
    await waitFor(() => expect(writes).toEqual([{ route: 'toolkit', body: { discovery_off: false } }]));
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Auto-discovery' })).toBeChecked());
  });

  it('is read-only on a published version and says why', () => {
    mount({ target: versionTarget, off: false, published: true });
    expect(screen.getByRole('switch', { name: 'Auto-discovery' })).toBeDisabled();
    expect(screen.getByTestId('item-discovery-published')).toHaveTextContent('A published version cannot be changed');
  });

  it('is disabled for a person who may not edit, without a published line', () => {
    mount({ target: toolkitTarget, off: false, disabled: true });
    expect(screen.getByRole('switch', { name: 'Auto-discovery' })).toBeDisabled();
    expect(screen.queryByTestId('item-discovery-published')).toBeNull();
  });

  it('shows the weak-description line when the server says so, also while the switch is on', () => {
    mount({ target: versionTarget, off: false, weakDescription: true });
    expect(screen.getByRole('switch', { name: 'Auto-discovery' })).toBeChecked();
    expect(screen.getByTestId('item-discovery-weak-description')).toHaveTextContent('Listed only by search: the description is too short.');
  });

  it('takes the weak-description line of a version from its detail', () => {
    const version: ApplicationVersionDetail = { id: VERSION, application_id: APP, name: 'base', status: 'draft', discovery_off: false };
    const show = (detail: ApplicationVersionDetail) =>
      renderWithTheme(
        <QueryClientProvider client={new QueryClient()}>
          <VersionDiscoverySwitch projectId={PROJECT} applicationId={APP} version={detail} disabled={false} />
        </QueryClientProvider>,
      );
    const strong = show({ ...version, discovery_weak_description: false });
    expect(screen.queryByTestId('item-discovery-weak-description')).toBeNull();
    strong.unmount();
    show({ ...version, discovery_weak_description: true });
    expect(screen.getByTestId('item-discovery-weak-description')).toBeInTheDocument();
  });

  it('hides the weak-description line until the server sends the field', () => {
    mount({ target: versionTarget, off: false });
    expect(screen.queryByTestId('item-discovery-weak-description')).toBeNull();
  });

  it('shows the reason of a refused write and keeps the stored value', async () => {
    const user = userEvent.setup();
    refusal = 403;
    mount({ target: versionTarget, off: false });
    await user.click(screen.getByRole('switch', { name: 'Auto-discovery' }));
    expect(await screen.findByText('You do not have permission to change this setting.')).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Auto-discovery' })).toBeChecked();
  });
});

describe('VersionDiscoverySwitch', () => {
  const detail = { id: VERSION, application_id: APP, name: 'base', status: 'draft' };

  it('shows nothing until the version is saved', () => {
    renderWithTheme(
      <QueryClientProvider client={new QueryClient()}>
        <VersionDiscoverySwitch projectId={PROJECT} applicationId={APP} version={undefined} disabled={false} />
      </QueryClientProvider>,
    );
    expect(screen.queryByTestId('item-discovery-version')).toBeNull();
  });

  it('reads the version detail: off, and published makes it read-only', () => {
    renderWithTheme(
      <QueryClientProvider client={new QueryClient()}>
        <VersionDiscoverySwitch
          projectId={PROJECT}
          applicationId={APP}
          version={{ ...detail, status: 'published', discovery_off: true }}
          disabled={false}
        />
      </QueryClientProvider>,
    );
    const toggle = screen.getByRole('switch', { name: 'Auto-discovery' });
    expect(toggle).not.toBeChecked();
    expect(toggle).toBeDisabled();
  });
});
