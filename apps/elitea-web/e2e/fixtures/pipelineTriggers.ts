/**
 * The two UNATTENDED pipeline entry points, driven the way their callers
 * really drive them (#939 group 1, moved to the webhook routes by #4589).
 *
 * A webhook is its own resource. It is made, paused, rotated and revoked on
 * `/projects/{project}/inbound_webhooks` and
 * `/projects/{project}/application_versions/{version}/inbound_webhooks`, and a
 * sender calls the address the create answers:
 *
 *     POST /api/v2/hooks/{id}
 *
 * That route is mounted on the ROOT mux, ABOVE the Auth group. It is
 * authenticated by a credential the SENDER holds and by nothing else. A
 * fixture that posted at it through `page.request` would be testing a request
 * the real sender can never make, because `page.request` carries the
 * persona's session cookie. {@link webhookSender} therefore mints an
 * ANONYMOUS context, and every probe below goes through it.
 *
 * The old `/pipeline_triggers/...` create route now answers 409
 * `webhook_legacy_create_refused`. Only the read and the revoke of an old
 * trigger remain, and nothing here creates one.
 *
 * ## AUTHENTICATION MODES
 *
 * A `token` webhook accepts the secret in three carriers, in this order:
 * `Authorization: Bearer <secret>`, `X-Elitea-Trigger-Token: <secret>`, then
 * `?token=<secret>`. An `hmac_sha256` webhook (provider `github`) accepts none
 * of them: the sender signs the RAW body and sends the digest in the
 * `signature_header`. {@link sendSignedWebhook} signs the EXACT bytes it puts
 * on the wire.
 *
 * ## WHAT AN ACCEPTED CREDENTIAL LOOKS LIKE ON A RUNTIME-LESS STACK
 *
 * `deploy/docker-compose.e2e-standalone.yml` composes no worker, so an
 * accepted credential answers 503 with the runtime's own sentence, and a
 * refused one answers 401 with the one shared refusal. {@link
 * expectCredentialAccepted} asserts that distinction, and accepts the 202 the
 * full stack answers instead.
 */
import { createHmac } from 'node:crypto';

import { expect, request as apiRequest, type APIRequestContext, type APIResponse } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { API_BASE } from './api';

/** The header name `inbound.go::TriggerTokenHeader` reads. */
export const TRIGGER_TOKEN_HEADER = 'X-Elitea-Trigger-Token';

/** GitLab's secret-token header (`authmode.go::GitLabTokenHeader`) — a bearer carrier since legacy issue 6664. */
export const GITLAB_TOKEN_HEADER = 'X-Gitlab-Token';

/** The query parameter `inbound.go::TriggerTokenQueryParam` reads — the last-resort carrier. */
export const TRIGGER_TOKEN_QUERY_PARAM = 'token';

/**
 * The single sentence every credential refusal shares (`inbound.go::refusal`).
 * Asserting on it is how a test proves it got the REFUSAL and not some other
 * 401 the platform might grow later.
 */
export const TRIGGER_REFUSAL = 'this webhook cannot be used';

/** What a runtime-less deployment says instead — see this file's header. */
export const TRIGGER_NO_RUNTIME = 'this deployment cannot run pipelines or agents';

/** How the secret is presented. `none` sends no credential at all. */
export type WebhookCarrier = 'bearer' | 'header' | 'gitlab' | 'query' | 'none';

/** One inbound webhook, as the create, rotate and read routes answer it. */
export interface InboundTrigger {
  /** The webhook id (a uuid). Part of the address. */
  readonly id: string;
  /** The inbound path, `/api/v2/hooks/{id}` — ROOT-relative, no origin. Not a secret. */
  readonly url: string;
  /** The live credential. Present ONLY on create, rotate and regenerate. */
  readonly secret: string;
  /** `active`, `paused`, `pending_acceptance`, `suspended` or `revoked`. */
  readonly state: string;
  /** Absent until an inbound call is ADMITTED. */
  readonly lastUsedAt: string | undefined;
  /** Absent while the webhook is live. */
  readonly revokedAt: string | undefined;
  /** `token`, `hmac_sha256` or `standard_webhooks_hmac`. */
  readonly authMode: string | undefined;
  /** The header a signing webhook reads the digest from. */
  readonly signatureHeader: string | undefined;
}

