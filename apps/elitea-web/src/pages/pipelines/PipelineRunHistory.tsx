import type { ReactNode } from 'react';
import { useCallback, useMemo } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { useNavigate, useParams, useSearch } from '@tanstack/react-router';

import { RunHistoryPanel } from '@/entities/run-history';
import { t } from '@/shared/i18n';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { pageSx } from '@/widgets/page-header';

import { pipelineDetailDisplayName } from './lib/editPipelineMappers';
import { useEditPipelineData } from './lib/useEditPipelineData';
import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { EditPipelineNotFound } from './ui/EditPipelineNotFound';
import { wireId } from '@elitea/client-core/ids';

const bodySx: SxProps<Theme> = { flex: 1, minHeight: 0, overflowY: 'auto', padding: 3 };

interface PipelineRunHistoryParams {
  readonly tab?: string;
  readonly agentId?: string;
}

/**
 * The pipeline's Run history as a page of its own, `/pipelines/:tab/:agentId/history` (#3894): v1 opens its
 * History icon on a separate `/history` page, so the editor and its test conversation are not in the way, and
 * the page can be linked to. The panel is the editor's Test history (`entities/run-history`): a table of the
 * runs by saved version with their input, response and trace. Closing it goes back to the editor.
 */
export function PipelineRunHistory(): ReactNode {
  const projectId = useSelectedProjectId();
  const params = useParams({ strict: false }) as PipelineRunHistoryParams;
  const search = useSearch({ strict: false }) as { readonly version?: string };
  const navigate = useNavigate();
  const applicationId = params.agentId !== undefined && /^\d+$/.test(params.agentId) ? wireId(params.agentId) : undefined;
  const { detail, versions, isDetailNotFound } = useEditPipelineData(projectId, applicationId, undefined);
  const tab = params.tab ?? 'latest';

  const editorPath = `/pipelines/${tab}/${params.agentId ?? ''}${search.version === undefined ? '' : `/${search.version}`}`;
  const name = detail ? pipelineDetailDisplayName(detail) : t('pages.pipelines.editPipeline.title', 'Pipeline');
  usePageCrumbs([{ label: name, to: editorPath }, { label: t('pages.pipelines.runHistory.title', 'Run history') }]);

  const versionNames = useMemo(() => versions.map((version) => ({ id: version.id, name: version.name })), [versions]);
  const handleClose = useCallback(() => {
    // Back to the version the editor had open, when it was told.
    void navigate({ to: editorPath });
  }, [navigate, editorPath]);

  if (isDetailNotFound) return <EditPipelineNotFound kind="pipeline" />;
  return (
    <Box sx={pageSx} data-testid="pipeline-run-history-page">
      <Box sx={bodySx}>
        <RunHistoryPanel
          projectId={projectId}
          entityName="application"
          editorTest
          entityId={applicationId}
          versions={versionNames}
          onClose={handleClose}
        />
      </Box>
    </Box>
  );
}
