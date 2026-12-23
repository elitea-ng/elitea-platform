import { normaliseArtifactList, type Artifact, type ArtifactListWire } from '@/entities/artifact';
import { isSystemBucket, normaliseBuckets, type Bucket, type BucketWire, sortBucketsPinnedFirst } from '@/entities/bucket';
import {
  batchDeleteObjects,
  createBucket,
  deleteBucket,
  deleteObject,
  moveObject,
  updateBucket,
} from '@/shared/api/generated/artifacts/artifacts';
import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';

import { listArtifacts, listBuckets } from '@/shared/api/artifacts';

import { envelopeMessage } from '../lib/uploadFailure';
import type { ArtifactStorageConfiguration } from '../model/types';
import { wireId, parseObjectId } from '@elitea/client-core/ids';

interface BucketListWire {
  readonly buckets: readonly BucketWire[];
}

interface ConfigurationWire {
  readonly id?: string | number;
  readonly uid?: string;
  readonly title?: string;
  readonly elitea_title?: string;
  readonly name?: string;
  readonly shared?: boolean;
}

interface ConfigurationPageWire {
  readonly items?: readonly ConfigurationWire[];
  readonly shared?: { readonly items?: readonly ConfigurationWire[] };
}

function isBucketListWire(value: unknown): value is BucketListWire {
  if (typeof value !== 'object' || value === null) return false;
  const buckets = (value as { buckets?: unknown }).buckets;
  return Array.isArray(buckets) && buckets.every((bucket) =>
    typeof bucket === 'object' &&
    bucket !== null &&
    typeof (bucket as { name?: unknown }).name === 'string' &&
    typeof (bucket as { is_pinned?: unknown }).is_pinned === 'boolean' &&
    typeof (bucket as { created_at?: unknown }).created_at === 'string',
  );
}

function isArtifactListWire(value: unknown): value is ArtifactListWire {
  if (typeof value !== 'object' || value === null) return false;
  const objects = (value as { objects?: unknown }).objects;
  return Array.isArray(objects) && objects.every((entry) =>
    typeof entry === 'object' &&
    entry !== null &&
    typeof (entry as { key?: unknown }).key === 'string' &&
    typeof (entry as { size_bytes?: unknown }).size_bytes === 'number' &&
    typeof (entry as { modified_at?: unknown }).modified_at === 'string',
  );
}

/**
 * One call, not two: `GET /api/v2/artifacts/buckets/{projectID}` already
 * carries `is_pinned` and `created_at` (handler.go:27-37). The second fetch
 * that used to merge in "bucket metadata" targeted the legacy runtime's route
 * `/artifacts/buckets/default/{projectId}`, whose literal `default` was
 * consumed as elitea-main's `{projectID}` segment and answered 403 (#138).
 */
export async function fetchArtifactBuckets(baseUrl: string, projectId: string, signal?: AbortSignal): Promise<Bucket[]> {
  const result = await listBuckets({ baseUrl, projectId, ...(signal ? { signal } : {}) });
  if (!result.ok) throw new Error('Unable to load buckets.');
  if (!isBucketListWire(result.data)) throw new Error('The bucket response has an unexpected shape.');
  return sortBucketsPinnedFirst(
    normaliseBuckets(result.data.buckets).filter((bucket) => !isSystemBucket(bucket.name)),
  );
}

export async function fetchArtifacts(
  baseUrl: string,
  projectId: string,
  bucket: string,
  signal?: AbortSignal,
): Promise<Artifact[]> {
  const result = await listArtifacts({ baseUrl, projectId, bucket, ...(signal ? { signal } : {}) });
  if (!result.ok) throw new Error('Unable to load artifacts.');
  if (!isArtifactListWire(result.data)) throw new Error('The artifact response has an unexpected shape.');
  return normaliseArtifactList(result.data, bucket);
}

/**
 * MIGRATION NOTE (Phase 1c) — this module was written against the LEGACY
 * runtime's artifacts plugin (`legacy/plugins/artifacts`, routes
 * `/artifacts/buckets/default/{project}`, `/artifacts/artifact(s)/...`).
 * elitea-main serves a different, newer API (S11): `/api/v2/artifacts/
 * {buckets,objects,grants}`. The legacy operation names survived here only
 * because the checked-in orval client was stale and still exported them —
 * regenerating removed them and surfaced that these four calls had no
 * endpoint on either side. Mapping applied:
 *
 *   editBucket      (PUT, retention)  -> updateBucket  { retention_days }
 *   updateBucketPin (PATCH, is_pinned)-> updateBucket  { is_pinned }
 *   deleteArtifact                    -> deleteObject
 *   deleteArtifacts (URL-chunked)     -> batchDeleteObjects (body, one call)
 *
 * `projectId` is a numeric path segment in the new client, so it is parsed
 * once here rather than threaded as a string through every call site.
 */
function toProjectID(projectId: string): number {
  const id = parseObjectId(projectId);
  if (id === null) throw new Error(`Project id "${projectId}" is not numeric.`);
  return wireId(id);
}

