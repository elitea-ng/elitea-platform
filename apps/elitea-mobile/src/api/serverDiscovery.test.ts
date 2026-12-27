import { FIXTURE_ORIGIN, SERVER_CONTRACT } from '@/api/__fixtures__/nativeClient';
import { getClientVersion } from '@/api/clientVersion';
import {
  DiscoveryDocumentSchema,
  SUPPORTED_CONTRACT_MAJOR,
  __clearDiscoveryCacheForTests,
  assessDiscovery,
  contractMajor,
  fetchDiscovery,
  speaksContract,
} from '@/api/discovery';
import type { BaseFetch } from '@/api/middleware';
import { canConnect, checkWorkspace } from '@/features/connect/connectFlow';
import { serverDiscoveryGolden } from '@/test/serverDiscoveryGolden';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const golden = serverDiscoveryGolden();

beforeEach(() => __clearDiscoveryCacheForTests());

describe("the server's own discovery document", () => {
  it('speaks the contract major this app speaks', () => {
    expect(contractMajor(String(golden.client_contract))).toBe(SUPPORTED_CONTRACT_MAJOR);
  });

  it('is the version the test fixtures use', () => {
    expect(golden.client_contract).toBe(SERVER_CONTRACT);
  });

  it('parses with the app schema, with every block the server sends', () => {
    const parsed = DiscoveryDocumentSchema.parse(golden);
    expect(parsed.attachments).toBeDefined();
    expect(parsed.native_auth?.code_challenge_methods_supported).toContain('S256');
  });

  it('is assessed as ready for this version of the app', () => {
    const parsed = DiscoveryDocumentSchema.parse(golden);
    expect(assessDiscovery(parsed, getClientVersion())).toEqual({ kind: 'ready' });
  });

  it('holds every function of 1.x for the gates of the app', () => {
    const parsed = DiscoveryDocumentSchema.parse(golden);
    expect(speaksContract(parsed, 1, 142)).toBe(true);
  });

  it('is fetched and confirmed like a real workspace', async () => {
    const fetch: BaseFetch = async () =>
      new Response(JSON.stringify(golden), { status: 200, headers: { 'Content-Type': 'application/json' } });
    const result = await fetchDiscovery(FIXTURE_ORIGIN, { fetch });
    expect(result.ok).toBe(true);

    const check = await checkWorkspace(FIXTURE_ORIGIN, {
      fetchDiscovery: async () => result,
      fetchBrandTheme: async () => null,
      clientVersion: getClientVersion(),
    });
    expect(check).toMatchObject({ kind: 'confirm', assessment: { kind: 'ready' } });
    expect(canConnect(check, false)).toBe(true);
  });
});
