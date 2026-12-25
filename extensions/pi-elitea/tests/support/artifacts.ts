/**
 * The artifact routes of Main, as the handler answers them
 * (services/elitea-main/internal/api/v2/artifacts/{grants,multipart,objects}.go).
 * What a client could get wrong is checked here the way the server checks it:
 *   - the stored key of a grant is the grant id; `display_name` is ignored;
 *   - the grant URL is an absolute presigned address (a request that carries a
 *     bearer is refused, as a store refuses a signed request with another
 *     credential) or the server's own upload path (which needs the bearer and
 *     takes the grant id as the multipart file name);
 *   - a commit checks size, media type and digest, and a grant commits once;
 *   - an object key is checked for traversal before the bucket is looked at.
 */
import { createHash, randomUUID } from "node:crypto";
import type { ServerResponse } from "node:http";
import { TOKEN, type FakeElitea } from "./elitea.ts";
import { json, type StubRequest } from "./stub.ts";

export interface StoredObject {
  bytes: Buffer;
  contentType: string;
}
interface Grant {
  id: string;
  bucket: string;
  contentType: string;
  maxBytes: number;
  digest: string | null;
  consumed: boolean;
  uploadId?: string;
  parts: Map<number, { bytes: Buffer; etag: string }>;
}

export interface FakeArtifacts {
  /** The buckets of the project; a missing one answers 404. */
  buckets: Set<string>;
  objects: Map<string, StoredObject>;
  grants: Map<string, Grant>;
  /** How grants are served: a presigned address, or the server's own upload path. */
  mode: "presign" | "facade";
  /** A PUT grant above this many bytes starts a native multipart upload (the server's is 64 MiB). */
  multipartAbove: number;
  /** Every request that reached the store address, with whether it carried a credential. */
  storeRequests: Array<{ method: string; path: string; hadAuthorization: boolean }>;
  aborted: string[];
}

const err = (res: ServerResponse, status: number, code: string, message: string) => json(res, status, { error: code, message });
const key = (bucket: string, k: string) => `${bucket}/${k}`;
const SIG = "X-Amz-Signature=secret-signature-value";

