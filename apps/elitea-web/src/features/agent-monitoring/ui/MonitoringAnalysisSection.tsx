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
import type { ReactNode } from 'react';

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
import { parseObjectId, type AgentId } from '@elitea/client-core/ids';

import { monitoringError } from '../lib/monitoring';
import { useMonitoringAnalysis, useSaveInstructionDraft } from '../model/useAgentMonitoring';

interface AnalysisTurn {
  readonly id: string;
  readonly label: string;
}

export interface MonitoringAnalysisSectionProps {
  readonly projectId: string;
  readonly applicationId: AgentId;
  /** The turns of the run, to name the ones a finding cites. */
  readonly turns: readonly AnalysisTurn[];
  readonly onOpenTurn: (turnId: string) => void;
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
  return reason === 'instructions_too_long'
    ? t('features.agentMonitoring.analysis.withheldTooLong', 'The instructions are too long to rewrite here, so no new text is proposed.')
    : t('features.agentMonitoring.analysis.withheldMasked', 'The proposed text held data that looked personal, so it is not shown.');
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
}

function Proposal({ projectId, applicationId, analysis }: ProposalProps): ReactNode {
  const save = useSaveInstructionDraft(projectId, applicationId);
  const fix = analysis.instruction_fix;
  const versionId = parseObjectId(analysis.version_id);
  if (fix === null) {
    return analysis.instruction_fix_withheld === undefined ? null : (
      <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-fix-withheld">
        {withheldNote(analysis.instruction_fix_withheld)}
      </Typography>
    );
  }
  return (
    <Box sx={proposalSx} data-testid="agent-monitoring-fix">
      <Typography variant="labelMedium">{t('features.agentMonitoring.analysis.fixTitle', 'Proposed change to the instructions')}</Typography>
      <Typography variant="bodyMedium" sx={textSx}>
        {fix.rationale}
      </Typography>
      <DiffView parts={lineDiff(analysis.current_instructions, fix.instructions)} data-testid="agent-monitoring-fix-diff" />
      {save.isSuccess ? (
        <Alert severity="success" data-testid="agent-monitoring-fix-saved">
          {t('features.agentMonitoring.analysis.saved', 'Saved as a new draft version. It is not published: open the agent to test and release it.')}
        </Alert>
      ) : (
        <>
          {save.isError ? <Alert severity="error">{monitoringError(save.error)}</Alert> : null}
          <Box>
            <BaseBtn
              variant="secondary"
              disabled={save.isPending || versionId === null}
              onClick={() => {
                if (versionId !== null) {
                  save.mutate({ versionId, instructions: fix.instructions, name: `analysis-fix-${Date.now().toString(36)}` });
                }
              }}
              data-testid="agent-monitoring-save-fix"
            >
              {t('features.agentMonitoring.analysis.save', 'Save as a new draft version')}
            </BaseBtn>
          </Box>
        </>
      )}
    </Box>
  );
}

export function MonitoringAnalysisSection({ projectId, applicationId, turns, onOpenTurn }: MonitoringAnalysisSectionProps): ReactNode {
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
        <Box>
          <BaseBtn variant="secondary" disabled={analyze.isPending} onClick={() => analyze.mutate()} data-testid="agent-monitoring-analyze">
            {t('features.agentMonitoring.analysis.start', 'Analyze with AI')}
          </BaseBtn>
        </Box>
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
          <Proposal projectId={projectId} applicationId={applicationId} analysis={analysis} />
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
