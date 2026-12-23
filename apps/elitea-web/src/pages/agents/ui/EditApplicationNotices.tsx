import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import type { MarketplaceOrigin } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { supportRefOf } from '@/shared/api/supportRef';
import { t } from '@/shared/i18n';
import { FailureReference } from '@/shared/ui/FailureReference';

import { agentSaveErrorMessage } from '../lib/agentSaveErrorMessage';
import { MarketplaceOriginBanner } from './MarketplaceOriginBanner';
import type { AgentId } from '@elitea/client-core/ids';

export interface EditApplicationNoticesProps {
  readonly origin: MarketplaceOrigin | undefined;
  /** The agent the notices are about: the origin banner edits its bindings. */
  readonly at: { readonly projectId: string | undefined; readonly applicationId: AgentId | undefined };
  readonly isError: boolean;
  readonly saveError: unknown;
}

/** The refusal's `code` (`avatar_pack_invalid`, …), shown in the support details. */
function refusalCode(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const body = error.failure.body;
  const code = typeof body === 'object' && body !== null ? (body as Record<string, unknown>)['code'] : undefined;
  return typeof code === 'string' ? code : undefined;
}

/**
 * A failed save: the server's reason and, when the server named the request, its support reference with the
 * refusal's code (issue 4110: the banner used to say only "Failed to save your changes.").
 */
function SaveError({ error }: { readonly error: unknown }): ReactNode {
  return (
    <>
      <Typography role="alert" variant="bodyMedium">
        {agentSaveErrorMessage(error, t('pages.agents.editApplication.saveError', 'Failed to save your changes.'))}
      </Typography>
      {supportRefOf(error) !== undefined && <FailureReference messageId="" code={refusalCode(error)} error={error} />}
    </>
  );
}

/** What sits above the editor tabs: where a hired agent came from, a failed load and a failed save. */
export function EditApplicationNotices({ origin, at, isError, saveError }: EditApplicationNoticesProps): ReactNode {
  return (
    <>
      {origin !== undefined && (
        <MarketplaceOriginBanner origin={origin} projectId={at.projectId} applicationId={at.applicationId} />
      )}
      {isError && (
        <Typography role="alert" variant="bodyMedium">
          {t('pages.agents.editApplication.error', 'Failed to load this agent.')}
        </Typography>
      )}
      {saveError !== undefined && <SaveError error={saveError} />}
    </>
  );
}
