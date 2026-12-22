/**
 * The `web_search` Configuration section as the "Search and web providers"
 * panel uses it (#4199): which providers are enabled and which is the default.
 *
 * Both are written through the existing platform configuration path, so the
 * section's own validation, permission pair and audit apply: the panel owns no
 * second store. The permission to write the section is not the permission to
 * set a key (the Models and spend catalogue), so `writable` is the section's
 * own level and a caller who may set keys but not the policy sees the switches
 * disabled, not failing.
 */
import { useCallback } from 'react';

import { t } from '@/shared/i18n';

import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';

import {
  configFailureReason,
  useAdminConfigSections,
  useAdminConfigValues,
  useSaveAdminPolicyValues,
} from './api/adminConfigurationApi';

const SECTION_ID = 'web_search';
const KEY_ENABLED = 'enabled_providers';
const KEY_DEFAULT = 'default_search_provider';

const NO_PROVIDERS: readonly string[] = [];

export interface WebSearchPolicy {
  /** The ids in `enabled_providers`. */
  readonly enabled: readonly string[];
  /** The default search provider id, or the empty string. */
  readonly defaultProvider: string;
  /** The section is listed for the caller, is available and is not read-level, and the console item is writable. */
  readonly writable: boolean;
  /** Whether the section is listed at all (a caller without the read permission does not see it). */
  readonly visible: boolean;
  readonly loading: boolean;
  readonly saving: boolean;
  readonly saveError: string | undefined;
  readonly setEnabled: (providerId: string, on: boolean) => void;
  readonly setDefault: (providerId: string) => void;
}

function stringList(value: unknown): readonly string[] {
  return Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === 'string') : NO_PROVIDERS;
}

function saveErrorText(error: Error | null): string | undefined {
  if (error === null) return undefined;
  return configFailureReason(error) ?? t('pages.admin.webProviders.policyError', 'Failed to save the Web Search policy.');
}

export function useWebSearchPolicy(): WebSearchPolicy {
  const sections = useAdminConfigSections();
  const section = sections.data?.find((candidate) => candidate.id === SECTION_ID);
  const available = section !== undefined && (section.unavailable_reason ?? '') === '';
  const values = useAdminConfigValues(SECTION_ID, available);
  const access = useAdminWritable(ADMIN_ITEM.providersModels);
  const save = access.guard(useSaveAdminPolicyValues());

  const enabled = stringList(values.data?.values[KEY_ENABLED]);
  const rawDefault = values.data?.values[KEY_DEFAULT];
  const defaultProvider = typeof rawDefault === 'string' ? rawDefault : '';

  const write = useCallback(
    (changed: Record<string, unknown>) => save.mutate({ sectionId: SECTION_ID, values: changed }),
    [save],
  );
  const setEnabled = useCallback(
    (providerId: string, on: boolean) => {
      const next = on ? [...enabled.filter((id) => id !== providerId), providerId] : enabled.filter((id) => id !== providerId);
      // A provider that is switched off cannot stay the default: the freeze
      // ignores a default that is not enabled, so the setting would only lie.
      write(!on && defaultProvider === providerId ? { [KEY_ENABLED]: next, [KEY_DEFAULT]: '' } : { [KEY_ENABLED]: next });
    },
    [enabled, defaultProvider, write],
  );
  const setDefault = useCallback((providerId: string) => write({ [KEY_DEFAULT]: providerId }), [write]);

  return {
    enabled,
    defaultProvider,
    // The save is guarded by the console item, so a control that the item
    // would silently drop is not offered either.
    writable: available && section.level !== 'read' && access.writable,
    visible: section !== undefined,
    loading: sections.isPending || (available && values.isPending),
    saving: save.isPending,
    saveError: saveErrorText(save.error),
    setEnabled,
    setDefault,
  };
}
