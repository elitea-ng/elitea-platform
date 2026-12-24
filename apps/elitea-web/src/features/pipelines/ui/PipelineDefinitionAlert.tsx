import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import AlertTitle from '@mui/material/AlertTitle';
import Button from '@mui/material/Button';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { usePipelineDefinitionError } from '../lib/flow-editor/definitionErrorContext';
import { useFlowNodeSelector } from '../model/flowNodeSelectorStore';

const alertSx: SxProps<Theme> = { mb: 1 };

/**
 * Issue 4245: inline, non-blocking alert above the canvas with what a run would
 * refuse in the definition, in the server's words. When the answer names a node
 * and the canvas is shown, a button selects that node and centres it. Saving a
 * draft is never held back by it.
 */
export function PipelineDefinitionAlert(): ReactNode {
  const error = usePipelineDefinitionError();
  const selectNode = useFlowNodeSelector();
  if (error === null) return null;
  const nodeId = error.node;
  const action =
    nodeId !== undefined && selectNode !== null ? (
      <Button
        color="inherit"
        size="small"
        onClick={() => selectNode(nodeId)}
        data-testid="pipeline-definition-error-show-node"
      >
        {t('features.pipelines.definitionError.showNode', 'Show node')}
      </Button>
    ) : undefined;
  return (
    <Alert
      severity="error"
      sx={alertSx}
      action={action}
      data-testid="pipeline-definition-error"
    >
      <AlertTitle>{t('features.pipelines.definitionError.title', 'This pipeline cannot start')}</AlertTitle>
      {error.message}
    </Alert>
  );
}
