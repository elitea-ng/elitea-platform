import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  batchDeleteObjects,
  createBucket,
  deleteBucket,
  deleteObject,
  updateBucket,
} from '@/shared/api/generated/artifacts/artifacts';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import { listArtifacts, listBuckets } from '@/shared/api/artifacts';
import * as generatedArtifacts from '@/shared/api/generated/artifacts/artifacts';
import * as generatedMutator from '@/shared/api/generated/mutator';
import * as sharedArtifacts from '@/shared/api/artifacts';

import {
  createArtifactBucket,
  fetchArtifacts,
  fetchArtifactBuckets,
  fetchArtifactStorageConfigurations,
  removeArtifact,
  removeArtifacts,
  removeArtifactBucket,
  renameArtifact,
  setArtifactBucketPinned,
  setArtifactBucketRetention,
} from './artifactsApi';

const PROJECT = '00000001-0000-4000-8001-000000000000';
const okResponse = { data: {}, status: 200, headers: new Headers() };

beforeEach(() => {
  vi.restoreAllMocks();
  vi.spyOn(generatedArtifacts, 'createBucket');
  vi.spyOn(generatedArtifacts, 'deleteObject');
  vi.spyOn(generatedArtifacts, 'batchDeleteObjects');
  vi.spyOn(generatedArtifacts, 'deleteBucket');
  vi.spyOn(generatedArtifacts, 'updateBucket');
  vi.spyOn(generatedArtifacts, 'moveObject');
  vi.spyOn(generatedMutator, 'eliteaFetch');
  vi.spyOn(sharedArtifacts, 'listArtifacts');
  vi.spyOn(sharedArtifacts, 'listBuckets');
  vi.mocked(eliteaFetch).mockResolvedValue({ data: { rows: [] } });
});

