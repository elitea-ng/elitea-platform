/**
 * Skill publishing — the behaviour, not the buttons.
 *
 * Every test here asserts the REQUEST a control produced or the ANSWER the
 * server's own reply produced, because the failure mode of a publish control is
 * one that looks live and publishes nothing (or publishes the wrong version),
 * and both render identically to a working one.
 */
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { PublishSkillModal } from '../ui/PublishSkillModal';
import { useSkillPublishing, type SkillPublishTarget } from '../model/useSkillPublishing';
import { renderHookWithProviders, renderWithProviders } from './testUtils';

const BASE = '/api/v2';
const PROJECT = '00000002-0000-4000-8001-000000000000';

interface Recorded {
  readonly url: string;
  readonly body: unknown;
}

let recorded: Recorded[] = [];

const draftTarget: SkillPublishTarget = {
  skillId: '00000007-0000-4000-8001-000000000000',
  versionId: '00000011-0000-4000-8001-000000000000',
  versionStatus: 'draft',
  versionNames: ['base', 'v1.0-taken'],
};

const publishPermissions = new Set([PERMISSIONS.skills.publish]);

function stubPlatform(settings: Record<string, unknown>): void {
  server.use(
    http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, () => HttpResponse.json(settings)),
  );
}

beforeEach(() => {
  recorded = [];
  configureGeneratedClient({ baseUrl: BASE });
  stubPlatform({ is_skill_publish_blocked: false });
  server.use(
    http.get(`${BASE}/elitea_core/skill_categories/prompt_lib/:projectId`, () =>
      HttpResponse.json({
        categories: [
          { name: 'Development', is_default: true },
          // An operator's own addition. It reaches the dialog only if the
          // client renders what the server sent rather than a hardcoded list.
          { name: 'Security', is_default: false },
          { name: 'Other', is_default: true },
        ],
        total: 3,
      }),
    ),
    http.post(
      `${BASE}/elitea_core/publish_skill_validate/prompt_lib/:projectId/:skillId/:versionId`,
      async ({ request }) => {
        recorded.push({ url: request.url, body: await request.json() });
        return HttpResponse.json({
          status: 'PASS',
          critical_issues: [],
          warnings: [],
          recommendations: [],
          summary: 'Ready to publish.',
          ai_validation_available: false,
          validation_token: 'token-1',
        });
      },
    ),
    http.post(
      `${BASE}/elitea_core/publish_skill/prompt_lib/:projectId/:skillId/:versionId`,
      async ({ request }) => {
        recorded.push({ url: request.url, body: await request.json() });
        return HttpResponse.json({ ok: true });
      },
    ),
    http.post(
      `${BASE}/elitea_core/unpublish_skill/prompt_lib/:projectId/:skillId/:versionId`,
      ({ request }) => {
        recorded.push({ url: request.url, body: null });
        return HttpResponse.json({ ok: true });
      },
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useSkillPublishing', () => {
  it('validates then publishes the version in view, forwarding the gate token', async () => {
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    act(() => result.current.open());
    act(() => result.current.setVersionName('v1.0-first'));
    act(() => result.current.setCategory('Security'));
    await act(async () => {
      await result.current.validate();
    });
    await act(async () => {
      await result.current.publish();
    });

    const validate = recorded.find((entry) => entry.url.includes('publish_skill_validate'));
    const publish = recorded.find(
      (entry) => entry.url.includes('/publish_skill/') && !entry.url.includes('validate'),
    );
    // The ids in the path are the skill and the VERSION the editor is showing —
    // publishing a different version would look identical on screen.
    expect(publish?.url).toContain(`/publish_skill/prompt_lib/${PROJECT}/00000007-0000-4000-8001-000000000000/00000011-0000-4000-8001-000000000000`);
    expect(validate?.body).toEqual({ version_name: 'v1.0-first', category: 'Security' });
    // The token the gate issued is sent back, which is what lets the server
    // skip re-validating content it already approved.
    expect(publish?.body).toEqual({
      version_name: 'v1.0-first',
      category: 'Security',
      validation_token: 'token-1',
    });
  });

  it('keeps a FAILED gate report instead of throwing it away with the 422', async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/publish_skill_validate/prompt_lib/:projectId/:skillId/:versionId`,
        () =>
          HttpResponse.json(
            {
              status: 'FAIL',
              critical_issues: [{ field: 'instructions', issue: 'Instructions are missing' }],
              warnings: [],
              recommendations: [],
              summary: 'Not ready.',
              ai_validation_available: false,
            },
            { status: 422 },
          ),
      ),
    );
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    act(() => result.current.open());
    act(() => result.current.setVersionName('v1.0-first'));
    await act(async () => {
      await result.current.validate();
    });

    expect(result.current.report?.status).toBe('FAIL');
    expect(result.current.report?.critical_issues[0]?.issue).toBe('Instructions are missing');
    // A FAIL carries no token, so a publish attempted anyway re-runs the gate
    // server-side rather than reusing a stale approval.
    expect(result.current.error).toBeUndefined();
  });

  it('surfaces the server sentence when a publish is refused', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/publish_skill/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json(
          { error: 'publishing_blocked', msg: 'Skill publishing is blocked for this project by platform policy.' },
          { status: 403 },
        ),
      ),
    );
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    act(() => result.current.open());
    act(() => result.current.setVersionName('v1.0-first'));
    await act(async () => {
      await result.current.publish();
    });

    // The server's own sentence, not the transport's `eliteaFetch: 403 from …`.
    expect(result.current.error).toBe(
      'Skill publishing is blocked for this project by platform policy.',
    );
    expect(result.current.isOpen).toBe(true);
  });

  it('refuses a version name that already exists on this skill, before the request', () => {
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    act(() => result.current.setVersionName('v1.0-taken'));
    expect(result.current.versionNameError).toContain('already exists');

    act(() => result.current.setVersionName('spaces are not allowed'));
    expect(result.current.versionNameError).toContain('letters, digits');
  });

  it('hides the control without the publish permission, and for a published version', () => {
    const { result: noPermission } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, new Set<string>()),
    );
    expect(noPermission.current.canShowPublish).toBe(false);

    const { result: published } = renderHookWithProviders(() =>
      useSkillPublishing(
        PROJECT,
        { ...draftTarget, versionStatus: 'published' },
        publishPermissions,
      ),
    );
    // A published version offers Unpublish instead — not a second Publish.
    expect(published.current.canShowPublish).toBe(false);
    expect(published.current.canUnpublish).toBe(true);
  });

  it('blocks publishing for a project outside the whitelist, but still shows the control', async () => {
    stubPlatform({
      is_skill_publish_blocked: true,
      skill_publish_whitelist_project_ids: ['00000099-0000-4000-8001-000000000000'],
    });
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    await waitFor(() => expect(result.current.blockedByPolicy).toBe(true));
    // Shown-but-disabled, not hidden: a control that vanishes when an operator
    // throws a platform switch reads as a broken page.
    expect(result.current.canShowPublish).toBe(true);
    expect(result.current.canPublish).toBe(false);
  });

  it('leaves publishing allowed for a whitelisted project', async () => {
    stubPlatform({
      is_skill_publish_blocked: true,
      skill_publish_whitelist_project_ids: [PROJECT],
    });
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    await waitFor(() => expect(result.current.categories.length).toBeGreaterThan(0));
    expect(result.current.blockedByPolicy).toBe(false);
    expect(result.current.canPublish).toBe(true);
  });

  it('discards a FAIL verdict when the input it judged is edited', async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/publish_skill_validate/prompt_lib/:projectId/:skillId/:versionId`,
        () =>
          HttpResponse.json(
            {
              status: 'FAIL',
              critical_issues: [{ field: 'version', issue: 'version name already exists' }],
              warnings: [],
              recommendations: [],
              summary: 'Not ready.',
              ai_validation_available: false,
            },
            { status: 422 },
          ),
      ),
    );
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(PROJECT, draftTarget, publishPermissions),
    );

    act(() => result.current.open());
    act(() => result.current.setVersionName('v1.0-taken'));
    await act(async () => {
      await result.current.validate();
    });
    expect(result.current.report?.status).toBe('FAIL');

    // Fixing the very thing the gate complained about must put the dialog back
    // in a state that can re-run it; a stale FAIL keeps Publish disabled with
    // no Continue button left, which is a dead end.
    act(() => result.current.setVersionName('v1.0-fresh'));
    expect(result.current.report).toBeUndefined();
    expect(result.current.step).toBe('preparation');
  });

  it('surfaces an unpublish refusal, which happens with no dialog open', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/unpublish_skill/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json({ error: 'not_published', msg: 'This skill version is not published.' }, { status: 409 }),
      ),
    );
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(
        PROJECT,
        { ...draftTarget, versionStatus: 'published' },
        publishPermissions,
      ),
    );

    await act(async () => {
      await result.current.unpublish();
    });

    expect(result.current.isOpen).toBe(false);
    expect(result.current.error).toBe('This skill version is not published.');
    act(() => result.current.dismissError());
    expect(result.current.error).toBeUndefined();
  });

  it('unpublishes the version in view', async () => {
    const { result } = renderHookWithProviders(() =>
      useSkillPublishing(
        PROJECT,
        { ...draftTarget, versionStatus: 'published' },
        publishPermissions,
      ),
    );

    await act(async () => {
      await result.current.unpublish();
    });

    expect(recorded.some((entry) => entry.url.includes(`/unpublish_skill/prompt_lib/${PROJECT}/00000007-0000-4000-8001-000000000000/00000011-0000-4000-8001-000000000000`))).toBe(
      true,
    );
  });
});

