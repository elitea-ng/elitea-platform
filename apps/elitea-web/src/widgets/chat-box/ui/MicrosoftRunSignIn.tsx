/**
 * MicrosoftRunSignIn: a run paused because its Microsoft credential has no token. The dialog
 * signs the person in with the saved credential (the flow of the credential form), keeps the
 * token under the key the paused run looks it up by, and lets the run go on.
 */
import { useCallback } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { ChatContinueProps } from '@/features/chat-messages';
import { setAccessToken } from '@/features/mcps';
import { MicrosoftLoginPanel, useMicrosoftLogin } from '@/features/microsoft-login';
import type { SignedIn } from '@/features/microsoft-login';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { parseObjectId } from '@elitea/client-core/ids';

type AuthModalSlotProps = Parameters<NonNullable<ChatContinueProps['renderAuthModal']>>[0];

const NO_FORM_DATA = {};
const nothingToDo = (): void => undefined;

export function MicrosoftRunSignIn({ projectId, slot }: { readonly projectId: string | undefined; readonly slot: AuthModalSlotProps }) {
  const credentialUuid = slot.mcpAuthMetadata?.configurationUuid;
  const { open, tokenStorageKey, onClose, onCancel } = slot;
  const author = useGetCurrentAuthor().data?.data as { readonly personal_project_id?: unknown } | undefined;
  const ensureSaved = useCallback(() => Promise.resolve(credentialUuid), [credentialUuid]);
  const onSignedIn = useCallback(
    ({ tokenKey, redeemed }: SignedIn) => {
      // `project_id` is the project whose runs send this token (`getExecutionTokens`), so it is the
      // chat's, also when the credential lives in the person's own project.
      setAccessToken(tokenStorageKey ?? tokenKey, redeemed.access_token, redeemed.expires_in, null, null, null, { project_id: projectId });
      onClose(true);
    },
    [tokenStorageKey, projectId, onClose],
  );
  const login = useMicrosoftLogin({
    projectId,
    fallbackProjectId: parseObjectId(author?.personal_project_id) ?? undefined,
    credentialUuid,
    ensureSaved,
    credentialData: NO_FORM_DATA,
    onSignedIn,
  });
  return (
    <BaseModal
      open={open}
      title={t('features.microsoftLogin.title', 'Microsoft sign-in')}
      onClose={onCancel}
      content={
        <Box data-testid="microsoft-run-sign-in">
          <Typography variant="bodyMedium">
            {t('features.microsoftLogin.runNeedsLogin', 'This run needs your Microsoft sign-in. After you sign in, the run goes on.')}
          </Typography>
          <MicrosoftLoginPanel login={login} signedIn={false} needsLogin={false} saved canLogin onSignOut={nothingToDo} />
        </Box>
      }
    />
  );
}
