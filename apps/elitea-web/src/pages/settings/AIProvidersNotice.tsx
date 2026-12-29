/**
 * The messages at the top of AI Providers: a failed load with the next step,
 * why the page is read-only, and a failed connection check.
 */
import type { ReactNode } from 'react';

import type { Theme } from '@mui/material/styles';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

const cardRadiusSx = (theme: Theme) => ({ borderRadius: theme.vars.shape.radiusMd });

export interface AIProvidersNoticeProps {
  readonly error: unknown;
  readonly onRetry: () => void;
  /** The server has said what the caller may do: until then the page does not call itself read-only. */
  readonly rightsKnown: boolean;
  readonly canEdit: boolean;
  readonly addDisabledReason: string | undefined;
  readonly checkError: string;
}

/** `EliteaApiError`'s 403 case. */
function isForbidden(error: unknown): boolean {
  if (!(error instanceof EliteaApiError)) return false;
  const { failure } = error;
  return (failure.kind === 'http' || failure.kind === 'auth') && failure.status === 403;
}

function Notice({ tone, children, testId }: { readonly tone: 'danger' | 'info'; readonly children: ReactNode; readonly testId: string }): ReactNode {
  return (
    <Box
      role={tone === 'danger' ? 'alert' : 'note'}
      data-testid={testId}
      sx={[
        {
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 2,
          flexWrap: 'wrap',
          padding: 1.5,
          border: 1,
          borderColor: tone === 'danger' ? 'role.danger' : 'role.border',
          backgroundColor: 'role.bg',
        },
        cardRadiusSx,
      ]}
    >
      {children}
    </Box>
  );
}

/**
 * A failed read is not an empty list: the page says it could not load, and what to do. A person who may not read
 * configurations is told that, not "try again".
 */
export function AIProvidersNotice({ error, onRetry, rightsKnown, canEdit, addDisabledReason, checkError }: AIProvidersNoticeProps): ReactNode {
  return (
    <>
      {error === null ? null : (
        <Notice tone="danger" testId="ai-providers-error">
          <Typography variant="bodyMedium" sx={{ color: 'role.text' }}>
            {isForbidden(error)
              ? t('ai-configuration.section.forbidden', 'You do not have permission to read the configurations of this project.')
              : t('ai-configuration.section.loadFailed', 'The configurations could not be loaded.')}
          </Typography>
          {isForbidden(error) ? null : (
            <Button variant="outlined" onClick={onRetry}>
              {t('ai-configuration.section.retry', 'Try again')}
            </Button>
          )}
        </Notice>
      )}
      {error === null && rightsKnown && !canEdit ? (
        <Notice tone="info" testId="ai-providers-read-only">
          <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
            {t('ai-providers.readOnly.page', 'You can see the providers and models of this project but not change them. Changing them needs the right to edit configurations: ask a project admin.')}
          </Typography>
        </Notice>
      ) : null}
      {error === null && addDisabledReason !== undefined && canEdit ? (
        <Notice tone="info" testId="ai-providers-platform-level">
          <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
            {addDisabledReason}
          </Typography>
        </Notice>
      ) : null}
      {checkError === '' ? null : (
        <Notice tone="danger" testId="ai-providers-check-error">
          <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
            {checkError}
          </Typography>
        </Notice>
      )}
    </>
  );
}
