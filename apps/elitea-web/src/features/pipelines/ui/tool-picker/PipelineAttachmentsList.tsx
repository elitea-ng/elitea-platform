import { memo, useCallback, useMemo, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { useIsMcpVisible } from '../../api/useIsMcpVisible';
import { useGetToolkitNameFromSchema } from '../../lib/flow-editor/hooks/useGetToolkitNameFromSchema';
import { useToolkitTypeSchemas } from '../../lib/flow-editor/hooks/useToolkitTypeSchemas';
import { getAttachmentKey } from '../../lib/tool-picker/attachmentDiff.helpers';
import { collectToolReferences, groupAttachmentsByKind } from '../../lib/tool-picker/pipelineToolUsage.helpers';
import { attachmentUnavailableReason } from '../../lib/tool-picker/pickerItems.helpers';
import { PICKER_KINDS } from '../../lib/tool-picker/toolPicker.constants';
import type { PickerToolEntry, PipelineYamlDocument } from '../../lib/tool-picker/toolPicker.types';
import { useIsVersionLocked } from '../../lib/tool-picker/useIsVersionLocked';
import { useFlowNodeSelector } from '../../model/flowNodeSelectorStore';
import { usePipelineAttachmentsStore } from '../../model/pipelineAttachmentsStore';
import { useReconciledTools } from '../../model/usePipelineAttachmentsPlane';
import { usePipelineYamlStore } from '../../model/pipelineYamlStore';
import { PipelineToolCard } from './PipelineToolCard';
import type { ToolkitId } from '@elitea/client-core/ids';

export interface PipelineAttachmentsListProps {
  readonly projectId: string | undefined;
  readonly versionStatus: string | undefined;
  readonly attachmentToolkitId: ToolkitId | string | undefined;
  readonly disabled: boolean;
}

const listSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing(1),
});

/**
 * The pipeline's attachments, as the nodes picked them (issues 3541, 3545): toolkits, MCPs, agents,
 * then pipelines, each with the nodes that use it. Read-only apart from removing an attachment no
 * node uses (one stored before tools came from the nodes); the change is applied on Save.
 */
export const PipelineAttachmentsList = memo(function PipelineAttachmentsList({
  projectId,
  versionStatus,
  attachmentToolkitId,
  disabled,
}: PipelineAttachmentsListProps): ReactNode {
  const setTools = usePipelineAttachmentsStore((state) => state.setTools);
  const yamlJsonObject = usePipelineYamlStore((state) => state.yamlJsonObject) as PipelineYamlDocument;
  const isMcpVisible = useIsMcpVisible();
  // The canvas's select callback; a "Used by" chip selects its node (#3783 follow-up).
  const selectNode = useFlowNodeSelector();
  const isVersionLocked = useIsVersionLocked(versionStatus);
  const { toolkitTypeSchemas } = useToolkitTypeSchemas(projectId);
  const { getToolkitNameFromSchema } = useGetToolkitNameFromSchema(toolkitTypeSchemas);
  // Matched to the live YAML: a pick no node uses any more is not listed (issue 3545).
  const tools = useReconciledTools(getToolkitNameFromSchema);

  const groups = useMemo(
    () =>
      groupAttachmentsByKind({
        tools,
        refs: collectToolReferences(yamlJsonObject),
        getToolkitName: getToolkitNameFromSchema,
        hiddenKinds: isMcpVisible ? [] : [PICKER_KINDS.mcp],
        hiddenToolIds: attachmentToolkitId === undefined ? [] : [attachmentToolkitId],
      }),
    [attachmentToolkitId, getToolkitNameFromSchema, isMcpVisible, tools, yamlJsonObject],
  );

  const onRemove = useCallback(
    (tool: PickerToolEntry) => {
      const key = getAttachmentKey(tool);
      setTools(usePipelineAttachmentsStore.getState().tools.filter((item) => getAttachmentKey(item) !== key));
    },
    [setTools],
  );
  const canRemove = !disabled && !isVersionLocked;

  if (groups.length === 0) {
    return (
      <Typography variant="bodySmall" color="role.textMuted" data-testid="pipeline-tools-section-empty">
        {t('pipelines.toolPicker.toolsSectionEmpty', 'Tools you select in nodes will appear here.')}
      </Typography>
    );
  }
  return (
    <Box sx={listSx} data-testid="pipeline-tools-list">
      {groups.flatMap((group) =>
        group.items.map((item) => (
          <PipelineToolCard
            key={item.key}
            tool={item.tool}
            kind={item.kind}
            usedBy={item.usedBy}
            onSelectNode={selectNode ?? undefined}
            projectId={projectId}
            unavailableReason={attachmentUnavailableReason(toolkitTypeSchemas, item.kind, item.tool.type)}
            onRemove={canRemove && item.usedBy.length === 0 ? onRemove : undefined}
          />
        )),
      )}
    </Box>
  );
});
