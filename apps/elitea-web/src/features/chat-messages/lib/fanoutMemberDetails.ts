interface FanoutMetaView {
  readonly kind: string;
  readonly node: string;
  readonly member: string;
  readonly ordinal: number;
  readonly total: number;
}

function readFanoutMeta(toolMeta: Readonly<Record<string, unknown>> | undefined): FanoutMetaView | undefined {
  const raw = toolMeta?.['fanout_v1'];
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) return undefined;
  const obj = raw as Readonly<Record<string, unknown>>;
  if (
    typeof obj['kind'] !== 'string' ||
    typeof obj['node'] !== 'string' ||
    typeof obj['member'] !== 'string' ||
    typeof obj['ordinal'] !== 'number' ||
    typeof obj['total'] !== 'number'
  ) {
    return undefined;
  }
  return {
    kind: obj['kind'],
    node: obj['node'],
    member: obj['member'],
    ordinal: obj['ordinal'],
    total: obj['total'],
  };
}

function readFanoutStatus(
  toolMeta: Readonly<Record<string, unknown>> | undefined,
  actionStatus: string | undefined,
  isError: boolean,
): string {
  const recorded = toolMeta?.['fanout_status'];
  if (typeof recorded === 'string' && recorded !== '') return recorded;
  if (isError || actionStatus === 'error') return 'failed';
  if (actionStatus === 'complete') return 'complete';
  if (actionStatus === 'cancelled') return 'cancelled';
  return 'running';
}

/** Plain-text preview row for a fan-out member that emitted no text delta (e.g. direct HTTP/DB branch). */
export function fanoutMemberPreview(
  toolMeta: Readonly<Record<string, unknown>> | undefined,
  actionStatus: string | undefined,
  isError: boolean,
): string {
  const meta = readFanoutMeta(toolMeta);
  if (meta === undefined) return '';
  const kindLabel = meta.kind === 'map' ? 'Map item' : 'Parallel branch';
  const stateLabel = readFanoutStatus(toolMeta, actionStatus, isError);
  return `${kindLabel} "${meta.member}" (${meta.ordinal}/${meta.total}) — ${stateLabel}`;
}

/** Formatted INPUT metadata for a fan-out member modal pane when no separate toolInputs payload exists. */
export function fanoutMemberFallbackInput(
  toolMeta: Readonly<Record<string, unknown>> | undefined,
): string {
  const meta = readFanoutMeta(toolMeta);
  if (meta === undefined) return '';
  return JSON.stringify(meta, null, 2);
}

/** Plain-text OUTPUT summary for a fan-out member modal pane when no output/content arrived. */
export function fanoutMemberFallbackOutput(
  toolMeta: Readonly<Record<string, unknown>> | undefined,
  actionStatus: string | undefined,
  isError: boolean,
): string {
  const meta = readFanoutMeta(toolMeta);
  if (meta === undefined) return '';
  const stateLabel = readFanoutStatus(toolMeta, actionStatus, isError);
  const roleLabel = meta.kind === 'map' ? 'map item' : 'parallel branch';
  const suffix = stateLabel === 'failed'
    ? ' Open Execution details or server logs for diagnostics.'
    : '';
  return `Status: ${stateLabel} (${roleLabel} "${meta.member}", ${meta.ordinal}/${meta.total}).${suffix}`;
}
