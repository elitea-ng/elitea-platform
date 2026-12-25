import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, render, screen } from '@testing-library/react-native';
import type { ReactElement } from 'react';

import { shortId } from '@/api/ids';
import { discoveryDocument13 } from '@/api/__fixtures__/nativeClient';
import { DiscoveryDocumentSchema } from '@/api/discovery';
import { SECURITY_SIGNAL_COPY, signalLabels } from '@/api/queries/securitySignal';
import SecuritySignalScreen from '@/app/(app)/security-signals/[id]';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { __resetWorkspaceInfoForTests, setWorkspaceInfo } from '@/state/workspaceInfo';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { securitySignalDetailExample } from '@/test/securitySignalExample';
import { gid } from '@/test/ids';

declare const __dirname: string;
const fs = require('fs') as { readFileSync(path: string, encoding: 'utf8'): string };

let mockParams: Record<string, string> = {};
jest.mock('expo-router', () => ({
  useLocalSearchParams: () => mockParams,
  Stack: { Screen: () => null },
}));
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

const EXAMPLE = securitySignalDetailExample();
const ID = EXAMPLE.signal_id as string;
const CENTRAL = `/admin/security_signals/${ID}`;
const PROJECT = `/elitea_core/security_signals/prompt_lib/${gid(7)}/${ID}`;

function install(contract = '1.87'): FakeServer {
  const server = fakeServer();
  globalThis.fetch = ((input: RequestInfo, init?: RequestInit) => server.fetch(new Request(input, init))) as typeof fetch;
  setWorkspaceInfo({ origin: FAKE_ORIGIN, discovery: DiscoveryDocumentSchema.parse(discoveryDocument13({ client_contract: contract })) });
  return server;
}

let queries: QueryClient;
const withQueries = (ui: ReactElement) => <QueryClientProvider client={queries}>{ui}</QueryClientProvider>;
const settle = () => act(() => new Promise<void>((resolve) => setImmediate(() => resolve())));
const paths = (server: FakeServer) => server.requests.map((r) => r.url.pathname.replace(/^\/api\/v2/, ''));

beforeEach(() => {
  __resetSessionForTests();
  __resetWorkspaceInfoForTests();
  queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, workspaceId: 'aaaaaaaaaaaa', projectId: gid(3) });
  setCredential({ kind: 'pat', token: 't' });
});
afterEach(() => queries.clear());

it('renders the contract example from the central route for scope=central', async () => {
  const server = install();
  server.on('GET', CENTRAL, { status: 200, body: EXAMPLE });
  mockParams = { id: ID, scope: 'central' };
  await render(withQueries(<SecuritySignalScreen />));
  expect(await screen.findByText('derived.prompt_attack_burst')).toBeTruthy();
  expect(screen.getByText('High')).toBeTruthy();
  expect(screen.getByText(SECURITY_SIGNAL_COPY.noConfidence)).toBeTruthy();
  expect(screen.getByText('derived')).toBeTruthy();
  expect(screen.getByText(`Project ${shortId(EXAMPLE.project_id as string)}`)).toBeTruthy();
  expect(screen.getByText(SECURITY_SIGNAL_COPY.roleSubject)).toBeTruthy();
  expect(paths(server)).toEqual([CENTRAL]);
});

it('renders the contract example from the project route for scope=project, and a platform signal as Platform', async () => {
  const server = install();
  server.on('GET', PROJECT, { status: 200, body: { ...EXAMPLE, project_id: null } });
  mockParams = { id: ID, scope: 'project', project: gid(7) };
  await render(withQueries(<SecuritySignalScreen />));
  expect(await screen.findByText('derived.prompt_attack_burst')).toBeTruthy();
  expect(screen.getByText(SECURITY_SIGNAL_COPY.platform)).toBeTruthy();
  expect(paths(server)).toEqual([PROJECT]);
});

it('a project link with an old project number calls no route and says "not available"', async () => {
  const server = install();
  mockParams = { id: ID, scope: 'project', project: '7' };
  await render(withQueries(<SecuritySignalScreen />));
  await settle();
  expect(screen.getAllByText(SECURITY_SIGNAL_COPY.notAvailableTitle).length).toBeGreaterThan(0);
  expect(server.requests).toEqual([]);
});

it.each([403, 404])('a %i renders one "not available" state and is not retried', async (status) => {
  const server = install();
  server.on('GET', CENTRAL, { status, body: { error: 'no' } });
  mockParams = { id: ID, scope: 'central' };
  await render(withQueries(<SecuritySignalScreen />));
  expect(await screen.findByText(SECURITY_SIGNAL_COPY.notAvailableTitle)).toBeTruthy();
  expect(screen.getByText(SECURITY_SIGNAL_COPY.notAvailable)).toBeTruthy();
  await settle();
  expect(paths(server)).toEqual([CENTRAL]);
  expect(screen.queryByRole('button')).toBeNull();
});

it('calls no route for a link without a scope it reads, or a workspace before contract 1.87', async () => {
  const server = install('1.86');
  mockParams = { id: ID, scope: 'central' };
  await render(withQueries(<SecuritySignalScreen />));
  expect(screen.getByText(SECURITY_SIGNAL_COPY.unsupported)).toBeTruthy();
  mockParams = { id: ID, scope: 'everything' };
  const current = install();
  await render(withQueries(<SecuritySignalScreen />));
  await settle();
  expect(screen.getAllByText(SECURITY_SIGNAL_COPY.notAvailableTitle).length).toBeGreaterThan(0);
  expect(server.requests).toEqual([]);
  expect(current.requests).toEqual([]);
});

it('has no edit control: no button on the detail, and no mutation in the modules', async () => {
  const server = install();
  server.on('GET', CENTRAL, { status: 200, body: EXAMPLE });
  mockParams = { id: ID, scope: 'central' };
  await render(withQueries(<SecuritySignalScreen />));
  expect(await screen.findByText('derived.prompt_attack_burst')).toBeTruthy();
  expect(screen.queryByRole('button')).toBeNull();
  expect(screen.queryByRole('link')).toBeNull();
  for (const file of ['../../api/queries/securitySignal.ts', './SecuritySignalView.tsx', '../../app/(app)/security-signals/[id].tsx']) {
    const source = fs.readFileSync(`${__dirname}/${file}`, 'utf8');
    expect(source).not.toMatch(/useMutation|\.(POST|PUT|PATCH|DELETE)\(|onPress|<Button\b/);
  }
});

it('labels an affected actor as affected and never as the source, and names own content and client reports', () => {
  expect(signalLabels({ actorRole: 'affected', origin: 'server', selfSupplied: false })).toEqual([SECURITY_SIGNAL_COPY.roleAffected]);
  expect(signalLabels({ actorRole: 'affected', origin: 'client_attested', selfSupplied: false })).toEqual([
    SECURITY_SIGNAL_COPY.roleAffected,
    SECURITY_SIGNAL_COPY.reportedByDesktop,
  ]);
  expect(signalLabels({ actorRole: 'subject', origin: 'server', selfSupplied: true })).toEqual([SECURITY_SIGNAL_COPY.roleSubject, SECURITY_SIGNAL_COPY.ownContent]);
  expect(signalLabels({ actorRole: 'subject', origin: 'client', selfSupplied: false })).toContain(SECURITY_SIGNAL_COPY.reportedByClient);
});
