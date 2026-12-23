import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';

import { t } from '@/shared/i18n';

/** Said under the bindings when the project has more skills than the list can hold (a skill past it cannot be chosen here). */
export function SkillsTruncatedNotice({ show }: { readonly show: boolean }): ReactNode {
  if (!show) return null;
  return (
    <Alert severity="info" data-testid="hire-skills-truncated">
      {t('marketplace.hire.bindings.skillsTruncated', 'This project has more skills than this list can show, so some are missing from the skill choices.')}
    </Alert>
  );
}
