import type { ReactNode } from 'react';

import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { PageChromeProvider, useShellCrumbs } from '../page-chrome';
import { SettingsPageCrumb, SettingsPageTitleProvider, useSettingsPageTitle } from './SettingsPageTitle';

function CrumbProbe(): ReactNode {
  return <div data-testid="crumbs">{useShellCrumbs().map((crumb) => crumb.label).join(' / ')}</div>;
}

function TitleProbe(): ReactNode {
  return <div data-testid="title">{useSettingsPageTitle() ?? 'none'}</div>;
}

describe('SettingsPageTitle', () => {
  it('gives the menu entry name to what is under it, and nothing outside', () => {
    renderWithTheme(
      <>
        <SettingsPageTitleProvider title="Analytics">
          <TitleProbe />
        </SettingsPageTitleProvider>
        <SettingsPageTitleProvider title="">
          <TitleProbe />
        </SettingsPageTitleProvider>
        <TitleProbe />
      </>,
    );
    expect(screen.getAllByTestId('title').map((node) => node.textContent)).toEqual(['Analytics', 'none', 'none']);
  });

  it('names the page in the shell title row for a page whose own header does not', () => {
    renderWithTheme(
      <PageChromeProvider>
        <SettingsPageCrumb title="AI Providers" />
        <CrumbProbe />
      </PageChromeProvider>,
    );
    expect(screen.getByTestId('crumbs')).toHaveTextContent(/^AI Providers$/);
  });
});
