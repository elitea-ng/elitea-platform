/**
 * The Evaluation tab's own sub-navigation: Library, Datasets, Runs.
 *
 * THREE ENTRIES NOW, AND ONE BEFORE. The tab strip that mounts this used to say
 * "ONE TAB, NOT THREE ... only the Library has a backend in this release", and
 * that was true of slice 1. Slice 2 (#617) serves the dataset, the run and the
 * scorecard, so Datasets and Runs have backends and appear. The reference's
 * fourth entry — Suite config — still does not: there is no suite table, and a
 * sub-tab that renders an empty panel is indistinguishable, to the person
 * looking at it, from a feature that is broken.
 *
 * EACH PANEL IS UNMOUNTED WHEN IT IS NOT SELECTED, unlike the agent editor's
 * outer strip. The outer one keeps the configuration panel mounted because it
 * holds unsaved edits; nothing here does. Unmounting stops the run poll when
 * the person is not looking at it, which is the difference between a request
 * every three seconds and a request every three seconds for the rest of the
 * session.
 */
import { useState, type ReactNode, type SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';

import { RequestPublishSlot, type RenderRequestPublish } from '../model/requestPublishSlot';

import { EvaluationDatasetsView } from './EvaluationDatasetsView';
import { EvaluationLibraryView } from './EvaluationLibraryView';
import { EvaluationRunsView, type EvaluationRunsViewProps } from './EvaluationRunsView';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

const EVALUATION_VIEWS = {
  library: 'library',
  datasets: 'datasets',
  runs: 'runs',
} as const;
type EvaluationView = (typeof EVALUATION_VIEWS)[keyof typeof EVALUATION_VIEWS];

const stripSx: SxProps<Theme> = { marginBottom: '0.75rem' };

export interface EvaluationPanelProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  /** The version a run scores and Build with AI reads. `undefined` disables the start control with a stated reason. */
  readonly applicationVersionId: VersionId | undefined;
  /** Renders the change-request dialog for a draft Enhance with AI created; see `requestPublishSlot`. */
  readonly renderRequestPublish?: RenderRequestPublish;
  /** Open on Runs: the way back from the Analytics page of a run. */
  readonly startOnRuns?: boolean | undefined;
  /** The agent's versions, to name the one a run scored. */
  readonly versions?: EvaluationRunsViewProps['versions'];
  /** Opens the Analytics page of a run; it has its own address. */
  readonly onOpenAnalytics?: EvaluationRunsViewProps['onOpenAnalytics'];
}

export function EvaluationPanel(props: EvaluationPanelProps): ReactNode {
  const { projectId, applicationId, applicationVersionId, renderRequestPublish, startOnRuns, versions, onOpenAnalytics } = props;
  const [view, setView] = useState<EvaluationView>(startOnRuns === true ? EVALUATION_VIEWS.runs : EVALUATION_VIEWS.library);

  const handleChange = (_event: SyntheticEvent, value: EvaluationView): void => setView(value);

  return (
    <RequestPublishSlot.Provider value={renderRequestPublish}>
      <Box data-testid="evaluation-panel">
        <BaseTabs
          sx={stripSx}
          value={view}
          onChange={handleChange}
          aria-label={t('features.agentEvaluation.views.label', 'Evaluation sections')}
        >
          <BaseTab
            value={EVALUATION_VIEWS.library}
            label={t('features.agentEvaluation.views.library', 'Library')}
            data-testid="evaluation-view-library"
          />
          <BaseTab
            value={EVALUATION_VIEWS.datasets}
            label={t('features.agentEvaluation.views.datasets', 'Datasets')}
            data-testid="evaluation-view-datasets"
          />
          <BaseTab
            value={EVALUATION_VIEWS.runs}
            label={t('features.agentEvaluation.views.runs', 'Runs')}
            data-testid="evaluation-view-runs"
          />
        </BaseTabs>

        {view === EVALUATION_VIEWS.library && (
          <EvaluationLibraryView
            projectId={projectId}
            applicationId={applicationId}
            applicationVersionId={applicationVersionId}
          />
        )}
        {view === EVALUATION_VIEWS.datasets && (
          <EvaluationDatasetsView projectId={projectId} applicationId={applicationId} />
        )}
        {view === EVALUATION_VIEWS.runs && (
          <EvaluationRunsView
            projectId={projectId}
            applicationId={applicationId}
            applicationVersionId={applicationVersionId}
            versions={versions}
            onOpenAnalytics={onOpenAnalytics}
          />
        )}
      </Box>
    </RequestPublishSlot.Provider>
  );
}
