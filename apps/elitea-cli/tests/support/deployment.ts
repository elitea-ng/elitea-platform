/**
 * A stand-in for a deployment that serves the native sign-in as the contract
 * writes it (services/elitea-main/api/openapi/v2.yaml: `/.well-known/elitea-client`,
 * `/auth/native/authorize`, `/auth/native/token`, `/auth/native/revoke`), on top
 * of the fake of the API and the run event stream that the Pi extension's tests
 * use (extensions/pi-elitea/tests/support/elitea.ts), whose frames come from the
 * real workers. An earlier client passed its tests against a made-up fake and
 * could not sign in to a real deployment, so this one enforces what the server
 * enforces:
 *
 *  - the authorize request must have every parameter the server requires, a
 *    43-character S256 challenge, a state, a device name of at most 64 bytes and
 *    a platform from the list; the redirect goes to the loopback address with
 *    `code`, `state` and `iss`;
 *  - a code is single use, bound to the redirect address and to the PKCE verifier;
 *  - a refresh token is single use. `redelivery: false` is the strict reading
 *    (a second presentation ends the device's whole session, `device_revoked`);
 *  - an Authorization header on the token endpoint is refused;
 *  - every API call needs the access token of a live session, and a revoked
 *    session is refused with the nested envelope the server writes.
 */
import { createHash, randomBytes } from "node:crypto";
import type { ServerResponse } from "node:http";
import { startElitea, TOKEN, type FakeElitea, type Run } from "../../../../extensions/pi-elitea/tests/support/elitea.ts";
import { json, type StubRequest } from "./stub.ts";

export const CLIENT = "elitea-cli";
const PLATFORMS = ["ios", "android", "macos", "windows", "linux", "other"];

interface Family {
  id: string;
  revoked: boolean;
  /** The one refresh token that is good. */
  refresh: string;
  /** The one before it, for the re-delivery window. */
  previous?: { token: string; reply: Record<string, unknown> };
  access: Set<string>;
}

export interface Deployment extends FakeElitea {
  /** Registered clients; `false` makes the discovery document say that no native client is registered. */
  nativeAuth: boolean;
  /** The discovery document points the token and revocation endpoints at another address. */
  foreignEndpoints: boolean;
  /** Which client ids the server knows. */
  registered: Set<string>;
  families: Map<string, Family>;
  /** How many refresh grants were accepted, and how many were refused as reuse. */
  refreshes: number;
  reuses: number;
  /** Seconds an access token lives. */
  accessTtl: number;
  /** The most recent authorize requests, as the server parsed them. */
  authorizations: Array<Record<string, string>>;
  /** Revoke calls: the token presented. */
  revoked: string[];
  /** Answer 503 on the token endpoint while true. */
  tokenOutage: boolean;
  /** Answer the revoke endpoint with 503 while true. */
  revokeOutage: boolean;
  /** Personal access tokens the deployment accepts (the `ELITEA_API_KEY` of a pipeline). Every other bearer value is refused with a 401. */
  apiKeys: Set<string>;
  /** The bearer value of every API call, as the client sent it. */
  bearers: string[];
  /** Answer every API call with a redirect to this address. */
  redirectApiTo?: string;
  /** Take an access token to the expired state, as the passing of time does. */
  expireAccess(): void;
  /** What the browser does at the end of the authorize page: the redirect target. */
  authorize(url: string): Promise<{ location: string } | { status: number; body: string }>;
}

const b64 = (n: number) => randomBytes(n).toString("base64url");
const form = (req: StubRequest) => new URLSearchParams(req.body);

export interface Options {
  /** The strict reading of rotation: no re-delivery of the previous pair. */
  redelivery?: boolean;
  nativeAuth?: boolean;
  accessTtl?: number;
  run?: Run;
  /** Delay (ms) of every refresh answer: lets two processes meet at the lock. */
  refreshDelayMs?: number;
}

