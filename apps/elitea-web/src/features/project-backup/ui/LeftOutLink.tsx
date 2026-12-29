/**
 * "What is left out?": the link from the create dialog and the restore preview
 * to the section of the how-to page that names every type a backup leaves out,
 * with the reason and what to do after a restore (issue 3920). The origin is
 * the brand pack's.
 */
import type { ReactNode } from 'react';

import Link from '@mui/material/Link';

import { docsLink } from '@/shared/brand';
import { t } from '@/shared/i18n';

/** The page and the heading of the section; the heading is an anchor the docs keep. */
const LEFT_OUT_DOCS_PATH = 'how-tos/administration/back-up-and-restore-a-project#what-a-backup-leaves-out-and-why';

export function LeftOutLink(): ReactNode {
  return (
    <Link href={docsLink(LEFT_OUT_DOCS_PATH)} target="_blank" rel="noopener noreferrer" variant="bodySmall" data-testid="backup-left-out-link">
      {t('projectBackup.leftOut.link', 'What is left out?')}
    </Link>
  );
}
