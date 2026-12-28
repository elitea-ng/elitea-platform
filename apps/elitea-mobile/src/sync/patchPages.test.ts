import { QueryClient, type InfiniteData } from '@tanstack/react-query';

import { queryKeys } from '@/api/queries/keys';
import type { ConversationPage } from '@/api/queries/conversations';
import { patchConversationPages } from '@/sync/appConversationOps';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const row = (id: number) => ({ id: gid(id), name: `c${id}`, created_at: '', updated_at: '', duration: -1, message_groups_count: 0 });
const pages = (...ids: number[]): InfiniteData<ConversationPage, number> => ({ pages: [{ offset: 0, total: ids.length, rows: ids.map(row) }], pageParams: [0] });

describe('patchConversationPages', () => {
  it('a delete leaves both the Chats list and the Local work list', () => {
    const client = new QueryClient();
    client.setQueryData(queryKeys.conversations(gid(7)), pages(1, 2));
    client.setQueryData(queryKeys.localWork(gid(7)), pages(2, 3));
    patchConversationPages(client, gid(7), gid(2), { kind: 'delete' });
    expect(client.getQueryData<InfiniteData<ConversationPage>>(queryKeys.conversations(gid(7)))?.pages[0].rows.map((r) => r.id)).toEqual([gid(1)]);
    expect(client.getQueryData<InfiniteData<ConversationPage>>(queryKeys.localWork(gid(7)))?.pages[0].rows.map((r) => r.id)).toEqual([gid(3)]);
  });

  it('a read (client contract 1.12) sets unread on the row in both lists, nothing else', () => {
    const client = new QueryClient();
    client.setQueryData(queryKeys.conversations(gid(7)), pages(1, 2));
    client.setQueryData(queryKeys.localWork(gid(7)), pages(2, 3));
    patchConversationPages(client, gid(7), gid(2), { kind: 'unread', unread: false });
    const unread = (key: readonly unknown[]) => client.getQueryData<InfiniteData<ConversationPage>>(key)?.pages[0].rows.map((r) => [r.id, r.unread]);
    expect(unread(queryKeys.conversations(gid(7)))).toEqual([
      [gid(1), undefined],
      [gid(2), false],
    ]);
    expect(unread(queryKeys.localWork(gid(7)))).toEqual([
      [gid(2), false],
      [gid(3), undefined],
    ]);
  });
});
