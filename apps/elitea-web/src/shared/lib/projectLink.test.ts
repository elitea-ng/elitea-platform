import { afterEach, describe, expect, it } from 'vitest';

import { resetConfigForTests } from '@/shared/config/get-config';

import { appPageLink, buildProjectLink, currentPageProjectLink } from './projectLink';

describe('buildProjectLink (#2148)', () => {
  it('puts the project segment between the basename and the page path', () => {
    expect(
      buildProjectLink({ origin: 'https://demo.elitea.ai', basename: '/app/', projectId: '00017015-0000-4000-8001-000000000000', pathname: '/app/toolkits/all/00000012-0000-4000-8001-000000000000' }),
    ).toBe('https://demo.elitea.ai/app/00017015-0000-4000-8001-000000000000/toolkits/all/00000012-0000-4000-8001-000000000000');
  });

  it('takes a path that carries no basename (dev) and keeps search and hash', () => {
    expect(
      buildProjectLink({
        origin: 'http://localhost:3000',
        basename: '',
        projectId: '00000005-0000-4000-8001-000000000000',
        pathname: '/toolkits/all/00000012-0000-4000-8001-000000000000',
        search: '?name=Docs',
        hash: '#indexes',
      }),
    ).toBe('http://localhost:3000/00000005-0000-4000-8001-000000000000/toolkits/all/00000012-0000-4000-8001-000000000000?name=Docs#indexes');
  });

  it('does not repeat a project segment the page already carries', () => {
    expect(
      buildProjectLink({ origin: 'https://h', basename: '/app', projectId: '00000005-0000-4000-8001-000000000000', pathname: '/app/00000005-0000-4000-8001-000000000000/toolkits/all/00000012-0000-4000-8001-000000000000' }),
    ).toBe('https://h/app/00000005-0000-4000-8001-000000000000/toolkits/all/00000012-0000-4000-8001-000000000000');
  });

  it('does not mistake a path that merely starts with the basename text for the basename', () => {
    expect(buildProjectLink({ origin: 'https://h', basename: '/app', projectId: '00000005-0000-4000-8001-000000000000', pathname: '/apple/x' })).toBe('https://h/app/00000005-0000-4000-8001-000000000000/apple/x');
  });
});

describe('currentPageProjectLink (#2148)', () => {
  it('falls back to the page address when no project is selected', () => {
    expect(currentPageProjectLink(undefined)).toBe(window.location.href);
    expect(currentPageProjectLink('')).toBe(window.location.href);
  });

  it('names the project when one is selected', () => {
    window.history.pushState({}, '', '/toolkits/all/00000012-0000-4000-8001-000000000000?name=x');
    expect(currentPageProjectLink('9')).toBe(`${window.location.origin}/9/toolkits/all/00000012-0000-4000-8001-000000000000?name=x`);
  });
});

describe('appPageLink (#4458)', () => {
  const holder = globalThis as { elitea_ui_config?: unknown };
  const before = holder.elitea_ui_config;
  afterEach(() => {
    holder.elitea_ui_config = before;
    resetConfigForTests();
  });

  it('is the full link to a path that names its own project', () => {
    holder.elitea_ui_config = { vite_server_url: 'https://elitea.example/api/v2', vite_base_uri: '/app/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    expect(appPageLink('/5/chat/3f2a0000-0000-4000-8000-000000000001')).toBe(
      `${window.location.origin}/5/chat/3f2a0000-0000-4000-8000-000000000001`,
    );
  });

  it('is no link before the deployment is known', () => {
    holder.elitea_ui_config = {};
    resetConfigForTests();
    expect(appPageLink('/5/chat/x')).toBeNull();
  });
});