export async function startDeployment(options: Options = {}): Promise<Deployment> {
  const codes = new Map<string, { challenge: string; redirectUri: string; used: boolean }>();
  const byAccess = new Map<string, Family>();
  const d = (await startElitea(options.run)) as Deployment;
  Object.assign(d, {
    nativeAuth: options.nativeAuth ?? true,
    foreignEndpoints: false,
    registered: new Set([CLIENT]),
    families: new Map<string, Family>(),
    refreshes: 0,
    reuses: 0,
    accessTtl: options.accessTtl ?? 900,
    authorizations: [] as Array<Record<string, string>>,
    revoked: [] as string[],
    tokenOutage: false,
    revokeOutage: false,
    apiKeys: new Set<string>(),
    bearers: [] as string[],
  });
  const expired = new Set<string>();
  d.expireAccess = () => { for (const t of byAccess.keys()) expired.add(t); };

  const issue = (family: Family) => {
    const access = `elnat_${b64(24)}`;
    const refresh = `elnrt_${b64(24)}`;
    family.refresh = refresh;
    family.access.add(access);
    byAccess.set(access, family);
    return {
      access_token: access, token_type: "Bearer", expires_in: d.accessTtl, refresh_token: refresh,
      refresh_token_expires_in: 30 * 86_400, device_id: family.id,
      client_policy: { require_device_lock: false, idle_lock_seconds: 0, allow_screenshots: true, offline_retention_days: 0, offline_max_mb: 0, offline_attachments: false, min_client_version: "", allow_share_out: true },
    };
  };

  const oauth = (res: ServerResponse, status: number, error: string, description?: string) =>
    json(res, status, description ? { error, error_description: description } : { error });

  d.authorize = async (url) => {
    const u = new URL(url);
    const q = Object.fromEntries(u.searchParams) as Record<string, string>;
    const page = (body: string) => ({ status: 400, body });
    if (u.pathname !== "/api/v2/auth/native/authorize") return { status: 404, body: "not found" };
    if (!d.registered.has(q.client_id)) return page("unknown client");
    // internal/api/nativeauth/authorize.go: loopback redirects take any port, nothing else is accepted.
    let redirect: URL;
    try { redirect = new URL(q.redirect_uri); } catch { return page("bad redirect_uri"); }
    if (redirect.protocol !== "http:" || redirect.hostname !== "127.0.0.1" || redirect.pathname !== "/oauth/callback") return page("unregistered redirect_uri");
    if (!q.state || q.state.length > 512 || !/^[\x20-\x7e]+$/.test(q.state)) return page("bad state");
    if (q.response_type !== "code") return page("unsupported response_type");
    if (q.code_challenge_method !== "S256" || !/^[A-Za-z0-9_-]{43}$/.test(q.code_challenge ?? "")) return page("bad challenge");
    if (!q.device_name || Buffer.byteLength(q.device_name) > 64) return page("bad device_name");
    if (!PLATFORMS.includes(q.platform)) return page("bad platform");
    if (q.client_version !== undefined && !/^[A-Za-z0-9.+-]{1,32}$/.test(q.client_version)) return page("bad client_version");
    if (q.resource !== undefined) return page("invalid_target");
    d.authorizations.push(q);
    const code = b64(18);
    codes.set(code, { challenge: q.code_challenge, redirectUri: q.redirect_uri, used: false });
    redirect.search = new URLSearchParams({ code, state: q.state, iss: d.origin }).toString();
    return { location: redirect.toString() };
  };

  d.intercept = async (req, res) => {
    const path = new URL(req.url, "http://x").pathname;
    if (path === "/.well-known/elitea-client") {
      json(res, 200, {
        server_version: "1.70", client_contract: "1.2", deployment_kind: "self_hosted", display_name: "Elitea", brand_pack_url: `${d.origin}/api/v2/branding/pack.json`,
        native_auth: d.nativeAuth
          ? { issuer: d.origin, authorization_endpoint: `${d.origin}/api/v2/auth/native/authorize`, token_endpoint: `${d.foreignEndpoints ? "https://elsewhere.example.test" : d.origin}/api/v2/auth/native/token`, revocation_endpoint: `${d.foreignEndpoints ? "https://elsewhere.example.test" : d.origin}/api/v2/auth/native/revoke`, code_challenge_methods_supported: ["S256"] }
          : null,
        client_policy: {}, min_client_version: {}, attachments: {},
      });
      return true;
    }
    if (path === "/api/v2/auth/native/token") {
      if (req.method !== "POST") { json(res, 405, {}); return true; }
      if (d.tokenOutage) { json(res, 503, { error: "temporarily_unavailable" }, { "retry-after": "2" }); return true; }
      if (req.headers.authorization) { oauth(res, 400, "invalid_request", "authorization header refused"); return true; }
      if (!req.headers["x-client-version"]) { oauth(res, 400, "invalid_request", "missing X-Client-Version"); return true; }
      const f = form(req);
      if (!d.nativeAuth) { json(res, 404, { error: "not_found" }); return true; }
      if (!d.registered.has(f.get("client_id") ?? "")) { oauth(res, 401, "invalid_client"); return true; }
      if (f.get("grant_type") === "authorization_code") {
        const code = codes.get(f.get("code") ?? "");
        if (!code || code.used || code.redirectUri !== f.get("redirect_uri")) { oauth(res, 400, "invalid_grant"); return true; }
        code.used = true;
        if (createHash("sha256").update(f.get("code_verifier") ?? "").digest("base64url") !== code.challenge) { oauth(res, 400, "invalid_grant", "PKCE verification failed"); return true; }
        const family: Family = { id: `dev-${d.families.size + 1}`, revoked: false, refresh: "", access: new Set() };
        d.families.set(family.id, family);
        json(res, 200, issue(family), { "cache-control": "no-store" });
        return true;
      }
      if (f.get("grant_type") === "refresh_token") {
        if (options.refreshDelayMs) await new Promise((resolve) => setTimeout(resolve, options.refreshDelayMs));
        const presented = f.get("refresh_token") ?? "";
        const family = [...d.families.values()].find((x) => x.refresh === presented || x.previous?.token === presented);
        if (!family) { oauth(res, 400, "invalid_grant"); return true; }
        if (family.revoked) { json(res, 401, { error: "device_revoked" }); return true; }
        if (family.refresh !== presented) {
          if ((options.redelivery ?? true) && family.previous?.token === presented) { json(res, 200, family.previous.reply); return true; }
          // Reuse is read as theft: the whole device session ends.
          d.reuses++;
          family.revoked = true;
          json(res, 401, { error: "device_revoked" });
          return true;
        }
        d.refreshes++;
        const reply = issue(family);
        family.previous = { token: presented, reply };
        json(res, 200, reply, { "cache-control": "no-store" });
        return true;
      }
      oauth(res, 400, "unsupported_grant_type");
      return true;
    }
    if (path === "/api/v2/auth/native/revoke") {
      if (d.revokeOutage) { json(res, 503, { error: "temporarily_unavailable" }); return true; }
      const f = form(req);
      const presented = f.get("token") ?? "";
      d.revoked.push(presented);
      const family = [...d.families.values()].find((x) => x.refresh === presented || x.previous?.token === presented);
      if (family) family.revoked = true;
      res.writeHead(200).end();
      return true;
    }
    if (d.redirectApiTo && path.startsWith("/api/v2/")) {
      res.writeHead(302, { location: `${d.redirectApiTo}${path}` }).end();
      return true;
    }
    // A personal access token acts as the fixed contract token, in every project its user may use.
    const presented = (req.headers.authorization ?? "").replace(/^Bearer /, "");
    if (path.startsWith("/api/v2/")) d.bearers.push(presented);
    if (d.apiKeys.has(presented)) req.headers.authorization = `Bearer ${TOKEN}`;
    // Every other call needs a live session's access token; the default handlers then see the fixed contract token.
    const header = req.headers.authorization ?? "";
    const token = header.startsWith("Bearer ") ? header.slice(7) : "";
    const family = byAccess.get(token);
    if (family) {
      if (family.revoked || expired.has(token)) {
        json(res, 401, { error: { message: "token not accepted", type: "authentication_error", code: family.revoked ? "device_revoked" : "token_expired" } }, family.revoked ? { "www-authenticate": 'Bearer error="invalid_token", error_description="device_revoked"' } : {});
        return true;
      }
      req.headers.authorization = `Bearer ${TOKEN}`;
    }
    return false;
  };
  return d;
}

/** What a browser does with an authorize address: take the redirect, and follow it to the loopback callback. */
export async function browserFollows(deployment: Deployment, url: string): Promise<{ status: number; callback?: string }> {
  const result = await deployment.authorize(url);
  if ("status" in result) return { status: result.status };
  const reply = await fetch(result.location);
  await reply.body?.cancel();
  return { status: reply.status, callback: result.location };
}
