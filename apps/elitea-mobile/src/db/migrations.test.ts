import { FutureSchemaError, MIGRATIONS, SCHEMA_VERSION, migrate, schemaVersion } from '@/db/migrations';
import { Db } from '@/db/sql';
import { openNodeSqlite } from '@/test/nodeSqlite';

const tables = async (db: Db) =>
  (await db.all<{ name: string }>("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")).map((r) => r.name);

describe('migrate', () => {
  it('builds the schema from an empty file', async () => {
    const db = new Db(openNodeSqlite());
    expect(await migrate(db)).toBe(SCHEMA_VERSION);
    expect(await schemaVersion(db)).toBe(SCHEMA_VERSION);
    expect(await tables(db)).toEqual(expect.arrayContaining(['conversations', 'messages', 'meta', 'notifications', 'sync_state']));
    expect(await db.get('PRAGMA auto_vacuum;')).toEqual({ auto_vacuum: 2 }); // INCREMENTAL
  });

  it('upgrades a schema-1 file (before the outbox) and keeps its rows up to schema 5', async () => {
    const db = new Db(openNodeSqlite());
    await migrate(db, MIGRATIONS.slice(0, 1));
    await db.run("INSERT INTO conversations (project_id, id, row_json) VALUES (7, 1, '{}')");
    expect(await tables(db)).not.toContain('outbox');
    expect(await migrate(db, MIGRATIONS.slice(0, 5))).toBe(5);
    expect(await tables(db)).toContain('outbox');
    expect(await db.get('SELECT count(*) AS n FROM conversations')).toEqual({ n: 1 });
  });

  it('is a no-op the second time', async () => {
    const raw = openNodeSqlite();
    const db = new Db(raw);
    await migrate(db);
    const before = raw.statements.length;
    await migrate(db);
    expect(raw.statements.slice(before)).toEqual(['PRAGMA user_version;']);
  });

  it('runs only the steps above the stored version, each with its version bump', async () => {
    const db = new Db(openNodeSqlite());
    await migrate(db, MIGRATIONS);
    const next = [...MIGRATIONS, { version: SCHEMA_VERSION + 1, sql: 'CREATE TABLE extra (x INTEGER);' }];
    expect(await migrate(db, next)).toBe(SCHEMA_VERSION + 1);
    expect(await tables(db)).toContain('extra');
  });

  it('leaves the previous version when a step fails', async () => {
    const db = new Db(openNodeSqlite());
    await migrate(db);
    const broken = [...MIGRATIONS, { version: SCHEMA_VERSION + 1, sql: 'CREATE TABLE ok (x); CREATE TABLE broken (' }];
    await expect(migrate(db, broken)).rejects.toThrow();
    expect(await schemaVersion(db)).toBe(SCHEMA_VERSION);
    expect(await tables(db)).not.toContain('ok');
  });

  it('refuses a file written by a newer app', async () => {
    const db = new Db(openNodeSqlite());
    await db.exec(`PRAGMA user_version = ${SCHEMA_VERSION + 5};`);
    await expect(migrate(db)).rejects.toBeInstanceOf(FutureSchemaError);
  });

  it('migration 4 puts the rows already stored in the Chats list', async () => {
    const db = new Db(openNodeSqlite());
    await migrate(db, MIGRATIONS.slice(0, 3));
    await db.run("INSERT INTO conversations (project_id, id, name, row_json) VALUES (7, 1, 'old', '{}')");
    await migrate(db, MIGRATIONS.slice(0, 5));
    expect(await db.get('SELECT list_kind FROM conversations WHERE id = 1')).toEqual({ list_kind: 'chat' });
  });

  describe('migration 6 (GUID ids, contract 2.0)', () => {
    const GUID = '254d24d7-d582-43db-8eba-218657890e39';
    const CHAT = '0192f5e2-7c3a-7b1e-8a9d-2b4c6d8e1b04';
    const MESSAGE = '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a';

    async function oldFile(): Promise<Db> {
      const db = new Db(openNodeSqlite());
      await migrate(db, MIGRATIONS.slice(0, 5));
      await db.run("INSERT INTO meta (key, value) VALUES ('origin', 'https://ai.example.com')");
      await db.run("INSERT INTO conversations (project_id, id, name, row_json) VALUES (7, 41, 'Old plan', '{}')");
      await db.run("INSERT INTO messages (project_id, conversation_id, id, row_json) VALUES (7, 41, 5, ?)", [JSON.stringify({ content: 'old words' })]);
      await db.run("INSERT INTO notifications (project_id, id, row_json) VALUES (7, 3, '{}')");
      await db.run("INSERT INTO sync_state (scope, project_id, cursor) VALUES ('conv:7:mine', 7, 'abc')");
      await db.run(
        "INSERT INTO outbox (question_id, project_id, conversation_ref, conversation_uuid, body_json, user_text, created_ms) VALUES ('q', 7, '41', 'u', '{}', 'unsent', 1)",
      );
      await db.run("INSERT INTO conversation_ops (project_id, conversation_id, kind, created_ms) VALUES (7, 41, 'delete', 1)");
      await db.run("INSERT INTO drafts (key, text, updated_ms) VALUES ('7:41', 'old draft', 1), ('7:new', 'another', 1), (?, 'kept draft', 1)", [`${GUID}:${CHAT}`]);
      return db;
    }

    it('drops every cached row and queued item that names an old number, and the sync cursors with them', async () => {
      const db = await oldFile();
      expect(await migrate(db)).toBe(SCHEMA_VERSION);
      for (const table of ['conversations', 'messages', 'notifications', 'sync_state', 'outbox', 'conversation_ops']) {
        expect(await db.get(`SELECT count(*) AS n FROM ${table}`)).toEqual({ n: 0 });
      }
      for (const table of ['conversation_search', 'message_search']) expect(await db.get(`SELECT count(*) AS n FROM ${table}`)).toEqual({ n: 0 });
    });

    it('keeps the workspace origin and the drafts that belong to a GUID project, and drops the drafts of old numbers', async () => {
      const db = await oldFile();
      await migrate(db);
      expect(await db.get("SELECT value FROM meta WHERE key = 'origin'")).toEqual({ value: 'https://ai.example.com' });
      expect((await db.all('SELECT key FROM drafts')).map((r) => (r as { key: string }).key)).toEqual([`${GUID}:${CHAT}`]);
    });

    it('stores project and conversation ids as text, and the search index follows the new tables', async () => {
      const db = await oldFile();
      await migrate(db);
      await db.run("INSERT INTO conversations (project_id, id, name, row_json) VALUES (?, ?, 'Quarterly plan', '{}')", [GUID, CHAT]);
      await db.run('INSERT INTO messages (project_id, conversation_id, id, row_json) VALUES (?, ?, ?, ?)', [GUID, CHAT, MESSAGE, JSON.stringify({ content: 'fresh words' })]);
      expect(await db.get('SELECT typeof(project_id) AS p, typeof(id) AS c FROM conversations')).toEqual({ p: 'text', c: 'text' });
      expect(await db.get("SELECT count(*) AS n FROM conversation_search WHERE conversation_search MATCH 'quarterly'")).toEqual({ n: 1 });
      expect(await db.get("SELECT count(*) AS n FROM message_search WHERE message_search MATCH 'fresh'")).toEqual({ n: 1 });
      await db.run('DELETE FROM conversations WHERE id = ?', [CHAT]);
      expect(await db.get('SELECT count(*) AS n FROM conversation_search')).toEqual({ n: 0 });
    });

    it('a new file starts with the text columns and no rows', async () => {
      const db = new Db(openNodeSqlite());
      await migrate(db);
      expect(await db.get("SELECT type FROM pragma_table_info('conversations') WHERE name = 'project_id'")).toEqual({ type: 'TEXT' });
      expect(await db.get("SELECT type FROM pragma_table_info('outbox') WHERE name = 'project_id'")).toEqual({ type: 'TEXT' });
      for (const table of ['messages', 'notifications']) {
        expect(await db.get(`SELECT type FROM pragma_table_info('${table}') WHERE name = 'id'`)).toEqual({ type: 'TEXT' });
      }
    });
  });
});
