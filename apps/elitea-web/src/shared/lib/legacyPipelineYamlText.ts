/**
 * The sentences that report a legacy-YAML conversion (`./legacyPipelineYaml.ts`,
 * issue 2930). Shared by the two places that convert: paste into the pipeline
 * YAML editor and the Import dialog, so the person reads the same summary in
 * both.
 */
import { t } from '@/shared/i18n';

import type { LegacyPipelineChange, LegacyPipelineRefusal, LegacyPipelineWarning } from './legacyPipelineYaml';

export function legacyPipelineChangeText(change: LegacyPipelineChange): string {
  switch (change.kind) {
    case 'renamed':
      return t('shared.legacyPipelineYaml.renamed', 'Node "{{from}}" is now "{{to}}", the name the legacy platform ran it under.', { from: change.from, to: change.to });
    case 'referencesUpdated':
      return t('shared.legacyPipelineYaml.referencesUpdated', 'References to the renamed nodes updated: {{count}}.', { count: change.count });
    case 'entryPointAdded':
      return t('shared.legacyPipelineYaml.entryPointAdded', 'The pipeline had no entry point: it now starts at the first node, "{{to}}".', { to: change.to });
  }
}

export function legacyPipelineWarningText(warning: LegacyPipelineWarning): string {
  return t(
    'shared.legacyPipelineYaml.reservedStateKey',
    'State variable "{{key}}" is reserved by the runtime, so the pipeline will not run until it is renamed. Rename it in State and in every node that reads it. It was not renamed for you, because templates read it by name.',
    { key: warning.key },
  );
}

export function legacyPipelineRefusalText(refusal: LegacyPipelineRefusal): string {
  switch (refusal.kind) {
    case 'idCollision':
      return t('shared.legacyPipelineYaml.idCollision', 'Not converted: nodes "{{first}}" and "{{second}}" would both become "{{to}}". Rename one of them, then try again.', {
        first: refusal.ids[0] ?? '',
        second: refusal.ids[1] ?? '',
        to: refusal.to,
      });
    case 'idEmpty':
      return t('shared.legacyPipelineYaml.idEmpty', 'Not converted: node "{{id}}" has no letters or digits the runtime accepts. Rename it, then try again.', { id: refusal.id });
    case 'idTooLong':
      return t('shared.legacyPipelineYaml.idTooLong', 'Not converted: node "{{id}}" is longer than 128 characters. Rename it, then try again.', { id: refusal.id });
    case 'idIsEnd':
      return t('shared.legacyPipelineYaml.idIsEnd', 'Not converted: node "{{id}}" would become "END", which ends a pipeline. Rename it, then try again.', { id: refusal.id });
    case 'unverifiable':
      return t('shared.legacyPipelineYaml.unverifiable', 'Not converted: the converted YAML would not read back as the same pipeline. Rename its node ids by hand.');
  }
}
