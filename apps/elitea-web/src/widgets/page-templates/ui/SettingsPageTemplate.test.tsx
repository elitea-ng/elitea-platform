import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { PageChromeProvider } from '@/shared/ui/page-chrome';

import { SettingsPageTemplate } from '..';

describe('SettingsPageTemplate', () => {
  it('puts the zones in the order of a settings page', () => {
    const { container } = renderWithTheme(
      <SettingsPageTemplate title="Secrets" actions={<p>Export</p>} notices={<p>Notice</p>} overlays={<p>Dialog</p>}>
        <p>Table</p>
      </SettingsPageTemplate>,
    );
    expect(container.textContent).toBe('SecretsExportNoticeTableDialog');
  });

  it.each([undefined, null, false, ''])('keeps no empty row in the shell for the actions and notices %j', (nothing) => {
    renderWithTheme(
      <PageChromeProvider>
        <SettingsPageTemplate title="Privacy" actions={nothing} notices={nothing}>
          <p data-testid="form">Form</p>
        </SettingsPageTemplate>
      </PageChromeProvider>,
    );
    const content = screen.getByTestId('form').parentElement;
    expect(content?.parentElement?.childElementCount).toBe(1);
  });

  it('shows the search and the add button only when the page gives them', () => {
    const { rerender } = renderWithTheme(<SettingsPageTemplate title="Secrets">Table</SettingsPageTemplate>);
    expect(screen.queryByRole('textbox')).toBeNull();
    expect(screen.queryByRole('button')).toBeNull();
    rerender(
      <SettingsPageTemplate
        title="Secrets"
        search={{ search: 'key', onChangeSearch: () => undefined }}
        addButton={{ tooltip: 'Create new secret' }}
      >
        Table
      </SettingsPageTemplate>,
    );
    expect(screen.getByRole('textbox', { name: 'Search' })).toHaveValue('key');
    expect(screen.getByRole('button', { name: 'Create new secret' })).toBeEnabled();
  });

  it('turns the add button off when the page says so', () => {
    renderWithTheme(
      <SettingsPageTemplate title="Secrets" addButton={{ tooltip: 'Create new secret', disabled: true }}>
        Table
      </SettingsPageTemplate>,
    );
    expect(screen.getByRole('button', { name: 'Create new secret' })).toBeDisabled();
  });
});