interface TriggerScope {
  readonly projectId: string;
  readonly versionId: string;
}

function describe(response: APIResponse, body: string): string {
  return `${String(response.status())} ${response.statusText()} ${body.slice(0, 300)}`;
}

function triggerFrom(raw: Record<string, unknown>): InboundTrigger {
  return {
    id: typeof raw['id'] === 'string' ? raw['id'] : '',
    url: typeof raw['address'] === 'string' ? raw['address'] : '',
    secret: typeof raw['secret'] === 'string' ? raw['secret'] : '',
    state: typeof raw['state'] === 'string' ? raw['state'] : '',
    lastUsedAt: typeof raw['last_used_at'] === 'string' ? raw['last_used_at'] : undefined,
    revokedAt: typeof raw['revoked_at'] === 'string' ? raw['revoked_at'] : undefined,
    authMode: typeof raw['auth_mode'] === 'string' ? raw['auth_mode'] : undefined,
    signatureHeader: typeof raw['signature_header'] === 'string' ? raw['signature_header'] : undefined,
  };
}

function versionRoute(scope: TriggerScope): string {
  return `${API_BASE}/projects/${scope.projectId}/application_versions/${scope.versionId}/inbound_webhooks`;
}

/** What a create may name. `provider` is the sender (custom, github, gitlab). */
export interface WebhookPlan {
  readonly name?: string;
  readonly provider?: 'custom' | 'github' | 'gitlab';
  readonly authMode?: 'token' | 'hmac_sha256' | 'standard_webhooks_hmac';
  readonly signatureHeader?: string;
  readonly targetKind?: 'pipeline' | 'agent';
  /** A GitLab signing token cannot be made by the platform, so the sender's own is sent. */
  readonly secret?: string;
}

let webhookCounter = 0;

/**
 * Make a webhook on the version and return it WITH its credential. Carries the
 * run permission, because the route refuses an owner who could not run the
 * version. The name is unique per call, because a name is unique per owner.
 */
export async function createInboundTrigger(
  request: APIRequestContext,
  scope: TriggerScope,
  plan: WebhookPlan = {},
): Promise<InboundTrigger> {
  const url = versionRoute(scope);
  webhookCounter += 1;
  const data: Record<string, unknown> = {
    name: plan.name ?? `e2e-hook-${String(Date.now() % 1e9)}-${String(webhookCounter)}`,
    target_kind: plan.targetKind ?? 'pipeline',
    type: plan.provider ?? 'custom',
    ...(plan.authMode === undefined ? {} : { auth_mode: plan.authMode }),
    ...(plan.signatureHeader === undefined ? {} : { signature_header: plan.signatureHeader }),
    ...(plan.secret === undefined ? {} : { secret: plan.secret }),
  };
  const response = await request.post(url, { data });
  if (!response.ok()) {
    throw new Error(`createInboundTrigger: POST ${url} -> ${describe(response, await response.text())}`);
  }
  const trigger = triggerFrom((await response.json()) as Record<string, unknown>);
  if (trigger.id === '' || trigger.secret === '' || trigger.url === '') {
    throw new Error(`createInboundTrigger: the create answered without a usable webhook: ${JSON.stringify(trigger)}`);
  }
  return trigger;
}

/** Read one webhook back WITHOUT its credential. The read never carries one. */
export async function readInboundTrigger(
  request: APIRequestContext,
  scope: TriggerScope & { readonly id: string },
): Promise<InboundTrigger> {
  const url = `${API_BASE}/projects/${scope.projectId}/inbound_webhooks/${scope.id}`;
  const response = await request.get(url);
  if (!response.ok()) {
    throw new Error(`readInboundTrigger: GET ${url} -> ${describe(response, await response.text())}`);
  }
  return triggerFrom((await response.json()) as Record<string, unknown>);
}

/** The live webhooks of the version, as the list route answers them. */
export async function listInboundTriggers(request: APIRequestContext, scope: TriggerScope): Promise<InboundTrigger[]> {
  const url = versionRoute(scope);
  const response = await request.get(url);
  if (!response.ok()) {
    throw new Error(`listInboundTriggers: GET ${url} -> ${describe(response, await response.text())}`);
  }
  const body = (await response.json()) as { items?: unknown };
  const items = Array.isArray(body.items) ? body.items : [];
  return items.map((item) => triggerFrom(item as Record<string, unknown>));
}

