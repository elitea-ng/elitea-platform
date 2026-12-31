/**
 * The agent/pipeline lifecycle plane — the REQUESTS, not the buttons.
 *
 * Every route exercised here was generated months ago and had zero callers
 * (`endpoints.manifest.json` recorded `"usedBy": []` for publish, unpublish,
 * publish_validate, fork and import_wizard alike). A control that renders and
 * calls nothing looks exactly like one that works, so every test below asserts
 * the request that reached the server, or the answer the server's own reply
 * produced — never that a button exists.
 */
import type { ReactElement } from 'react';

import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import JSZip from 'jszip';
import { focusManager, onlineManager } from '@tanstack/react-query';
import { HttpResponse, delay, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getGetPlatformSettingsMockHandler, getGetPlatformSettingsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { EntityLifecycleControls } from '../ui/EntityLifecycleControls';
import { MAX_PERMISSION_CHECKS } from '../model/useCreatableProjects';
import { EntityImportButton } from '../ui/EntityImportButton';
import { EntityLifecycleMenu } from '../ui/EntityLifecycleMenu';
import { useEntityImport } from '../model/useEntityLifecycle';
import { renderHookWithProviders, renderWithProviders } from './testUtils';

const BASE = '/api/v2';
const PROJECT = '00000002-0000-4000-8001-000000000000';

interface Recorded {
  readonly url: string;
  readonly method: string;
  readonly body: unknown;
}

let recorded: Recorded[] = [];

function record(request: Request, body: unknown): void {
  recorded.push({ url: request.url, method: request.method, body });
}

const registryLow = {
  project_id: '00000002-0000-4000-8001-000000000000',
  application_id: '00000007-0000-4000-8001-000000000000',
  application_name: 'Audit Agent',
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
};

const passValidation = {
  status: 'PASS',
  critical_issues: [],
  warnings: [],
  recommendations: [],
  validation_token: '0123456789abcdef',
};

function controls(overrides: Partial<Parameters<typeof EntityLifecycleControls>[0]> = {}): ReactElement {
  return (
    <EntityLifecycleControls
      entity="agents"
      projectId={PROJECT}
      projects={[
        { id: '00000002-0000-4000-8001-000000000000', name: 'Private' },
        { id: '00000005-0000-4000-8001-000000000000', name: 'Team' },
      ]}
      entityId="00000007-0000-4000-8001-000000000000"
      entityName="Audit Agent"
      tab="all"
      activeVersionId={'00000011-0000-4000-8001-000000000000'}
      activeVersionStatus="draft"
      {...overrides}
    />
  );
}

/** A project owner's lifecycle rights. The generated default answers random names, which grant nothing. */
const OWNER_GRANTS = [PERMISSIONS.applications.publish, 'models.applications.unpublish.post', PERMISSIONS.applications.fork, PERMISSIONS.applications.create];

function grant(names: readonly string[]): void {
  server.use(getPermissionListMockHandler(names.map((name) => ({ name, enabled: true }))));
}

interface ForkDocumentParts {
  readonly toolkits?: readonly unknown[];
  readonly skills?: readonly unknown[];
  readonly versionMeta?: Record<string, unknown>;
  readonly versionSkills?: readonly unknown[];
}

/** The fork document that the source project answers, with the parts a test names. */
function forkDocument(parts: ForkDocumentParts): void {
  server.use(
    http.get(`${BASE}/elitea_core/export_import/prompt_lib/:projectId/:entityId`, ({ request }) => {
      record(request, null);
      return HttpResponse.json({
        ok: true,
        applications: [
          {
            id: '00000007-0000-4000-8001-000000000000',
            name: 'Audit Agent',
            owner_id: '2',
            original_exported: true,
            versions: [{ name: 'base', meta: parts.versionMeta ?? {}, skills: parts.versionSkills ?? [] }],
          },
        ],
        toolkits: parts.toolkits ?? [],
        ...(parts.skills === undefined ? {} : { skills: parts.skills }),
      });
    }),
  );
}

beforeEach(() => {
  recorded = [];
  configureGeneratedClient({ baseUrl: BASE });
  grant(OWNER_GRANTS);
  server.use(
    // Publishing is not blocked unless a test says so; the generated default is random.
    getGetPlatformSettingsMockHandler(getGetPlatformSettingsResponseMock({ is_publish_blocked: false, publish_whitelist_project_ids: [] })),
    // Tier low publishes directly (ADR-0040 decision 3); the generated
    // default answers the spec example, which is high. The tier-aware path
    // has its own suite (governance.test.tsx).
    http.get(`${BASE}/elitea_core/agent_registry/prompt_lib/:projectId/:applicationId`, () =>
      HttpResponse.json({ ...registryLow, project_id: Number(PROJECT) }),
    ),
    http.post(`${BASE}/elitea_core/publish_validate/prompt_lib/:projectId/:versionId`, async ({ request }) => {
      record(request, await request.json());
      return HttpResponse.json(passValidation);
    }),
    http.post(`${BASE}/elitea_core/publish/prompt_lib/:projectId/:versionId`, async ({ request }) => {
      record(request, await request.json());
      return HttpResponse.json({
        public_agent_id: '00000007-0000-4000-8001-000000000000',
        public_version_id: '00000012-0000-4000-8001-000000000000',
        version_name: 'v1',
        catalog_agent_id: '00000031-0000-4000-8001-000000000000',
        catalog_version_id: '00000044-0000-4000-8001-000000000000',
      });
    }),
    http.post(`${BASE}/elitea_core/unpublish/prompt_lib/:projectId/:versionId`, async ({ request }) => {
      record(request, await request.json().catch(() => null));
      return HttpResponse.json({ status: 'deleted' });
    }),
    http.get(`${BASE}/elitea_core/export_import/prompt_lib/:projectId/:entityId`, ({ request }) => {
      record(request, null);
      return HttpResponse.json({
        ok: true,
        applications: [{ id: '00000007-0000-4000-8001-000000000000', name: 'Audit Agent', owner_id: '2', original_exported: true, versions: [] }],
        toolkits: [],
      });
    }),
    http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, async ({ request }) => {
      record(request, await request.json());
      return HttpResponse.json({ result: { agents: [] }, errors: {} }, { status: 201 });
    }),
    http.post(`${BASE}/elitea_core/import_wizard/prompt_lib/:projectId`, async ({ request }) => {
      record(request, await request.json());
      return HttpResponse.json({ result: { agents: [{ id: '9' }] }, errors: {} }, { status: 201 });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

async function openMenu(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
}

/**
 * Picks a category. It is REQUIRED by the wizard, because the Catalog buckets
 * published agents by `meta.category` and renders no bucket for an agent that
 * has none — a publish without one is published and invisible.
 */
async function chooseCategory(user: ReturnType<typeof userEvent.setup>, name = 'Development'): Promise<void> {
  await user.click(screen.getByRole('combobox'));
  await user.click(await screen.findByRole('option', { name }));
}


/** The Publish item once the platform policy has answered: until then it renders disabled (issue 3553). */
async function enabledPublishItem(): Promise<HTMLElement> {
  await waitFor(() => expect(screen.getByTestId('agent-publish-menuitem')).not.toHaveAttribute('aria-disabled', 'true'));
  return screen.getByTestId('agent-publish-menuitem');
}

describe('publish', () => {
  it('validates first, then publishes with the token the validation returned', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());

    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await chooseCategory(user);
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));

    // The wizard advances only when the validation ANSWER arrives.
    expect(await screen.findByTestId('publish-validation-status')).toHaveTextContent('PASS');
    await user.click(screen.getByRole('button', { name: 'Publish' }));

    await waitFor(() => expect(recorded.filter((call) => call.url.includes('/publish/'))).toHaveLength(1));
    const validate = recorded.find((call) => call.url.includes('/publish_validate/'));
    const publish = recorded.find((call) => call.url.includes('/publish/'));
    expect(validate?.url).toContain(`/prompt_lib/${PROJECT}/00000011-0000-4000-8001-000000000000`);
    expect(validate?.body).toMatchObject({ version_name: 'v1' });
    expect(publish?.body).toMatchObject({ version_name: 'v1', validation_token: '0123456789abcdef' });
  });

  it('sends the chosen category, because the catalogue groups by it', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await user.click(screen.getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Development' }));
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));

    await waitFor(() => expect(recorded.some((call) => call.url.includes('/publish_validate/'))).toBe(true));
    expect(recorded.find((call) => call.url.includes('/publish_validate/'))?.body).toMatchObject({
      category: 'Development',
    });
  });

  // The terms checkbox is the gate production puts on Continue. Without the
  // guard the wizard would validate on the first click regardless.
  it('sends nothing until the terms are accepted', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(recorded).toHaveLength(0);
  });

  // #2025: Continue with required fields missing used to do nothing at all.
  it('marks every missing field when Continue is pressed with the form incomplete', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.click(screen.getByRole('button', { name: 'Continue' }));

    expect(recorded).toHaveLength(0);
    expect(screen.getByTestId('publish-missing-summary')).toBeInTheDocument();
    expect(screen.getByTestId('publish-category-error')).toBeInTheDocument();
    expect(screen.getByTestId('publish-terms-error')).toBeInTheDocument();
    expect(screen.getByTestId('publish-version-name')).toHaveAttribute('aria-invalid', 'true');
  });

  // The server refuses `v 1` with a 400 and a regex message. Sending it and
  // rendering the refusal is worse than not sending it.
  it('sends nothing when the version name breaks the server rule', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v 1');
    await chooseCategory(user);
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(recorded).toHaveLength(0);
  });

  // `publish_validate` answers 422 on FAIL with the SAME body it uses for a
  // pass. Reported as a transport error, the author sees "the request failed"
  // for the one case where it worked and said no.
  it('renders a 422 FAIL as a result and refuses to publish', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/publish_validate/prompt_lib/:projectId/:versionId`, () =>
        HttpResponse.json(
          {
            status: 'FAIL',
            validation_token: null,
            critical_issues: [{ rule: 'generic_name', issue: 'The name is too generic' }],
          },
          { status: 422 },
        ),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await chooseCategory(user);
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));

    expect(await screen.findByTestId('publish-validation-status')).toHaveTextContent('FAIL');
    expect(screen.getByText('The name is too generic')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Publish' }));
    expect(recorded.some((call) => call.url.includes('/publish/'))).toBe(false);
  });

  // The deployment-wide guardrail answers 403. Told "the version did not pass
  // validation", the author would edit an agent that is not the problem.
  it('names the guardrail when the server answers 403', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/publish/prompt_lib/:projectId/:versionId`, () =>
        HttpResponse.json({ error: 'publishing is blocked on this deployment' }, { status: 403 }),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await chooseCategory(user);
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await screen.findByTestId('publish-validation-status');
    await user.click(screen.getByRole('button', { name: 'Publish' }));

    expect(await screen.findByTestId('lifecycle-error')).toHaveTextContent('publishing is blocked on this deployment');
  });

  // The catalogue ids are the difference between "the Published tab lists it"
  // and "the Catalog serves it" — the split the server change closed.
  it('reports the catalogue when the publish returned catalogue ids', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await chooseCategory(user);
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await screen.findByTestId('publish-validation-status');
    await user.click(screen.getByRole('button', { name: 'Publish' }));

    expect(await screen.findByTestId('lifecycle-notice')).toHaveTextContent('published to the Catalog');
  });

  it('does not claim the Catalog when the publish named no catalogue rows', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/publish/prompt_lib/:projectId/:versionId`, () =>
        HttpResponse.json({ public_agent_id: '00000007-0000-4000-8001-000000000000', public_version_id: '00000012-0000-4000-8001-000000000000', version_name: 'v1' }),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());
    await user.type(screen.getByTestId('publish-version-name'), 'v1');
    await chooseCategory(user);
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await screen.findByTestId('publish-validation-status');
    await user.click(screen.getByRole('button', { name: 'Publish' }));

    const notice = await screen.findByTestId('lifecycle-notice');
    expect(notice).toHaveTextContent('This version is published.');
    expect(notice).not.toHaveTextContent('Catalog');
  });
});

describe('unpublish', () => {
  it('is offered only for a published version, and posts to the version', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls({ activeVersionStatus: 'published' }));
    await openMenu(user);
    expect(screen.queryByTestId('agent-publish-menuitem')).not.toBeInTheDocument();
    await user.click(await screen.findByTestId('agent-unpublish-menuitem'));
    // Issue 3439: it confirms first, and nothing is sent until it is confirmed.
    const dialog = await screen.findByRole('dialog');
    expect(recorded.some((call) => call.url.includes('/unpublish/'))).toBe(false);
    await user.click(within(dialog).getByRole('button', { name: 'Unpublish' }));

    await waitFor(() => expect(recorded.some((call) => call.url.includes('/unpublish/'))).toBe(true));
    expect(recorded.find((call) => call.url.includes('/unpublish/'))?.url).toContain(`/prompt_lib/${PROJECT}/00000011-0000-4000-8001-000000000000`);
    expect(await screen.findByTestId('lifecycle-notice')).toHaveTextContent('no longer published');
  });

  it('keeps the confirmation open, Confirm disabled, until the server answers', async () => {
    let release: () => void = () => undefined;
    const released = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      http.post(`${BASE}/elitea_core/unpublish/prompt_lib/:projectId/:versionId`, async () => {
        await released;
        return HttpResponse.json({ status: 'deleted' });
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(controls({ activeVersionStatus: 'published' }));
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-unpublish-menuitem'));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Unpublish' }));

    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Unpublish' })).toBeDisabled());
    release();
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(screen.getByTestId('lifecycle-notice')).toHaveTextContent('no longer published');
  });

  it('is not offered for a draft version', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    expect(screen.queryByTestId('agent-unpublish-menuitem')).not.toBeInTheDocument();
    expect(await screen.findByTestId('agent-publish-menuitem')).toBeInTheDocument();
  });
});

/*
 * Issue 3466: a Viewer holds `fork.post` but neither publish string, and the
 * menu offered Publish anyway. The permission list here is the Viewer's
 * lifecycle subset, not an admin's.
 */
describe('as a Viewer (issue 3466)', () => {
  it('offers no Publish to a caller without the publish permission, and keeps Fork when it is granted', async () => {
    grant([PERMISSIONS.applications.fork, PERMISSIONS.applications.export]);
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);

    expect(await screen.findByTestId('agent-fork-menuitem')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-publish-menuitem')).not.toBeInTheDocument();
    expect(screen.getByTestId('agent-share-entity-menuitem')).toBeInTheDocument();
  });

  it('offers no Unpublish on a published version without the unpublish permission', async () => {
    grant([PERMISSIONS.applications.fork]);
    const user = userEvent.setup();
    renderWithProviders(controls({ activeVersionStatus: 'published' }));
    await openMenu(user);

    expect(await screen.findByTestId('agent-fork-menuitem')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-unpublish-menuitem')).not.toBeInTheDocument();
  });

  it('offers no Fork without the fork permission', async () => {
    grant([]);
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);

    expect(await screen.findByTestId('agent-share-entity-menuitem')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-fork-menuitem')).not.toBeInTheDocument();
    expect(screen.queryByTestId('agent-publish-menuitem')).not.toBeInTheDocument();
  });

  it('leaves the owner menu as it was: Fork and Publish', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);

    expect(await enabledPublishItem()).toBeInTheDocument();
    expect(await screen.findByTestId('agent-fork-menuitem')).toBeInTheDocument();
  });
});

/*
 * Issue 3553: Block Agent Publishing was on and Publish opened the wizard,
 * which ran validation and only then met the server's 403.
 */
describe('while the platform blocks agent publishing (issue 3553)', () => {
  function block(whitelist: readonly string[]): void {
    server.use(getGetPlatformSettingsMockHandler(getGetPlatformSettingsResponseMock({ is_publish_blocked: true, publish_whitelist_project_ids: [...whitelist] })));
  }

  it('shows Publish disabled with the reason, and the wizard cannot be opened', async () => {
    block([]);
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);

    expect(await screen.findByTestId('agent-publish-blocked-reason')).toHaveTextContent('Publishing is blocked on this deployment');
    const item = screen.getByTestId('agent-publish-menuitem');
    expect(item).toHaveAttribute('aria-disabled', 'true');
    fireEvent.click(item);
    expect(screen.queryByTestId('publish-version-name')).not.toBeInTheDocument();
    expect(recorded.some((call) => call.url.includes('/publish_validate/'))).toBe(false);
  });

  it('keeps Publish disabled, with no reason, until the policy has answered', async () => {
    let answer: () => void = () => undefined;
    const answered = new Promise<void>((resolve) => {
      answer = resolve;
    });
    server.use(
      http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, async () => {
        await answered;
        return HttpResponse.json(getGetPlatformSettingsResponseMock({ is_publish_blocked: false, publish_whitelist_project_ids: [] }));
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);

    const pending = await screen.findByTestId('agent-publish-menuitem');
    expect(pending).toHaveAttribute('aria-disabled', 'true');
    expect(screen.queryByTestId('agent-publish-blocked-reason')).not.toBeInTheDocument();
    fireEvent.click(pending);
    expect(screen.queryByTestId('publish-version-name')).not.toBeInTheDocument();

    answer();
    await user.click(await enabledPublishItem());
    expect(await screen.findByTestId('publish-version-name')).toBeInTheDocument();
  });

  it('keeps Publish enabled for a whitelisted project', async () => {
    block([PROJECT]);
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await enabledPublishItem());

    expect(await screen.findByTestId('publish-version-name')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-publish-blocked-reason')).not.toBeInTheDocument();
  });

  it('keeps Unpublish available on a published version', async () => {
    block([]);
    const user = userEvent.setup();
    renderWithProviders(controls({ activeVersionStatus: 'published' }));
    await openMenu(user);

    expect(await screen.findByTestId('agent-unpublish-menuitem')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-publish-blocked-reason')).not.toBeInTheDocument();
  });
});

describe('share', () => {
  it('copies a VERSION link and says so', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(screen.getByTestId('agent-share-version-menuitem'));

    expect(await screen.findByTestId('lifecycle-notice')).toHaveTextContent('copied to the clipboard');
    expect(await navigator.clipboard.readText()).toContain('/agents/all/00000007-0000-4000-8001-000000000000/00000011-0000-4000-8001-000000000000');
  });

  it('copies an ENTITY link with no version segment', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(screen.getByTestId('agent-share-entity-menuitem'));

    await screen.findByTestId('lifecycle-notice');
    const link = await navigator.clipboard.readText();
    expect(link).toContain('/agents/all/00000007-0000-4000-8001-000000000000?');
    expect(link).not.toContain('/agents/all/00000007-0000-4000-8001-000000000000/00000011-0000-4000-8001-000000000000');
  });

  // Share is a link, not a server call. A share that quietly posted somewhere
  // would be inventing a contract the server does not have.
  it('reaches no endpoint at all', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(screen.getByTestId('agent-share-entity-menuitem'));
    await screen.findByTestId('lifecycle-notice');
    expect(recorded).toHaveLength(0);
  });
});

describe('fork', () => {
  // Two calls in order: read the source with `?fork=true`, then write to the
  // TARGET project. Reading without `fork=true` drops the parent pointers;
  // writing to the source project makes a copy where the original already is.
  it('reads the fork document from the source and writes it to the chosen project', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await waitFor(() => expect(screen.queryByTestId('fork-preview-loading')).not.toBeInTheDocument());

    await user.click(screen.getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    await user.click(screen.getByRole('button', { name: 'Fork' }));

    await waitFor(() => expect(recorded.some((call) => call.url.includes('/fork/'))).toBe(true));
    const read = recorded.find((call) => call.url.includes('/export_import/'));
    const write = recorded.find((call) => call.url.includes('/fork/'));
    expect(read?.url).toContain(`/prompt_lib/${PROJECT}/00000007-0000-4000-8001-000000000000`);
    expect(read?.url).toContain('fork=true');
    // #1993: the open version (11) is the one copied, not the newest.
    expect(read?.url).toContain('follow_version_ids=00000011-0000-4000-8001-000000000000');
    expect(write?.url).toContain('/fork/prompt_lib/00000005-0000-4000-8001-000000000000');
    expect(write?.body).toMatchObject({ applications: [{ id: '00000007-0000-4000-8001-000000000000', name: 'Audit Agent' }] });
  });

  // #3756 and #4956: the dialog shows the notes the server holds now, read from
  // the fork document each time it opens, not the ones the page loaded before a Save.
  it('shows the Editor notes that the fork document holds, and nothing when there are none', async () => {
    forkDocument({ versionMeta: { notes: 'Owner: support team' } });
    const user = userEvent.setup();
    const { unmount } = renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    expect(await screen.findByTestId('fork-entity-notes')).toHaveTextContent('Owner: support team');
    unmount();

    forkDocument({ versionMeta: { notes: '  ' } });
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await waitFor(() => expect(screen.queryByTestId('fork-preview-loading')).not.toBeInTheDocument());
    expect(screen.queryByTestId('fork-entity-notes')).not.toBeInTheDocument();
  });

  it('shows the notes saved after the page loaded, on the second opening', async () => {
    forkDocument({ versionMeta: { notes: 'FK8 editor notes original' } });
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    expect(await screen.findByTestId('fork-entity-notes')).toHaveTextContent('FK8 editor notes original');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    // A Save changes the notes on the server. The page does not reload.
    forkDocument({ versionMeta: { notes: 'FK8 editor notes MODIFIED IN B' } });
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await waitFor(() => expect(screen.getByTestId('fork-entity-notes')).toHaveTextContent('FK8 editor notes MODIFIED IN B'));
  });

  // #4950
  it('keeps Fork off until a project is picked, and does not preselect the source project', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls({ projects: [{ id: PROJECT, name: 'Source' }, { id: '00000005-0000-4000-8001-000000000000', name: 'Team' }] }));
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await waitFor(() => expect(screen.queryByTestId('fork-preview-loading')).not.toBeInTheDocument());

    expect(screen.getByRole('button', { name: 'Fork' })).toBeDisabled();
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    expect(screen.queryByRole('option', { name: 'Source' })).not.toBeInTheDocument();
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    expect(screen.getByRole('button', { name: 'Fork' })).toBeEnabled();
    expect(recorded.some((call) => call.url.includes('/fork/'))).toBe(false);
  });

  // #4976, #4953, #4954, #4977
  it('lists the toolkits, the nested agents and the skills of the fork, with a count and the credentials note', async () => {
    forkDocument({
      toolkits: [
        { name: 'tavily', type: 'tavily', import_uuid: 't1' },
        { name: 'mcp', type: 'mcp', import_uuid: 't2' },
        { name: 'Helper agent', type: 'application', import_uuid: 't3', settings: { application_id: '00000009-0000-4000-8001-000000000000' } },
      ],
      skills: [
        { name: 'Skill A', import_uuid: 's1' },
        { name: 'Skill B', import_uuid: 's2' },
      ],
    });
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));

    const toolkits = await screen.findByTestId('fork-toolkits');
    expect(toolkits).toHaveTextContent('tavily (tavily)');
    expect(toolkits).toHaveTextContent('mcp (mcp)');
    expect(toolkits).not.toHaveTextContent('Helper agent');
    expect(screen.getByTestId('fork-nested')).toHaveTextContent('Helper agent');
    expect(screen.getByTestId('fork-credentials-note')).toHaveTextContent('enter the credentials again');
    expect(screen.getByTestId('fork-skills-count')).toHaveTextContent('2 of 2 skills selected');
    expect(screen.getByTestId('fork-skills')).toHaveTextContent('Skill A');

    await user.click(screen.getByRole('checkbox', { name: 'Skill B' }));
    expect(screen.getByTestId('fork-skills-count')).toHaveTextContent('1 of 2 skills selected');
  });

  it('does not copy a skill that the user unticked: it leaves the skills and the version references', async () => {
    forkDocument({
      skills: [
        { name: 'Skill A', import_uuid: 's1' },
        { name: 'Skill B', import_uuid: 's2' },
      ],
      versionSkills: [{ import_uuid: 's1', version_name: 'base' }, { import_uuid: 's2', version_name: 'base' }],
    });
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await screen.findByTestId('fork-skills');
    await user.click(screen.getByRole('checkbox', { name: 'Skill B' }));
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    await user.click(screen.getByRole('button', { name: 'Fork' }));

    await waitFor(() => expect(recorded.some((call) => call.url.includes('/fork/'))).toBe(true));
    const write = recorded.find((call) => call.url.includes('/fork/'));
    const body = write?.body as { skills: { import_uuid: string }[]; applications: { versions: { skills: { import_uuid: string }[] }[] }[] };
    expect(body.skills.map((skill) => skill.import_uuid)).toEqual(['s1']);
    expect(body.applications[0]?.versions[0]?.skills.map((reference) => reference.import_uuid)).toEqual(['s1']);
    // The document that the dialog showed is the one that was sent: one read, one write.
    expect(recorded.filter((call) => call.url.includes('/export_import/'))).toHaveLength(1);
  });

  async function forkIntoTeam(user: ReturnType<typeof userEvent.setup>): Promise<void> {
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await waitFor(() => expect(screen.queryByTestId('fork-preview-loading')).not.toBeInTheDocument());
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    await user.click(screen.getByRole('button', { name: 'Fork' }));
  }

  // #4956 again: the component stays mounted, so the second opening must not show or send the first one.
  it('shows and sends the document of the second opening, and keeps Fork off while it is read', async () => {
    forkDocument({ versionMeta: { notes: 'first notes' }, skills: [{ name: 'Old skill', import_uuid: 'old' }], versionSkills: [{ import_uuid: 'old' }] });
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    expect(await screen.findByTestId('fork-entity-notes')).toHaveTextContent('first notes');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    // The notes and the skills change on the server, and the answer is slow.
    server.use(
      http.get(`${BASE}/elitea_core/export_import/prompt_lib/:projectId/:entityId`, async ({ request }) => {
        record(request, null);
        await delay(150);
        return HttpResponse.json({
          ok: true,
          applications: [{ id: '00000007-0000-4000-8001-000000000000', name: 'Audit Agent', versions: [{ name: 'base', meta: { notes: 'second notes' }, skills: [{ import_uuid: 'new' }] }] }],
          toolkits: [],
          skills: [{ name: 'New skill', import_uuid: 'new' }],
        });
      }),
    );
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    // While it is read: no old notes, no old list, Fork off.
    expect(screen.getByTestId('fork-preview-loading')).toBeInTheDocument();
    expect(screen.queryByTestId('fork-entity-notes')).not.toBeInTheDocument();
    expect(screen.queryByText('Old skill')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Fork' })).toBeDisabled();

    await waitFor(() => expect(screen.getByTestId('fork-entity-notes')).toHaveTextContent('second notes'));
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    await user.click(screen.getByRole('button', { name: 'Fork' }));
    await waitFor(() => expect(recorded.some((call) => call.url.includes('/fork/'))).toBe(true));
    const body = recorded.find((call) => call.url.includes('/fork/'))?.body as { skills: { import_uuid: string }[] };
    expect(body.skills.map((skill) => skill.import_uuid)).toEqual(['new']);
  });

  it('does not read the document again on focus, so the ticks keep matching it', async () => {
    forkDocument({ skills: [{ name: 'Skill A', import_uuid: 's1' }] });
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await screen.findByTestId('fork-skills');
    const reads = recorded.filter((call) => call.url.includes('/export_import/')).length;

    // The two events of a background read: the window gets focus again, and the network comes back.
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(recorded.filter((call) => call.url.includes('/export_import/'))).toHaveLength(reads);
  });

  it('shows an error with Try again when the document cannot be read, and keeps Fork off', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/export_import/prompt_lib/:projectId/:entityId`, () => HttpResponse.json({ error: 'boom' }, { status: 500 })),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    expect(await screen.findByTestId('fork-preview-error')).toBeInTheDocument();
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    expect(screen.getByRole('button', { name: 'Fork' })).toBeDisabled();

    forkDocument({ skills: [{ name: 'Skill A', import_uuid: 's1' }] });
    await user.click(screen.getByTestId('fork-preview-retry'));
    expect(await screen.findByTestId('fork-skills')).toBeInTheDocument();
    expect(screen.queryByTestId('fork-preview-error')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Fork' })).toBeEnabled();
  });

  it('says there is no project to copy to when the only project is the source', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls({ projects: [{ id: PROJECT, name: 'Source' }] }));
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    expect(await screen.findByTestId('fork-no-projects')).toBeInTheDocument();
  });

  function forkAnswer(agents: unknown[], errors: unknown = {}, status = 201): void {
    server.use(http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, () => HttpResponse.json({ result: { agents }, errors }, { status })));
  }
  const copyOf = (id: string, name: string, source: string): unknown => ({ id, name, version_details: { agent_type: 'openai', meta: { parent_entity_id: source } } });

  it('opens the copy of the main entity even when a nested agent comes first in the answer', async () => {
    forkAnswer([
      copyOf('00000055-0000-4000-8001-000000000000', 'Helper', '00000099-0000-4000-8001-000000000000'),
      copyOf('00000044-0000-4000-8001-000000000000', 'Audit Agent', '00000007-0000-4000-8001-000000000000'),
    ]);
    const openCopy = vi.fn();
    const user = userEvent.setup();
    renderWithProviders(controls({ openCopy }));
    await forkIntoTeam(user);
    await user.click(await screen.findByTestId('fork-complete-got-it'));
    expect(String(openCopy.mock.calls[0]?.[0])).toContain('/agents/all/00000044-0000-4000-8001-000000000000');
  });

  it('does not say Fork Complete, and Got it opens nothing, when only a nested agent was created', async () => {
    forkAnswer(
      [copyOf('00000055-0000-4000-8001-000000000000', 'Helper', '00000099-0000-4000-8001-000000000000')],
      { agents: [{ index: 0, name: 'Audit Agent', msg: 'the main agent failed' }] },
      207,
    );
    const openCopy = vi.fn();
    const user = userEvent.setup();
    renderWithProviders(controls({ openCopy }));
    await forkIntoTeam(user);

    expect(await screen.findByTestId('fork-complete-dialog')).toHaveTextContent('The main entity was not copied');
    expect(screen.queryByText('Got it')).not.toBeInTheDocument();
    expect(screen.getByTestId('fork-complete-failures')).toHaveTextContent('the main agent failed');
    await user.click(screen.getByTestId('fork-complete-got-it'));
    expect(openCopy).not.toHaveBeenCalled();
  });

  // #4951
  it('shows Fork Complete with what was created, and Got it opens the copy in the target project', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, () =>
        HttpResponse.json(
          {
            result: {
              agents: [{ id: '00000044-0000-4000-8001-000000000000', name: 'Audit Agent', version_details: { agent_type: 'openai' } }],
              toolkits: [{ id: '1', name: 'tavily', needs_connection: true }],
              skills: [{ id: '2', name: 'Skill A' }],
            },
            errors: {},
          },
          { status: 201 },
        ),
      ),
    );
    {
      const user = userEvent.setup();
      const openCopy = vi.fn();
      renderWithProviders(controls({ openCopy }));
      await forkIntoTeam(user);

      expect(await screen.findByTestId('fork-complete-dialog')).toBeInTheDocument();
      expect(screen.getByTestId('fork-complete-entities')).toHaveTextContent('Audit Agent (agent)');
      expect(screen.getByTestId('fork-complete-skills')).toHaveTextContent('Skill A');
      expect(screen.getByTestId('fork-complete-toolkits')).toHaveTextContent('tavily');
      expect(screen.getByTestId('fork-complete-setup')).toHaveTextContent('1 toolkits need their credentials');
      expect(screen.queryByTestId('fork-complete-failures')).not.toBeInTheDocument();

      await user.click(screen.getByTestId('fork-complete-got-it'));
      expect(openCopy).toHaveBeenCalledOnce();
      const target = String(openCopy.mock.calls[0]?.[0]);
      expect(target).toContain('/00000005-0000-4000-8001-000000000000/agents/all/00000044-0000-4000-8001-000000000000');
    }
  });

  // 207 means part of it forked. Reported as a plain success, the errors
  // channel the server just sent is invisible.
  it('lists what failed in Fork Complete when the route answers 207', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, () =>
        HttpResponse.json(
          {
            result: { agents: [{ id: '00000044-0000-4000-8001-000000000000', name: 'Audit Agent' }] },
            errors: { skills: [{ index: 1, name: 'Skill B', msg: 'unable to link skill' }] },
          },
          { status: 207 },
        ),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls());
    await forkIntoTeam(user);

    const failures = await screen.findByTestId('fork-complete-failures');
    expect(failures).toHaveTextContent('Skill B: unable to link skill');
    expect(screen.getByTestId('fork-complete-entities')).toHaveTextContent('Audit Agent');
  });
});

