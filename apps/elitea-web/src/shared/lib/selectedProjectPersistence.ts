/**
 * Reads/writes the selected-project id+name. Storage keys
 * (`el.project.id`/`el.project.name`) are deliberately the SAME logical
 * keys `shared/lib/storage.ts`'s own doc comment cites as its example
 * (`local:el.project.id`) and that unit X5 (spec Wave-3,
 * `src/shared/lib/storageMigration.ts`) is chartered to migrate the OLD
 * app's `elitea_ui.project.id`/`.name` INTO — i.e. this widget is the
 * intended first writer of that namespaced key, not an invented one.
 *
 * Old app: `settings.js`'s `setProject` reducer/initial state read/write
 * BOTH `sessionStorage` (checked FIRST) and `localStorage` (fallback) —
 * sessionStorage is per-tab, so this let a user hold a different selected
 * project in each open tab, while localStorage still seeded new tabs with
 * a sensible default. Reproduced here the same way: every write goes to
 * both areas; every read checks the session layer first and only falls
 * back to the local layer when the session layer has no (complete) entry
 * of its own.
 *
 * `createStorage(...)` called fresh per function, not cached at this
 * module's top level — see `widgets/sidebar/lib/collapsedPersistence.ts`'s
 * header for why that specific pattern matters under vitest 4 + Node 24.
 */
import { parseObjectId } from '@elitea/client-core/ids';

import { createStorage } from '@/shared/lib/storage';

const ID_KEY = 'project.id';
const NAME_KEY = 'project.name';

export interface PersistedProject {
  readonly id: string;
  readonly name: string;
}

function readFrom(area: 'session' | 'local'): PersistedProject | null {
  const storage = createStorage(area);
  const id = storage.get(ID_KEY);
  const name = storage.get(NAME_KEY);
  if (id === null || name === null) return null;
  // A number saved by an older version names no project now: it is dropped, never sent.
  const project = parseObjectId(id);
  return project === null ? null : { id: project, name };
}

export function readPersistedProject(): PersistedProject | null {
  return readFrom('session') ?? readFrom('local');
}

export function writePersistedProject(project: PersistedProject): void {
  for (const area of ['session', 'local'] as const) {
    const storage = createStorage(area);
    storage.set(ID_KEY, project.id);
    storage.set(NAME_KEY, project.name);
  }
}
