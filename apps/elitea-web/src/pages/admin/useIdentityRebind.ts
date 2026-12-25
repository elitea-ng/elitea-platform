/**
 * The state and the call of the accounts re-bind (#2624) of the identity
 * provider editor: the offer after an issuer change, the provider whose source
 * the operator is choosing, and the outcome. The editor keeps the pending
 * confirmation; this hook runs it.
 */
import { useState } from "react";

import type { PendingRebind, RebindOutcome } from "./AdminIdentityProviderAlerts";
import type { AdminReason } from "./adminDangerousAction";
import type { PendingProviderAction } from "./adminIdentityProviderDangerous";
import { useAdminWritable } from "./adminWriteAccess";
import { identityTrustFailureReason } from "./api/identityTrustRefusal";
import { useRebindAdminIdentityProvider, type AdminIdentityProvider } from "./api/adminIdentityProvidersApi";

type Rebinding = Extract<PendingProviderAction, { kind: "rebind" }>;

export function useIdentityRebind(
  access: ReturnType<typeof useAdminWritable>,
  onFailure: (reason: string) => void,
  onSettled: () => void,
) {
  const mutation = access.guard(useRebindAdminIdentityProvider());
  const [offer, setOffer] = useState<PendingRebind | undefined>(undefined);
  const [outcome, setOutcome] = useState<RebindOutcome | undefined>(undefined);
  // The row action asks which accounts to move before the confirmation.
  const [choice, setChoice] = useState<AdminIdentityProvider | undefined>(undefined);

  const run = (pending: Rebinding, reason: AdminReason): void => {
    mutation.mutate({ key: pending.key, source: pending.source, reason }, {
      onSuccess: (done) => {
        onSettled();
        setOffer(undefined);
        setOutcome(done);
      },
      // A caller who is not a super admin gets the console's own sentence for the 403.
      onError: (error: unknown) => {
        onFailure(identityTrustFailureReason(error) ?? "rebind");
        onSettled();
      },
    });
  };

  return { offer, setOffer, outcome, setOutcome, choice, setChoice, run, isPending: mutation.isPending };
}
