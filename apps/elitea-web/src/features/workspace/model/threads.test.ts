import { beforeEach, describe, expect, it } from 'vitest';

import { archiveLocalThread, unarchiveLocalThread } from '@/shared/desktop/archivedThreads';
import { clearNamespace, createStorage } from '@/shared/lib/storage';

import { forgetThread, forgetThreads, readLastLocation, readThreads, recordThread, renameThread, writeLastLocation } from './threads';

beforeEach(() => clearNamespace());

describe('folder threads', () => {
  it('puts the latest thread first, keeps one entry per conversation, and caps the list', () => {
    recordThread('w1', { id: '00000001-0000-4000-8001-000000000000', title: 'first', updatedAt: 1 });
    recordThread('w1', { id: '00000002-0000-4000-8001-000000000000', title: 'second', updatedAt: 2 });
    recordThread('w1', { id: '00000001-0000-4000-8001-000000000000', title: 'first again', updatedAt: 3 });
    expect(readThreads('w1').map((t) => [t.id, t.title])).toEqual([
      ['00000001-0000-4000-8001-000000000000', 'first again'],
      ['00000002-0000-4000-8001-000000000000', 'second'],
    ]);
    expect(readThreads('w2')).toEqual([]);
    for (let i = 0; i < 60; i += 1) recordThread('w1', { id: `${String(i).padStart(8, '0')}-0000-4000-8001-000000000001`, title: 'x', updatedAt: i });
    expect(readThreads('w1')).toHaveLength(50);
    forgetThreads('w1');
    expect(readThreads('w1')).toEqual([]);
  });

  it('puts a rewound thread in its source\'s place and lists the source under it as the earlier attempt', () => {
    recordThread('w1', { id: '00000010-0000-4000-8001-000000000000', title: 'a', updatedAt: 1 });
    recordThread('w1', { id: '00000012-0000-4000-8001-000000000000', title: 'try', updatedAt: 2 });
    recordThread('w1', { id: '00000011-0000-4000-8001-000000000000', title: 'b', updatedAt: 3 });
    recordThread('w1', { id: '00000013-0000-4000-8001-000000000000', title: 'try (fork)', updatedAt: 4 }, '00000012-0000-4000-8001-000000000000');
    expect(readThreads('w1').map((t) => [t.id, t.earlierAttemptOf])).toEqual([
      ['00000011-0000-4000-8001-000000000000', undefined],
      ['00000013-0000-4000-8001-000000000000', undefined],
      ['00000012-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000'],
      ['00000010-0000-4000-8001-000000000000', undefined],
    ]);
    // Rewound again: both earlier attempts move under the newest thread.
    recordThread('w1', { id: '00000014-0000-4000-8001-000000000000', title: 'try again', updatedAt: 5 }, '00000013-0000-4000-8001-000000000000');
    expect(readThreads('w1').map((t) => [t.id, t.earlierAttemptOf])).toEqual([
      ['00000011-0000-4000-8001-000000000000', undefined],
      ['00000014-0000-4000-8001-000000000000', undefined],
      ['00000013-0000-4000-8001-000000000000', '00000014-0000-4000-8001-000000000000'],
      ['00000012-0000-4000-8001-000000000000', '00000014-0000-4000-8001-000000000000'],
      ['00000010-0000-4000-8001-000000000000', undefined],
    ]);
    // A source this machine does not list: the rewound thread goes first.
    recordThread('w2', { id: '00000015-0000-4000-8001-000000000000', title: 'r', updatedAt: 1 }, '00000016-0000-4000-8001-000000000000');
    expect(readThreads('w2').map((t) => t.id)).toEqual(['00000015-0000-4000-8001-000000000000']);
  });

  it('reads corrupt storage as no threads, and lives under the logout-swept namespace', () => {
    createStorage('local').set('desktop.workspace.w1.threads', '{not json');
    expect(readThreads('w1')).toEqual([]);
    recordThread('w1', { id: '00000001-0000-4000-8001-000000000000', title: '  a long  ', updatedAt: 1 });
    expect(readThreads('w1')[0]?.title).toBe('a long');
    clearNamespace();
    expect(readThreads('w1')).toEqual([]);
  });

  it('remembers where the person last was', () => {
    expect(readLastLocation()).toBeNull();
    writeLastLocation({ workspaceId: 'w1', conversationId: '00000077-0000-4000-8001-000000000000' });
    expect(readLastLocation()).toEqual({ workspaceId: 'w1', conversationId: '00000077-0000-4000-8001-000000000000' });
    writeLastLocation(null);
    expect(readLastLocation()).toBeNull();
  });

  it('reads a chat number saved by an older version as a new thread, and drops its thread records', () => {
    writeLastLocation({ workspaceId: 'w1', conversationId: '00000077-0000-4000-8001-000000000000' });
    expect(readLastLocation()).toEqual({ workspaceId: 'w1', conversationId: '' });
    recordThread('w1', { id: '00000077-0000-4000-8001-000000000000', title: 'old', updatedAt: 1 });
    expect(readThreads('w1')).toEqual([]);
  });
});

describe('archived and deleted threads', () => {
  it('hides an archived thread and keeps its record, so an unarchive lists it again in its place', () => {
    recordThread('w1', { id: '00000001-0000-4000-8001-000000000000', title: 'first', updatedAt: 1 });
    recordThread('w1', { id: '00000002-0000-4000-8001-000000000000', title: 'second', updatedAt: 2 });
    archiveLocalThread('00000001-0000-4000-8001-000000000000');
    expect(readThreads('w1').map((t) => t.id)).toEqual(['00000002-0000-4000-8001-000000000000']);
    // Writes keep the hidden record.
    recordThread('w1', { id: '00000003-0000-4000-8001-000000000000', title: 'third', updatedAt: 3 });
    renameThread('w1', '00000001-0000-4000-8001-000000000000', 'renamed while archived');
    expect(unarchiveLocalThread('00000001-0000-4000-8001-000000000000')).toBe(true);
    expect(unarchiveLocalThread('00000001-0000-4000-8001-000000000000')).toBe(false);
    expect(readThreads('w1').map((t) => [t.id, t.title])).toEqual([
      ['00000003-0000-4000-8001-000000000000', 'third'],
      ['00000002-0000-4000-8001-000000000000', 'second'],
      ['00000001-0000-4000-8001-000000000000', 'renamed while archived'],
    ]);
  });

  it('forgets a deleted thread; its earlier attempts stand alone', () => {
    recordThread('w1', { id: '00000010-0000-4000-8001-000000000000', title: 'attempt one', updatedAt: 1 });
    recordThread('w1', { id: '00000011-0000-4000-8001-000000000000', title: 'attempt two', updatedAt: 2 }, '00000010-0000-4000-8001-000000000000');
    expect(readThreads('w1').find((t) => t.id === '00000010-0000-4000-8001-000000000000')?.earlierAttemptOf).toBe('00000011-0000-4000-8001-000000000000');
    forgetThread('w1', '00000011-0000-4000-8001-000000000000');
    expect(readThreads('w1')).toEqual([{ id: '00000010-0000-4000-8001-000000000000', title: 'attempt one', updatedAt: 1 }]);
    forgetThread('w1', '00000017-0000-4000-8001-000000000000');
    expect(readThreads('w1')).toHaveLength(1);
  });
});
