import { t } from '@/shared/i18n';
import { toolkitTypeUnavailableReason } from '@/shared/lib/toolkitTypeAvailability';

import { getAgentDisabledReason } from './agentNesting.helpers';
import { getAttachmentRefName, isApplicationTool } from './pipelineToolUsage.helpers';
import { PICKER_KINDS } from './toolPicker.constants';
import type {
  ApplicationListRow,
  GetToolkitNameFn,
  PickerItem,
  PickerKind,
  PickerToolEntry,
  ToolkitListRow,
} from './toolPicker.types';
import type { AgentId } from '@elitea/client-core/ids';

export function DUPLICATE_NAME_REASON(name: string): string {
  return `Another toolkit is also named "${name}". Nodes bind toolkits by name, so rename one of them to use it.`;
}

export function INTERRUPT_REASON(name: string): string {
  return `The ${name} pipeline can't be used as it contains interruptions in subgraphs, which are not allowed.`;
}

export function DUPLICATE_APPLICATION_NAME_REASON(name: string): string {
  return `The pipeline already uses another agent or pipeline named "${name}". Nodes bind them by name, so rename one of them to use it.`;
}

function matchesQuery(item: Pick<PickerItem, 'label' | 'name'>, query: string): boolean {
  const text = query.trim().toLowerCase();
  if (!text) return true;
  return [item.label, item.name].some((value) => value.toLowerCase().includes(text));
}

export interface BuildToolkitPickerItemsParams {
  readonly rows?: readonly ToolkitListRow[] | undefined;
  readonly attachedTools?: readonly PickerToolEntry[] | undefined;
  readonly usedNames?: ReadonlySet<string> | undefined;
  readonly query?: string | undefined;
  readonly getToolkitName?: GetToolkitNameFn | undefined;
  readonly getLabel?: ((source: PickerToolEntry | ToolkitListRow) => string) | undefined;
}

/**
 * Picker items for toolkits or MCPs. Toolkits used by the pipeline nodes come first (from the attachments,
 * so they show even when not loaded yet); a toolkit whose name another toolkit already has is disabled.
 */
export function buildToolkitPickerItems({
  rows = [],
  attachedTools = [],
  usedNames = new Set(),
  query = '',
  getToolkitName,
  getLabel = (source) => source.name ?? '',
}: BuildToolkitPickerItemsParams): PickerItem<PickerToolEntry | ToolkitListRow>[] {
  const toItem = (
    source: PickerToolEntry | ToolkitListRow,
    isAttached: boolean,
  ): PickerItem<PickerToolEntry | ToolkitListRow> => {
    const name = getAttachmentRefName(source, getToolkitName);
    return {
      key: `toolkit:${String(source.id ?? name)}`,
      id: source.id,
      name,
      label: getLabel(source) || name,
      description: source.description ?? '',
      source,
      isAttached,
      inUse: usedNames.has(name),
      disabledReason: '',
    };
  };

  const ownerIdByName = new Map<string, number | string | undefined>();
  const claimName = (item: PickerItem<PickerToolEntry | ToolkitListRow>): boolean => {
    const ownerId = ownerIdByName.get(item.name);
    if (ownerId === undefined) {
      ownerIdByName.set(item.name, item.id);
      return true;
    }
    return ownerId === item.id;
  };

  const attachedItems = attachedTools
    .filter((tool) => !isApplicationTool(tool))
    .map((tool) => toItem(tool, true));
  attachedItems.forEach(claimName);
  const attachedIds = new Set(attachedItems.map((item) => item.id));

  const pinned = attachedItems.filter((item) => item.inUse && matchesQuery(item, query));
  const listed = rows
    .filter((row) => !attachedIds.has(row.id) || !usedNames.has(getAttachmentRefName(row, getToolkitName)))
    .map((row) => {
      const item: PickerItem<PickerToolEntry | ToolkitListRow> = {
        ...toItem(row, attachedIds.has(row.id)),
        inUse: false,
      };
      return claimName(item) ? item : { ...item, disabledReason: DUPLICATE_NAME_REASON(item.name) };
    });

  return [...pinned, ...listed];
}

/** What the pipeline pickers know of the type catalogue's worker verdict (#3998). */
export interface ToolkitAvailability {
  /** The catalogue, or `undefined` before it answers (or when its read failed). */
  readonly schemas: Readonly<Record<string, unknown>> | undefined;
  /** The catalogue read is still in flight: no row can be judged yet. */
  readonly pending: boolean;
}

