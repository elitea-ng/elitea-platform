import { beforeEach, describe, expect, it } from 'vitest';

import { clearNamespace, createStorage } from '@/shared/lib/storage';

import { readThreadUuids, rememberThreadUuid } from './threadUuids';

const C77 = '00000077-0000-4000-8001-000000000000';
const C78 = '00000078-0000-4000-8001-000000000000';
const C1 = '00000001-0000-4000-8001-000000000000';

beforeEach(() => clearNamespace());

describe('thread UUIDs', () => {
  it('remembers a thread\'s UUID per folder', () => {
    rememberThreadUuid('w1', C77, 'uuid-77');
    rememberThreadUuid('w1', C78, 'uuid-78');
    rememberThreadUuid('w2', C77, 'other');
    expect(readThreadUuids('w1')).toEqual({ [C77]: 'uuid-77', [C78]: 'uuid-78' });
    expect(readThreadUuids('w2')).toEqual({ [C77]: 'other' });
    expect(readThreadUuids('w3')).toEqual({});
  });

  it('drops a conversation that an older version keyed by its number', () => {
    createStorage('local').setJSON('desktop.workspace.w1.threadUuids', { '77': 'old', [C78]: 'uuid-78' });
    expect(readThreadUuids('w1')).toEqual({ [C78]: 'uuid-78' });
  });

  it('reads corrupt storage as none, and lives under the logout-swept namespace', () => {
    createStorage('local').set('desktop.workspace.w1.threadUuids', '{not json');
    expect(readThreadUuids('w1')).toEqual({});
    rememberThreadUuid('w1', C1, 'u');
    expect(readThreadUuids('w1')).toEqual({ [C1]: 'u' });
    clearNamespace();
    expect(readThreadUuids('w1')).toEqual({});
  });
});
