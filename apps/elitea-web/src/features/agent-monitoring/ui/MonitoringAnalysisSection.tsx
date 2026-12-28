/**
 * Analyze with AI on real traffic (ADR-0040 Amendment 1, A1.10), inside the run
 * dialog. A person presses the button; the model reads the judge's notes on the
 * run's lowest-scoring turns and answers findings and a proposed change to the
 * instructions. Nothing is saved by the analysis. Saving the proposal as a new
 * draft version is a second, separate click, and publishing is not offered here.
 *
 * The analysis is held in this component only and is gone when the dialog
 * closes: it carries words from the judge's notes.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { MonitoringAnalysis, MonitoringFinding } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { lineDiff } from '@/shared/lib/lineDiff';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { DiffView } from '@/shared/ui/DiffView';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import FormControlLabel from '@mui/material/FormControlLabel';
import { parseObjectId, type AgentId } from '@elitea/client-core/ids';

import { StaleInstructionsError } from '../api/agentMonitoringApi';
import { monitoringError } from '../lib/monitoring';
import { useMonitoringAnalysis, useSaveInstructionDraft, useVersionState } from '../model/useAgentMonitoring';

interface AnalysisTurn {
  readonly id: string;
  readonly label: string;
}

export interface MonitoringAnalysisSectionProps {
  readonly projectId: string;
  readonly applicationId: AgentId;
  /** The run the dialog shows: the one that is analysed. */
  readonly runId: string;
  /** True only on the agent's newest run on chat history; any other run is not offered the button. */
  readonly isLatest: boolean;
  /** The turns of the run, to name the ones a finding cites. */
  readonly turns: readonly AnalysisTurn[];
  readonly onOpenTurn: (turnId: string) => void;
  /** Absent without the permission to start a run: the button is then not shown. */
  readonly onEvaluateVersion?: ((versionId: string) => void) | undefined;
}

function impactLabel(impact: string): string {
  switch (impact) {
    case 'high':
      return t('features.agentMonitoring.analysis.impactHigh', 'High impact');
    case 'medium':
      return t('features.agentMonitoring.analysis.impactMedium', 'Medium impact');
    default:
      return t('features.agentMonitoring.analysis.impactLow', 'Low impact');
  }
}

function withheldNote(reason: string): string {
  switch (reason) {
    case 'instructions_too_long':
      return t('features.agentMonitoring.analysis.withheldTooLong', 'The instructions are too long to rewrite here, so no new text is proposed.');
    case 'adds_link':
      return t('features.agentMonitoring.analysis.withheldLink', 'The proposed text added a web address, e-mail address or domain that the instructions do not have, so it is not shown.');
    default:
      return t('features.agentMonitoring.analysis.withheldMasked', 'The proposed text held data that looked personal, so it is not shown.');
  }
}

/** The text of a conflict: the instructions changed after they were analysed, and what they say now. */
function StaleNote({ current }: { readonly current: string }): ReactNode {
  return (
    <Alert severity="warning" data-testid="agent-monitoring-fix-stale">
      <Typography variant="bodyMedium">
        {t('features.agentMonitoring.analysis.stale', 'The instructions changed after they were analysed, so nothing was saved. They now say:')}
      </Typography>
      <Typography variant="bodySmall" sx={textSx} data-testid="agent-monitoring-fix-stale-text">
        {current}
      </Typography>
    </Alert>
  );
}

function Finding({ finding, turns, onOpenTurn }: { readonly finding: MonitoringFinding; readonly turns: readonly AnalysisTurn[]; readonly onOpenTurn: (id: string) => void }): ReactNode {
  return (
    <Box sx={findingSx} data-testid={`agent-monitoring-finding-${finding.rank}`}>
      <Typography variant="labelMedium">{`${finding.rank}. ${finding.title}`}</Typography>
      <Typography variant="bodySmall" color="role.textMuted">
        {impactLabel(finding.impact)}
      </Typography>
      <Typography variant="bodyMedium" sx={textSx}>
        {finding.detail}
      </Typography>
      <Box sx={citedSx}>
        <Typography variant="bodySmall" color="role.textMuted">
          {t('features.agentMonitoring.analysis.cited', 'Turns it is based on:')}
        </Typography>
        {finding.turns.map((id) => (
          <BaseBtn key={id} variant="tertiary" onClick={() => onOpenTurn(id)} data-testid={`agent-monitoring-cited-${id}`}>
            {turns.find((turn) => turn.id === id)?.label ?? t('features.agentMonitoring.analysis.turn', 'Turn')}
          </BaseBtn>
        ))}
      </Box>
    </Box>
  );
}

