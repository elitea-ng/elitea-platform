import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { AdminPageTemplate } from '..';

describe('AdminPageTemplate', () => {
  it('puts the zones in the order of an admin page', () => {
    const { container } = renderWithTheme(
      <AdminPageTemplate
        title="Users"
        subtitle="Accounts"
        actions={<button type="button">Invite</button>}
        notices={<p>View only</p>}
        tabs={<p>Tabs</p>}
        footer={<p>Pager</p>}
        overlays={<p>Dialog</p>}
      >
        <p>Table</p>
      </AdminPageTemplate>,
    );
    expect(container.textContent).toBe('UsersInviteAccountsView onlyTabsTablePagerDialog');
  });

  it('gives a pager that draws nothing no box, so no gap stays under the content', () => {
    const NoPager = () => null;
    const { getByTestId } = renderWithTheme(
      <AdminPageTemplate title="Users" footer={<NoPager />}>
        <p data-testid="table">Table</p>
      </AdminPageTemplate>,
    );
    expect(getByTestId('table').parentElement?.childElementCount).toBe(1);
  });
});