/**
 * An error whose message is the server's own explanation of a 4xx refusal, so a page may show it as
 * written. Marked by `name` rather than a class so the slice's public API does not grow; any other
 * thrown error must be shown as a generic sentence.
 */
function serverRefusal(message: string): Error {
  const error = new Error(message);
  error.name = 'ServerRefusal';
  return error;
}

/** A refusal the server explains (a retention above the project's ceiling, a storage quota, a name that is taken) is shown as the server wrote it. */
function throwServerRefusal(cause: unknown): void {
  if (cause instanceof EliteaApiError && cause.failure.kind === 'http' && cause.failure.status < 500) {
    const message = envelopeMessage(cause.failure.body);
    if (message !== undefined) throw serverRefusal(message);
  }
}

export async function createArtifactBucket(
  projectId: string,
  name: string,
  retentionDays?: number | null,
): Promise<void> {
  // `retention_days` is omitted (not sent as null) when unset, so the project's
  // default retention still applies server-side.
  // Converted outside the try: a non-numeric id is a caller bug and must surface as such.
  const id = toProjectID(projectId);
  try {
    await createBucket(id, {
      name,
      ...(retentionDays === undefined || retentionDays === null ? {} : { retention_days: retentionDays }),
    });
  } catch (cause) {
    throwServerRefusal(cause);
    throw new Error('Failed to create the bucket.');
  }
}

/**
 * Set a bucket's retention window. NOT a rename: the legacy `editBucket` PUT
 * configured the S3 lifecycle (`expiration_measure`/`expiration_value` ->
 * `configure_bucket_lifecycle`, `legacy/plugins/artifacts/api/v2/buckets.py:184`);
 * the new API models the same thing as `retention_days`. There is no rename
 * operation in either API — S3 buckets cannot be renamed in place.
 */
export async function setArtifactBucketRetention(
  projectId: string,
  name: string,
  retentionDays: number | null,
): Promise<void> {
  const id = toProjectID(projectId);
  try {
    await updateBucket(id, name, { retention_days: retentionDays });
  } catch (cause) {
    throwServerRefusal(cause);
    throw new Error('Failed to update the bucket.');
  }
}

export async function setArtifactBucketPinned(projectId: string, name: string, isPinned: boolean): Promise<void> {
  await updateBucket(toProjectID(projectId), name, { is_pinned: isPinned });
}

export async function removeArtifactBucket(projectId: string, name: string): Promise<void> {
  await deleteBucket(toProjectID(projectId), name);
}

export async function removeArtifact(projectId: string, bucket: string, key: string): Promise<void> {
  await deleteObject(toProjectID(projectId), bucket, key);
}

/**
 * Legacy chunked deletion by URL length is gone: `batchDeleteObjects` takes
 * the keys in a request BODY, so there is no path-length ceiling to work
 * around. An empty array is a 400 on the server and never means "delete the
 * bucket", so it is skipped here instead of being sent.
 */
export async function removeArtifacts(projectId: string, bucket: string, keys: readonly string[]): Promise<void> {
  if (keys.length === 0) return;
  await batchDeleteObjects(toProjectID(projectId), bucket, { keys: [...keys] });
}

/**
 * Rename or move one file inside its bucket (#2015): `POST
 * /artifacts/objects/{projectID}/{bucket}:move` copies to `to` and then
 * deletes `from` on the server, so a failure leaves the original in place.
 * A name that is already taken is refused (409) rather than replaced.
 */
export async function renameArtifact(projectId: string, bucket: string, from: string, to: string): Promise<void> {
  try {
    await moveObject(toProjectID(projectId), bucket, { from, to });
  } catch (cause) {
    if (cause instanceof EliteaApiError && cause.failure.kind === 'http') {
      if (cause.failure.status === 409) throw new Error('A file with that name already exists.');
      if (cause.failure.status === 404) throw new Error('The file no longer exists.');
      if (cause.failure.status === 400) throw new Error('That name is not allowed.');
      if (cause.failure.status === 403) throw new Error('You do not have permission to rename this file.');
    }
    throw new Error('Failed to rename the file.');
  }
}

function configurationTitle(configuration: ConfigurationWire): string {
  return configuration.title ?? configuration.elitea_title ?? configuration.name ?? 'S3 storage';
}

export async function fetchArtifactStorageConfigurations(
  projectId: string,
  signal?: AbortSignal,
): Promise<ArtifactStorageConfiguration[]> {
  const query = new URLSearchParams({
    include_shared: 'true',
    shared_offset: '0',
    shared_limit: '100',
    limit: '100',
    offset: '0',
    type: 's3',
  });
  const envelope = await eliteaFetch<{ data: ConfigurationPageWire }>(
    `/configurations/configurations/${encodeURIComponent(projectId)}?${query.toString()}`,
    signal ? { signal } : undefined,
  );
  const page = envelope.data;
  const regular = page.items ?? [];
  const shared = page.shared?.items ?? [];
  return [...regular, ...shared].map((configuration, index) => ({
    id: String(configuration.id ?? configuration.uid ?? `${configurationTitle(configuration)}-${index}`),
    title: configurationTitle(configuration),
    shared: configuration.shared ?? index >= regular.length,
  }));
}
