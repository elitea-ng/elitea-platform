/**
 * The load, action and re-bind alerts of the identity provider editor.
 *
 * The load and action alerts render the SERVER's own sentence when it gave one.
 * On this surface the refusals name the field they refused ("the URL must use
 * https: a plaintext federation endpoint exposes the login"), and collapsing
 * them into "Failed" would discard the only words that say which value to fix.
 */
import Alert from "@mui/material/Alert";
import Button from "@mui/material/Button";

import { t } from "@/shared/i18n";

import { configFailureReason } from "./api/adminConfigurationApi";

/** The provider that was saved with a new issuer, and the issuer its accounts are still bound to. */
export interface PendingRebind {
  readonly key: string;
  readonly issuer: string;
}

/** How a finished re-bind is reported. */
export interface RebindOutcome {
  readonly rebound: number;
  readonly issuer: string;
}

export function ProviderAlerts({
  loadError,
  actionError,
  onDismissAction,
  rebind,
  onRebind,
  onDismissRebind,
  rebound,
  onDismissRebound,
  canRebind,
}: {
  readonly loadError: unknown;
  readonly actionError: string | undefined;
  readonly onDismissAction: () => void;
  readonly rebind: PendingRebind | undefined;
  /** Opens the confirmation of the re-bind the note offers. */
  readonly onRebind: (rebind: PendingRebind) => void;
  readonly onDismissRebind: () => void;
  readonly rebound: RebindOutcome | undefined;
  readonly onDismissRebound: () => void;
  /** A super admin on a writable page: the others see the note without the button. */
  readonly canRebind: boolean;
}) {
  return (
    <>
      {/* After an issuer change the existing accounts are still bound to the
          old issuer (issue 2558): say so at once, before every user's next
          sign-in is refused with no hint of why, and offer the re-bind (#2624). */}
      {rebind !== undefined ? (
        <Alert
          severity="warning"
          onClose={onDismissRebind}
          data-testid="admin-identity-providers-rebind-note"
          action={
            canRebind ? (
              <Button
                color="inherit"
                size="small"
                onClick={() => {
                  onRebind(rebind);
                }}
                data-testid="admin-identity-providers-rebind-offer"
              >
                {t("pages.admin.identityProviders.rebind.offer", "Re-bind accounts from {{issuer}}", { issuer: rebind.issuer })}
              </Button>
            ) : undefined
          }
        >
          {t(
            "pages.admin.identityProviders.rebindNote",
            "The existing accounts are still bound to the previous issuer {{issuer}}, so they cannot sign in through the new one. If the identity provider really moved, a super admin re-binds them: see Authentication, Rotate an issuer, in the documentation.",
            { issuer: rebind.issuer },
          )}
        </Alert>
      ) : null}

      {rebound !== undefined ? (
        <Alert severity="success" onClose={onDismissRebound} data-testid="admin-identity-providers-rebound">
          {t(
            "pages.admin.identityProviders.rebind.done",
            "{{count}} accounts were moved onto the issuer {{issuer}}.",
            { count: rebound.rebound, issuer: rebound.issuer },
          )}
        </Alert>
      ) : null}

      {loadError != null ? (
        <Alert severity="warning" data-testid="admin-identity-providers-error">
          {configFailureReason(loadError) ??
            t(
              "pages.admin.identityProviders.error.load",
              "Failed to load the identity providers.",
            )}
        </Alert>
      ) : null}

      {actionError !== undefined ? (
        <Alert
          severity="error"
          onClose={onDismissAction}
          data-testid="admin-identity-providers-action-error"
        >
          {actionError === "delete"
            ? t(
                "pages.admin.identityProviders.error.delete",
                "Failed to remove that identity provider.",
              )
            : actionError === "rebind"
              ? t(
                  "pages.admin.identityProviders.error.rebind",
                  "Failed to re-bind the accounts.",
                )
              : actionError}
        </Alert>
      ) : null}
    </>
  );
}
