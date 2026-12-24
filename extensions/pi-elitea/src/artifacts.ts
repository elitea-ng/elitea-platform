/**
 * Artifact transfer: put a local file into a project bucket, get an object back.
 *
 * The routes are the client-tagged ones of the v2 contract (`artifacts` and
 * `client`): a transfer grant, the bytes, then a commit. Read the server's
 * rules in services/elitea-main/internal/api/v2/artifacts/grants.go before
 * changing anything here:
 *   - the stored key is the grant id; `display_name` is accepted and unused;
 *   - a grant URL is either an absolute presigned address (no credential of
 *     ours goes there, and its text is never shown, it is a bearer secret) or,
 *     when the store cannot presign, the server's own upload path, which wants
 *     the bearer and a multipart body whose file name is the grant id;
 *   - above 64 MiB a store with native multipart answers an `upload_id` and
 *     the bytes go part by part.
 * Nothing in here imports Pi.
 */
import { createHash } from "node:crypto";
import { createReadStream, openAsBlob } from "node:fs";
import { Readable } from "node:stream";
import { extname, posix } from "node:path";
import { ApiClient, ApiError, TRANSFER_TIMEOUT_MS, withTimeout } from "./core/api.ts";
import { prepareDestination, writeStreamTo } from "./core/safe-fs.ts";
import type { ObjectId } from "./core/ids.ts";

/** The largest file the tools move. A bigger file belongs in the web app. */
export const MAX_ARTIFACT_BYTES = 256 * 1024 * 1024;
/** A part of a native multipart upload; the last may be smaller. */
const PART_BYTES = 16 * 1024 * 1024;
const MAX_PARTS = 10_000;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const TYPES: Record<string, string> = {
  ".txt": "text/plain", ".log": "text/plain", ".diff": "text/plain", ".patch": "text/plain", ".md": "text/markdown", ".csv": "text/csv",
  ".json": "application/json", ".xml": "application/xml", ".yaml": "application/yaml", ".yml": "application/yaml", ".html": "text/html",
  ".js": "text/javascript", ".mjs": "text/javascript", ".css": "text/css", ".pdf": "application/pdf", ".zip": "application/zip",
  ".gz": "application/gzip", ".tar": "application/x-tar", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
  ".gif": "image/gif", ".webp": "image/webp", ".svg": "image/svg+xml",
};

/** The content type of a file name, by its extension. */
export function contentTypeFor(name: string): string {
  return TYPES[extname(name).toLowerCase()] ?? "application/octet-stream";
}

/** Percent-encode each segment of an object key and keep the `/` between them. */
export function encodeKey(key: string): string {
  return key.split("/").map(encodeURIComponent).join("/");
}

/** A key that the tools accept for a download: no traversal, no empty segment. */
export function checkKey(key: unknown): string {
  if (typeof key !== "string" || key === "" || key.length > 1_024 || key.includes("\0") || key.includes("\\")) throw new ApiError("bad-input", "key must be an object key from an earlier result");
  if (key.startsWith("/") || key.split("/").some((s) => s === "" || s === "." || s === "..")) throw new ApiError("bad-input", "key must not start with / or contain empty, . or .. segments");
  return key;
}

export function checkBucket(bucket: unknown): string {
  if (typeof bucket !== "string" || !/^[\w.-]{1,128}$/.test(bucket)) throw new ApiError("bad-input", "bucket must be a bucket name (letters, digits, . _ -)");
  return bucket;
}

interface Grant {
  grant_id?: unknown;
  url?: unknown;
  upload_id?: unknown;
}

export interface Uploaded {
  key: string;
  sizeBytes: number;
  mediaType: string;
  etag: string;
}

export interface PutRequest {
  client: ApiClient;
  /** The deployment origin: a relative upload address is read against it, and a credential is sent nowhere else. */
  origin: string;
  projectId: ObjectId;
  bucket: string;
  /** The real file. */
  file: string;
  /** The name the file has, for the grant and the content type. */
  name: string;
  size: number;
  signal?: AbortSignal;
}

async function digestOf(file: string, signal?: AbortSignal): Promise<string> {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(file, { signal })) hash.update(chunk as Buffer);
  return hash.digest("hex");
}

/**
 * Where a grant says to send the bytes. An absolute address is a presigned one
 * (any host, no credential); a path is the server's own, and only that is
 * answered with the bearer.
 */
function transferTarget(url: unknown, origin: string): { kind: "presigned"; url: string } | { kind: "facade"; path: string } {
  if (typeof url !== "string" || url === "") throw new ApiError("server", "The grant has no upload address");
  if (url.startsWith("/") && !url.startsWith("//")) {
    const parsed = new URL(url, origin);
    if (parsed.origin !== new URL(origin).origin || !parsed.pathname.startsWith("/api/v2/")) throw new ApiError("server", "The grant names an upload address that is not the deployment's");
    return { kind: "facade", path: parsed.pathname.slice("/api/v2".length) };
  }
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    throw new ApiError("server", "The grant has an upload address that is not an address");
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") throw new ApiError("server", "The grant has an upload address that is not http or https");
  return { kind: "presigned", url };
}

/** PUT to a presigned address. The address is a secret: no message names it. */
async function putPresigned(url: string, body: Blob, headers: Record<string, string>, signal?: AbortSignal): Promise<Response> {
  let response: Response;
  try {
    response = await fetch(url, { method: "PUT", headers, body, signal: withTimeout(signal, TRANSFER_TIMEOUT_MS), redirect: "error" });
  } catch {
    if (signal?.aborted) throw new ApiError("transport", "Request cancelled");
    throw new ApiError("transport", "The upload to the store failed (the connection broke or timed out)");
  }
  if (!response.ok) {
    await response.body?.cancel().catch(() => undefined);
    throw new ApiError(response.status >= 500 ? "server" : "bad-input", `The store refused the upload (${response.status})`, response.status);
  }
  return response;
}