export function mountArtifacts(elitea: FakeElitea, project: string, options: Partial<Pick<FakeArtifacts, "mode" | "multipartAbove">> = {}): FakeArtifacts {
  const fake: FakeArtifacts = {
    buckets: new Set(["reports"]), objects: new Map(), grants: new Map(), mode: options.mode ?? "presign", multipartAbove: options.multipartAbove ?? 64 * 1024 * 1024,
    storeRequests: [], aborted: [],
  };

  elitea.intercept = async (req: StubRequest, res: ServerResponse) => {
    const url = new URL(req.url, "http://x");
    const path = url.pathname;
    // The store: no credential of ours is accepted here.
    const store = /^\/store\/(put|part)\/([0-9a-f-]+)(?:\/(\d+))?$/.exec(path);
    if (store) {
      fake.storeRequests.push({ method: req.method, path, hadAuthorization: req.headers.authorization !== undefined });
      if (req.headers.authorization !== undefined || url.search.slice(1) !== SIG) return err(res, 403, "SignatureDoesNotMatch", "refused"), true;
      const grant = fake.grants.get(store[2] as string);
      if (!grant) return err(res, 404, "NoSuchUpload", "no grant"), true;
      if (store[1] === "put") {
        fake.objects.set(key(grant.bucket, `${grant.id}.upload`), { bytes: req.raw, contentType: String(req.headers["content-type"] ?? "") });
        res.writeHead(200).end();
      } else {
        const etag = `"${createHash("md5").update(req.raw).digest("hex")}"`;
        grant.parts.set(Number(store[3]), { bytes: req.raw, etag });
        res.writeHead(200, { etag }).end();
      }
      return true;
    }
    const m = /^\/api\/v2\/artifacts\/(grants|objects)\/([0-9a-f-]{36})\/(.+)$/.exec(path);
    if (!m) return false;
    if (req.headers.authorization !== `Bearer ${TOKEN}`) return err(res, 401, "Unauthorized", "missing credential"), true;
    if (m[2] !== project) return err(res, 403, "AccessDenied", "other project"), true;
    const rest = decodeURIComponent(m[3] as string);

    if (m[1] === "grants") {
      const action = /^([0-9a-f-]{36})(:commit|:completeMultipart|:abortMultipart|\/parts\/(\d+))$/.exec(rest);
      if (req.method !== "POST") return err(res, 405, "MethodNotAllowed", "POST only"), true;
      if (!action) return createGrant(fake, req, res, rest, elitea.origin), true;
      const grant = fake.grants.get(action[1] as string);
      if (!grant) return err(res, 404, "NotFound", "grant not found"), true;
      if (action[2] === ":abortMultipart") {
        if (!grant.uploadId) return err(res, 400, "InvalidArgument", "not a multipart grant"), true;
        fake.aborted.push(grant.id);
        res.writeHead(204).end();
        return true;
      }
      if (action[2]?.startsWith("/parts/")) {
        const n = Number(action[3]);
        if (!grant.uploadId || n < 1 || n > 10_000) return err(res, 400, "InvalidArgument", "bad part"), true;
        return json(res, 200, { part_number: n, url: `${elitea.origin}/store/part/${grant.id}/${n}?${SIG}`, expires_at: "2026-12-22T00:15:00Z" }), true;
      }
      if (grant.consumed) return err(res, 409, "AlreadyExists", "grant has already been committed"), true;
      let bytes: Buffer;
      let contentType = grant.contentType;
      if (action[2] === ":completeMultipart") {
        const body = JSON.parse(req.body) as { parts?: Array<{ part_number: number; etag: string }> };
        if (!grant.uploadId || !Array.isArray(body.parts) || body.parts.length === 0) return err(res, 400, "InvalidArgument", "parts required"), true;
        const ordered = body.parts.map((p) => grant.parts.get(p.part_number));
        if (ordered.some((p, i) => !p || p.etag !== body.parts?.[i]?.etag)) return err(res, 400, "InvalidArgument", "etag mismatch"), true;
        bytes = Buffer.concat(ordered.map((p) => p?.bytes as Buffer));
      } else if (fake.mode === "presign") {
        const staged = fake.objects.get(key(grant.bucket, `${grant.id}.upload`));
        if (!staged) return err(res, 404, "NotFound", "object not found"), true;
        bytes = staged.bytes;
        contentType = staged.contentType;
      } else {
        const stored = fake.objects.get(key(grant.bucket, grant.id));
        if (!stored) return err(res, 404, "NotFound", "object not found"), true;
        bytes = stored.bytes;
        contentType = stored.contentType;
      }
      // grants.go finalizeGrantCommit: size, then media type, then digest. A refusal deletes the upload.
      const refuse = (status: number, code: string, message: string) => { fake.objects.delete(key(grant.bucket, grant.id)); return err(res, status, code, message), true; };
      if (bytes.length > grant.maxBytes) return refuse(413, "TooLarge", "uploaded object exceeds the grant's max_bytes");
      if (action[2] === ":commit" && contentType !== grant.contentType) return refuse(409, "MediaTypeMismatch", "uploaded object's media type does not match the grant");
      if (grant.digest && createHash("sha256").update(bytes).digest("hex") !== grant.digest) return refuse(409, "DigestMismatch", "uploaded object's digest does not match the grant");
      grant.consumed = true;
      fake.objects.set(key(grant.bucket, grant.id), { bytes, contentType: grant.contentType });
      return json(res, 200, { key: grant.id, size_bytes: bytes.length, media_type: grant.contentType, etag: createHash("md5").update(bytes).digest("hex"), created_at: "2026-12-22T00:00:00Z", updated_at: "2026-12-22T00:00:00Z" }), true;
    }

    // objects/{project}/{bucket}[/{key}]
    const [bucket, ...keyParts] = rest.split("/");
    const objectKey = keyParts.join("/");
    if (req.method === "POST" && keyParts.length === 0) return upload(fake, req, res, bucket as string), true;
    if (req.method === "GET" && keyParts.length > 0) {
      // objects.go DownloadObject: a bad key is 400 before the bucket is looked at.
      if (objectKey.startsWith("/") || objectKey.split("/").some((s) => s === "" || s === "." || s === "..")) return err(res, 400, "InvalidKey", "invalid key"), true;
      if (!fake.buckets.has(bucket as string)) return err(res, 404, "NotFound", "bucket not found"), true;
      const found = fake.objects.get(key(bucket as string, objectKey));
      if (!found) return err(res, 404, "NotFound", "object not found"), true;
      res.writeHead(200, { "content-type": "application/octet-stream", "content-length": String(found.bytes.length) }).end(found.bytes);
      return true;
    }
    return false;
  };
  return fake;
}

