import { describe, expect, it } from 'vitest';

import type { NativeClient } from '@/shared/api/generated/model';

import {
  initialNativeClientForm,
  isEditableNativeClient,
  nativeClientDraft,
  placeNativeClientReasons,
  splitRedirectUris,
  saveNeedsReason,
} from './adminNativeClientForm';

const CLIENT: NativeClient = {
  client_id: 'com.example.app',
  display_name: 'Example',
  redirect_uris: ['com.example.app:/cb', 'http://127.0.0.1/cb'],
  enabled: false,
  min_client_version: '2.0.0',
  kind: 'app',
  metadata_document_url: '',
  source: 'db',
  overridden_file: true,
  active_devices: 0,
};

describe('splitRedirectUris', () => {
  it('keeps one trimmed URI per non-blank line', () => {
    expect(splitRedirectUris('  a:/x \n\n   \nb:/y\n')).toEqual(['a:/x', 'b:/y']);
  });
});

describe('saveNeedsReason', () => {
  const agent = { ...CLIENT, kind: 'mcp', enabled: true, metadata_document_url: 'https://a.example/c.json' } as const;
  const draft = nativeClientDraft(initialNativeClientForm(agent));

  it('asks for an agent client, and not for an app', () => {
    expect(saveNeedsReason(draft, undefined)).toBe(true);
    expect(saveNeedsReason(draft, agent)).toBe(true);
    expect(saveNeedsReason({ ...draft, kind: 'app' }, undefined)).toBe(false);
  });

  it('does not ask when the save only switches the agent client off', () => {
    const off = { ...draft, enabled: false };
    expect(saveNeedsReason(off, agent)).toBe(false);
    expect(saveNeedsReason(off, undefined)).toBe(true);
    expect(saveNeedsReason({ ...off, displayName: 'x' }, agent)).toBe(true);
    expect(saveNeedsReason({ ...off, minClientVersion: '9.0.0' }, agent)).toBe(true);
    expect(saveNeedsReason({ ...off, metadataDocumentUrl: '' }, agent)).toBe(true);
    expect(saveNeedsReason({ ...off, redirectUris: ['https://x.example/cb', 'b'] }, agent)).toBe(true);
  });

  it('sends no metadata document for an app', () => {
    expect(nativeClientDraft({ ...initialNativeClientForm(agent), kind: 'app' }).metadataDocumentUrl).toBe('');
  });
});

describe('initialNativeClientForm / nativeClientDraft', () => {
  it('round-trips a stored client, including a DISABLED one', () => {
    // `enabled` must come from the row: defaulting it to true would re-enable
    // a disabled client the moment an operator edited its name.
    const draft = nativeClientDraft(initialNativeClientForm(CLIENT));
    expect(draft).toEqual({
      clientId: 'com.example.app',
      displayName: 'Example',
      redirectUris: ['com.example.app:/cb', 'http://127.0.0.1/cb'],
      enabled: false,
      minClientVersion: '2.0.0',
      kind: 'app',
      metadataDocumentUrl: '',
    });
  });

  it('starts a new client enabled with nothing else filled', () => {
    expect(initialNativeClientForm(undefined)).toEqual({
      clientId: '',
      displayName: '',
      redirectUris: '',
      enabled: true,
      minClientVersion: '',
      kind: 'app',
      metadataDocumentUrl: '',
    });
  });
});

describe('placeNativeClientReasons', () => {
  it('places field reasons, prefixes per-URI reasons with the URI, and keeps unknown keys', () => {
    const placed = placeNativeClientReasons(
      {
        client_id: 'bad id',
        'redirect_uris[1]': 'loopback must not carry a port',
        redirect_uris: 'at least one redirect URI is required',
        surprise: 'something new',
      },
      ['com.example.app:/cb', 'http://127.0.0.1:8080/cb'],
    );
    expect(placed.clientId).toBe('bad id');
    expect(placed.redirectUris).toEqual([
      'at least one redirect URI is required',
      'http://127.0.0.1:8080/cb: loopback must not carry a port',
    ]);
    expect(placed.other).toEqual(['surprise: something new']);
  });

  it('keeps a per-URI reason whose index is past the list', () => {
    expect(placeNativeClientReasons({ 'redirect_uris[4]': 'bad' }, []).redirectUris).toEqual(['bad']);
  });
});

describe('isEditableNativeClient', () => {
  it('is false only for the file layer', () => {
    expect(isEditableNativeClient(CLIENT)).toBe(true);
    expect(isEditableNativeClient({ ...CLIENT, source: 'file' })).toBe(false);
  });
});