describe('PublishSkillModal', () => {
  it('offers the categories the SERVER listed, including an operator addition', async () => {
    const user = userEvent.setup();
    function Harness() {
      const state = useSkillPublishing(PROJECT, draftTarget, publishPermissions);
      return (
        <>
          <button
            type="button"
            onClick={state.open}
          >
            open
          </button>
          <PublishSkillModal state={state} />
        </>
      );
    }
    renderWithProviders(<Harness />);
    await user.click(screen.getByRole('button', { name: 'open' }));

    await user.click(await screen.findByLabelText('Category'));
    expect(await screen.findByRole('option', { name: 'Security' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'Development' })).toBeInTheDocument();
  });

  // #4392 follow-up: a role with publish but no icon permission must not be told advice it cannot follow.
  it.each([
    ['without the icon permission', new Set([PERMISSIONS.skills.publish]), true],
    ['with the icon permission', new Set([PERMISSIONS.skills.publish, PERMISSIONS.skills.updateIcon]), false],
  ])('a missing icon, %s: says who can set it only when the caller cannot', async (_label, permissions, noted) => {
    const user = userEvent.setup();
    server.use(
      http.post(
        `${BASE}/elitea_core/publish_skill_validate/prompt_lib/:projectId/:skillId/:versionId`,
        () =>
          HttpResponse.json(
            {
              status: 'FAIL',
              critical_issues: [{ field: 'icon', issue: 'No custom icon set', fix: 'Add a custom icon before publishing' }],
              warnings: [],
              recommendations: [],
              summary: 'Skill has 1 critical issue(s) that must be fixed before publishing.',
              ai_validation_available: false,
            },
            { status: 422 },
          ),
      ),
    );
    function Harness() {
      const state = useSkillPublishing(PROJECT, draftTarget, permissions);
      return (
        <>
          <button type="button" onClick={state.open}>open</button>
          <PublishSkillModal state={state} />
        </>
      );
    }
    renderWithProviders(<Harness />);
    await user.click(screen.getByRole('button', { name: 'open' }));
    await user.type(screen.getByLabelText('Published version name'), 'v1.0-first');
    await user.click(await screen.findByLabelText('Category'));
    await user.click(await screen.findByRole('option', { name: 'Security' }));
    await user.click(screen.getByTestId('publish-terms-agree'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));

    expect(await screen.findByText(/No custom icon set/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Publish' })).toBeDisabled();
    if (noted) {
      expect(screen.getByTestId('skill-publish-icon-no-permission')).toHaveTextContent('Your role cannot set a skill icon');
    } else {
      expect(screen.queryByTestId('skill-publish-icon-no-permission')).not.toBeInTheDocument();
    }
  });

  // #4375: the dialog shows the Publishing Terms, and Continue waits for name, category and the box.
  function terms() {
    function Harness() {
      const state = useSkillPublishing(PROJECT, draftTarget, publishPermissions);
      return (
        <>
          <button type="button" onClick={state.open}>open</button>
          <PublishSkillModal state={state} />
        </>
      );
    }
    return renderWithProviders(<Harness />);
  }

  it('shows the terms as headings and lists, with the Marketplace named', async () => {
    const user = userEvent.setup();
    terms();
    await user.click(screen.getByRole('button', { name: 'open' }));

    const region = screen.getByRole('region', { name: 'Publishing Terms' });
    expect(region).toHaveAttribute('tabindex', '0');
    expect(within(region).getAllByRole('heading').map((h) => h.textContent)).toEqual([
      '1. What is published',
      '2. Before you publish',
      '3. After you publish',
    ]);
    expect(within(region).getAllByRole('list')).toHaveLength(3);
    expect(region).toHaveTextContent('Package files are not published.');
    expect(region).toHaveTextContent('Everyone who can open the Marketplace can see and use this skill.');
    expect(region).not.toHaveTextContent(/catalog/i);
    expect(screen.getByRole('checkbox', { name: 'I agree with the Publishing Terms.' })).not.toBeChecked();
  });

  it('keeps Continue off, and says why, until name, category and the box are set', async () => {
    const user = userEvent.setup();
    terms();
    await user.click(screen.getByRole('button', { name: 'open' }));
    const continueButton = screen.getByRole('button', { name: 'Continue' });
    const reason = 'Continue is available once you have entered a version name, chosen a category and agreed with the Publishing Terms.';

    expect(continueButton).toBeDisabled();
    expect(screen.getByTestId('skill-publish-continue-reason')).toHaveTextContent(reason);

    await user.type(screen.getByLabelText('Published version name'), 'v1.0-first');
    await user.click(screen.getByTestId('publish-terms-agree'));
    expect(continueButton).toBeDisabled();

    await user.click(await screen.findByLabelText('Category'));
    await user.click(await screen.findByRole('option', { name: 'Security' }));
    expect(continueButton).toBeEnabled();
    expect(screen.queryByTestId('skill-publish-continue-reason')).not.toBeInTheDocument();

    await user.click(screen.getByTestId('publish-terms-agree'));
    expect(continueButton).toBeDisabled();
  });

  it('asks for the box again when the dialog is reopened', async () => {
    const user = userEvent.setup();
    terms();
    await user.click(screen.getByRole('button', { name: 'open' }));
    await user.click(screen.getByTestId('publish-terms-agree'));
    expect(screen.getByRole('checkbox', { name: 'I agree with the Publishing Terms.' })).toBeChecked();

    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await user.click(await screen.findByRole('button', { name: 'open' }));
    expect(screen.getByRole('checkbox', { name: 'I agree with the Publishing Terms.' })).not.toBeChecked();
  });
});