/**
 * #4975: a fork creates an application in the target project, so the dialog
 * offers only the projects where the caller can create. A Viewer holds
 * `fork.post` in a project and cannot create there.
 */
describe('the fork targets (#4975)', () => {
  const TEAM = '00000005-0000-4000-8001-000000000000';
  const VIEWED = '00000006-0000-4000-8001-000000000000';

  function permissionsPerProject(byProject: Record<string, readonly string[]>): void {
    server.use(
      http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, ({ params }) =>
        HttpResponse.json(
          (byProject[String(params['projectId'])] ?? OWNER_GRANTS).map((name) => ({ name, enabled: true })),
        ),
      ),
    );
  }

  async function openFork(user: ReturnType<typeof userEvent.setup>): Promise<void> {
    await openMenu(user);
    await user.click(await screen.findByTestId('agent-fork-menuitem'));
    await waitFor(() => expect(screen.queryByTestId('fork-preview-loading')).not.toBeInTheDocument());
  }

  it('offers a project where the caller can create and not one where the caller is a Viewer', async () => {
    permissionsPerProject({ [PROJECT]: OWNER_GRANTS, [TEAM]: OWNER_GRANTS, [VIEWED]: [PERMISSIONS.applications.fork] });
    const user = userEvent.setup();
    renderWithProviders(
      controls({
        projects: [
          { id: TEAM, name: 'Team' },
          { id: VIEWED, name: 'Read only' },
        ],
      }),
    );
    await openFork(user);
    await waitFor(() => expect(screen.queryByTestId('fork-projects-checking')).not.toBeInTheDocument());
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));

    expect(await screen.findByRole('option', { name: 'Team' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'Read only' })).not.toBeInTheDocument();
  });

  it('says so when there is no project to copy to', async () => {
    permissionsPerProject({ [PROJECT]: OWNER_GRANTS, [VIEWED]: [PERMISSIONS.applications.fork] });
    const user = userEvent.setup();
    renderWithProviders(controls({ projects: [{ id: VIEWED, name: 'Read only' }] }));
    await openFork(user);
    expect(await screen.findByTestId('fork-no-projects')).toBeInTheDocument();
  });

  it('keeps a project whose permissions could not be read, and the server decides', async () => {
    server.use(
      http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, ({ params }) =>
        params['projectId'] === TEAM
          ? HttpResponse.json({ error: 'boom' }, { status: 500 })
          : HttpResponse.json(OWNER_GRANTS.map((name) => ({ name, enabled: true }))),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls({ projects: [{ id: TEAM, name: 'Team' }] }));
    await openFork(user);
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    expect(await screen.findByRole('option', { name: 'Team' })).toBeInTheDocument();
  });

  it('reads no permission list beyond the bound and shows every project', async () => {
    const many = Array.from({ length: MAX_PERMISSION_CHECKS + 1 }, (_, index) => ({
      id: `0000${String(index + 10).padStart(4, '0')}-0000-4000-8001-000000000000`,
      name: `Project ${String(index)}`,
    }));
    const user = userEvent.setup();
    renderWithProviders(controls({ projects: many }));
    await openFork(user);
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    expect(await screen.findAllByRole('option')).toHaveLength(many.length + 1);
  });

  it('shows a clear message when the server refuses the fork with 403', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, () =>
        HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 }),
      ),
    );
    const user = userEvent.setup();
    renderWithProviders(controls({ projects: [{ id: TEAM, name: 'Team' }] }));
    await openFork(user);
    await user.click(within(screen.getByTestId('fork-target-project')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Team' }));
    await user.click(screen.getByRole('button', { name: 'Fork' }));

    expect(await screen.findByTestId('fork-error')).toHaveTextContent('You cannot create in the chosen project');
  });
});

