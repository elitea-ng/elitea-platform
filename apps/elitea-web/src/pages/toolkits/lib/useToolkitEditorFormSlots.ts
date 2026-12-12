import { useMemo } from 'react';

import type { ToolkitEditorDeps } from '@/features/toolkits';

import { useToolkitCredentialPickerSlot } from './credentialPickerSlots';
import { SHAREPOINT_AUTH_MODALS } from './sharepointAuthModals';
import { useMcpLoadTools } from './useMcpLoadTools';

type UseToolkitFormSlots = NonNullable<ToolkitEditorDeps['useFormSlots']>;

/**
 * The slots the chat's inline toolkit editor hands its form: the same ones
 * `CreateToolkit.tsx` builds for the Toolkits page (credential picker,
 * SharePoint login modals, MCP "Load Tools").
 *
 * The chat editor rendered `ToolkitForm` with none of them, so an MCP made
 * from the chat's "+" > Create MCP kept Load Tools disabled and was saved with
 * no tools (issue 3538). `features/toolkits` may not import `features/mcps` or
 * `features/credentials`, so the editor takes this hook through
 * `deps.useFormSlots` and `processes/chat` supplies it.
 *
 * No credential refusal sink is passed: the chat editor has no save gate that
 * would read one (`EditToolkit.tsx`'s `reportCredentialRefusal` belongs to that
 * page's save controls). A refused credential is still answered by the save's
 * own server refusal, which `ToolkitEditor` paints on the fields (#613).
 */
export const useToolkitEditorFormSlots: UseToolkitFormSlots = ({ projectId, editToolDetail, onChangeToolDetail }) => {
  // A detail with no id is still being created: the picker then pre-selects the only saved credential (#953).
  const renderCredentialPicker = useToolkitCredentialPickerSlot(projectId, undefined, editToolDetail?.id === undefined);
  const mcpLoadTools = useMcpLoadTools({ projectId, editToolDetail, onChangeToolDetail });
  return useMemo(
    () => ({
      sharepointAuthModals: SHAREPOINT_AUTH_MODALS,
      renderCredentialPicker,
      ...(mcpLoadTools !== undefined && { toolActionsExtra: mcpLoadTools, mcpAuthStatus: mcpLoadTools.mcpAuthStatus }),
    }),
    [renderCredentialPicker, mcpLoadTools],
  );
};