/** Revoke one webhook. Best effort — a cleanup step must not fail the test it is cleaning up after. */
export async function revokeInboundTrigger(
  request: APIRequestContext,
  scope: TriggerScope & { readonly id: string },
): Promise<void> {
  await request.delete(`${API_BASE}/projects/${scope.projectId}/inbound_webhooks/${scope.id}`);
}

/** Revoke every live webhook of a version. For an afterEach that does not hold the ids. */
export async function revokeAllInboundTriggers(request: APIRequestContext, scope: TriggerScope): Promise<void> {
  const url = versionRoute(scope);
  const response = await request.get(url);
  if (!response.ok()) return;
  const body = (await response.json()) as { items?: Array<{ id?: unknown }> };
  for (const item of body.items ?? []) {
    if (typeof item.id === 'string') {
      await request.delete(`${API_BASE}/projects/${scope.projectId}/inbound_webhooks/${item.id}`);
    }
  }
}

/** Options for {@link savePipelineSchedule}. */
export interface SchedulePlan {
  /** Five cron fields. `@daily` and friends are refused by the write path. */
  readonly cron: string;
  /**
   * Whether the schedule may fire. DEFAULTS TO FALSE SERVER-SIDE when the key
   * is omitted (`schedules.go::SaveSchedule`), so a fixture that left it out
   * would save a schedule that can never fire and a test waiting on it would
   * time out with nothing to say why.
   */
  readonly active?: boolean;
  /** The text placed in front of the pipeline. Bounded at 4096 bytes. */
  readonly input?: string;
  /** An IANA time zone the cron runs in (issue 3782). Absent keeps the stored zone; none stored is UTC. */
  readonly timezone?: string;
}

/**
 * Save the pipeline version's cron schedule. The CALLER becomes its author,
 * and the author's project permission is re-resolved at every fire — so the
 * persona that saves it is the identity a scheduled run executes as.
 *
 * ## THIS IS THE "FIRE NOW" CAPABILITY, AND IT NEEDS NO PRODUCT CHANGE
 *
 * A test does not have to wait for a cron expression to come round.
 * `schedulerun.go::timeToRun` opens with
 *
 *     if schedule.LastRun == nil { return true }
 *
 * so a schedule that has NEVER run is due on the very next tick whatever its
 * expression says, and the tick itself is registered at `* * * * *`
 * (`job.go::ScheduleJobCadence`). An `active: true` schedule therefore fires
 * within ONE tick — at most ~60 s — of being saved, deterministically and
 * without an e2e-only endpoint, an env-gated clock, or a one-minute cron
 * expression whose minute boundary the test would have to race.
 *
 * The tick is only registered where a runtime is composed
 * (`cmd/elitea-main/main.go`, inside the `publicRoutes.AgentStart != nil`
 * block), so this fires on the chat-stream stack and never on the journeys
 * stack — which is why the schedule FIRE cases live in the streaming lane.
 */
export async function savePipelineSchedule(
  request: APIRequestContext,
  scope: TriggerScope,
  plan: SchedulePlan,
): Promise<Record<string, unknown>> {
  const url = `${API_BASE}/pipeline_schedules/prompt_lib/${scope.projectId}/${scope.versionId}`;
  const response = await request.put(url, {
    data: {
      cron: plan.cron,
      active: plan.active ?? true,
      ...(plan.input === undefined ? {} : { input: plan.input }),
      ...(plan.timezone === undefined ? {} : { timezone: plan.timezone }),
    },
  });
  if (!response.ok()) {
    throw new Error(`savePipelineSchedule: PUT ${url} -> ${describe(response, await response.text())}`);
  }
  return (await response.json()) as Record<string, unknown>;
}

/** Read the schedule back — `last_run`/`last_result` are how a fire is observed. */
export async function readPipelineSchedule(
  request: APIRequestContext,
  scope: TriggerScope,
): Promise<Record<string, unknown>> {
  const url = `${API_BASE}/pipeline_schedules/prompt_lib/${scope.projectId}/${scope.versionId}`;
  const response = await request.get(url);
  if (!response.ok()) {
    throw new Error(`readPipelineSchedule: GET ${url} -> ${describe(response, await response.text())}`);
  }
  return (await response.json()) as Record<string, unknown>;
}

