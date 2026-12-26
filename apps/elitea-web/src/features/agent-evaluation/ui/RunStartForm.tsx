/**
 * Start one evaluation run: pick a dataset, pick the dimensions, optionally
 * pick saved run limits, go.
 *
 * The dimensions are chosen here and the server freezes their own defaults into
 * the run's snapshot. The limits picker appears only when the project has saved
 * limits (RunSuitesPanel); the chosen suite's limits are frozen into the run.
 *
 * THE START BUTTON IS DISABLED WITH A STATED REASON, never silently. A run
 * needs a version, a dataset with at least one case, and at least one
 * dimension the run can score (`ai` or `human`); a button that does nothing when pressed is how each of those
 * reads as a broken feature.
 */
import { useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalDataset, EvalRun, EvalRunStartRequest, EvalSuite } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { runErrorMessage } from '../lib/evaluationError';
import { estimateRequest } from '../lib/runEstimate';
import type { ExecutionMode } from '../lib/suiteForm';
import { EVAL_ENGINE, type EvalDimension } from '../model/types';
import { RunEstimatePanel } from './RunEstimatePanel';
import { type AgentId, type VersionId } from '@elitea/client-core/ids';

const formSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: '0.5rem',
  padding: '0.75rem',
  border: 1,
  borderColor: 'divider',
  borderRadius: 'var(--el-shape-radiusSm, 4px)',
};

/** The server's own bound (`MaxDimensionsPerRun`). Stated here so the form refuses before the request does. */
const MAX_DIMENSIONS_PER_RUN = 5;

export interface RunStartFormProps {
  readonly projectId: string | undefined;
  /** The agent's runs, newest first: what the estimate is based on. `undefined` until they are read. */
  readonly runs: readonly EvalRun[] | undefined;
  readonly datasets: readonly EvalDataset[];
  /** Already filtered by the caller to what a run can score: the ai and human engines. */
  readonly dimensions: readonly EvalDimension[];
  /** Saved run limits. Empty hides the picker. */
  readonly suites: readonly EvalSuite[];
  readonly applicationId: AgentId | undefined;
  readonly applicationVersionId: VersionId | undefined;
  readonly isStarting: boolean;
  readonly error: unknown;
  readonly onStart: (input: EvalRunStartRequest) => void;
}

/**
 * Why the form cannot be submitted, or `undefined`.
 *
 * The REASON is rendered, not only used to disable the button: "disabled" is
 * true for four different causes, and a person needs to know which one they are
 * looking at. `EvaluationRunsView.test.tsx` asserts on the rendered text for
 * that reason rather than on the disabled attribute.
 */
function runStartBlockedReason(props: {
  readonly datasetId: string;
  readonly dimensionIds: readonly string[];
  readonly datasets: readonly EvalDataset[];
  readonly applicationVersionId: VersionId | undefined;
}): string | undefined {
  if (props.applicationVersionId === undefined) {
    return t(
      'features.agentEvaluation.runs.needVersion',
      'Save this agent before running an evaluation: a run scores one specific version.',
    );
  }
  if (props.datasetId === '') {
    return t('features.agentEvaluation.runs.needDataset', 'Choose a dataset.');
  }
  const dataset = props.datasets.find((entry) => entry.id === props.datasetId);
  if (dataset !== undefined && dataset.case_count === 0) {
    return t(
      'features.agentEvaluation.runs.needCases',
      'This dataset has no cases. Add at least one before starting a run.',
    );
  }
  // Every case excluded: the dataset has cases and nothing to run. The server
  // refuses this start with a 422, so the form says so before the request.
  if (dataset !== undefined && dataset.active_case_count === 0) {
    return t(
      'features.agentEvaluation.runs.allCasesExcluded',
      'Every case in this dataset is excluded. Include at least one before starting a run.',
    );
  }
  if (props.dimensionIds.length === 0) {
    return t('features.agentEvaluation.runs.needDimension', 'Choose at least one dimension to score against.');
  }
  if (props.dimensionIds.length > MAX_DIMENSIONS_PER_RUN) {
    return t(
      'features.agentEvaluation.runs.tooManyDimensions',
      'A run may score against at most {{max}} dimensions.',
      { max: MAX_DIMENSIONS_PER_RUN },
    );
  }
  return undefined;
}

