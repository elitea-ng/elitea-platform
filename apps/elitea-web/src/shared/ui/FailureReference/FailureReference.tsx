import type { ReactNode } from 'react';
import { Box, Button, Typography } from '@mui/material';
import type { Theme } from '@mui/material/styles';
import { supportRefOf, traceIdOf } from '@/shared/api/supportRef';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { WELCOME_MESSAGE_ID } from '@/shared/lib/enums';

interface FailureReferenceProps {
  readonly messageId: string;
  readonly code: string | undefined;
  readonly supportRef?: string | undefined;
  readonly executionId?: string | undefined;
  /** The failure itself: a failed request's `X-Elitea-Support-Ref` (ADR-0058 E8.13a) wins over `supportRef`. */
  readonly error?: unknown;
  /**
   * Said in the details when the failure has no support reference (a failure no server answered: the desktop's local
   * turn, ADR-0058 E8.13b); absent: nothing is said.
   */
  readonly noSupportRefNote?: string | undefined;
}

/** No code and no stored id (a client-side message): there is nothing a log lookup can use but the time. */
function NoReference(): ReactNode {
  return (
    <Box component="details" sx={{ mt: 1 }} data-testid="failure-reference">
      <Typography component="summary" variant="bodyMedium" sx={{ cursor: 'pointer' }}>
        {t('chatMessages.error.supportDetails', 'Details for support')}
      </Typography>
      <Typography
        variant="bodyMedium"
        component="p"
        sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}
      >
        {t('chatMessages.error.noReference', 'No error reference is available for this failure. Contact your administrator and say when it happened.')}
      </Typography>
    </Box>
  );
}

/** Why there is no support reference, when the caller says so. */
function NoSupportRefNote({ note }: { note: string | undefined }): ReactNode {
  if (note === undefined) return null;
  return (
    <Typography variant="bodyMedium" component="p" data-testid="failure-reference-no-support-ref">
      {note}
    </Typography>
  );
}

const MAX_REFERENCE_ID_LENGTH = 128;
const SAFE_REFERENCE_ID_PATTERN = /^[A-Za-z0-9_.:-]+$/;

function safeIdentifier(value: string | undefined): string | undefined {
  const trimmed = value?.trim();
  if (!trimmed || trimmed.length > MAX_REFERENCE_ID_LENGTH || !SAFE_REFERENCE_ID_PATTERN.test(trimmed)) {
    return undefined;
  }
  return trimmed;
}

/** Copy public identifiers without copying conversation content or internal traces. */
export function FailureReference({ messageId, code, supportRef, executionId, error, noSupportRefNote }: FailureReferenceProps): ReactNode {
  // The welcome message is a client-side placeholder (it carries the index run
  // history's failure as well): its id names nothing a server log could find.
  const trimmedMessageId = safeIdentifier(messageId);
  const realMessageId = trimmedMessageId && trimmedMessageId !== WELCOME_MESSAGE_ID ? trimmedMessageId : undefined;
  const realCode = safeIdentifier(code);
  const realSupportRef = safeIdentifier(supportRefOf(error) ?? supportRef);
  // The failed request's trace id, beside the reference only (ADR-0058 E8.20).
  const traceId = realSupportRef ? traceIdOf(error) : undefined;
  const realExecutionId = safeIdentifier(executionId);
  const reference = [
    realCode ? `Error code: ${realCode}` : undefined,
    realSupportRef ? `Support ref: ${realSupportRef}` : undefined,
    traceId ? `Trace ID: ${traceId}` : undefined,
    realExecutionId ? `Execution ID: ${realExecutionId}` : undefined,
    realMessageId ? `Message ID: ${realMessageId}` : undefined,
  ]
    .filter(Boolean).join('\n');
  if (!reference) return <NoReference />;
  return (
    <Box component="details" sx={{ mt: 1 }} data-testid="failure-reference">
      <Typography component="summary" variant="bodyMedium" sx={{ cursor: 'pointer' }}>
        {t('chatMessages.error.supportDetails', 'Details for support')}
      </Typography>
      <Typography component="pre" variant="bodySmall" sx={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', my: 1 }}>
        {reference}
      </Typography>
      <NoSupportRefNote note={realSupportRef ? undefined : noSupportRefNote} />
      <Typography
        variant="bodyMedium"
        component="p"
        sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}
      >
        {t('chatMessages.error.operatorDiagnostics', 'Share this reference with your administrator. Detailed diagnostics are available to operators in service logs.')}
      </Typography>
      <Button size="small" data-testid="failure-reference-copy" onClick={() => { void handleCopy(reference); }}>
        {t('chatMessages.error.copyReference', 'Copy error reference')}
      </Button>
    </Box>
  );
}
