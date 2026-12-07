/**
 * The bell row of a `security_signal` notification (ADR-0058 E5.6b): the
 * title for its severity (or the hour's "more signals" notice), the
 * server's plain sentence (it names nobody), the person's name when the
 * server sent one (only a holder of the central view gets it), and — for
 * that holder, once the console page is routed — a link to the signals
 * page of the admin console. See `../lib/securitySignal.ts`.
 */
import type { ReactElement } from 'react';

import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { TypographyProps } from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { FullNotificationMeta } from '../api/normalize';
import { securitySignalPerson, securitySignalTarget, securitySignalText } from '../lib/securitySignal';

export interface SecuritySignalMessageProps {
  readonly meta: FullNotificationMeta | undefined;
  readonly textVariant: TypographyProps['variant'];
  readonly textColor: string;
  readonly linkColor: string;
  readonly onCloseNotificationList?: (() => void) | undefined;
}

export function SecuritySignalMessage(props: SecuritySignalMessageProps): ReactElement {
  const { meta, textVariant, textColor, linkColor, onCloseNotificationList } = props;
  const { title, body } = securitySignalText(meta);
  const person = securitySignalPerson(meta);
  const target = securitySignalTarget(meta);
  const label = meta?.kind === 'more_signals' ? t('notifications.securitySignal.openList', 'Open the signals') : t('notifications.securitySignal.open', 'Open the signal');

  return (
    <Typography
      variant={textVariant}
      sx={{ color: textColor }}
      data-testid="security-signal-message"
    >
      <strong>{title}</strong> {body}
      {person !== null && <> ({person})</>}
      {target.kind === 'console' && (
        <>
          {' '}
          <Link
            variant={textVariant}
            sx={{ textDecoration: 'underline', cursor: 'pointer', color: linkColor, verticalAlign: 'baseline' }}
            href={target.href}
            onClick={() => onCloseNotificationList?.()}
          >
            {label}
          </Link>
        </>
      )}
    </Typography>
  );
}
