/**
 * Which accounts a re-bind moves, asked before the dangerous-action
 * confirmation (#2624). Two sources are named here, as a super admin's own
 * choice: the accounts that are bound to no issuer yet, and the accounts of the
 * environment provider (its issuer is typed, the server does not guess it).
 * The accounts of a previous issuer of this very provider are offered by the
 * note after the save that changed the issuer.
 */
import { useState } from "react";

import FormControlLabel from "@mui/material/FormControlLabel";
import Radio from "@mui/material/Radio";
import RadioGroup from "@mui/material/RadioGroup";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";

import { t } from "@/shared/i18n";
import { BaseModal } from "@/shared/ui/BaseModal";

import type { AdminIdentityProvider, RebindSource } from "./api/adminIdentityProvidersApi";

/** Nothing while no provider is chosen. */
export function AdminIdentityRebindChoice({
  provider,
  onClose,
  onContinue,
}: {
  readonly provider: AdminIdentityProvider | undefined;
  readonly onClose: () => void;
  readonly onContinue: (provider: AdminIdentityProvider, source: RebindSource) => void;
}) {
  if (provider === undefined) return null;
  return (
    <AdminIdentityRebindDialog
      name={provider.display_name}
      onClose={onClose}
      onContinue={(source) => {
        onContinue(provider, source);
      }}
    />
  );
}

function AdminIdentityRebindDialog({
  name,
  onClose,
  onContinue,
}: {
  /** The provider the accounts move onto. */
  readonly name: string;
  readonly onClose: () => void;
  readonly onContinue: (source: RebindSource) => void;
}) {
  const [mode, setMode] = useState<"unbound" | "environment">("unbound");
  const [issuer, setIssuer] = useState("");
  const trimmed = issuer.trim();
  const incomplete = mode === "environment" && trimmed === "";
  return (
    <BaseModal
      open
      onClose={onClose}
      onConfirm={() => {
        if (incomplete) return;
        onContinue(mode === "unbound" ? { kind: "unbound" } : { kind: "environment", issuer: trimmed });
      }}
      title={t("pages.admin.identityProviders.rebind.title", "Re-bind accounts")}
      data-testid="admin-identity-rebind-dialog"
      actions={{ confirmText: t("pages.admin.identityProviders.rebind.next", "Continue"), confirmDisabled: incomplete }}
      content={
        <>
          <Typography variant="bodySmall" color="text.secondary" sx={{ mb: 1 }}>
            {t("pages.admin.identityProviders.rebind.choose", "Choose the accounts to move onto the current issuer of “{{name}}”. Only a super admin can do this.", { name })}
          </Typography>
          <RadioGroup
            value={mode}
            onChange={(event) => {
              setMode(event.target.value === "environment" ? "environment" : "unbound");
            }}
          >
            <FormControlLabel
              value="unbound"
              control={<Radio />}
              label={t("pages.admin.identityProviders.rebind.optionUnbound", "Accounts bound to no issuer yet")}
              data-testid="admin-identity-rebind-unbound"
            />
            <FormControlLabel
              value="environment"
              control={<Radio />}
              label={t("pages.admin.identityProviders.rebind.optionEnvironment", "Accounts of the environment provider")}
              data-testid="admin-identity-rebind-environment"
            />
          </RadioGroup>
          {mode === "environment" ? (
            <TextField
              size="small"
              fullWidth
              value={issuer}
              onChange={(event) => {
                setIssuer(event.target.value);
              }}
              label={t("pages.admin.identityProviders.rebind.issuerLabel", "Issuer the accounts are bound to now")}
              slotProps={{ htmlInput: { "data-testid": "admin-identity-rebind-issuer" } }}
              sx={{ mt: 1 }}
            />
          ) : null}
        </>
      }
    />
  );
}