describe('the pipeline copy of the menu', () => {
  // `Publish` answers 400 `pipeline_not_publishable` for a pipeline. A control
  // whose only possible outcome is a refusal must not be offered.
  it('offers share and fork but never publish', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls({ entity: 'pipelines' }));
    await user.click(screen.getByTestId('pipeline-lifecycle-menu-button'));
    expect(await screen.findByTestId('pipeline-fork-menuitem')).toBeInTheDocument();
    expect(screen.getByTestId('pipeline-share-entity-menuitem')).toBeInTheDocument();
    expect(screen.queryByTestId('pipeline-publish-menuitem')).not.toBeInTheDocument();
    expect(screen.queryByTestId('pipeline-unpublish-menuitem')).not.toBeInTheDocument();
  });

  it('builds its share link on the pipelines route', async () => {
    const user = userEvent.setup();
    renderWithProviders(controls({ entity: 'pipelines' }));
    await user.click(screen.getByTestId('pipeline-lifecycle-menu-button'));
    await user.click(screen.getByTestId('pipeline-share-entity-menuitem'));
    await screen.findByTestId('lifecycle-notice');
    expect(await navigator.clipboard.readText()).toContain('/pipelines/all/00000007-0000-4000-8001-000000000000');
  });
});

describe('EntityLifecycleMenu on its own', () => {
  it('offers no version share when there is no open version', async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="agent"
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
      />,
    );
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    expect(screen.queryByTestId('agent-share-version-menuitem')).not.toBeInTheDocument();
    expect(screen.getByTestId('agent-share-entity-menuitem')).toBeInTheDocument();
  });

  it('#1997 offers "Compare versions" only when the caller passes a handler, and calls it', async () => {
    const user = userEvent.setup();
    const onCompareVersions = vi.fn();
    const { unmount } = renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="agent"
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
        onCompareVersions={onCompareVersions}
      />,
    );
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    await user.click(screen.getByTestId('agent-compare-versions-menuitem'));
    expect(onCompareVersions).toHaveBeenCalledOnce();
    unmount();

    renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="agent"
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
      />,
    );
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    expect(screen.queryByTestId('agent-compare-versions-menuitem')).not.toBeInTheDocument();
  });

  it('#4974 offers "Compare to public version" only when the caller passes a handler, and calls it', async () => {
    const user = userEvent.setup();
    const onComparePublic = vi.fn();
    const { unmount } = renderWithProviders(
      <EntityLifecycleMenu testIdPrefix="agent" isPublished={false} onShareEntity={vi.fn()} onFork={vi.fn()} entityActions={{ onComparePublic }} />,
    );
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    await user.click(screen.getByTestId('agent-compare-public-menuitem'));
    expect(onComparePublic).toHaveBeenCalledOnce();
    unmount();

    renderWithProviders(<EntityLifecycleMenu testIdPrefix="agent" isPublished={false} onShareEntity={vi.fn()} onFork={vi.fn()} />);
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    expect(screen.queryByTestId('agent-compare-public-menuitem')).not.toBeInTheDocument();
  });

  it('disables the trigger while the entity id is unknown', () => {
    renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="agent"
        disabled
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
      />,
    );
    expect(screen.getByTestId('agent-lifecycle-menu-button')).toBeDisabled();
  });

  /*
   * Export and Delete are the two items the PIPELINE editor adds and the AGENT
   * editor does not — the agent keeps its own toolbar buttons, and a second
   * Delete beside the first is how two code paths drift. The menu must
   * therefore render each item only when the caller asked for it.
   */
  it('offers no export and no delete when the caller passes neither handler', async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="agent"
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
      />,
    );
    await user.click(screen.getByTestId('agent-lifecycle-menu-button'));
    expect(screen.queryByTestId('agent-export-menuitem')).not.toBeInTheDocument();
    expect(screen.queryByTestId('agent-delete-menuitem')).not.toBeInTheDocument();
  });

  it('runs the export handler and closes the menu', async () => {
    const onExport = vi.fn();
    const user = userEvent.setup();
    renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="pipeline"
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
        entityActions={{ onExport, onDelete: vi.fn() }}
      />,
    );
    await user.click(screen.getByTestId('pipeline-lifecycle-menu-button'));
    await user.click(screen.getByTestId('pipeline-export-menuitem'));

    expect(onExport).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.queryByTestId('pipeline-export-menuitem')).not.toBeInTheDocument());
  });

  it('runs the delete handler', async () => {
    const onDelete = vi.fn();
    const user = userEvent.setup();
    renderWithProviders(
      <EntityLifecycleMenu
        testIdPrefix="pipeline"
        isPublished={false}
        onShareEntity={vi.fn()}
        onFork={vi.fn()}
        entityActions={{ onExport: vi.fn(), onDelete }}
      />,
    );
    await user.click(screen.getByTestId('pipeline-lifecycle-menu-button'));
    await user.click(screen.getByTestId('pipeline-delete-menuitem'));

    expect(onDelete).toHaveBeenCalledTimes(1);
  });

  it('forwards both handlers through EntityLifecycleControls', async () => {
    const onExport = vi.fn();
    const onDelete = vi.fn();
    const user = userEvent.setup();
    renderWithProviders(
      controls({
        entity: 'pipelines',
        entityActions: { onExport, onDelete },
      }),
    );
    await user.click(screen.getByTestId('pipeline-lifecycle-menu-button'));
    await user.click(screen.getByTestId('pipeline-export-menuitem'));
    await user.click(screen.getByTestId('pipeline-lifecycle-menu-button'));
    await user.click(screen.getByTestId('pipeline-delete-menuitem'));

    expect(onExport).toHaveBeenCalledTimes(1);
    expect(onDelete).toHaveBeenCalledTimes(1);
  });
});