/** Delete the schedule. Best effort, for the same reason as {@link revokeInboundTrigger}. */
export async function deletePipelineSchedule(request: APIRequestContext, scope: TriggerScope): Promise<void> {
  await request.delete(`${API_BASE}/pipeline_schedules/prompt_lib/${scope.projectId}/${scope.versionId}`);
}

/**
 * An ANONYMOUS request context — no persona, no cookie, no storage state.
 *
 * This is the capability the webhook cases were deferred for: it is the only
 * way to send what a third-party webhook sender actually sends. Dispose it in
 * `finally`.
 */
export async function webhookSender(): Promise<APIRequestContext> {
  return apiRequest.newContext({ baseURL: BASE_URL });
}

export interface WebhookProbe {
  /** Defaults to `bearer`. */
  readonly carrier?: WebhookCarrier;
  /** The credential to present. Ignored when `carrier` is `none`. */
  readonly secret?: string;
  /** The raw request body. Defaults to no body at all, which the route treats as an empty input. */
  readonly body?: string;
  /** Defaults to `POST` — the only method the route registers. */
  readonly method?: 'POST' | 'GET' | 'PUT' | 'DELETE' | 'PATCH';
}

/**
 * Send one request at the trigger's inbound URL, exactly as a webhook sender
 * would: an anonymous context, a raw body, and the credential in one of the
 * three carriers the handler reads.
 */
export async function sendWebhook(
  sender: APIRequestContext,
  trigger: Pick<InboundTrigger, 'url'>,
  probe: WebhookProbe = {},
): Promise<APIResponse> {
  const carrier = probe.carrier ?? 'bearer';
  const secret = probe.secret ?? '';
  const headers: Record<string, string> = { 'content-type': 'application/json' };
  if (carrier === 'bearer') headers['Authorization'] = `Bearer ${secret}`;
  if (carrier === 'header') headers[TRIGGER_TOKEN_HEADER] = secret;
  if (carrier === 'gitlab') headers[GITLAB_TOKEN_HEADER] = secret;
  const url =
    carrier === 'query'
      ? `${BASE_URL}${trigger.url}?${TRIGGER_TOKEN_QUERY_PARAM}=${encodeURIComponent(secret)}`
      : `${BASE_URL}${trigger.url}`;
  const options = { headers, ...(probe.body === undefined ? {} : { data: probe.body }) };
  switch (probe.method ?? 'POST') {
    case 'GET':
      return sender.get(url, options);
    case 'PUT':
      return sender.put(url, options);
    case 'DELETE':
      return sender.delete(url, options);
    case 'PATCH':
      return sender.patch(url, options);
    default:
      return sender.post(url, options);
  }
}

/** The header the GitHub preset signs into (`authmode.go::GitHubSignatureHeader`). */
export const GITHUB_SIGNATURE_HEADER = 'X-Hub-Signature-256';

/** Options for {@link sendSignedWebhook}. */
export interface SignedWebhookProbe {
  /** The secret the trigger was minted with — the HMAC key. */
  readonly secret: string;
  /** The raw body. Signed and sent VERBATIM; nothing re-serialises it. */
  readonly body: string;
  /** Defaults to the GitHub header. */
  readonly header?: string;
  /**
   * Send this instead of the computed digest. For the tampered-signature case;
   * leave it out to send a correct one.
   */
  readonly signature?: string;
}

/**
 * Send one request the way a GitHub repository webhook sends it: no
 * `Authorization` header at all, the raw body, and
 * `X-Hub-Signature-256: sha256=<hex>` over exactly those bytes.
 *
 * The digest is computed HERE rather than asked of the server, which is the
 * whole point: a signature the server produced would prove nothing about
 * whether it verifies one.
 */
export async function sendSignedWebhook(
  sender: APIRequestContext,
  trigger: Pick<InboundTrigger, 'url'>,
  probe: SignedWebhookProbe,
): Promise<APIResponse> {
  const digest = probe.signature ?? `sha256=${createHmac('sha256', probe.secret).update(probe.body).digest('hex')}`;
  return sender.post(`${BASE_URL}${trigger.url}`, {
    headers: { 'content-type': 'application/json', [probe.header ?? GITHUB_SIGNATURE_HEADER]: digest },
    data: probe.body,
  });
}

