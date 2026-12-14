/**
 * Data layer of Admin › Security signals › Rules (ADR-0058 decision 5,
 * E5.13c, issue 2675). Every call goes through the GENERATED fetchers; this
 * module peels the transport envelope.
 *
 *   GET  /admin/security_signal_rules                   security.signals.view
 *   PUT  /admin/security_signal_rules/{rule_id}         security.signals.manage
 *   POST /admin/security_signal_rules/{rule_id}/reset   security.signals.manage
 *
 * There is no delete route, and this module has no delete call. An update
 * sends the WHOLE override (`SecuritySignalRuleUpdate`): the fields this tab
 * does not edit (the baseline multiple, the notification route, the bound
 * responses) are sent as stored, so a tune here never clears what another
 * section of the tab (routes E5.6d, responses E5.14c) set.
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import {
  getListSecuritySignalRulesQueryKey,
  listSecuritySignalRules,
  resetSecuritySignalRule,
  updateSecuritySignalRule,
} from '@/shared/api/generated/admin/admin';
import type { SecuritySignalRule, SecuritySignalRuleUpdate } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

export type { SecuritySignalRule };

/** The values the rule editor changes; null keeps the code default. */
export interface RuleDraft {
  readonly enabled: boolean;
  readonly threshold: number | null;
  readonly windowSeconds: number | null;
  readonly minConfidence: string | null;
}

/** `GET /admin/security_signal_rules`: every rule, sorted by id. */
export function useSecuritySignalRules(): UseQueryResult<readonly SecuritySignalRule[], Error> {
  return useQuery({
    queryKey: getListSecuritySignalRulesQueryKey(),
    queryFn: async ({ signal }): Promise<readonly SecuritySignalRule[]> => {
      const body = unwrapBody(await listSecuritySignalRules({ signal })) as { rules?: unknown } | undefined;
      // A body without the list is a failed read, never "no rules".
      if (!Array.isArray(body?.rules)) throw new Error('admin/security_signal_rules: the answer holds no rules list');
      return body.rules as SecuritySignalRule[];
    },
  });
}

/** The whole override `draft` makes of `rule`, keeping what this tab does not edit. */
function ruleUpdateBody(rule: SecuritySignalRule, draft: RuleDraft): SecuritySignalRuleUpdate {
  const stored = rule.override;
  return {
    enabled: draft.enabled,
    threshold: draft.threshold,
    window_seconds: draft.windowSeconds,
    min_confidence: draft.minConfidence,
    params: stored?.multiple == null ? null : { multiple: stored.multiple },
    notify_route_id: stored?.notify_route_id ?? null,
    responses: stored === null || Object.keys(stored.responses).length === 0 ? null : stored.responses,
  };
}

function useRefreshRules(): () => Promise<void> {
  const queryClient = useQueryClient();
  return () => queryClient.invalidateQueries({ queryKey: getListSecuritySignalRulesQueryKey() });
}

export interface RuleUpdateInput {
  readonly rule: SecuritySignalRule;
  readonly draft: RuleDraft;
}

/** `PUT .../{rule_id}`: the rule as it now is; the list is read again. */
export function useUpdateSecuritySignalRule(): UseMutationResult<SecuritySignalRule, Error, RuleUpdateInput> {
  const refresh = useRefreshRules();
  return useMutation({
    mutationFn: async ({ rule, draft }: RuleUpdateInput): Promise<SecuritySignalRule> =>
      unwrapBody(await updateSecuritySignalRule(rule.rule_id, ruleUpdateBody(rule, draft))) as SecuritySignalRule,
    onSuccess: refresh,
  });
}

/** `POST .../{rule_id}/reset`: the override is removed, the rule stays. */
export function useResetSecuritySignalRule(): UseMutationResult<SecuritySignalRule, Error, string> {
  const refresh = useRefreshRules();
  return useMutation({
    mutationFn: async (ruleId: string): Promise<SecuritySignalRule> =>
      unwrapBody(await resetSecuritySignalRule(ruleId)) as SecuritySignalRule,
    onSuccess: refresh,
  });
}
