/**
 * Issue 3439 — Publish and Unpublish through the REAL agent editor route.
 *
 * Both mutations invalidate the agent query on success. The editor used to
 * hide its actions while ANY fetch was in flight, so that refetch unmounted
 * `EntityLifecycleControls` and the notice it had just set ("This version is
 * no longer published.") never reached the screen. The component suite
 * (`features/agent-lifecycle/__tests__/lifecycle.test.tsx`) renders the
 * controls alone and could not see it; this suite renders the page.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { ApplicationDetail, ApplicationVersionDetail } from '@/shared/api/generated/model';
import {
  getGetApplicationMockHandler,
  getGetApplicationVersionDetailMockHandler,
} from '@/shared/api/generated/applications/applications.msw';
import { getGetPlatformSettingsMockHandler, getGetPlatformSettingsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';

import { EditApplication } from './EditApplication';
import { editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';
import { testTimeout } from '@/test/timeouts';

installCodeMirrorTestPolyfills();

/**
 * How long a wait may take for the editor to be ready (the agent, and the
 * picked version, loaded). Scaled for coverage runs (`testTimeout`): a literal
 * ceiling timed the file's FIRST test out on a busy coverage shard, where it
 * pays the cold-load cost of the page.
 */
const READY_TIMEOUT_MS = testTimeout(15_000);

function detail(status: string, name: string): ApplicationDetail {
  return {
    id: '00000042-0000-4000-8001-000000000000',
    name: 'My Agent',
    description: 'A helpful agent',
    icon: '',
    owner_id: 'user-1',
    created_at: '2026-01-01T00:00:00Z',
    versions: [{ id: '1', name, status, agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' }],
    version_details: {
      id: '1',
      application_id: '00000042-0000-4000-8001-000000000000',
      name,
      status,
      instructions: 'Be helpful.',
      conversation_starters: [],
    },
  };
}

/** Serves `before` on the first read and `after` on every refetch; answers how many reads there were. */
function serveAgent(before: ApplicationDetail, after: ApplicationDetail): () => number {
  let reads = 0;
  server.use(
    getGetApplicationMockHandler(() => {
      reads += 1;
      return reads === 1 ? before : after;
    }),
  );
  return () => reads;
}

let unpublishCalls = 0;

beforeEach(() => {
  unpublishCalls = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    // The owner's write rights: the editor is read-only without them (issue 3509).
    editorGrants(),
    // Publishing is open; the generated default is random (issue 3553 gates Publish on it).
    getGetPlatformSettingsMockHandler(getGetPlatformSettingsResponseMock({ is_publish_blocked: false, publish_whitelist_project_ids: [] })),
    http.get('*/social/author*', () => HttpResponse.json({ id: '6', name: 'Driver', avatar: '' })),
    // Every other request the editor makes while it loads, answered so no
    // unhandled request is left in flight: the voice list of the default
    // model, the service prompts, and the chat panel's conversation reads.
    http.get('*/configurations/tts_voices/:projectId', () => HttpResponse.json({ voices: [] })),
    http.get('*/configurations/available/', () => HttpResponse.json([])),
    http.get('*/elitea_core/conversations/prompt_lib/:projectId', () => HttpResponse.json({ rows: [], total: 0 })),
    http.get('*/elitea_core/conversation/prompt_lib/:projectId/:conversationId', () =>
      HttpResponse.json({ error: 'not found' }, { status: 404 }),
    ),
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({
        items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true }],
        default_model_name: 'gpt-4o',
      }),
    ),
    // Tier low publishes directly (ADR-0040 decision 3).
    http.get('*/elitea_core/agent_registry/prompt_lib/:projectId/:applicationId', () =>
      HttpResponse.json({
        project_id: '00000009-0000-4000-8001-000000000000',
        application_id: '00000042-0000-4000-8001-000000000000',
        application_name: 'My Agent',
        business_owner_id: null,
        technical_owner_id: '00000004-0000-4000-8001-000000000000',
        risk_tier: 'low',
        intended_use: '',
        out_of_scope_use: '',
        data_classes: [],
        certification_state: 'uncertified',
        certified_release_id: null,
        certified_at: null,
        recertify_by: null,
        state_reason: '',
        state_changed_at: '2026-10-29T09:00:00Z',
        suspension_id: null,
        updated_at: '2026-10-29T09:00:00Z',
      }),
    ),
    http.post('*/elitea_core/unpublish/prompt_lib/:projectId/:versionId', () => {
      unpublishCalls += 1;
      return HttpResponse.json({ status: 'deleted' });
    }),
    http.post('*/elitea_core/publish_validate/prompt_lib/:projectId/:versionId', () =>
      HttpResponse.json({
        status: 'PASS',
        critical_issues: [],
        warnings: [],
        recommendations: [],
        validation_token: '0123456789abcdef',
      }),
    ),
    http.post('*/elitea_core/publish/prompt_lib/:projectId/:versionId', () =>
      HttpResponse.json({
        public_agent_id: '00000007-0000-4000-8001-000000000000',
        public_version_id: '00000012-0000-4000-8001-000000000000',
        version_name: 'v1',
        catalog_agent_id: '00000031-0000-4000-8001-000000000000',
        catalog_version_id: '00000044-0000-4000-8001-000000000000',
      }),
    ),
  );
});

