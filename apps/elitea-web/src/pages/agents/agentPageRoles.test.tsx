/**
 * The pages of an agent take their spacing from the scale and their colours
 * from the theme roles (ADR-0062 stage 4): the page of a new agent, the editor
 * with its toolbar and its test chat, the Persona and Avatar tabs, and the
 * banner of an agent that came from the Marketplace.
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { MarketplaceOrigin } from '@/shared/api/generated/model';
import { getGetApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { CreateApplication } from './CreateApplication';
import { EditApplication } from './EditApplication';
import { editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';
import { MarketplaceOriginBanner } from './ui/MarketplaceOriginBanner';

installCodeMirrorTestPolyfills();

const PROJECT = '00000009-0000-4000-8001-000000000000';
const AGENT = '00000042-0000-4000-8001-000000000000';
const DANGER = 'color: var(--el-palette-role-danger);';

const gapOf = (element: Element | null | undefined): string => getComputedStyle(element as Element).gap;
/** Read from the rule: jsdom does not give the sides of a `padding` or `margin` that is a `calc()`. */
const expectRule = (element: Element | null | undefined, rule: string): void => expect(rulesOf(element as Element)).toContain(rule);

/** An agent whose persona holds `body`. */
function detail(body: string) {
  return {
    id: AGENT,
    name: 'My Agent',
    description: 'A helpful agent',
    icon: '',
    owner_id: 'user-1',
    created_at: '2026-01-01T00:00:00Z',
    versions: [{ id: '1', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' }],
    version_details: {
      id: '1',
      application_id: AGENT,
      name: 'base',
      status: 'draft',
      instructions: 'Be helpful.',
      conversation_starters: [],
      soul: { schema: 'elitea.soul/v1' as const, body },
    },
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    editorGrants(),
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({ items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: PROJECT, default: true }], default_model_name: 'gpt-4o' }),
    ),
    http.get('*/social/author*', () => HttpResponse.json({ id: '6', name: 'Driver', avatar: '' })),
  );
});

afterEach(() => resetGeneratedClient());

async function openEditor(body = 'Dry and brief.'): Promise<ReturnType<typeof userEvent.setup>> {
  server.use(getGetApplicationMockHandler(detail(body)));
  renderAgentsRoute(<EditApplication />, `/agents/all/${AGENT}`, { projectId: PROJECT });
  await screen.findByTestId('agent-save-button', {}, { timeout: testTimeout(5_000) });
  return userEvent.setup({ delay: null });
}

describe('the page of a new agent', () => {
  it('has the scale around its form', async () => {
    renderAgentsRoute(<CreateApplication />, '/agents/create', { projectId: PROJECT });
    let scroller = (await screen.findByTestId('agent-name-input')).parentElement;
    while (scroller !== null && !rulesOf(scroller).includes('overflow-y: auto;')) scroller = scroller.parentElement;
    expectRule(scroller, `padding: ${spacingStep(3)};`);
  }, testTimeout(20_000));
});

