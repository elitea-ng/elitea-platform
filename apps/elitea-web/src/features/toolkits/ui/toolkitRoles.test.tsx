/**
 * The parts of a toolkit take their spacing from the scale and their colours
 * from the theme roles (ADR-0062 stage 4): the sign-in to SharePoint and the
 * indexes.
 */
import { fireEvent, screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { renderWithProviders, renderWithRouterSocketAndProject } from '../__tests__/testUtils';
import { IndexNameWrapper } from '../indexes/ui/IndexDetails/IndexNameWrapper';
import { IndexViewToggler } from '../indexes/ui/IndexDetails/IndexViewToggler';
import { IndexListItem } from '../indexes/ui/IndexesList/IndexListItem';
import { SharepointDelegatedLoginButton } from '../sharepoint/ui/SharepointDelegatedLoginButton';
import { SharepointOAuthStatus } from '../sharepoint/ui/SharepointOAuthStatus';

const ENDPOINT = 'https://login.microsoftonline.com/tenant';
const FAILED = { id: '1', metadata: { collection: 'docs', state: 'failed' } };
/** The rules at rest: the hover of the same button keeps its previous id. */
const atRest = (element: Element): string =>
  rulesOf(element)
    .split('}')
    .filter((rule) => !/:(hover|focus|disabled)/.test(rule))
    .join('}');

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  window.sessionStorage.clear();
});

afterEach(() => {
  resetGeneratedClient();
  window.sessionStorage.clear();
});

describe('the sign-in to SharePoint', () => {
  it('«Log in» is in the readable primary', () => {
    const spConfig = { oauth_discovery_endpoint: ENDPOINT, configuration_uuid: 'uuid-1' };
    renderWithProviders(<SharepointDelegatedLoginButton projectId="p" spConfig={spConfig} oauthTokenKey={`uuid-1:${ENDPOINT}`} />);
    // The variant of the button has a colour too: read the one that wins. jsdom can write the name in small letters.
    expect(getComputedStyle(screen.getByRole('button', { name: 'Log in' })).color).toMatch(/^var\(--el-palette-role-primaryText\)$/i);
  });

  it('«Log in» stays in the readable primary under the pointer, with a line under it', () => {
    const spConfig = { oauth_discovery_endpoint: ENDPOINT, configuration_uuid: 'uuid-1' };
    renderWithProviders(<SharepointDelegatedLoginButton projectId="p" spConfig={spConfig} oauthTokenKey={`uuid-1:${ENDPOINT}`} />);
    const hover = rulesOf(screen.getByRole('button', { name: 'Log in' }))
      .split('}')
      .filter((rule) => /:hover/.test(rule) && /text-decoration: underline/.test(rule));
    expect(hover.join('}')).toMatch(/[^-]color: var\(--el-palette-role-primaryText\)/i);
  });

  it('the reason why the sign-in did not start is in the readable red', async () => {
    const item = { id: 'uuid-1', type: 'sharepoint', elitea_title: 'My SP', data: { oauth_discovery_endpoint: ENDPOINT } };
    server.use(
      http.get('*/api/v2/configurations/configurations/p', () => HttpResponse.json({ items: [item], total: 1, limit: 20, offset: 0 })),
      http.post('*/api/v2/configurations/check_connection/p/sharepoint', () => HttpResponse.json({ error: 'bad' }, { status: 400 })),
    );
    renderWithRouterSocketAndProject(<SharepointOAuthStatus values={{ id: 't', settings: { sharepoint_configuration: { elitea_title: 'My SP' } } }} projectId="p" />, 'p');
    fireEvent.click(await screen.findByText('Login'));
    expect(atRest(await screen.findByRole('alert'))).toContain('color: var(--el-palette-role-danger)');
  });
});

describe('the indexes', () => {
  it('the mark of a failed index in the list is in the readable red', () => {
    renderWithTheme(<IndexListItem index={FAILED} />);
    expect(atRest(screen.getByRole('button', { name: 'More information' }))).toContain('color: var(--el-palette-role-danger)');
  });

  it('the mark of a failed index in its title is in the readable red', () => {
    renderWithTheme(<IndexNameWrapper index={FAILED} />);
    expect(atRest(screen.getByRole('button', { name: 'More information' }))).toContain('color: var(--el-palette-role-danger)');
  });

  it('the views of an index stand three steps above the content', () => {
    renderWithTheme(<IndexViewToggler activeTab="run" onChangeTab={vi.fn()} />);
    expect(getComputedStyle(screen.getByRole('group').parentElement as Element).marginBottom).toBe(spacingStep(3));
  });
});
