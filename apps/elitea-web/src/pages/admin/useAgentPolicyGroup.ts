/**
 * State and handlers of one group of the Agent policies page (#4201).
 *
 * A group lists several Configuration sections under one heading and has ONE
 * Save. Storage does not change: every section is still its own value
 * document behind its own endpoint with its own permission pair, so a group
 * save is one PUT per section the operator changed, in page order, each
 * sending only the keys that changed (the rule `useAdminConfigurationPage`
 * documents). The first refusal stops the run and names its section; the
 * sections saved before it stay saved and show the server's answer.
 *
 * A section the caller may read but not write (`level: 'read'`), or one the
 * server declared unavailable, never joins the save.
 */
import { useCallback, useMemo, useState } from 'react';

import { useQueries } from '@tanstack/react-query';

import { t } from '@/shared/i18n';

import { useAdminWritable } from './adminWriteAccess';
import {
  adminConfigValuesQuery,
  configFailureReason,
  useSaveAdminPolicyValues,
  type AdminConfigSection,
  type AdminConfigSectionData,
  type AdminConfigStatus,
} from './api/adminConfigurationApi';
import { cleanForSave } from './useAdminConfigurationPage';

export interface PolicyBlock {
  readonly section: AdminConfigSection;
  /** The server's reason this section cannot be edited, when it gave one. */
  readonly unavailableReason: string | undefined;
  readonly values: Readonly<Record<string, unknown>>;
  readonly status: AdminConfigStatus | undefined;
  readonly isLoading: boolean;
  readonly error: string | undefined;
  /** The page, or this section alone, is view only for the caller. */
  readonly readOnly: boolean;
  /** This section alone is view only, on a page the caller may write. */
  readonly sectionReadOnly: boolean;
  readonly isDirty: boolean;
}

export interface PolicyGroupState {
  readonly blocks: readonly PolicyBlock[];
  readonly onFieldChange: (sectionId: string, key: string, next: unknown) => void;
  /** At least one writable section has an unsaved change. */
  readonly canSave: boolean;
  readonly isSaving: boolean;
  readonly saveError: string | undefined;
  readonly savedAt: number | undefined;
  readonly onSave: () => void;
  readonly onDiscard: () => void;
  readonly onDismissSaved: () => void;
  readonly onDismissError: () => void;
}

type Drafts = Readonly<Record<string, Readonly<Record<string, unknown>>>>;

function unavailableOf(section: AdminConfigSection): string | undefined {
  const reason = section.unavailable_reason ?? '';
  return reason === '' ? undefined : reason;
}

function failureText(section: AdminConfigSection, error: unknown): string {
  const reason = configFailureReason(error);
  return reason === undefined
    ? t('pages.admin.agentPolicies.error.save', 'Failed to save {{section}}.', { section: section.title })
    : t('pages.admin.agentPolicies.error.saveReason', '{{section}}: {{reason}}', { section: section.title, reason });
}

/** The slice of a values query one block reads. */
interface ValuesResult {
  readonly data: AdminConfigSectionData | undefined;
  readonly isLoading: boolean;
  readonly error: unknown;
}

function blockOf(
  section: AdminConfigSection,
  result: ValuesResult | undefined,
  draft: Readonly<Record<string, unknown>>,
  pageWritable: boolean,
): PolicyBlock {
  const unavailableReason = unavailableOf(section);
  const sectionRead = section.level === 'read';
  return {
    section,
    unavailableReason,
    values: { ...result?.data?.values, ...draft },
    status: result?.data?.status,
    isLoading: unavailableReason === undefined && result?.isLoading === true,
    error: result?.error == null ? undefined : (configFailureReason(result.error) ?? 'load'),
    readOnly: !pageWritable || sectionRead,
    sectionReadOnly: pageWritable && sectionRead,
    isDirty: Object.keys(draft).length > 0,
  };
}

export function useAgentPolicyGroup(
  sections: readonly AdminConfigSection[],
  itemId: string,
): PolicyGroupState {
  const access = useAdminWritable(itemId);
  const saveMutation = access.guard(useSaveAdminPolicyValues());
  const results = useQueries({
    queries: sections.map((section) => ({
      ...adminConfigValuesQuery(section.id),
      enabled: unavailableOf(section) === undefined,
    })),
  });
  const [drafts, setDrafts] = useState<Drafts>({});
  const [saveError, setSaveError] = useState<string | undefined>(undefined);
  const [savedAt, setSavedAt] = useState<number | undefined>(undefined);

  const blocks = useMemo(
    (): readonly PolicyBlock[] =>
      sections.map((section, index) =>
        blockOf(section, results[index], drafts[section.id] ?? {}, access.writable),
      ),
    [sections, results, drafts, access.writable],
  );

  const onFieldChange = useCallback((sectionId: string, key: string, next: unknown) => {
    setDrafts((previous) => ({ ...previous, [sectionId]: { ...previous[sectionId], [key]: next } }));
  }, []);

  const onDiscard = useCallback(() => {
    setDrafts({});
    setSaveError(undefined);
  }, []);

  const pending = blocks.filter((block) => block.isDirty && !block.readOnly && block.unavailableReason === undefined);

  const onSave = useCallback(() => {
    setSaveError(undefined);
    void (async () => {
      for (const block of pending) {
        const { section } = block;
        try {
          await saveMutation.mutateAsync({
            sectionId: section.id,
            values: cleanForSave(drafts[section.id] ?? {}, section.fields ?? []),
          });
        } catch (error) {
          setSaveError(failureText(section, error));
          return;
        }
        setDrafts((previous) => ({ ...previous, [section.id]: {} }));
      }
      setSavedAt(Date.now());
    })();
  }, [pending, drafts, saveMutation]);

  return {
    blocks,
    onFieldChange,
    canSave: pending.length > 0,
    isSaving: saveMutation.isPending,
    saveError,
    savedAt,
    onSave,
    onDiscard,
    onDismissSaved: useCallback(() => {
      setSavedAt(undefined);
    }, []),
    onDismissError: useCallback(() => {
      setSaveError(undefined);
    }, []),
  };
}
