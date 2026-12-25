import { migrate } from '@/db/migrations';
import {
  deleteConversation,
  dirtyConversations,
  readConversation,
  readConversationRows,
  readMessageRows,
  upsertConversationRow,
  upsertMessageRow,
  type ConversationMessage,
  type ConversationSummary,
} from '@/db/repo';
import { Db } from '@/db/sql';
import { openNodeSqlite } from '@/test/nodeSqlite';

const PROJECT = '3f2b8c1e-5a47-4d6b-9e0f-1c2d3e4f5a6b';
const CHAT = '9a1d7e20-0b3c-4f58-8d6e-2a4b6c8d0e1f';
const OTHER = '11111111-2222-4333-8444-555555555555';

const row = (id: string | number, name: string, updatedAt: string): ConversationSummary =>
  ({ id, name, created_at: updatedAt, updated_at: updatedAt, duration: -1, message_groups_count: 0 }) as unknown as ConversationSummary;

describe('the offline store with GUID ids', () => {
  it('inserts, reads, lists as dirty and deletes a conversation of a GUID project', async () => {
    const db = new Db(openNodeSqlite());
    await migrate(db);
    await db.transaction(async (tx) => {
      await upsertConversationRow(tx, PROJECT, row(CHAT, 'Plan', '2026-10-07T09:00:00Z'), 1);
      await upsertConversationRow(tx, PROJECT, row(OTHER, 'Other', '2026-10-07T09:00:00Z'), 1);
    });
    const { rows, total } = await readConversationRows(db, PROJECT, 10, 0);
    expect(total).toBe(2);
    expect(rows.map((r) => r.id).sort()).toEqual([CHAT, OTHER].sort());
    expect((await readConversation(db, PROJECT, CHAT))?.id).toBe(CHAT);
    expect(await dirtyConversations(db, PROJECT, 10)).toEqual(expect.arrayContaining([CHAT, OTHER]));
    await db.transaction((tx) => deleteConversation(tx, PROJECT, CHAT));
    expect(await readConversation(db, PROJECT, CHAT)).toBeNull();
    expect((await readConversationRows(db, PROJECT, 10, 0)).total).toBe(1);
  });

  it('keeps messages of one time in the order the server sent, not in the order of their GUIDs', async () => {
    const db = new Db(openNodeSqlite());
    await migrate(db);
    const sent = ['ffffffff-0000-4000-8000-000000000001', '00000000-0000-4000-8000-000000000002', '88888888-0000-4000-8000-000000000003'];
    await db.transaction(async (tx) => {
      for (const id of sent) {
        await upsertMessageRow(tx, PROJECT, CHAT, { id, uid: id, content: id, created_at: '2026-10-07T09:00:00Z' } as unknown as ConversationMessage, 1);
      }
      // A row named by an old number is not stored.
      await upsertMessageRow(tx, PROJECT, CHAT, { id: '7', content: 'old' } as unknown as ConversationMessage, 1);
    });
    expect((await readMessageRows(db, PROJECT, CHAT)).map((m) => m.id)).toEqual(sent);
  });
});