interface ProposalProps {
  readonly projectId: string;
  readonly applicationId: AgentId;
  readonly analysis: MonitoringAnalysis;
  readonly onEvaluateVersion: ((versionId: string) => void) | undefined;
}

/** Why the answering version cannot be rewritten in place, or undefined when it can. */
function inPlaceBlock(state: { readonly name: string; readonly status: string } | undefined): string | undefined {
  if (state === undefined) return t('features.agentMonitoring.analysis.inPlaceUnread', 'The pinned version could not be read, so it cannot be updated in place.');
  if (state.status === 'draft') return undefined;
  return t(
    'features.agentMonitoring.analysis.inPlaceNotDraft',
    '{{name}} is not an unreleased draft (it is {{status}}). A fix to it is saved as a new draft version, which follows the release path.',
    { name: state.name, status: state.status },
  );
}

interface InPlaceChoiceProps {
  readonly state: { readonly name: string; readonly status: string } | undefined;
  readonly blocked: string | undefined;
  readonly checked: boolean;
  readonly disabled: boolean;
  readonly onChange: (checked: boolean) => void;
}

/** Update in place is offered only for an unreleased draft; for any other version the reason is shown. */
function InPlaceChoice({ state, blocked, checked, disabled, onChange }: InPlaceChoiceProps): ReactNode {
  return (
    <>
      <FormControlLabel
        control={
          <BaseCheckbox
            checked={checked}
            disabled={blocked !== undefined || disabled}
            onChange={(event) => onChange(event.target.checked)}
            data-testid="agent-monitoring-in-place"
          />
        }
        label={t('features.agentMonitoring.analysis.inPlace', 'Update “{{name}}” in place', { name: state?.name ?? '' })}
      />
      {blocked === undefined ? null : (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-in-place-note">
          {blocked}
        </Typography>
      )}
    </>
  );
}

interface SavedProps {
  readonly inPlace: boolean;
  readonly versionId: string;
  readonly onEvaluateVersion: ((versionId: string) => void) | undefined;
}

function Saved({ inPlace, versionId, onEvaluateVersion }: SavedProps): ReactNode {
  return (
    <>
      <Alert severity="success" data-testid="agent-monitoring-fix-saved">
        {inPlace
          ? t('features.agentMonitoring.analysis.savedInPlace', 'The draft version was updated. It is not published: open the agent to test and release it.')
          : t('features.agentMonitoring.analysis.saved', 'Saved as a new draft version. It is not published: open the agent to test and release it.')}
      </Alert>
      {onEvaluateVersion === undefined ? null : (
        <Box>
          <BaseBtn variant="secondary" onClick={() => onEvaluateVersion(versionId)} data-testid="agent-monitoring-evaluate-version">
            {t('features.agentMonitoring.analysis.evaluate', 'Evaluate the new version now')}
          </BaseBtn>
        </Box>
      )}
    </>
  );
}

