/**
 * The `BlockedNotice*` examples of `services/elitea-main/api/openapi/v2.yaml`
 * (client contract 1.72), as the blocked notice journey serves them: the
 * pinned Playwright container mounts only this app, not the contract.
 * `src/shared/ui/BlockedNotice/BlockedNotice.test.tsx` asserts this copy
 * still equals the contract's examples, so the contract stays the one source.
 */
export const BLOCKED_NOTICE_EXAMPLES: Readonly<Record<string, Readonly<Record<string, unknown>>>> = {
  BlockedNoticeGuardrailInput: { kind: 'guardrail', stage: 'input', reference: '3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c', reported: true },
  BlockedNoticeGuardrailOutput: { kind: 'guardrail', stage: 'output', policy: 'Customer data', reference: '9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e', reported: false },
  BlockedNoticeToolDenied: { kind: 'tool_denied', reference: '0a1b2c3d4e5f60718293a4b5c6d7e8f9', reported: true },
  BlockedNoticeApprovalRejected: { kind: 'approval_rejected', reported: false },
  BlockedNoticeRateLimited: { kind: 'rate_limited', reference: '5e6f708192a3b4c5d6e7f8091a2b3c4d', retry_after: 30, reported: false },
  BlockedNoticeBudgetExceeded: { kind: 'budget_exceeded', policy: 'Monthly team budget', reference: '6f708192a3b4c5d6e7f8091a2b3c4d5e', reported: false },
  BlockedNoticeSuspended: { kind: 'suspended', reference: '708192a3b4c5d6e7f8091a2b3c4d5e6f', reported: true },
  BlockedNoticeCapReached: { kind: 'cap_reached', reference: '8192a3b4c5d6e7f8091a2b3c4d5e6f70', reported: false },
  BlockedNoticeEgressRefused: { kind: 'egress_refused', reference: '92a3b4c5d6e7f8091a2b3c4d5e6f7081', reported: true },
  BlockedNoticeAccessDenied: { kind: 'access_denied', reference: 'a3b4c5d6e7f8091a2b3c4d5e6f708192', reported: true },
};
