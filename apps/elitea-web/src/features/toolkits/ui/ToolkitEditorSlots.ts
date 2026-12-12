import type { ToolBaseSlots } from './form/ToolBase/ToolBase.types';
import type { ToolkitFormEditDetail } from './form/ToolkitForm/ToolkitForm';

/**
 * Builds `ToolkitForm`'s `slots` for the detail the inline editor is editing:
 * the same inputs the Toolkits pages pass to theirs. The credential picker and
 * the MCP Load Tools action come from other slices, which this slice may not
 * import, so the chat's composition root supplies the hook (issue 3538).
 */
export type UseToolkitFormSlots = (params: {
  readonly projectId: string | undefined;
  readonly editToolDetail: ToolkitFormEditDetail | null;
  readonly onChangeToolDetail: (updater: (prev: ToolkitFormEditDetail | null) => ToolkitFormEditDetail | null) => void;
}) => ToolBaseSlots | undefined;
