import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { toParticipants } from './ChatBox.helpers';
import { DeletedToolkitsNotice } from './DeletedToolkitsNotice';

const toolkit = (id: string, name: string, deleted?: boolean) => ({
  id, entity_name: 'toolkit', entity_meta: { id, project_id: '00000001-0000-4000-8001-000000000000' }, entity_settings: {}, meta: { name, ...(deleted === undefined ? {} : { toolkit_deleted: deleted }) },
});

function show(wire: readonly unknown[]) {
  renderWithTheme(<DeletedToolkitsNotice participants={toParticipants(wire)} />);
}

describe('DeletedToolkitsNotice (issue 4081)', () => {
  it('names every deleted toolkit, and none that exists', () => {
    show([toolkit('00000001-0000-4000-8001-000000000000', 'Jira', true), toolkit('00000002-0000-4000-8001-000000000000', 'Confluence', true), toolkit('00000003-0000-4000-8001-000000000000', 'GitHub')]);
    expect(screen.getByRole('status')).toHaveTextContent('Deleted from the project: Jira, Confluence. Agents answer without the deleted toolkits.');
    expect(screen.getByRole('status')).not.toHaveTextContent('GitHub');
  });

  it('shows nothing while every toolkit exists', () => {
    show([toolkit('00000003-0000-4000-8001-000000000000', 'GitHub')]);
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });
});
