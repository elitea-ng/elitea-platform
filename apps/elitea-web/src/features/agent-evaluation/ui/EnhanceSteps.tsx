/**
 * The three proposal steps of the Enhance with AI wizard: instructions,
 * rubrics and targets, expected outputs. Each lists what the model proposed
 * with its rationale and a checkbox to accept it. Accepting saves nothing: the
 * review step does that, through the normal routes.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type {
  EvalEnhanceDatasetChange,
  EvalEnhanceDimensionChange,
  EvalEnhanceProposal,
} from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { lineDiff } from '@/shared/lib/lineDiff';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { DiffView } from '@/shared/ui/DiffView';

import type { VersionBase } from '../api/evaluationInsightsApi';
import { casesMissing, type RunAnalysis } from '../lib/runAnalysis';

const itemSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: '0.25rem',
  padding: '0.5rem 0',
  borderBottom: (theme) => `1px solid ${theme.vars.palette.divider}`,
};

function Nothing({ text }: { readonly text: string }): ReactNode {
  return (
    <Typography component="output" variant="bodyMedium" color="text.secondary" data-testid="enhance-nothing">
      {text}
    </Typography>
  );
}

function Accept({ checked, label, onChange }: { readonly checked: boolean; readonly label: string; readonly onChange: (next: boolean) => void }): ReactNode {
  return (
    <FormControlLabel
      label={label}
      control={
        <BaseCheckbox checked={checked} onChange={(event) => onChange(event.target.checked)} />
      }
    />
  );
}

export interface InstructionStepProps {
  readonly proposal: EvalEnhanceProposal;
  /** The pinned version; `undefined` when it could not be read. */
  readonly base: VersionBase | undefined;
  readonly accepted: boolean;
  readonly onChange: (next: boolean) => void;
  readonly versionName: string;
  readonly onVersionName: (next: string) => void;
  readonly inPlace: boolean;
  readonly onInPlace: (next: boolean) => void;
}

/** Whether the pinned version may be rewritten in place: only an unreleased draft. The server refuses the rest. */
function inPlaceBlock(base: VersionBase | undefined): string | undefined {
  if (base === undefined) {
    return t('features.agentEvaluation.enhance.inPlaceUnread', 'The pinned version could not be read, so it cannot be updated in place.');
  }
  if (base.status === 'draft') return undefined;
  return t(
    'features.agentEvaluation.enhance.inPlaceNotDraft',
    '{{name}} is not an unreleased draft (it is {{status}}). A fix to it is saved as a new draft version, which follows the release path.',
    { name: base.name, status: base.status },
  );
}

function VersionChoice(props: Omit<InstructionStepProps, 'proposal' | 'accepted' | 'onChange'>): ReactNode {
  const { base, versionName, onVersionName, inPlace, onInPlace } = props;
  const blocked = inPlaceBlock(base);
  return (
    <Box sx={itemSx} data-testid="enhance-version-choice">
      <TextField
        size="small"
        fullWidth
        disabled={inPlace}
        label={t('features.agentEvaluation.enhance.versionName', 'Name of the new version (optional)')}
        value={versionName}
        slotProps={{ htmlInput: { maxLength: 128, 'data-testid': 'enhance-version-name' } }}
        onChange={(event) => onVersionName(event.target.value)}
      />
      <FormControlLabel
        label={t('features.agentEvaluation.enhance.inPlace', 'Update “{{name}}” in place', { name: base?.name ?? '' })}
        control={
          <BaseCheckbox
            checked={inPlace}
            disabled={blocked !== undefined}
            data-testid="enhance-in-place"
            onChange={(event) => onInPlace(event.target.checked)}
          />
        }
      />
      <Typography variant="bodySmall" color="text.secondary" data-testid="enhance-in-place-note">
        {blocked ??
          t(
            'features.agentEvaluation.enhance.inPlaceNote',
            'Rewrites this version. A later evaluation has no earlier text to compare with, and the runs already made of it keep their results only.',
          )}
      </Typography>
    </Box>
  );
}

export function InstructionStep(props: InstructionStepProps): ReactNode {
  const { proposal, base, accepted, onChange } = props;
  const current = base?.instructions;
  const patch = proposal.instruction_patch;
  if (patch === null || patch === undefined) {
    // When the instructions were too long to rewrite, say that; a plain "none proposed" would hide it.
    const unavailable = proposal.instruction_patch_unavailable;
    return (
      <Nothing
        text={
          unavailable !== undefined && unavailable !== ''
            ? t('features.agentEvaluation.enhance.instructionsUnavailable', 'No instruction change was requested: {{reason}}.', { reason: unavailable })
            : t('features.agentEvaluation.enhance.noInstructions', 'No instruction change proposed.')
        }
      />
    );
  }
  return (
    <Box sx={itemSx} data-testid="enhance-instruction">
      <Typography variant="bodyMedium">{patch.rationale}</Typography>
      {current === undefined ? (
        <Typography component="pre" variant="bodySmall" data-testid="enhance-instruction-text">
          {patch.instructions}
        </Typography>
      ) : (
        <DiffView parts={lineDiff(current, patch.instructions)} data-testid="enhance-instruction-diff" />
      )}
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'features.agentEvaluation.enhance.instructionsNote',
          'Accepting creates a new draft version of the agent. Publishing it follows the agent’s normal release path, including a change request for agents above low risk.',
        )}
      </Typography>
      <Accept
        checked={accepted}
        label={t('features.agentEvaluation.enhance.acceptInstructions', 'Create a draft version with these instructions')}
        onChange={onChange}
      />
      {accepted && <VersionChoice {...props} />}
    </Box>
  );
}

