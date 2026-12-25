import { QueryClient } from '@tanstack/react-query';
import { describe, expect, it } from 'vitest';

import { refreshApplicationListsAfterDelete } from './applicationListsAfterDelete';
import { getListApplicationsQueryKey } from './generated/applications/applications';

describe('refreshApplicationListsAfterDelete', () => {
  it("drops a list of the project's agents nobody is watching, so the list page cannot paint the deleted row", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } });
    const ownKey = getListApplicationsQueryKey('proj-1', { limit: 20, offset: 0 });
    const otherKey = getListApplicationsQueryKey('proj-2', { limit: 20, offset: 0 });
    queryClient.setQueryData(ownKey, { rows: [{ id: '00000005-0000-4000-8001-000000000000' }] });
    queryClient.setQueryData(otherKey, { rows: [{ id: '00000006-0000-4000-8001-000000000000' }] });

    await refreshApplicationListsAfterDelete(queryClient, 'proj-1');

    expect(queryClient.getQueryData(ownKey)).toBeUndefined();
    expect(queryClient.getQueryData(otherKey)).toEqual({ rows: [{ id: '00000006-0000-4000-8001-000000000000' }] });
  });
});