function createGrant(fake: FakeArtifacts, req: StubRequest, res: ServerResponse, bucket: string, origin: string): void {
  if (!fake.buckets.has(bucket)) return err(res, 404, "NotFound", "bucket not found");
  let body: Record<string, unknown>;
  try { body = JSON.parse(req.body) as Record<string, unknown>; } catch { return err(res, 400, "InvalidArgument", "invalid request body"); }
  if (body.method !== "PUT") return err(res, 400, "InvalidArgument", "method must be PUT");
  if (typeof body.content_type !== "string" || body.content_type === "") return err(res, 400, "InvalidArgument", "content_type is required");
  if (typeof body.max_bytes !== "number" || body.max_bytes <= 0) return err(res, 400, "InvalidArgument", "max_bytes must be positive");
  let digest: string | null = null;
  if ((body.digest_alg === undefined) !== (body.digest === undefined)) return err(res, 400, "InvalidArgument", "digest_alg and digest must both be supplied, or neither");
  if (body.digest !== undefined) {
    if (String(body.digest_alg).toLowerCase() !== "sha256") return err(res, 400, "InvalidArgument", 'digest_alg must be "sha256"');
    if (!/^[0-9a-f]{64}$/.test(String(body.digest))) return err(res, 400, "InvalidArgument", "digest must be 32 bytes of hex");
    digest = String(body.digest);
  }
  const grant: Grant = { id: randomUUID(), bucket, contentType: body.content_type, maxBytes: body.max_bytes, digest, consumed: false, parts: new Map() };
  fake.grants.set(grant.id, grant);
  const out: Record<string, unknown> = { grant_id: grant.id, method: "PUT", expires_at: "2026-12-22T00:15:00Z", content_type: grant.contentType, max_bytes: grant.maxBytes };
  if (grant.maxBytes > fake.multipartAbove) {
    grant.uploadId = `upload-${grant.id}`;
    out.upload_id = grant.uploadId;
  } else {
    out.url = fake.mode === "presign" ? `${origin}/store/put/${grant.id}?${SIG}` : `/api/v2/artifacts/objects/${new URL(req.url, "http://x").pathname.split("/")[5]}/${bucket}`;
  }
  json(res, 200, out);
}

/** objects.go UploadObject: the key is the multipart file name; the media type is the part's. */
function upload(fake: FakeArtifacts, req: StubRequest, res: ServerResponse, bucket: string): void {
  if (!fake.buckets.has(bucket)) return err(res, 404, "NotFound", "bucket not found");
  const text = req.raw.toString("latin1");
  const head = /Content-Disposition: form-data; name="file"; filename="([^"]*)"\r\nContent-Type: ([^\r]*)\r\n\r\n/i.exec(text);
  if (!head) return err(res, 400, "InvalidArgument", "file field is required");
  const start = (head.index ?? 0) + head[0].length;
  const end = text.lastIndexOf("\r\n--");
  const filename = head[1] as string;
  if (filename.split("/").some((s) => s === ".." || s === "")) return err(res, 400, "InvalidKey", "invalid key");
  const k = key(bucket, filename);
  if (fake.objects.has(k)) return err(res, 409, "AlreadyExists", "key already exists; pass overwrite=true to replace it");
  fake.objects.set(k, { bytes: req.raw.subarray(start, end), contentType: head[2] as string });
  json(res, 201, { key: filename, size_bytes: end - start, media_type: head[2], etag: "x", created_at: "2026-12-22T00:00:00Z", updated_at: "2026-12-22T00:00:00Z" });
}