export function RunStartForm(props: RunStartFormProps): ReactNode {
  const { projectId, runs, datasets, dimensions, suites, applicationId, applicationVersionId } = props;
  const { isStarting, error, onStart } = props;
  const [datasetId, setDatasetId] = useState('');
  const [dimensionIds, setDimensionIds] = useState<string[]>([]);
  const [chosenSuiteId, setChosenSuiteId] = useState('');
  // '' keeps what the saved limits say, and one model call without any.
  const [mode, setMode] = useState<ExecutionMode | ''>('');
  // A suite deleted while chosen is no longer a choice: the select would show
  // blank and the start would send an id the server answers 404 to.
  const suiteId = suites.some((suite) => suite.id === chosenSuiteId) ? chosenSuiteId : '';

  const blockedReason = runStartBlockedReason({ datasetId, dimensionIds, datasets, applicationVersionId });
  // The SERVER's own refusal wins. A 501 names which engine a dimension needs
  // and why this release does not serve it; the transport message would say
  // only "501 from …", which nobody can act on. See lib/evaluationError.ts.
  const startError = runErrorMessage(error);

  const estimate = useMemo(
    () =>
      estimateRequest({
        dataset: datasets.find((dataset) => dataset.id === datasetId),
        dimensionIds,
        dimensions,
        mode,
        suite: suites.find((suite) => suite.id === suiteId),
        versionId: applicationVersionId,
      }),
    [datasets, datasetId, dimensionIds, dimensions, mode, suites, suiteId, applicationVersionId],
  );

  const toggle = (id: string): void => {
    setDimensionIds((previous) =>
      previous.includes(id) ? previous.filter((entry) => entry !== id) : [...previous, id],
    );
  };

  return (
    <Box sx={formSx} data-testid="run-start-form">
      <TextField
        select
        fullWidth
        label={t('features.agentEvaluation.runs.datasetLabel', 'Dataset')}
        value={datasetId}
        slotProps={{ htmlInput: { 'data-testid': 'run-dataset-select' } }}
        onChange={(event) => setDatasetId(event.target.value)}
      >
        {datasets.map((dataset) => (
          <MenuItem key={dataset.id} value={dataset.id}>
            {dataset.name}
          </MenuItem>
        ))}
      </TextField>

      {suites.length > 0 && (
        <TextField
          select
          fullWidth
          label={t('features.agentEvaluation.runs.limitsLabel', 'Run limits')}
          value={suiteId}
          slotProps={{ htmlInput: { 'data-testid': 'run-suite-select' } }}
          onChange={(event) => setChosenSuiteId(event.target.value)}
        >
          <MenuItem value="">{t('features.agentEvaluation.runs.noLimits', 'No limits')}</MenuItem>
          {suites.map((suite) => (
            <MenuItem key={suite.id} value={suite.id}>
              {suite.name}
            </MenuItem>
          ))}
        </TextField>
      )}

      <TextField
        select
        fullWidth
        label={t('features.agentEvaluation.runs.modeLabel', 'How a case runs')}
        value={mode}
        slotProps={{ htmlInput: { 'data-testid': 'run-mode-select' } }}
        onChange={(event) => setMode(event.target.value as ExecutionMode | '')}
      >
        <MenuItem value="">{t('features.agentEvaluation.runs.modeDefault', 'As the saved limits set')}</MenuItem>
        <MenuItem value="predict_blocking">{t('features.agentEvaluation.runs.modeModelCall', 'One model call')}</MenuItem>
        <MenuItem value="runtime_plane">{t('features.agentEvaluation.runs.modeAgentRun', 'Agent run')}</MenuItem>
      </TextField>

      <Typography variant="bodySmall" color="text.secondary">
        {t('features.agentEvaluation.runs.dimensionsLabel', 'Score against')}
      </Typography>
      {dimensions.map((dimension) => (
        <FormControlLabel
          key={dimension.id}
          control={
            <BaseCheckbox
              checked={dimensionIds.includes(dimension.id)}
              data-testid={`run-dimension-${dimension.id}`}
              onChange={() => toggle(dimension.id)}
            />
          }
          label={dimension.name}
        />
      ))}

      {dimensions.some((dimension) => dimension.allowed_engines.includes(EVAL_ENGINE.path)) && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="run-path-rows-hint">
          {t(
            'features.agentEvaluation.runs.pathRowsHint',
            'Expected path and its three groups (Required tool calls, Forbidden tools, Tool call budget) judge the same rules. Select either Expected path or the groups, not both: the run is refused otherwise.',
          )}
        </Typography>
      )}

      <RunEstimatePanel projectId={projectId} runs={runs} request={estimate} />

      <BaseBtn
        variant="contained"
        data-testid="run-start"
        disabled={blockedReason !== undefined || isStarting}
        onClick={() => {
          if (blockedReason !== undefined || applicationVersionId === undefined) return;
          onStart({
            dataset_id: datasetId,
            application_id: applicationId ?? null,
            application_version_id: applicationVersionId,
            dimension_ids: dimensionIds,
            trigger_type: 'on_demand',
            ...(suiteId === '' ? {} : { suite_id: suiteId }),
            ...(mode === '' ? {} : { execution_mode: mode }),
          });
        }}
      >
        {t('features.agentEvaluation.runs.start', 'Run evaluation')}
      </BaseBtn>

      {(startError ?? blockedReason) !== undefined && (
        <Typography role="alert" variant="bodyMedium" component="p" color="error" data-testid="run-start-error">
          {startError ?? blockedReason}
        </Typography>
      )}
    </Box>
  );
}
