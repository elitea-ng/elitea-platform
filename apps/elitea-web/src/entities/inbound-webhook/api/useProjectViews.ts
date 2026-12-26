import { useMemo } from 'react';

import {
  useGetInboundWebhookGrantCandidates,
  useGetInboundWebhookGrantSettings,
  useListInboundWebhookWaitingRuns,
  useListLegacyInboundTriggers,
} from '@/shared/api/generated/applications/applications';
import type {
  InboundWebhookGrantCandidates,
  InboundWebhookGrantSettings,
  InboundWebhookWaitingRun,
  LegacyInboundTrigger,
} from '@/shared/api/generated/model';

function okBody<T>(answer: { readonly status: number; readonly data: unknown } | undefined): T | undefined {
  return answer !== undefined && answer.status >= 200 && answer.status < 300 ? (answer.data as T) : undefined;
}

/** The tools of a webhook that would stop an unattended run, each judged by the server's rules. Read each time the dialog opens. */
export function useGrantCandidates(project: string, webhookId: string) {
  const query = useGetInboundWebhookGrantCandidates(project, webhookId, { query: { retry: false, gcTime: 0 } });
  return { candidates: okBody<InboundWebhookGrantCandidates>(query.data), isLoading: query.isLoading, error: query.error };
}

/** The runs of the project's webhooks that wait for an answer. */
export function useWaitingRuns(project: string | undefined) {
  const query = useListInboundWebhookWaitingRuns(project ?? '', { query: { enabled: project !== undefined, retry: false } });
  return useMemo(() => okBody<{ readonly items: readonly InboundWebhookWaitingRun[] }>(query.data)?.items ?? [], [query.data]);
}

/** The triggers made before webhooks existed. Only true before the switch: after it the server lists none. */
export function useLegacyTriggers(project: string | undefined) {
  const query = useListLegacyInboundTriggers(project ?? '', { query: { enabled: project !== undefined, retry: false } });
  return useMemo(() => {
    const body = okBody<{ readonly items: readonly LegacyInboundTrigger[]; readonly truncated?: boolean }>(query.data);
    return { items: body?.items ?? [], truncated: body?.truncated === true };
  }, [query.data]);
}

/** The switch of the project and the limits an administrator set. The server answers a member 403; then nothing is shown. */
export function useGrantSettings(project: string | undefined, enabled: boolean) {
  const query = useGetInboundWebhookGrantSettings(project ?? '', { query: { enabled: enabled && project !== undefined, retry: false } });
  return okBody<InboundWebhookGrantSettings>(query.data);
}