/**
 * #3998 (the pipeline half of #3982): a toolkit or MCP whose TYPE the agent
 * worker cannot run is listed disabled with the type catalogue's reason, so a
 * node cannot bind it and have the run skip it. The catalogue is the server's
 * one answer (`shared/lib/toolkitTypeAvailability.ts`); nothing here names a
 * type, so a type the worker snapshot learns loses the mark on its own.
 *
 * Until the catalogue answers, a row is not offered either, so a fast click
 * cannot bind a toolkit the answer would refuse. A failed read offers it: the
 * server's verdict, not the client, is the gate.
 *
 * `isKept` leaves a row selectable (the multi-picker's toggle takes a picked
 * one off); it still carries the reason as a `notice`. A row already disabled
 * keeps its own reason.
 */
export function markUnavailableToolkitItems<TItem extends PickerItem<PickerToolEntry | ToolkitListRow>>(
  items: readonly TItem[],
  availability: ToolkitAvailability,
  isKept: (item: TItem) => boolean = () => false,
): TItem[] {
  return items.map((item) => {
    if (item.disabledReason !== '') return item;
    const kept = isKept(item);
    if (availability.pending) {
      return kept ? item : { ...item, disabledReason: t('pipelines.toolPicker.checkingAvailability', 'Checking whether this toolkit can run…') };
    }
    const reason = toolkitTypeUnavailableReason(availability.schemas, item.source.type);
    if (reason === undefined) return item;
    return kept ? { ...item, notice: reason } : { ...item, disabledReason: reason };
  });
}

/**
 * #3998: why the agent worker will skip a pipeline attachment, for the banner on its card, or
 * `undefined` when it will run. An agent or pipeline attachment has no toolkit type to ask about.
 */
export function attachmentUnavailableReason(
  toolkitTypeSchemas: Readonly<Record<string, unknown>> | undefined,
  kind: PickerKind,
  toolkitType: string | undefined,
): string | undefined {
  if (kind === PICKER_KINDS.agent || kind === PICKER_KINDS.pipeline) return undefined;
  return toolkitTypeUnavailableReason(toolkitTypeSchemas, toolkitType);
}

export interface BuildApplicationPickerItemsParams {
  readonly rows?: readonly ApplicationListRow[] | undefined;
  readonly attachedTools?: readonly PickerToolEntry[] | undefined;
  readonly allAttachedTools?: readonly PickerToolEntry[] | undefined;
  readonly usedNames?: ReadonlySet<string> | undefined;
  readonly query?: string | undefined;
  readonly excludeId?: number | string | undefined;
  readonly hostTier?: number | undefined;
}

/**
 * Picker items for agents or pipelines; the pipeline being edited is left out and
 * Swarm / over-nested / interrupting / duplicate-named candidates are disabled with a reason.
 */
export function buildApplicationPickerItems({
  rows = [],
  attachedTools = [],
  allAttachedTools = attachedTools,
  usedNames = new Set(),
  query = '',
  excludeId,
  hostTier,
}: BuildApplicationPickerItemsParams): PickerItem<PickerToolEntry | ApplicationListRow>[] {
  const attachedIdByName = new Map<string, AgentId | undefined>(
    allAttachedTools
      .filter(isApplicationTool)
      .map((tool) => [tool.name ?? '', tool.settings?.application_id]),
  );

  const getDisabledReason = (row: ApplicationListRow): string => {
    if (row.has_interrupt) return INTERRUPT_REASON(row.name);
    const agentReason = getAgentDisabledReason(row, hostTier);
    if (agentReason) return agentReason;
    const attachedId = attachedIdByName.get(row.name);
    return attachedId !== undefined && attachedId !== row.id
      ? DUPLICATE_APPLICATION_NAME_REASON(row.name)
      : '';
  };

  const pinned: PickerItem<PickerToolEntry | ApplicationListRow>[] = attachedTools
    .filter((tool) => isApplicationTool(tool) && Boolean(tool.name) && usedNames.has(tool.name ?? ''))
    .map((tool) => ({
      key: `application:${String(tool.settings?.application_id ?? tool.id ?? tool.name ?? '')}`,
      id: tool.settings?.application_id,
      name: tool.name ?? '',
      label: tool.name ?? '',
      description: tool.description ?? '',
      iconMeta: tool.icon_meta,
      source: tool,
      isAttached: true,
      inUse: true,
      disabledReason: '',
    }))
    .filter((item) => matchesQuery(item, query));

  const pinnedIds = new Set(pinned.map((item) => item.id));

  const listed: PickerItem<PickerToolEntry | ApplicationListRow>[] = rows
    .filter((row) => row.id !== excludeId && !pinnedIds.has(row.id))
    .map((row) => ({
      key: `application:${String(row.id)}`,
      id: row.id,
      name: row.name,
      label: row.name,
      description: row.description ?? '',
      iconMeta: row.icon_meta,
      source: row,
      isAttached: false,
      inUse: false,
      disabledReason: getDisabledReason(row),
    }));

  return [...pinned, ...listed];
}