function describeDimension(change: EvalEnhanceDimensionChange): string {
  const parts: string[] = [];
  if (change.description !== undefined) {
    parts.push(t('features.agentEvaluation.enhance.newRubric', 'New rubric: {{text}}', { text: change.description }));
  }
  if (change.default_target !== undefined) {
    parts.push(
      t('features.agentEvaluation.enhance.newTarget', 'New target: {{operator}} {{target}}', {
        operator: change.default_target_operator ?? '',
        target: change.default_target,
      }),
    );
  }
  return parts.join(' · ');
}

/** The cases behind a dimension change; nothing when no stored result missed it. */
function MissedCases({ dimensionId, cases }: { readonly dimensionId: string; readonly cases: readonly string[] }): ReactNode {
  if (cases.length === 0) return null;
  return (
    <Typography variant="bodySmall" data-testid={`enhance-dimension-cases-${dimensionId}`}>
      {t('features.agentEvaluation.enhance.dimensionCases', 'Cases that missed this dimension’s target: {{cases}}', {
        cases: cases.join(', '),
      })}
    </Typography>
  );
}

export interface DimensionStepProps {
  readonly changes: readonly EvalEnhanceDimensionChange[];
  /** The run's own missed results: they name the cases behind each change. */
  readonly analysis: RunAnalysis;
  readonly accepted: ReadonlySet<string>;
  readonly onToggle: (id: string, next: boolean) => void;
}

export function DimensionStep({ changes, analysis, accepted, onToggle }: DimensionStepProps): ReactNode {
  if (changes.length === 0) {
    return <Nothing text={t('features.agentEvaluation.enhance.noDimensions', 'No rubric or target change proposed.')} />;
  }
  return (
    <>
      {changes.map((change) => (
        <Box key={change.dimension_id} sx={itemSx} data-testid={`enhance-dimension-${change.dimension_id}`}>
          <Typography variant="labelMedium">{change.dimension_name}</Typography>
          <Typography variant="bodyMedium">{describeDimension(change)}</Typography>
          {change.default_target !== undefined && change.run_target !== undefined && (
            <Typography variant="bodySmall" color="text.secondary" data-testid={`enhance-run-target-${change.dimension_id}`}>
              {t(
                'features.agentEvaluation.enhance.runTarget',
                'This run was judged against {{operator}} {{target}}. Accepting changes the dimension’s default target, which new runs use.',
                { operator: change.run_target_operator ?? '', target: change.run_target },
              )}
            </Typography>
          )}
          <Typography variant="bodySmall" color="text.secondary">
            {change.rationale}
          </Typography>
          <MissedCases dimensionId={change.dimension_id} cases={casesMissing(analysis, change.dimension_id)} />
          <Accept
            checked={accepted.has(change.dimension_id)}
            label={t('features.agentEvaluation.enhance.acceptChange', 'Apply this change')}
            onChange={(next) => onToggle(change.dimension_id, next)}
          />
        </Box>
      ))}
      <Typography variant="bodySmall" color="text.secondary">
        {t('features.agentEvaluation.enhance.dimensionNote', 'A changed dimension applies to new runs. This run keeps the rubric it was scored with.')}
      </Typography>
    </>
  );
}

export interface CaseStepProps {
  readonly changes: readonly EvalEnhanceDatasetChange[];
  readonly accepted: ReadonlySet<string>;
  readonly onToggle: (id: string, next: boolean) => void;
}

export function CaseStep({ changes, accepted, onToggle }: CaseStepProps): ReactNode {
  if (changes.length === 0) {
    return <Nothing text={t('features.agentEvaluation.enhance.noCases', 'No expected-output change proposed.')} />;
  }
  return (
    <>
      {changes.map((change) => (
        <Box key={change.case_id} sx={itemSx} data-testid={`enhance-case-${change.case_id}`}>
          <Typography variant="labelMedium">
            {t('features.agentEvaluation.scorecard.caseLabel', 'Case {{id}}', { id: change.case_id })}
          </Typography>
          <Typography variant="bodySmall" color="text.secondary">
            {change.input}
          </Typography>
          <DiffView parts={lineDiff(change.current_expected_output ?? '', change.expected_output)} />
          <Typography variant="bodySmall" color="text.secondary">
            {change.rationale}
          </Typography>
          <Accept
            checked={accepted.has(change.case_id)}
            label={t('features.agentEvaluation.enhance.acceptChange', 'Apply this change')}
            onChange={(next) => onToggle(change.case_id, next)}
          />
        </Box>
      ))}
    </>
  );
}
