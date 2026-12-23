/**
 * A source's scope: the branch it reads and the include and exclude patterns
 * that select its files (issue 3889).
 *
 * THE STORED FORM IS THE ENGINE'S. `source_configs[<id>]` keeps
 * `file_patterns` and `exclude_patterns` as ONE string each, and the engine
 * splits them on commas and on line breaks (`ingest/source.rs` `patterns`;
 * line breaks since issue 3901, so a scope saved through the API one glob per
 * line selects what it says). This editor saves the comma-joined form and
 * shows one pattern per line, which is easier to read and to change; these
 * functions are the only place the two forms meet.
 *
 * A PATTERN WITH A COMMA CANNOT BE STORED. The engine would split it into two
 * patterns that select something else, so the editor refuses it rather than
 * saving a scope that reads differently from what the user typed.
 */
import { inventoryConfig, type InventorySettings } from '@/entities/inventory';

/** What the scope editor edits. */
export interface SourceScope {
  readonly branch: string;
  /** One pattern per line. */
  readonly include: string;
  /** One pattern per line. */
  readonly exclude: string;
  /** The graph follows the source's branch (issue 4214). */
  readonly autoRefresh: boolean;
  /**
   * The minimum minutes between two automatic runs, as typed: '' keeps the
   * job's default. The job holds it to its own limits.
   */
  readonly minIntervalMinutes: string;
}

/** The job's limits on the minimum interval, in minutes (a constant of the job). */
const MIN_INTERVAL_MINUTES = { least: 15, most: 1440, default: 60 } as const;

/** Whether the typed minimum interval is empty or a whole number of minutes in the job's range. */
export function validInterval(text: string): boolean {
  const trimmed = text.trim();
  if (trimmed === '') return true;
  if (!/^\d{1,5}$/.test(trimmed)) return false;
  const minutes = Number(trimmed);
  return minutes >= MIN_INTERVAL_MINUTES.least && minutes <= MIN_INTERVAL_MINUTES.most;
}

/** The stored patterns, separated by commas or line breaks, as lines. */
export function patternLines(stored: string): string {
  return stored
    .split(/[,\r\n]/)
    .map((pattern) => pattern.trim())
    .filter((pattern) => pattern !== '')
    .join('\n');
}

/** The patterns of the editor's lines, without empty lines. */
function patternsOf(lines: string): readonly string[] {
  return lines
    .split('\n')
    .map((pattern) => pattern.trim())
    .filter((pattern) => pattern !== '');
}

/** The lines that hold a comma, which the engine would split. */
export function invalidPatterns(lines: string): readonly string[] {
  return patternsOf(lines).filter((pattern) => pattern.includes(','));
}

/** The scope saved for one source, in the editor's form. */
export function storedScope(settings: InventorySettings, toolkitId: string): SourceScope {
  const config = inventoryConfig.sourceConfig(settings, toolkitId);
  return {
    branch: config.branch,
    include: patternLines(config.filePatterns),
    exclude: patternLines(config.excludePatterns),
    autoRefresh: config.autoRefresh,
    minIntervalMinutes: config.minIntervalMinutes,
  };
}

/** A shallow copy of a JSON object; anything else is an empty one. */
function copyOf(value: unknown): Record<string, unknown> {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return {};
  return { ...(value as Record<string, unknown>) };
}

/** The legacy UI's name for `source_configs`. */
const LEGACY_KEY = 'toolkit_configuration_source_configs';

/**
 * The stored per-source map, with the reader's precedence
 * (`inventoryConfig.sourceConfig`): `source_configs` unless it is unset or
 * empty, then the legacy alias. The editor shows what this map holds, so a
 * save must start from the same map.
 */
function storedConfigs(settings: InventorySettings): unknown {
  const bare = settings['source_configs'];
  if (bare !== undefined && bare !== null && bare !== '') return bare;
  return settings[LEGACY_KEY];
}

/**
 * The settings with one source's scope replaced.
 *
 * Every other key of the source's entry (a `preset`) and every other source's
 * entry are kept. An empty field is REMOVED rather than saved empty: the
 * facade reads an empty stored value as "not set" anyway, and a source whose
 * entry ends up empty is removed so the stored settings do not fill up with
 * `{}` entries.
 */
export function settingsWithScope(
  settings: InventorySettings,
  toolkitId: string,
  scope: SourceScope,
): InventorySettings {
  const all = copyOf(storedConfigs(settings));
  const fields: ReadonlyArray<readonly [string, string]> = [
    ['branch', scope.branch.trim()],
    ['file_patterns', patternsOf(scope.include).join(',')],
    ['exclude_patterns', patternsOf(scope.exclude).join(',')],
  ];
  // The refresh setting is JSON `true` or absent: the job honours only that.
  // The interval is a number and stays when the switch goes off, so switching
  // off and on keeps what a person chose. Switched off, the job's last note
  // goes too, since it described a refresh that no longer happens.
  const refresh: ReadonlyArray<readonly [string, unknown]> = [
    ...(scope.autoRefresh ? ([['auto_refresh', true]] as const) : []),
    ...(scope.minIntervalMinutes.trim() === ''
      ? []
      : ([['min_interval_minutes', Number(scope.minIntervalMinutes.trim())]] as const)),
  ];
  const owned = [...fields.map(([key]) => key), 'auto_refresh', 'min_interval_minutes'];
  const dropped = scope.autoRefresh ? owned : [...owned, 'auto_refresh_reason', 'auto_refresh_checked_at'];
  const kept = Object.entries(copyOf(all[toolkitId])).filter(([key]) => !dropped.includes(key));
  const entry = Object.fromEntries([...kept, ...fields.filter(([, value]) => value !== ''), ...refresh]);
  const others = Object.fromEntries(Object.entries(all).filter(([id]) => id !== toolkitId));
  // The legacy alias goes: its entries are carried over above, and the
  // facade reads only `source_configs` (`mergeSourceConfig`).
  const rest = Object.fromEntries(Object.entries(settings).filter(([key]) => key !== LEGACY_KEY));
  return {
    ...rest,
    source_configs: Object.keys(entry).length === 0 ? others : { ...others, [toolkitId]: entry },
  };
}
