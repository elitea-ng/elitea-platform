import { describe, expect, it, vi } from 'vitest';

import type { EntityFolder } from '@/entities/entity-folder';

import { ROOT_DROP_ID, entityAnnouncementLabels, entityDndPolicy, entityDragId, entityIdOfDragId, folderDropId } from '../lib/entityDnd';

const FOLDERS = [
  { id: '3', name: 'Support', item_ids: ['00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000'] },
  { id: '1', name: 'Release', item_ids: [] },
] as unknown as EntityFolder[];

const nameOf = (id: string | number): string => `Agent ${id}`;

describe('entity drag ids', () => {
  it('round-trips an entity id and refuses any other id', () => {
    expect(entityIdOfDragId(entityDragId('00000042-0000-4000-8001-000000000000'))).toBe('00000042-0000-4000-8001-000000000000');
    expect(entityIdOfDragId('folder-drop-3')).toBeUndefined();
    expect(entityIdOfDragId('entity-0F8FAD5B-D9CB-469F-A165-70867728950E')).toBe('0f8fad5b-d9cb-469f-a165-70867728950e');
    expect(entityIdOfDragId('entity-abc')).toBeUndefined();
    expect(entityIdOfDragId('entity-x')).toBeUndefined();
    expect(entityIdOfDragId(7)).toBeUndefined();
  });
});

describe('entityDndPolicy', () => {
  const move = vi.fn().mockResolvedValue(undefined);
  const policy = (selectedIds: readonly string[] = []) => entityDndPolicy({ folders: FOLDERS, selectedIds, nameOf, move });

  it('carries the dragged entity with its current folder', () => {
    expect(policy().resolveDrag(entityDragId('00000011-0000-4000-8001-000000000000'))).toEqual({ items: [{ id: '00000011-0000-4000-8001-000000000000', name: 'Agent 00000011-0000-4000-8001-000000000000' }], source: FOLDERS[0] });
    expect(policy().resolveDrag(entityDragId('00000099-0000-4000-8001-000000000000'))).toEqual({ items: [{ id: '00000099-0000-4000-8001-000000000000', name: 'Agent 00000099-0000-4000-8001-000000000000' }], source: null });
    expect(policy().resolveDrag('not-an-entity')).toBeUndefined();
  });

  it('carries the whole selection when the drag starts on a selected row, and only that row otherwise', () => {
    expect(policy(['00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000']).resolveDrag(entityDragId('00000012-0000-4000-8001-000000000000'))?.items.map((item) => item.id)).toEqual(['00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000']);
    expect(policy(['00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000']).resolveDrag(entityDragId('00000050-0000-4000-8001-000000000000'))?.items.map((item) => item.id)).toEqual(['00000050-0000-4000-8001-000000000000']);
    expect(policy(['00000011-0000-4000-8001-000000000000']).resolveDrag(entityDragId('00000011-0000-4000-8001-000000000000'))?.items.map((item) => item.id)).toEqual(['00000011-0000-4000-8001-000000000000']);
  });

  it('resolves a folder zone and the "no folder" zone, and nothing else', () => {
    expect(policy().resolveDrop(folderDropId('1'))).toEqual({ group: FOLDERS[1], label: 'Release' });
    expect(policy().resolveDrop(ROOT_DROP_ID)).toEqual({ group: null, label: 'No folder' });
    expect(policy().resolveDrop(folderDropId('404'))).toBeUndefined();
    expect(policy().resolveDrop('somewhere')).toBeUndefined();
  });

  it('moves an entity to another folder or back to the root, never onto where it already is', () => {
    const rules = policy();
    expect(rules.canMove({ id: '00000011-0000-4000-8001-000000000000', name: 'x' }, FOLDERS[0] as EntityFolder)).toBe(false);
    expect(rules.canMove({ id: '00000011-0000-4000-8001-000000000000', name: 'x' }, FOLDERS[1] as EntityFolder)).toBe(true);
    expect(rules.canMove({ id: '00000011-0000-4000-8001-000000000000', name: 'x' }, null)).toBe(true);
    expect(rules.canMove({ id: '00000099-0000-4000-8001-000000000000', name: 'x' }, null)).toBe(false);
    expect(rules.canMove({ id: '00000099-0000-4000-8001-000000000000', name: 'x' }, FOLDERS[1] as EntityFolder)).toBe(true);
  });

  it('writes the move with the folder id, or null at the root', async () => {
    const rules = policy();
    await rules.move({ id: '00000011-0000-4000-8001-000000000000', name: 'x' }, FOLDERS[1] as EntityFolder);
    await rules.move({ id: '00000011-0000-4000-8001-000000000000', name: 'x' }, null);
    expect(move.mock.calls).toEqual([
      ['00000011-0000-4000-8001-000000000000', '1'],
      ['00000011-0000-4000-8001-000000000000', null],
    ]);
  });
});

describe('entityAnnouncementLabels', () => {
  const labels = entityAnnouncementLabels(FOLDERS, nameOf);

  it('names the entity and the zone a screen reader is over', () => {
    expect(labels.itemName(entityDragId('00000011-0000-4000-8001-000000000000'))).toBe('Agent 00000011-0000-4000-8001-000000000000');
    expect(labels.itemName('other')).toBeUndefined();
    expect(labels.targetName(folderDropId('3'))).toBe('Support');
    expect(labels.targetName(ROOT_DROP_ID)).toBe('No folder');
    expect(labels.targetName('other')).toBeUndefined();
  });

  it('speaks the keyboard instructions and every step', () => {
    expect(labels.pickedUp('Agent 00000011-0000-4000-8001-000000000000')).toContain('Space to drop');
    expect(labels.over('Agent 00000011-0000-4000-8001-000000000000', 'Support')).toBe('Agent 00000011-0000-4000-8001-000000000000 is over Support.');
    expect(labels.dropped('Agent 00000011-0000-4000-8001-000000000000', 'Support')).toBe('Agent 00000011-0000-4000-8001-000000000000 dropped on Support.');
    expect(labels.cancelled('Agent 00000011-0000-4000-8001-000000000000')).toBe('Moving Agent 00000011-0000-4000-8001-000000000000 cancelled.');
    expect(labels.overNothing('Agent 00000011-0000-4000-8001-000000000000')).toBe('Agent 00000011-0000-4000-8001-000000000000 is not over a folder.');
  });
});