afterEach(() => resetGeneratedClient());

async function openLifecycleMenu(): Promise<ReturnType<typeof userEvent.setup>> {
  renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
  const user = userEvent.setup();
  await user.click(await screen.findByTestId('agent-lifecycle-menu-button', {}, { timeout: READY_TIMEOUT_MS }));
  return user;
}


/** The Publish item once the platform policy has answered: until then it renders disabled (issue 3553). */
async function enabledPublishItem(): Promise<HTMLElement> {
  await waitFor(() => expect(screen.getByTestId('agent-publish-menuitem')).not.toHaveAttribute('aria-disabled', 'true'));
  return screen.getByTestId('agent-publish-menuitem');
}

describe('EditApplication — lifecycle notices survive the refetch (issue 3439)', () => {
  it(
    'asks before Unpublish, and Cancel sends nothing',
    async () => {
      serveAgent(detail('published', 'v1'), detail('published', 'v1'));
      const user = await openLifecycleMenu();
      await user.click(await screen.findByTestId('agent-unpublish-menuitem'));

      const dialog = await screen.findByRole('dialog');
      expect(within(dialog).getByText('My Agent')).toBeInTheDocument();
      await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));

      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
      expect(unpublishCalls).toBe(0);
      expect(screen.queryByTestId('lifecycle-notice')).not.toBeInTheDocument();
    },
    testTimeout(30_000),
  );

  it(
    'shows "This version is no longer published." after a confirmed Unpublish, and keeps it after the refetch',
    async () => {
      const reads = serveAgent(detail('published', 'v1'), detail('draft', 'v1-withdrawn-1'));
      const user = await openLifecycleMenu();
      await user.click(await screen.findByTestId('agent-unpublish-menuitem'));
      const dialog = await screen.findByRole('dialog');
      await user.click(within(dialog).getByRole('button', { name: 'Unpublish' }));

      const notice = await screen.findByTestId('lifecycle-notice', {}, { timeout: READY_TIMEOUT_MS });
      expect(notice).toHaveTextContent('This version is no longer published.');
      expect(unpublishCalls).toBe(1);
      await waitFor(() => expect(reads()).toBeGreaterThanOrEqual(2));
      // The refetched agent has rendered (the version is a draft again, so the
      // menu now offers Publish) and the notice is still there.
      await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
      expect(await screen.findByTestId('agent-publish-menuitem')).toBeInTheDocument();
      expect(screen.getByTestId('lifecycle-notice')).toHaveTextContent('This version is no longer published.');
    },
    testTimeout(30_000),
  );

  it(
    'keeps "published to the Catalog" visible after Publish refetches the agent',
    async () => {
      const reads = serveAgent(detail('draft', 'base'), detail('published', 'v1'));
      const user = await openLifecycleMenu();
      await user.click(await enabledPublishItem());

      const dialog = await screen.findByRole('dialog');
      await user.type(within(dialog).getByTestId('publish-version-name'), 'v1');
      await user.click(within(dialog).getByRole('combobox'));
      await user.click(await screen.findByRole('option', { name: 'Development' }));
      await user.click(within(dialog).getByTestId('publish-terms-agree'));
      await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
      await within(dialog).findByTestId('publish-validation-status');
      await user.click(within(dialog).getByRole('button', { name: 'Publish' }));

      const notice = await screen.findByTestId('lifecycle-notice', {}, { timeout: READY_TIMEOUT_MS });
      expect(notice).toHaveTextContent('published to the Catalog');
      await waitFor(() => expect(reads()).toBeGreaterThanOrEqual(2));
      await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
      expect(await screen.findByTestId('agent-unpublish-menuitem')).toBeInTheDocument();
      expect(screen.getByTestId('lifecycle-notice')).toHaveTextContent('published to the Catalog');
    },
    testTimeout(30_000),
  );

  it(
    'keeps the actions hidden while a version picked in the selector is still loading',
    async () => {
      const agent = detail('published', 'v1');
      serveAgent(
        {
          ...agent,
          versions: [
            ...agent.versions,
            { id: '00000002-0000-4000-8001-000000000000', name: 'v2', status: 'draft', agent_type: 'classic', created_at: '2026-01-02T00:00:00Z' },
          ],
        },
        agent,
      );
      let release: () => void = () => undefined;
      const released = new Promise<void>((resolve) => {
        release = resolve;
      });
      server.use(
        getGetApplicationVersionDetailMockHandler(async () => {
          await released;
          return { ...agent.version_details, id: '00000002-0000-4000-8001-000000000000', name: 'v2', status: 'draft' } as ApplicationVersionDetail;
        }),
      );
      renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000/00000002-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

      // The agent itself has loaded (its name is in the form); only the version has not.
      await screen.findByDisplayValue('My Agent', {}, { timeout: READY_TIMEOUT_MS });
      expect(screen.queryByTestId('agent-lifecycle-menu-button')).not.toBeInTheDocument();
      release();
      expect(
        await screen.findByTestId('agent-lifecycle-menu-button', {}, { timeout: READY_TIMEOUT_MS }),
      ).toBeInTheDocument();
    },
    testTimeout(30_000),
  );
});