function Proposal({ projectId, applicationId, analysis, onEvaluateVersion }: ProposalProps): ReactNode {
  const save = useSaveInstructionDraft(projectId, applicationId);
  const fix = analysis.instruction_fix;
  const versionId = parseObjectId(analysis.version_id);
  const state = useVersionState(projectId, applicationId, versionId);
  const [inPlace, setInPlace] = useState(false);
  const blocked = inPlaceBlock(state.data);
  if (fix === null) {
    return analysis.instruction_fix_withheld === undefined ? null : (
      <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-fix-withheld">
        {withheldNote(analysis.instruction_fix_withheld)}
      </Typography>
    );
  }
  const rewrite = inPlace && blocked === undefined;
  return (
    <Box sx={proposalSx} data-testid="agent-monitoring-fix">
      <Typography variant="labelMedium">{t('features.agentMonitoring.analysis.fixTitle', 'Proposed change to the instructions')}</Typography>
      <Typography variant="bodyMedium" sx={textSx}>
        {fix.rationale}
      </Typography>
      <DiffView parts={lineDiff(analysis.current_instructions, fix.instructions)} data-testid="agent-monitoring-fix-diff" />
      {save.isSuccess ? (
        <Saved inPlace={save.variables.inPlace} versionId={save.data.id} onEvaluateVersion={onEvaluateVersion} />
      ) : (
        <>
          {save.error instanceof StaleInstructionsError ? <StaleNote current={save.error.current} /> : null}
          {save.isError && !(save.error instanceof StaleInstructionsError) ? <Alert severity="error">{monitoringError(save.error)}</Alert> : null}
          {state.isPending ? null : (
            <InPlaceChoice state={state.data} blocked={blocked} checked={inPlace} disabled={save.isPending} onChange={setInPlace} />
          )}
          <Box>
            <BaseBtn
              variant="secondary"
              disabled={save.isPending || versionId === null}
              onClick={() => {
                if (versionId !== null) {
                  save.mutate({
                    versionId,
                    instructions: fix.instructions,
                    name: `analysis-fix-${Date.now().toString(36)}`,
                    inPlace: rewrite,
                    analysed: analysis.current_instructions,
                  });
                }
              }}
              data-testid="agent-monitoring-save-fix"
            >
              {rewrite
                ? t('features.agentMonitoring.analysis.saveInPlace', 'Update this version')
                : t('features.agentMonitoring.analysis.save', 'Save as a new draft version')}
            </BaseBtn>
          </Box>
        </>
      )}
    </Box>
  );
}

export function MonitoringAnalysisSection({ projectId, applicationId, runId, isLatest, turns, onOpenTurn, onEvaluateVersion }: MonitoringAnalysisSectionProps): ReactNode {
  const analyze = useMonitoringAnalysis(projectId, applicationId);
  const analysis = analyze.data;
  return (
    <Box sx={sectionSx} data-testid="agent-monitoring-analysis">
      <Typography variant="labelMedium">{t('features.agentMonitoring.analysis.title', 'Analyze with AI')}</Typography>
      <Typography variant="bodySmall" color="role.textMuted">
        {t(
          'features.agentMonitoring.analysis.intro',
          "The model reads the judge's notes on the lowest-scoring turns of this run and suggests what to change. It costs model budget. It saves nothing by itself.",
        )}
      </Typography>
      {analyze.isPending ? <LinearProgress /> : null}
      {analyze.isError ? (
        <Alert severity="error" data-testid="agent-monitoring-analysis-error">
          {monitoringError(analyze.error)}
        </Alert>
      ) : null}
      {analysis === undefined ? (
        isLatest ? (
          <Box>
            <BaseBtn variant="secondary" disabled={analyze.isPending} onClick={() => analyze.mutate(runId)} data-testid="agent-monitoring-analyze">
              {t('features.agentMonitoring.analysis.start', 'Analyze with AI')}
            </BaseBtn>
          </Box>
        ) : (
          <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-analysis-not-latest">
            {t('features.agentMonitoring.analysis.notLatest', 'Only the newest run on chat history can be analysed. Open that run to analyse it.')}
          </Typography>
        )
      ) : (
        <>
          <Typography variant="bodySmall" color="role.textMuted">
            {t('features.agentMonitoring.analysis.basedOn', 'Based on the {{used}} lowest of {{considered}} judged turns.', {
              used: analysis.used_turns,
              considered: analysis.considered_turns,
            })}
          </Typography>
          <Typography variant="bodyMedium" sx={textSx} data-testid="agent-monitoring-analysis-summary">
            {analysis.summary}
          </Typography>
          {analysis.findings.length === 0 ? (
            <Typography variant="bodySmall" color="role.textMuted">
              {t('features.agentMonitoring.analysis.noFindings', 'No finding is backed by the turns that were read.')}
            </Typography>
          ) : (
            analysis.findings.map((finding) => <Finding key={finding.rank} finding={finding} turns={turns} onOpenTurn={onOpenTurn} />)
          )}
          <Proposal projectId={projectId} applicationId={applicationId} analysis={analysis} onEvaluateVersion={onEvaluateVersion} />
        </>
      )}
    </Box>
  );
}

const sectionSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
  py: 1.5,
  borderTop: `1px solid ${theme.vars.palette.divider}`,
});
const findingSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 0.5 };
const citedSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1 };
const proposalSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1 };
const textSx: SxProps<Theme> = { whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' };
