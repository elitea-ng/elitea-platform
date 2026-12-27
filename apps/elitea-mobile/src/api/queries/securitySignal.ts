import { useQuery } from '@tanstack/react-query';
import { z } from 'zod';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { isApiError } from '@/api/errors';
import type { SignalLink } from '@/linking/securitySignalLink';
import { type ObjectId, projectOrPlatformIdSchema, shortId } from '@/api/ids';

/**
 * One security signal, read-only (ADR-0058 E5.16, client contract 1.87;
 * since 2.1 `getClientSecuritySignal`, `getProjectSecuritySignal`). The screen behind a
 * security notification's deep link shows what the signal is about and
 * nothing else: no content exists (signals are content-free), and editing,
 * triage, rules and sinks stay in the web admin console. This module has
 * reads only.
 */

export const SECURITY_SIGNAL_CONTRACT = { major: 1, minor: 87 } as const;

/** Every string of the signal screen (the app has no translation library: source strings). */
export const SECURITY_SIGNAL_COPY = {
  title: 'Security signal',
  notAvailableTitle: 'This signal is not available',
  notAvailable: 'It no longer exists, or your role does not let you read it here.',
  offline: 'Security signals need a connection to your workspace.',
  unsupported: "This workspace doesn't show security signals in the app yet.",
  failed: "Couldn't load this signal. Go back and open it again.",
  platform: 'Platform',
  project: (id: ObjectId) => `Project ${shortId(id)}`,
  sectionSignal: 'Signal',
  sectionActor: 'Who and where from',
  type: 'Type',
  severity: 'Severity',
  confidence: 'Confidence',
  category: 'Category',
  time: 'Time',
  scope: 'Project',
  noConfidence: 'Not rated',
  roleSubject: 'Source: the actor did this',
  roleAffected: 'Affected: the actor’s run met this; not the source',
  ownContent: 'In the actor’s own content',
  reportedByDesktop: 'Reported by the desktop app',
  reportedByClient: 'Reported by a client app',
  footer: 'Review, triage and rules are in the admin console on the web.',
} as const;

export type SignalFailure = 'offline' | 'not_available' | 'unsupported' | 'failed';

export class SecuritySignalError extends Error {
  constructor(readonly reason: SignalFailure) {
    super(
      reason === 'offline'
        ? SECURITY_SIGNAL_COPY.offline
        : reason === 'not_available'
          ? SECURITY_SIGNAL_COPY.notAvailable
          : reason === 'unsupported'
            ? SECURITY_SIGNAL_COPY.unsupported
            : SECURITY_SIGNAL_COPY.failed,
    );
    this.name = 'SecuritySignalError';
  }
}

export interface SecuritySignalView {
  signalId: string;
  type: string;
  severity: string;
  confidence: string | null;
  category: string;
  time: string;
  /** null is the platform partition. */
  projectId: ObjectId | null;
  /** subject, affected, or what a later server sends. */
  actorRole: string;
  /** server, client or client_attested. */
  origin: string;
  /** The finding was in the actor's own content. */
  selfSupplied: boolean;
}

const Text = z.string().max(200);
const Detail = z.looseObject({
  signal_id: Text,
  type: Text,
  severity: Text,
  confidence: Text.nullish(),
  category: Text,
  time: Text,
  project_id: projectOrPlatformIdSchema,
  origin: Text.catch(''),
  actor: z.looseObject({ role: Text.catch('') }).catch({ role: '' }),
  signal: z
    .looseObject({ provenance: z.looseObject({ self_supplied: z.boolean().catch(false) }).nullish().catch(null) })
    .catch({ provenance: null }),
});

/** The signal as the screen shows it, or null when the answer is malformed (never shown half-read). */
export function signalOf(raw: unknown): SecuritySignalView | null {
  const parsed = Detail.safeParse(raw);
  if (!parsed.success) return null;
  const d = parsed.data;
  return {
    signalId: d.signal_id,
    type: d.type,
    severity: d.severity,
    confidence: d.confidence ?? null,
    category: d.category,
    time: d.time,
    projectId: d.project_id,
    actorRole: d.actor.role,
    origin: d.origin,
    selfSupplied: d.signal.provenance?.self_supplied === true,
  };
}

/**
 * The labels that say what the finding is about (the web console's rules,
 * E5.4a): an affected actor is never labelled as the source; a finding in the
 * actor's own content says so; a client-reported origin says who reported it.
 */
export function signalLabels(signal: Pick<SecuritySignalView, 'actorRole' | 'origin' | 'selfSupplied'>): string[] {
  const out: string[] = [];
  if (signal.actorRole === 'affected') out.push(SECURITY_SIGNAL_COPY.roleAffected);
  else if (signal.actorRole === 'subject') out.push(SECURITY_SIGNAL_COPY.roleSubject);
  if (signal.selfSupplied) out.push(SECURITY_SIGNAL_COPY.ownContent);
  if (signal.origin === 'client_attested') out.push(SECURITY_SIGNAL_COPY.reportedByDesktop);
  else if (signal.origin === 'client') out.push(SECURITY_SIGNAL_COPY.reportedByClient);
  return out;
}

const CENTRAL = '/security_signals/{signal_id}' as const;
const PROJECT = '/elitea_core/security_signals/prompt_lib/{project_id}/{signal_id}' as const;

async function request(link: SignalLink, client: ApiClient, signal?: AbortSignal) {
  if (link.scope.kind === 'central') return client.GET(CENTRAL, { params: { path: { signal_id: link.signalId } }, signal });
  return client.GET(PROJECT, { params: { path: { project_id: String(link.scope.projectId), signal_id: link.signalId } }, signal });
}

/**
 * Reads the signal from the route the link's scope names, and only that one.
 * A 403 or 404 is "not available" (no permission, or the signal is gone).
 */
export async function fetchSecuritySignal(link: SignalLink, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<SecuritySignalView> {
  try {
    const { data, response } = await request(link, client, signal);
    if (response.status === 403 || response.status === 404) throw new SecuritySignalError('not_available');
    if (!response.ok) throw new SecuritySignalError('failed');
    const view = signalOf(data);
    if (view === null) throw new SecuritySignalError('failed');
    return view;
  } catch (error) {
    if (error instanceof SecuritySignalError) throw error;
    if (isApiError(error) && (error.kind === 'network' || error.kind === 'timeout')) throw new SecuritySignalError('offline');
    throw new SecuritySignalError('failed');
  }
}

/** One read, never retried: a refusal or a missing signal shows its state once. */
export function useSecuritySignal(link: SignalLink | null, enabled: boolean) {
  return useQuery({
    queryKey: ['security-signal', link?.signalId ?? '', link?.scope.kind ?? '', link?.scope.kind === 'project' ? link.scope.projectId : null] as const,
    enabled: enabled && link !== null,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    gcTime: 0,
    queryFn: ({ signal }) => fetchSecuritySignal(link as SignalLink, sessionApiClient(), signal),
  });
}
