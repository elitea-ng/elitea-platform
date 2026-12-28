import { afterEach, describe, expect, it } from 'vitest';

import { installWebStorageShim } from '@/test/webstorage';

import { readPersistedProject, writePersistedProject } from './selectedProjectPersistence';

installWebStorageShim();

const P42 = '00000042-0000-4000-8001-000000000000';
const P99 = '00000099-0000-4000-8001-000000000000';
const S1 = '00000001-0000-4000-8001-000000000000';
const L1 = '00000002-0000-4000-8001-000000000000';

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe('writePersistedProject', () => {
  it('writes to both sessionStorage and localStorage', () => {
    writePersistedProject({ id: P42, name: 'Test' });
    expect(window.sessionStorage.getItem('el.project.id')).toBe(P42);
    expect(window.sessionStorage.getItem('el.project.name')).toBe('Test');
    expect(window.localStorage.getItem('el.project.id')).toBe(P42);
    expect(window.localStorage.getItem('el.project.name')).toBe('Test');
  });
});

describe('readPersistedProject', () => {
  it('returns null when neither storage has data', () => {
    expect(readPersistedProject()).toBeNull();
  });

  it('reads from sessionStorage first', () => {
    window.sessionStorage.setItem('el.project.id', S1);
    window.sessionStorage.setItem('el.project.name', 'SessionProj');
    window.localStorage.setItem('el.project.id', L1);
    window.localStorage.setItem('el.project.name', 'LocalProj');
    expect(readPersistedProject()).toEqual({ id: S1, name: 'SessionProj' });
  });

  it('falls back to localStorage when session is incomplete', () => {
    window.sessionStorage.setItem('el.project.id', S1);
    window.localStorage.setItem('el.project.id', L1);
    window.localStorage.setItem('el.project.name', 'LocalName');
    expect(readPersistedProject()).toEqual({ id: L1, name: 'LocalName' });
  });

  it('returns null when only partial data in local', () => {
    window.localStorage.setItem('el.project.id', P42);
    expect(readPersistedProject()).toBeNull();
  });

  it('drops a number an older version saved: it names no project now', () => {
    window.sessionStorage.setItem('el.project.id', '42');
    window.sessionStorage.setItem('el.project.name', 'Old');
    window.localStorage.setItem('el.project.id', '7');
    window.localStorage.setItem('el.project.name', 'Older');
    expect(readPersistedProject()).toBeNull();
  });

  it('falls back to the local project when the tab saved an old number', () => {
    window.sessionStorage.setItem('el.project.id', '42');
    window.sessionStorage.setItem('el.project.name', 'Old');
    window.localStorage.setItem('el.project.id', L1);
    window.localStorage.setItem('el.project.name', 'Current');
    expect(readPersistedProject()).toEqual({ id: L1, name: 'Current' });
  });

  it('roundtrips through write then read', () => {
    writePersistedProject({ id: P99, name: 'RoundTrip' });
    expect(readPersistedProject()).toEqual({ id: P99, name: 'RoundTrip' });
  });
});