function uploaded(value: unknown): Uploaded {
  const row = (typeof value === "object" && value !== null ? value : {}) as Record<string, unknown>;
  if (typeof row.key !== "string" || typeof row.size_bytes !== "number") throw new ApiError("server", "The commit answer is not an uploaded object");
  return { key: row.key, sizeBytes: row.size_bytes, mediaType: typeof row.media_type === "string" ? row.media_type : "", etag: typeof row.etag === "string" ? row.etag : "" };
}

/** Upload one file: grant, bytes, commit. The server keeps the object under the grant id. */
export async function putArtifact(request: PutRequest): Promise<Uploaded> {
  const { client, projectId, bucket, signal } = request;
  if (request.size <= 0) throw new ApiError("bad-input", `${request.name} is empty`);
  if (request.size > MAX_ARTIFACT_BYTES) throw new ApiError("bad-input", `${request.name} is larger than ${MAX_ARTIFACT_BYTES / 1024 / 1024} MiB`);
  const contentType = contentTypeFor(request.name);
  const digest = await digestOf(request.file, signal);
  const base = `/artifacts/grants/${projectId}`;
  const grant = await client.post<Grant>(`${base}/${encodeURIComponent(bucket)}`, {
    method: "PUT", display_name: request.name, content_type: contentType, max_bytes: request.size, digest_alg: "sha256", digest,
  }, { signal });
  if (typeof grant.grant_id !== "string" || !UUID.test(grant.grant_id)) throw new ApiError("server", "The grant has no valid id");
  const grantId = grant.grant_id;
  const blob = await openAsBlob(request.file, { type: contentType });
  if (blob.size !== request.size) throw new ApiError("conflict", `${request.name} changed while it was read`);

  if (typeof grant.upload_id === "string") {
    const parts = await putParts(request, grantId, blob);
    return uploaded(await client.post(`${base}/${grantId}:completeMultipart`, { parts }, { signal }).catch(async (error: unknown) => {
      await abort(client, projectId, grantId);
      throw error;
    }));
  }

  const target = transferTarget(grant.url, request.origin);
  if (target.kind === "presigned") {
    await putPresigned(target.url, blob, { "content-type": contentType }, signal);
  } else {
    // The server's own upload path: multipart, and the file name is the grant id (grants.go grantURL).
    const form = new FormData();
    form.append("file", blob, grantId);
    await (await client.raw(target.path, { method: "POST", body: form, signal })).body?.cancel();
  }
  return uploaded(await client.raw(`${base}/${grantId}:commit`, { method: "POST", signal }).then((r) => r.json()));
}

async function abort(client: ApiClient, projectId: ObjectId, grantId: string): Promise<void> {
  await client.raw(`/artifacts/grants/${projectId}/${grantId}:abortMultipart`, { method: "POST", timeoutMs: 15_000 }).catch(() => undefined);
}

async function putParts(request: PutRequest, grantId: string, blob: Blob): Promise<Array<{ part_number: number; etag: string }>> {
  const { client, projectId, signal } = request;
  const partBytes = Math.max(PART_BYTES, Math.ceil(blob.size / MAX_PARTS));
  const done: Array<{ part_number: number; etag: string }> = [];
  try {
    for (let start = 0, number = 1; start < blob.size; start += partBytes, number++) {
      const part = await client.post<{ url?: unknown }>(`/artifacts/grants/${projectId}/${grantId}/parts/${number}`, undefined, { signal });
      const target = transferTarget(part.url, request.origin);
      if (target.kind !== "presigned") throw new ApiError("server", "A part has no presigned address");
      const response = await putPresigned(target.url, blob.slice(start, Math.min(start + partBytes, blob.size)), {}, signal);
      const etag = response.headers.get("etag");
      if (!etag) throw new ApiError("server", "The store did not return an ETag for a part");
      done.push({ part_number: number, etag });
    }
  } catch (error) {
    await abort(client, projectId, grantId);
    throw error;
  }
  return done;
}

export interface GetRequest {
  client: ApiClient;
  projectId: ObjectId;
  bucket: string;
  key: string;
  /** The real working directory. */
  root: string;
  /** Relative to `root`; the last segment of the key when absent. */
  path?: string;
  overwrite: boolean;
  maxBytes: number;
  signal?: AbortSignal;
}

/** Download one object to a file under the working directory. Returns the path relative to it and the size. */
export async function getArtifact(request: GetRequest): Promise<{ path: string; sizeBytes: number }> {
  const key = checkKey(request.key);
  const bucket = checkBucket(request.bucket);
  const rel = request.path ?? posix.basename(key);
  const destination = await prepareDestination(request.root, rel, request.overwrite);
  const response = await request.client.raw(`/artifacts/objects/${request.projectId}/${encodeURIComponent(bucket)}/${encodeKey(key)}`, {
    headers: { accept: "*/*" }, signal: request.signal,
  });
  const declared = Number(response.headers.get("content-length"));
  if (Number.isFinite(declared) && declared > request.maxBytes) {
    await response.body?.cancel().catch(() => undefined);
    throw new ApiError("bad-input", `The object is ${declared} bytes; the limit is ${request.maxBytes}`);
  }
  if (!response.body) throw new ApiError("server", "The answer has no body");
  const sizeBytes = await writeStreamTo(destination, Readable.fromWeb(response.body as never), request.maxBytes, request.overwrite);
  return { path: rel, sizeBytes };
}