/**
 * Send one request the way a GitLab webhook with a SIGNING TOKEN sends it: the
 * Standard Webhooks headers, with `webhook-signature: v1,<base64>` over
 * `webhook-id.webhook-timestamp.body`, keyed by the base64 key behind the
 * secret's `whsec_` prefix. Computed HERE, for the reason `sendSignedWebhook`
 * states. `signedAt` defaults to now; pass an old time for the replay case.
 */
export async function sendStandardWebhook(
  sender: APIRequestContext,
  trigger: Pick<InboundTrigger, 'url'>,
  probe: { readonly secret: string; readonly body: string; readonly signedAt?: Date },
): Promise<APIResponse> {
  const id = `msg_${String(Date.now())}_${String(Math.floor(Math.random() * 1e6))}`;
  const timestamp = String(Math.floor((probe.signedAt ?? new Date()).getTime() / 1000));
  const key = Buffer.from(probe.secret.replace(/^whsec_/, ''), 'base64');
  const signature = createHmac('sha256', key).update(`${id}.${timestamp}.${probe.body}`).digest('base64');
  return sender.post(`${BASE_URL}${trigger.url}`, {
    headers: {
      'content-type': 'application/json',
      'webhook-id': id,
      'webhook-timestamp': timestamp,
      'webhook-signature': `v1,${signature}`,
    },
    data: probe.body,
  });
}

/**
 * Assert that a request was REFUSED for its credential: the one status and the
 * one sentence every credential failure shares.
 *
 * Reading the body matters. A 401 from the surrounding auth middleware — the
 * failure mode if this route were ever mounted INSIDE the Auth group — is also
 * a 401, and would pass a status-only check while proving the opposite of what
 * the case asks.
 */
export async function expectCredentialRefused(response: APIResponse, what: string): Promise<void> {
  const body = await response.text();
  expect(response.status(), `${what}: expected 401 for a bad credential, got ${describe(response, body)}`).toBe(401);
  expect(body, `${what}: the refusal must be the shared one, not a reason that identifies the cause`).toContain(
    TRIGGER_REFUSAL,
  );
}

/**
 * Assert that a request's credential was ACCEPTED — the run was admitted (202
 * on a stack with a runtime) or refused for the RUNTIME (503 with its own
 * sentence, on the journeys stack, which composes no worker).
 *
 * The two are the same statement about authentication and different statements
 * about the deployment, which is why one helper covers both lanes.
 */
export async function expectCredentialAccepted(response: APIResponse, what: string): Promise<void> {
  const body = await response.text();
  expect(
    [202, 503],
    `${what}: an accepted credential answers 202 (admitted) or 503 (no runtime), got ${describe(response, body)}`,
  ).toContain(response.status());
  if (response.status() === 503) {
    expect(body, `${what}: a 503 here must be the runtime's absence, not a credential refusal`).toContain(
      TRIGGER_NO_RUNTIME,
    );
  }
  expect(body, `${what}: an accepted credential must never carry the credential refusal`).not.toContain(
    TRIGGER_REFUSAL,
  );
}

/**
 * The conversations a trigger run would appear as, by name.
 *
 * A run started by either entry point creates one conversation named
 * `"<Origin>: <pipeline name>"` (`run.go::runConversationName`, origins
 * `Webhook` and `Schedule`), and the pipeline's run history is exactly the
 * list of conversations that used it. A uniquely named pipeline therefore
 * makes this count exact without a scratch project, even with four workers on
 * the shared project.
 */
export async function countTriggerRunConversations(
  request: APIRequestContext,
  projectId: string,
  pipelineName: string,
): Promise<number> {
  const url = `${API_BASE}/elitea_core/conversations/prompt_lib/${projectId}?limit=100`;
  const response = await request.get(url);
  if (!response.ok()) {
    throw new Error(`countTriggerRunConversations: GET ${url} -> ${describe(response, await response.text())}`);
  }
  const body = (await response.json()) as { rows?: unknown; items?: unknown };
  const rows = Array.isArray(body.rows) ? body.rows : Array.isArray(body.items) ? body.items : [];
  return rows.filter((row) => {
    const name = (row as { name?: unknown }).name;
    return typeof name === 'string' && (name === `Webhook: ${pipelineName}` || name === `Schedule: ${pipelineName}`);
  }).length;
}
