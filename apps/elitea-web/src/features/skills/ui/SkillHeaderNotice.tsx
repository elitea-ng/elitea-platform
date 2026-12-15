import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { SkillHeaderConflict } from '../lib/skillImport';

export interface SkillHeaderNoticeProps {
  readonly conflicts: readonly SkillHeaderConflict[];
  readonly onApply: () => void;
  readonly onDismiss: () => void;
}

/**
 * Shown after a pasted SKILL.md header named a Name or Description that differs
 * from what the user had already typed (#3698). The typed values were kept;
 * this offers the header's values in one click instead of overwriting silently.
 */
export function SkillHeaderNotice({ conflicts, onApply, onDismiss }: SkillHeaderNoticeProps): ReactNode {
  if (conflicts.length === 0) return null;
  const fields = conflicts
    .map((conflict) =>
      conflict.field === 'name' ? t('skills.form.name', 'Name') : t('skills.form.description', 'Description'),
    )
    .join(', ');
  return (
    <Alert
      severity="info"
      data-testid="skill-header-notice"
      action={
        <Box sx={actionsSx}>
          <BaseBtn
            variant="secondary"
            onClick={onApply}
            data-testid="skill-header-apply"
          >
            {t('skills.form.headerApply', 'Use header values')}
          </BaseBtn>
          <BaseBtn
            variant="tertiary"
            onClick={onDismiss}
            data-testid="skill-header-dismiss"
          >
            {t('skills.form.headerKeep', 'Keep mine')}
          </BaseBtn>
        </Box>
      }
    >
      {t(
        'skills.form.headerConflict',
        'The pasted SKILL.md header was moved out of Instructions. Your {{fields}} was kept; the header has a different value.',
        { fields },
      )}
    </Alert>
  );
}

const actionsSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', gap: theme.spacing(1) });