describe('artifacts API', () => {
  it('normalises the bucket list and sorts pinned first — one call, no metadata merge', async () => {
    vi.mocked(listBuckets).mockResolvedValue({
      ok: true,
      data: {
        buckets: [
          { name: 'zeta', is_pinned: false, created_at: '2026-01-01T00:00:00Z' },
          { name: 'alpha', is_pinned: true, created_at: '2026-02-01T00:00:00Z' },
        ],
      },
      status: 200,
      headers: new Headers(),
    });
    await expect(fetchArtifactBuckets('/api/v2', 'p1')).resolves.toEqual([
      { id: 'alpha', name: 'alpha', isPinned: true, createdAt: '2026-02-01T00:00:00Z', retentionDays: null, sizeBytes: 0 },
      { id: 'zeta', name: 'zeta', isPinned: false, createdAt: '2026-01-01T00:00:00Z', retentionDays: null, sizeBytes: 0 },
    ]);
    // The legacy `/artifacts/buckets/default/{projectId}` metadata fetch is gone (#138).
    expect(eliteaFetch).not.toHaveBeenCalled();
  });

  it('excludes internal system buckets (tasks, reports) from the listing', async () => {
    vi.mocked(listBuckets).mockResolvedValue({
      ok: true,
      data: {
        buckets: [
          { name: 'docs', is_pinned: false, created_at: '2026-01-01T00:00:00Z' },
          { name: 'tasks', is_pinned: false, created_at: '2026-01-01T00:00:00Z' },
          { name: 'reports', is_pinned: false, created_at: '2026-01-01T00:00:00Z' },
        ],
      },
      status: 200,
      headers: new Headers(),
    });
    await expect(fetchArtifactBuckets('/api/v2', 'p1')).resolves.toEqual([
      { id: 'docs', name: 'docs', isPinned: false, createdAt: '2026-01-01T00:00:00Z', retentionDays: null, sizeBytes: 0 },
    ]);
  });

  it('rejects failed and malformed bucket responses', async () => {
    vi.mocked(listBuckets).mockResolvedValue({
      ok: false,
      error: { kind: 'http', status: 500, url: '/x', body: null },
    });
    await expect(fetchArtifactBuckets('/api/v2', 'p1')).rejects.toThrow('Unable');
    vi.mocked(listBuckets).mockResolvedValue({ ok: true, data: {}, status: 200, headers: new Headers() });
    await expect(fetchArtifactBuckets('/api/v2', 'p1')).rejects.toThrow('unexpected');
  });

  it('normalizes artifact listings and rejects malformed responses', async () => {
    vi.mocked(listArtifacts).mockResolvedValue({
      ok: true,
      data: {
        common_prefixes: [],
        objects: [{ key: 'a.txt', size_bytes: 2, media_type: 'text/plain', etag: 'e', modified_at: '2026-01-01T00:00:00Z' }],
      },
      status: 200,
      headers: new Headers(),
    });
    await expect(fetchArtifacts('/api/v2', 'p1', 'docs')).resolves.toEqual([
      { key: 'a.txt', size: 2, lastModified: '2026-01-01T00:00:00Z', bucket: 'docs' },
    ]);
    vi.mocked(listArtifacts).mockResolvedValue({ ok: true, data: { bad: true }, status: 200, headers: new Headers() });
    await expect(fetchArtifacts('/api/v2', 'p1', 'docs')).rejects.toThrow('unexpected');
  });

  it('delegates bucket and artifact mutations to generated endpoints', async () => {
    vi.mocked(createBucket).mockResolvedValue(okResponse as never);
    vi.mocked(updateBucket).mockResolvedValue(okResponse as never);
    vi.mocked(deleteBucket).mockResolvedValue(okResponse as never);
    vi.mocked(deleteObject).mockResolvedValue(okResponse as never);
    vi.mocked(batchDeleteObjects).mockResolvedValue(okResponse as never);

    await createArtifactBucket(PROJECT, 'docs');
    await createArtifactBucket(PROJECT, 'kept', 7);
    await setArtifactBucketRetention(PROJECT, 'docs', 30);
    await setArtifactBucketPinned(PROJECT, 'reports', true);
    await removeArtifactBucket(PROJECT, 'reports');
    await removeArtifact(PROJECT, 'docs', 'a.txt');
    await removeArtifacts(PROJECT, 'docs', ['a.txt', 'b.txt']);

    // The project is a GUID path segment, sent as it is.
    expect(createBucket).toHaveBeenCalledWith(PROJECT, { name: 'docs' });
    expect(createBucket).toHaveBeenCalledWith(PROJECT, { name: 'kept', retention_days: 7 });
    expect(updateBucket).toHaveBeenCalledWith(PROJECT, 'docs', { retention_days: 30 });
    expect(updateBucket).toHaveBeenCalledWith(PROJECT, 'reports', { is_pinned: true });
    expect(deleteBucket).toHaveBeenCalledWith(PROJECT, 'reports');
    expect(deleteObject).toHaveBeenCalledWith(PROJECT, 'docs', 'a.txt');
    expect(batchDeleteObjects).toHaveBeenCalledWith(PROJECT, 'docs', { keys: ['a.txt', 'b.txt'] });
  });

  /* #2018 — a refusal the server explains is shown as written; anything else stays generic */
  it('surfaces the server message of a refused bucket create', async () => {
    vi.mocked(generatedArtifacts.createBucket).mockRejectedValue(new generatedMutator.EliteaApiError({
      kind: 'http', status: 403, url: '/x',
      body: { error: { code: 'QuotaExceeded', message: "retention_days exceeds the project's policy ceiling" } },
    }));
    await expect(createArtifactBucket(PROJECT, 'docs', 999)).rejects.toThrow("retention_days exceeds the project's policy ceiling");
    vi.mocked(generatedArtifacts.createBucket).mockRejectedValue(new generatedMutator.EliteaApiError({
      kind: 'http', status: 500, url: '/x', body: { error: { message: 'pq: connection refused' } },
    }));
    await expect(createArtifactBucket(PROJECT, 'docs')).rejects.toThrow('Failed to create the bucket.');
  });

  it('surfaces the server message of a refused retention change', async () => {
    vi.mocked(generatedArtifacts.updateBucket).mockRejectedValue(new generatedMutator.EliteaApiError({
      kind: 'http', status: 403, url: '/x',
      body: { error: { code: 'QuotaExceeded', message: "retention_days exceeds the project's policy ceiling" } },
    }));
    await expect(setArtifactBucketRetention(PROJECT, 'docs', 730)).rejects.toThrow("retention_days exceeds the project's policy ceiling");
    vi.mocked(generatedArtifacts.updateBucket).mockRejectedValue(new Error('boom'));
    await expect(setArtifactBucketRetention(PROJECT, 'docs', 730)).rejects.toThrow('Failed to update the bucket.');
  });

  /* #2015 — rename is a server move: POST :move with {from, to}, never replacing silently */
  it('renames a file through the :move operation and names a taken name', async () => {
    vi.mocked(generatedArtifacts.moveObject).mockResolvedValue(okResponse as never);
    await renameArtifact(PROJECT, 'docs', 'a/old.txt', 'a/new.txt');
    expect(generatedArtifacts.moveObject).toHaveBeenCalledWith(PROJECT, 'docs', { from: 'a/old.txt', to: 'a/new.txt' });

    vi.mocked(generatedArtifacts.moveObject).mockRejectedValue(
      new generatedMutator.EliteaApiError({ kind: 'http', status: 409, url: '/x', body: null }),
    );
    await expect(renameArtifact(PROJECT, 'docs', 'a.txt', 'b.txt')).rejects.toThrow('already exists');
    vi.mocked(generatedArtifacts.moveObject).mockRejectedValue(new Error('boom'));
    await expect(renameArtifact(PROJECT, 'docs', 'a.txt', 'b.txt')).rejects.toThrow('Failed to rename');
  });

  it('rejects a project id that is not a GUID (an old number too) rather than building a bad URL', async () => {
    await expect(createArtifactBucket('not-a-guid', 'docs')).rejects.toThrow('not a GUID');
    await expect(createArtifactBucket('00000001-0000-4000-8001-000000000000', 'docs')).rejects.toThrow('not a GUID');
    await expect(renameArtifact('7', 'docs', 'a', 'b')).rejects.toThrow('not a GUID');
    expect(createBucket).not.toHaveBeenCalled();
    expect(generatedArtifacts.moveObject).not.toHaveBeenCalled();
  });

  it('skips the bulk delete entirely when no keys are given (an empty array is a 400)', async () => {
    vi.mocked(batchDeleteObjects).mockResolvedValue(okResponse as never);
    await removeArtifacts(PROJECT, 'docs', []);
    expect(batchDeleteObjects).not.toHaveBeenCalled();
  });

  it('loads and normalizes regular and shared S3 configurations', async () => {
    vi.mocked(eliteaFetch).mockResolvedValue({
      data: {
        items: [{ id: '00000001-0000-4000-8001-000000000000', title: 'Primary' }],
        shared: { items: [{ uid: 'shared', elitea_title: 'Shared', shared: true }] },
      },
    });
    await expect(fetchArtifactStorageConfigurations('p1')).resolves.toEqual([
      { id: '00000001-0000-4000-8001-000000000000', title: 'Primary', shared: false },
      { id: 'shared', title: 'Shared', shared: true },
    ]);
    expect(vi.mocked(eliteaFetch).mock.calls[0]?.[0]).toContain('type=s3');
  });
});
