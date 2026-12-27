/**
 * The label of a value a graph extension setting can hold, and of a processing
 * limit. English shows the word of the pipeline document itself. The keys are
 * written out, so `i18n-backfill --check` sees each one.
 *
 * Only for the fixed words of the format. A node id or a state variable is a
 * person's own name and is never translated: a node may be called `stop`.
 */
import { t } from '@/shared/i18n';

const VALUE_LABELS: Readonly<Record<string, () => string>> = {
  all: () => t('pipelines.graphExtensions.values.all', 'all'),
  append: () => t('pipelines.graphExtensions.values.append', 'append'),
  collect: () => t('pipelines.graphExtensions.values.collect', 'collect'),
  collect_rows: () => t('pipelines.graphExtensions.values.collect_rows', 'collect_rows'),
  continue: () => t('pipelines.graphExtensions.values.continue', 'continue'),
  count_rows: () => t('pipelines.graphExtensions.values.count_rows', 'count_rows'),
  empty: () => t('pipelines.graphExtensions.values.empty', 'empty'),
  error: () => t('pipelines.graphExtensions.values.error', 'error'),
  except: () => t('pipelines.graphExtensions.values.except', 'except'),
  first: () => t('pipelines.graphExtensions.values.first', 'first'),
  fixed: () => t('pipelines.graphExtensions.values.fixed', 'fixed'),
  fstring: () => t('pipelines.graphExtensions.values.fstring', 'fstring'),
  keep: () => t('pipelines.graphExtensions.values.keep', 'keep'),
  keyed: () => t('pipelines.graphExtensions.values.keyed', 'keyed'),
  last: () => t('pipelines.graphExtensions.values.last', 'last'),
  list: () => t('pipelines.graphExtensions.values.list', 'list'),
  max_int: () => t('pipelines.graphExtensions.values.max_int', 'max_int'),
  merge: () => t('pipelines.graphExtensions.values.merge', 'merge'),
  min_int: () => t('pipelines.graphExtensions.values.min_int', 'min_int'),
  none: () => t('pipelines.graphExtensions.values.none', 'none'),
  null: () => t('pipelines.graphExtensions.values.null', 'null'),
  only: () => t('pipelines.graphExtensions.values.only', 'only'),
  ordered_collection: () => t('pipelines.graphExtensions.values.ordered_collection', 'ordered_collection'),
  parent: () => t('pipelines.graphExtensions.values.parent', 'parent'),
  plain: () => t('pipelines.graphExtensions.values.plain', 'plain'),
  row_field: () => t('pipelines.graphExtensions.values.row_field', 'row_field'),
  rows_field: () => t('pipelines.graphExtensions.values.rows_field', 'rows_field'),
  skip: () => t('pipelines.graphExtensions.values.skip', 'skip'),
  split_out: () => t('pipelines.graphExtensions.values.split_out', 'split_out'),
  stop: () => t('pipelines.graphExtensions.values.stop', 'stop'),
  sum_int: () => t('pipelines.graphExtensions.values.sum_int', 'sum_int'),
  variable: () => t('pipelines.graphExtensions.values.variable', 'variable'),
};

const LIMIT_LABELS: Readonly<Record<string, () => string>> = {
  input_items: () => t('pipelines.graphExtensions.limits.input_items', 'input_items'),
  output_items: () => t('pipelines.graphExtensions.limits.output_items', 'output_items'),
  groups: () => t('pipelines.graphExtensions.limits.groups', 'groups'),
  bytes: () => t('pipelines.graphExtensions.limits.bytes', 'bytes'),
  depth: () => t('pipelines.graphExtensions.limits.depth', 'depth'),
  values: () => t('pipelines.graphExtensions.limits.values', 'values'),
};

const labelIn = (labels: Readonly<Record<string, () => string>>, word: string): string =>
  Object.hasOwn(labels, word) ? (labels[word]?.() ?? word) : word;

export const extensionValueLabel = (value: string): string => labelIn(VALUE_LABELS, value);
export const extensionLimitLabel = (limit: string): string => labelIn(LIMIT_LABELS, limit);
