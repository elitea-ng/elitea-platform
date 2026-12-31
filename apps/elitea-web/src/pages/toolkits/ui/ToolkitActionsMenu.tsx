import type { ReactNode } from 'react';
import { useState } from 'react';

import SvgIcon from '@mui/material/SvgIcon';

import { useEntityFolderMutations, useEntityPins } from '@/entities/entity-folder';
import { useForkFlow } from '@/features/agent-lifecycle';
import { ToolkitsControls, useDeleteToolkit, useExportToolkit } from '@/features/toolkits';
import type { ToolkitInstance } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { ViewMode } from '@/shared/lib/enums';
import { CopyLinkIcon } from '@/shared/ui/icons/copy-link-icon';
import { DeleteIcon } from '@/shared/ui/icons/delete-icon';
import { DownloadIcon } from '@/shared/ui/icons/download-icon';
import { ForkIcon } from '@/shared/ui/icons/fork-icon';
import { PinIcon } from '@/shared/ui/icons/pin-icon';
import { useCopyLinkMenuItem } from '@/shared/ui/ControlsDropdown';
import type { ControlsDropdownItem } from '@/shared/ui/ControlsDropdown';
import { ErrorToast } from '@/shared/ui/ErrorToast';
import { useIsSelectedProjectPublic } from '@/widgets/sidebar';

import { useForkTargetProjects } from '../lib/useForkTargetProjects';
import { useSelectedProjectId } from '../lib/useSelectedProjectId';
import { useToolkitActionPermissions } from '../lib/useToolkitHeaderActions';
import { useToolkitDeleteFlow } from '../lib/useToolkitDeleteFlow';

interface ToolkitActionsMenuProps {
  readonly toolkitId: string;
  readonly detail: ToolkitInstance | undefined;
  readonly isMCP: boolean;
}

/**
 * The More actions menu of the toolkit and MCP page (#4978): Export, Fork, Copy
 * link, Pin and Delete, in the order of the earlier app. Export and
 * Delete were icon buttons beside the menu; each action has one place now, here.
 *
 * - **Export** and **Delete** keep their permission gates and their dialogs
 *   (Delete still asks for the toolkit's name). Neither shows a credential:
 *   the export document is the one the server writes without them.
 * - **Fork** copies the toolkit into another project, without its credentials,
 *   through the one Fork dialog every page shares. It is offered to a caller who
 *   holds the fork permission.
 * - **Pin** is the caller's own pin, the one the list card shows; it is
 *   not offered in the public project, whose lists have no pins.
 */
export function ToolkitActionsMenu({ toolkitId, detail, isMCP }: ToolkitActionsMenuProps): ReactNode {
  const projectId = useSelectedProjectId();
  const name = detail?.name;
  const { canExport, canDelete, canFork } = useToolkitActionPermissions(projectId);
  const [exportError, setExportError] = useState(false);
  const exporting = useExportToolkit({ toolkitId, name, onError: () => setExportError(true) });
  const deleteFlow = useToolkitDeleteFlow(isMCP, projectId, detail);
  const deleting = useDeleteToolkit({ toolkitId, name, onDeleted: deleteFlow.onDeleted, onError: deleteFlow.onError });
  const fork = useForkFlow({
    kind: 'toolkit',
    projectId,
    entityId: toolkitId,
    entityName: name ?? '',
    projects: useForkTargetProjects(projectId),
    link: isMCP ? 'mcps' : 'toolkits',
  });
  const copyLink = useCopyLinkMenuItem(projectId);
  const pinItem = usePinItem(projectId, toolkitId, isMCP);

  const items: ControlsDropdownItem[] = [
    {
      key: 'export',
      label: t('skills.list.export', 'Export'),
      icon: <MenuIcon icon={DownloadIcon} />,
      disabled: !canExport || exporting.isExporting,
      onClick: exporting.exportToolkit,
    },
    ...(canFork
      ? [{ key: 'fork', label: t('features.agentLifecycle.menu.fork', 'Fork'), icon: <MenuIcon icon={ForkIcon} />, onClick: fork.start }]
      : []),
    ...copyLink.map((item) => ({ ...item, icon: <MenuIcon icon={CopyLinkIcon} /> })),
    ...(pinItem === undefined ? [] : [pinItem]),
    {
      key: 'delete',
      label: t('common.delete', 'Delete'),
      icon: <MenuIcon icon={DeleteIcon} />,
      disabled: !canDelete || deleting.isDeleting,
      onClick: deleting.requestDelete,
    },
  ];

  return (
    <>
      <ToolkitsControls viewMode={ViewMode.Owner} menuItems={items} />
      {deleting.modal}
      {fork.dialog}
      <ErrorToast message={deleteFlow.error} onClose={deleteFlow.clearError} testId="toolkit-delete-error" />
      <ErrorToast
        message={exportError ? t('pages.toolkits.editToolkit.exportFailed', 'The toolkit could not be exported.') : undefined}
        onClose={() => setExportError(false)}
        testId="toolkit-export-error"
      />
    </>
  );
}

function MenuIcon({ icon }: { readonly icon: typeof DeleteIcon }): ReactNode {
  return <SvgIcon component={icon} inheritViewBox fontSize="small" />;
}

/** Pin to top, or Unpin when the caller pinned it already. Absent in the public project. */
function usePinItem(projectId: string | undefined, toolkitId: string, isMCP: boolean): ControlsDropdownItem | undefined {
  const isPublic = useIsSelectedProjectPublic(projectId);
  const kind = isMCP ? 'mcp' : 'toolkit';
  const pinned = useEntityPins(isPublic ? undefined : projectId, kind).data?.some((id) => String(id) === toolkitId) === true;
  const { pin } = useEntityFolderMutations(projectId, kind);
  if (isPublic) return undefined;
  return {
    key: 'pin',
    label: pinned ? t('widgets.entityFolders.unpinShort', 'Unpin') : t('widgets.entityFolders.pinShort', 'Pin'),
    icon: <MenuIcon icon={PinIcon} />,
    onClick: () => pin.mutate({ entityId: toolkitId, pinned: !pinned }),
  };
}
