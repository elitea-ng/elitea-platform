/**
 * **Test skill** in the skill editor (ADR-0051 amendment 1, A1.3): Try on the SAVED skill. A pin names the skill, and
 * the text is read when each turn starts, so unsaved edits would not be what runs. While the form holds unsaved
 * edits the button is off and says "Save to try".
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { useTrySkill } from '@/pages/marketplace/useTrySkill';
import { wireIdOrNone } from '@elitea/client-core/ids';

export interface SkillTryButtonProps {
  readonly skillId: string | undefined;
  readonly name: string;
  readonly isDirty: boolean;
}

export function SkillTryButton({ skillId, name, isDirty }: SkillTryButtonProps): ReactNode {
  const trySkill = useTrySkill();
  const id = wireIdOrNone(skillId);
  const known = id !== undefined;
  return (
    <>
      <BaseBtn
        variant="secondary"
        disabled={isDirty || !known || trySkill.start === undefined || trySkill.isStarting}
        onClick={() => trySkill.start?.({ name, pin: { skill_id: id } })}
        title={t('skills.try.testHint', 'Opens a chat on your default model with the saved skill pinned. A named version is not pinned separately: the chat uses the skill as it is saved.')}
        data-testid="skill-test-button"
      >
        {isDirty ? t('skills.try.saveFirst', 'Save to try') : t('skills.try.test', 'Test skill')}
      </BaseBtn>
      {trySkill.errorMessage !== undefined && (
        <Typography role="alert" variant="bodySmall" color="error">
          {trySkill.errorMessage}
        </Typography>
      )}
    </>
  );
}