describe('import', () => {
  function exportedFile(content: string, name = 'agent.json'): File {
    const file = new File([content], name, { type: 'application/json' });
    Object.defineProperty(file, 'text', { value: () => Promise.resolve(content) });
    return file;
  }

  const document = JSON.stringify({
    ok: true,
    applications: [{ name: 'Audit Agent', versions: [] }],
    toolkits: [{ name: 'GitHub' }],
    skills: [{ name: 'Reviewer' }],
  });

  it('previews the file, then posts the WHOLE document to the import wizard', async () => {
    const user = userEvent.setup();
    const { result } = renderHookWithProviders(() => useEntityImport(PROJECT));
    renderWithProviders(
      <EntityImportButton
        testIdPrefix="agents"
        isImporting={false}
        onImport={async (doc) => {
          await result.current.run.mutateAsync(doc);
        }}
      />,
    );
    await user.upload(screen.getByTestId('agents-import-input'), exportedFile(document));

    // The preview names what will be created before anything is written.
    expect(await screen.findByRole('heading', { name: 'Audit Agent' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Import' }));

    await waitFor(() => expect(recorded.some((call) => call.url.includes('/import_wizard/'))).toBe(true));
    const sent = recorded.find((call) => call.url.includes('/import_wizard/'));
    expect(sent?.url).toContain(`/import_wizard/prompt_lib/${PROJECT}`);
    // The toolkits and skills halves must ride along; a body narrowed to
    // `{applications}` imports an agent with none of its attachments.
    expect(sent?.body).toMatchObject({
      applications: [{ name: 'Audit Agent' }],
      toolkits: [{ name: 'GitHub' }],
      skills: [{ name: 'Reviewer' }],
    });
  });

  // Issue 3010: a zip with team.yaml goes to the team route with its team,
  // and a refusal stays in the dialog in the server's words.
  async function teamZipFile(): Promise<File> {
    const zip = new JSZip();
    zip.file('team.yaml', 'kind: team\nname: Dev team\nmembers: [lead.agent.md, impl.agent.md]\nlead: lead.agent.md\n');
    zip.file('lead.agent.md', '---\nname: Coordinator\n---\nLead.');
    zip.file('impl.agent.md', '---\nname: Implementer\n---\nBuild.');
    return new File([await zip.generateAsync({ type: 'arraybuffer' })], 'dev.team.zip');
  }

  function teamImportButton(run: ReturnType<typeof useEntityImport>['run']): ReactElement {
    return (
      <EntityImportButton
        testIdPrefix="agents"
        isImporting={false}
        onImport={async (request) => {
          await run.mutateAsync(request);
        }}
      />
    );
  }

  it('posts a team zip to the team import with the team and its lead', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/team_import/prompt_lib/:projectId`, async ({ request }) => {
        record(request, await request.json());
        return HttpResponse.json({ team: { id: '00000001-0000-4000-8001-000000000000' }, result: {}, errors: {} }, { status: 201 });
      }),
    );
    const user = userEvent.setup({ applyAccept: false });
    const { result } = renderHookWithProviders(() => useEntityImport(PROJECT));
    renderWithProviders(teamImportButton(result.current.run));
    await user.upload(screen.getByTestId('agents-import-input'), await teamZipFile());

    expect(await screen.findByTestId('agents-import-team')).toHaveTextContent('Dev team');
    // Issue 3142: the members are a list, the lead carries its badge, and the
    // labelled summary and the no-model notice are their own blocks.
    const members = within(screen.getByRole('list', { name: 'Members of Dev team' })).getAllByRole('listitem');
    expect(members.map((row) => row.textContent)).toEqual([
      expect.stringContaining('Coordinator'),
      expect.stringContaining('Implementer'),
    ]);
    expect(within(members[0] as HTMLElement).getByTestId('agent-roster-lead-badge')).toHaveTextContent('Lead');
    expect(within(members[1] as HTMLElement).queryByTestId('agent-roster-lead-badge')).toBeNull();
    expect(members[0]).toHaveTextContent("Model: this project's default");
    expect(screen.getByTestId('agents-import-stat-agents')).toHaveTextContent('Agents2');
    expect(screen.getByTestId('agents-import-stat-toolkits')).toHaveTextContent('Toolkits0');
    expect(screen.getByTestId('agents-import-notices')).toHaveTextContent('Coordinator, Implementer: the file names no model');
    const confirm = screen.getByRole('button', { name: 'Import team' });
    expect(confirm).toBeEnabled();
    await user.click(confirm);

    await waitFor(() => expect(recorded.some((call) => call.url.includes('/team_import/'))).toBe(true));
    const sent = recorded.find((call) => call.url.includes('/team_import/'))?.body as {
      team: { name: string; lead: string; members: string[] };
      applications: { import_uuid: string; name: string }[];
    };
    expect(sent.team.name).toBe('Dev team');
    expect(sent.applications.map((entry) => entry.name)).toEqual(['Coordinator', 'Implementer']);
    expect(sent.team.members).toEqual(sent.applications.map((entry) => entry.import_uuid));
    expect(sent.team.lead).toBe(sent.applications[0]?.import_uuid);
    expect(recorded.some((call) => call.url.includes('/import_wizard/'))).toBe(false);
  });

  it("shows the team import's refusal inside the dialog", async () => {
    server.use(
      http.post(`${BASE}/elitea_core/team_import/prompt_lib/:projectId`, () =>
        HttpResponse.json(
          { code: 'agent_name_taken', error: 'These agents already exist in this project: Implementer.', names: ['Implementer'] },
          { status: 409 },
        ),
      ),
    );
    const user = userEvent.setup({ applyAccept: false });
    const { result } = renderHookWithProviders(() => useEntityImport(PROJECT));
    renderWithProviders(teamImportButton(result.current.run));
    await user.upload(screen.getByTestId('agents-import-input'), await teamZipFile());
    await screen.findByTestId('agents-import-team');
    await user.click(screen.getByRole('button', { name: 'Import team' }));

    expect(await screen.findByTestId('agents-import-refusal')).toHaveTextContent('already exist in this project: Implementer');
    expect(screen.getByTestId('agents-import-dialog')).toBeInTheDocument();
  });

  it('refuses a team zip on the Pipelines list and posts nothing', async () => {
    const user = userEvent.setup({ applyAccept: false });
    renderWithProviders(
      <EntityImportButton
        testIdPrefix="pipelines"
        acceptsTeams={false}
        isImporting={false}
        onImport={vi.fn()}
      />,
    );
    await user.upload(screen.getByTestId('pipelines-import-input'), await teamZipFile());
    expect(await screen.findByRole('alert')).toHaveTextContent('Import it from the Agents list');
    expect(screen.queryByTestId('pipelines-import-team')).toBeNull();
    expect(recorded).toHaveLength(0);
  });

  it('refuses a file that is not an export and posts nothing', async () => {
    const user = userEvent.setup({ applyAccept: false });
    renderWithProviders(
      <EntityImportButton
        testIdPrefix="agents"
        isImporting={false}
        onImport={vi.fn()}
      />,
    );
    await user.upload(screen.getByTestId('agents-import-input'), exportedFile('{"ok":true}', 'other.json'));
    expect(await screen.findByRole('alert')).toHaveTextContent('holds no agents');
    expect(recorded).toHaveLength(0);
  });

  it('refuses a non-JSON extension before it reads the file', async () => {
    const user = userEvent.setup({ applyAccept: false });
    renderWithProviders(
      <EntityImportButton
        testIdPrefix="agents"
        isImporting={false}
        onImport={vi.fn()}
      />,
    );
    await user.upload(screen.getByTestId('agents-import-input'), exportedFile(document, 'agent.txt'));
    expect(await screen.findByRole('alert')).toHaveTextContent('Only .json, .md and .zip');
  });

  // #1996: a .md agent file (the Export ?format=md shape) and a zip of them
  // were refused with "Only .json export files can be imported."
  it('previews a .md agent file with YAML frontmatter', async () => {
    const user = userEvent.setup({ applyAccept: false });
    renderWithProviders(
      <EntityImportButton
        testIdPrefix="agents"
        isImporting={false}
        onImport={vi.fn()}
      />,
    );
    const markdown = '---\nname: Doc Bot\ndescription: answers\nmodel: gpt-5\n---\n\nBe helpful.';
    await user.upload(screen.getByTestId('agents-import-input'), exportedFile(markdown, 'doc.agent.md'));
    expect(await screen.findByRole('heading', { name: 'Doc Bot' })).toBeInTheDocument();
    expect(screen.getByTestId('agents-import-model')).toHaveTextContent('Model: gpt-5');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('names a markdown file with no frontmatter instead of the extension', async () => {
    const user = userEvent.setup({ applyAccept: false });
    renderWithProviders(
      <EntityImportButton
        testIdPrefix="agents"
        isImporting={false}
        onImport={vi.fn()}
      />,
    );
    await user.upload(screen.getByTestId('agents-import-input'), exportedFile('just text', 'x.md'));
    expect(await screen.findByRole('alert')).toHaveTextContent('YAML frontmatter');
  });
});