describe('the editor of an agent', () => {
  it('has the scale in its toolbar, around its content, between the form and the chat and under the tabs', async () => {
    await openEditor();
    const actions = screen.getByTestId('chat-with-agent-button').parentElement;
    expect(gapOf(actions)).toBe(spacingStep(0.5));
    expect(gapOf(actions?.parentElement)).toBe(spacingStep(1));
    const split = screen.getByTestId('edit-application-split');
    expect(gapOf(split)).toBe(spacingStep(3));
    expectRule(split.parentElement, `padding: ${spacingStep(3)};`);
    expectRule(screen.getByTestId('edit-application-editor-tabs').firstElementChild, `margin-bottom: ${spacingStep(2)};`);
  }, testTimeout(20_000));

  it('has the scale and the border role in its test chat, and the scale around the note about unsaved changes', async () => {
    const user = await openEditor();
    expectRule(screen.getByTestId('agent-test-chat'), 'border: 1px solid var(--el-palette-role-border);');
    const header = screen.getByTestId('agent-test-chat-header');
    expect(gapOf(header)).toBe(spacingStep(1));
    expectRule(header, `padding-top: ${spacingStep(1)};`);
    expectRule(header, `padding-bottom: ${spacingStep(1)};`);
    expectRule(header, `padding-left: ${spacingStep(1.5)};`);
    expectRule(header, `padding-right: ${spacingStep(1.5)};`);

    await user.click(screen.getByTestId('agent-description-input'));
    await user.paste('!');
    const note = await screen.findByTestId('agent-test-chat-dirty');
    expectRule(note, `padding-left: ${spacingStep(1.5)};`);
    expectRule(note, `padding-right: ${spacingStep(1.5)};`);
    expectRule(note, `padding-bottom: ${spacingStep(1)};`);
  }, testTimeout(20_000));

  it('has the scale in the Persona tab, and a size within the limit in the colour of the text', async () => {
    const user = await openEditor();
    await user.click(screen.getByTestId('edit-application-tab-persona'));
    expect(gapOf(await screen.findByTestId('edit-application-persona-panel'))).toBe(spacingStep(2));
    expect(rulesOf(screen.getByTestId('persona-size'))).not.toContain(DANGER);
  }, testTimeout(20_000));

  it('has the danger role in the size of a persona that is over the limit', async () => {
    const user = await openEditor('a'.repeat(17_000));
    await user.click(screen.getByTestId('edit-application-tab-persona'));
    expectRule(await screen.findByTestId('persona-size'), DANGER);
  }, testTimeout(20_000));

  it('has the scale in the Avatar tab, and the danger role in the refusal of a file', async () => {
    const user = await openEditor();
    await user.click(screen.getByTestId('edit-application-tab-avatar'));
    const panel = await screen.findByTestId('edit-application-avatar-panel');
    expect(gapOf(panel)).toBe(spacingStep(2));
    expect(gapOf(screen.getByTestId('avatar-slot-still').parentElement)).toBe(spacingStep(2));

    server.use(http.post('*/elitea_core/agent_media/prompt_lib/:projectId', () => HttpResponse.json({ error: 'The file is too large.' }, { status: 400 })));
    await user.click(screen.getByTestId('avatar-slot-still-upload'));
    await user.upload(screen.getByTestId('avatar-file-input'), new File(['x'], 'still.png', { type: 'image/png' }));
    expectRule(await screen.findByTestId('avatar-problem'), DANGER);
  }, testTimeout(20_000));

  it('has the danger role in the reason why the image model made no avatar', async () => {
    server.use(http.post('*/elitea_core/agent_media_generate/prompt_lib/:projectId', () => HttpResponse.json({ error: 'The model is busy.' }, { status: 400 })));
    const user = await openEditor();
    await user.click(screen.getByTestId('edit-application-tab-avatar'));
    await user.click(await screen.findByTestId('avatar-generate-stills'));
    expectRule(await screen.findByTestId('avatar-generate-problem'), DANGER);
  }, testTimeout(20_000));
});

describe('the banner of an agent from the Marketplace', () => {
  const ORIGIN: MarketplaceOrigin = {
    mode: 'installed',
    listing_id: '7',
    listing_name: 'Changelog Writer',
    listing_state: 'listed',
    version_id: '00000311-0000-4000-8001-000000000000',
    version_name: 'v2.3',
    version_state: 'available',
    digest: 'abc',
    latest_version: { id: '400', name: 'v2.4', published_at: '2026-11-01T00:00:00Z' },
  };

  it.each([
    ['an installed agent', 'installed', 'marketplace-upgrade-to'],
    ['a fork', 'forked', 'marketplace-review-update'],
  ] as const)('has the scale between its lines and between the actions of %s', async (_name, mode, action) => {
    renderAgentsRoute(<MarketplaceOriginBanner origin={{ ...ORIGIN, mode }} projectId={PROJECT} applicationId={AGENT} />, `/agents/all/${AGENT}`);
    expect(gapOf(await screen.findByTestId('marketplace-origin-banner'))).toBe(spacingStep(1));
    expect(gapOf(screen.getByTestId(action).parentElement)).toBe(spacingStep(1.5));
  });
});
