/** The drafts of Build with AI: select, open in the full form, and edit. */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { toggleEngine, validateDimensionForm } from '../lib/dimensionForm';
import { EVAL_ENGINE, type EvalDimensionForm } from '../model/types';
import { DimensionEditorFields } from './DimensionEditorFields';
import { secondaryTextSx } from './secondaryText';
import type { AgentId } from '@elitea/client-core/ids';

export interface DimensionDraftItem {
  readonly id: number;
  readonly form: EvalDimensionForm;
  readonly isSelected: boolean;
  /** The server's reason, when the save of this draft was refused. */
  readonly error?: string | undefined;
}

const listSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2 };
const rowSx: SxProps<Theme> = { display: 'flex', alignItems: 'flex-start', gap: 1 };
const textSx: SxProps<Theme> = { flexGrow: 1, minWidth: 0, overflowWrap: 'anywhere' };

function summary(form: EvalDimensionForm): string {
  const engines = form.allowed_engines.map((engine) =>
    engine === EVAL_ENGINE.ai ? t('features.agentEvaluation.engine.ai', 'AI') : t('features.agentEvaluation.engine.human', 'Human'),
  );
  const target =
    form.default_target === ''
      ? t('features.agentEvaluation.build.noTarget', 'No target')
      : t('features.agentEvaluation.build.target', 'Target {{target}} on {{min}} to {{max}}', {
          target: `${form.default_target_operator} ${form.default_target}`,
          min: form.scale_min,
          max: form.scale_max,
        });
  return [
    engines.join(', '),
    target,
    t('features.agentEvaluation.build.weight', 'Weight {{weight}}', { weight: form.default_weight }),
  ].join(' · ');
}

export interface DimensionDraftListProps {
  readonly drafts: readonly DimensionDraftItem[];
  readonly applicationId: AgentId | undefined;
  readonly isSaving: boolean;
  readonly onChange: (draft: DimensionDraftItem) => void;
}

export function DimensionDraftList({ drafts, applicationId, isSaving, onChange }: DimensionDraftListProps): ReactNode {
  const [openId, setOpenId] = useState<number>();
  return (
    <Box sx={listSx}>
      {drafts.map((draft) => {
        const { id, form } = draft;
        const isOpen = openId === id;
        const invalid = draft.isSelected ? validateDimensionForm(form, applicationId) : undefined;
        const message = invalid === undefined ? draft.error : t(invalid.key, invalid.text);
        const edit = (next: EvalDimensionForm): void => onChange({ ...draft, form: next, error: undefined });
        return (
          <Box key={id} data-testid={`dimension-draft-${id}`}>
            <Box sx={rowSx}>
              <BaseCheckbox
                checked={draft.isSelected}
                disabled={isSaving}
                aria-label={t('features.agentEvaluation.build.select', 'Save {{name}}', { name: form.name })}
                onChange={(event) => onChange({ ...draft, isSelected: event.target.checked })}
              />
              <Box sx={textSx}>
                <Typography variant="labelMedium" component="p">
                  {form.name}
                </Typography>
                <Typography variant="bodyMedium" component="p">
                  {form.description}
                </Typography>
                <Typography variant="bodySmall" component="p" sx={secondaryTextSx}>
                  {summary(form)}
                </Typography>
              </Box>
              <BaseBtn
                variant="tertiary"
                disabled={isSaving}
                aria-expanded={isOpen}
                onClick={() => setOpenId(isOpen ? undefined : id)}
              >
                {isOpen ? t('features.agentEvaluation.build.close', 'Close') : t('features.agentEvaluation.build.edit', 'Edit')}
              </BaseBtn>
            </Box>
            {isOpen && (
              <DimensionEditorFields
                form={form}
                isEdit={false}
                canScopeToAgent={applicationId !== undefined}
                canPromote
                storedTier={undefined}
                onFieldChange={(key, value) => edit({ ...form, [key]: value })}
                onToggleEngine={(engine) => edit({ ...form, allowed_engines: toggleEngine(form.allowed_engines, engine) })}
              />
            )}
            {message !== undefined && (
              <Typography role="alert" variant="bodyMedium" component="p" color="error">
                {message}
              </Typography>
            )}
          </Box>
        );
      })}
    </Box>
  );
}
