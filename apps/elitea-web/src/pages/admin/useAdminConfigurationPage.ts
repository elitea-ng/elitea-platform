/**
 * State and handlers for `pages/admin/Configuration.tsx` (unit A14, issue #200).
 *
 * Separated from the view in the same shape as `./useAdminSchedulesPage.ts`, so
 * the page file is layout and this file is behaviour.
 *
 * Two decisions are worth naming.
 *
 * **Only CHANGED keys are sent.** `draft` holds the operator's edits and
 * nothing else; the form reads `{...serverValues, ...draft}`. The reference
 * keeps a full copy of the section and PUTs all of it, which means a save of one
 * card re-asserts every other field — and a field the server would now refuse
 * (a link that was stored before the scheme check existed) would make an
 * unrelated save fail. Sending the delta also makes "is there anything to save"
 * a fact rather than a deep comparison.
 *
 * **The baseline is the SERVER's answer, always.** After a successful save the
 * draft is cleared and the query is invalidated, so what the form shows next is
 * what the server stored — not what was typed. A page that keeps showing the
 * typed value after a save cannot distinguish a write that landed from one that
 * was silently transformed.
 */
import { useCallback, useMemo, useState } from 'react';

import type { AdminReason } from './adminDangerousAction';
import { useAdminDeepLink } from './adminDeepLink';
import { homeOf, isOwnPage, type SectionHome } from './configurationPlacement';
import { codingClientsWidens } from './codingClientsSave';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable, type AdminWriteAccess } from './adminWriteAccess';
import { withoutBlankLinks, type ConfigLink } from './ConfigurationLinksEditor';
import { withoutBlankListEntries } from './ConfigurationListEditor';
import { listItemTypeFor } from './ConfigurationSectionForm';
import {
  configFailureReason,
  configFailureStatus,
  useAdminConfigSections,
  useAdminConfigValues,
  type AdminConfigStatus,
  useSaveAdminConfigValues,
  type AdminConfigField,
  type AdminConfigSection,
} from './api/adminConfigurationApi';

export interface AdminConfigurationPageState {
  readonly sections: readonly AdminConfigSection[];
  readonly isLoadingSections: boolean;
  readonly sectionsError: string | undefined;
  readonly activeSection: AdminConfigSection | undefined;
  readonly onSelectSection: (sectionId: string) => void;
  /** The server's reason this section cannot be edited, when it gave one. */
  readonly unavailableReason: string | undefined;
  readonly values: Readonly<Record<string, unknown>>;
  /** What the server shows next to the values (the Delegation section's pending count). */
  readonly status: AdminConfigStatus | undefined;
  readonly isLoadingValues: boolean;
  readonly valuesError: string | undefined;
  readonly onFieldChange: (key: string, next: unknown) => void;
  readonly isDirty: boolean;
  readonly isSaving: boolean;
  /**
   * View-only mode: the page's item is read for this caller (R3.4b, issue
   * 2613), or the open section is (its `level`, R3.7, issue 2538).
   */
  readonly readOnly: boolean;
  /** The open section alone is read for this caller, on a page it may write (R3.7). */
  readonly sectionReadOnly: boolean;
  /** Saves the draft; `reason` is the dialog's, for a save of the Maintenance section. */
  readonly onSave: (reason?: AdminReason) => void;
  /**
   * A save of the Maintenance section, which asks for a reason (R3.8b):
   * `on` when it turns maintenance mode on, `other` for any other save.
   * The server cannot tell the two apart from the request alone (it needs
   * the stored switch), so it asks a reason of every save of the section.
   */
  readonly maintenanceSave: 'on' | 'other' | undefined;
  /**
   * A save of the Agentic Administration section that widens it (ADR-0064
   * section 9): `widen_critical` when it turns writes or the client apply of
   * critical plans on, `widen` for any other switch turned on or a limit
   * raised. The form knows the stored and the edited value, so it asks for the
   * reason of exactly these saves; one that only narrows has none.
   */
  readonly agenticSave: 'widen' | 'widen_critical' | undefined;
  /**
   * True when a save of the Coding clients section widens it (a switch turned
   * on, the issuer changed, a lifetime or the consent window raised): the
   * server asks a reason of exactly these saves.
   */
  readonly codingClientsSave: boolean;
  readonly onDiscard: () => void;
  readonly saveError: string | undefined;
  readonly savedAt: number | undefined;
  readonly onDismissSaved: () => void;
  readonly onDismissError: () => void;
}

/**
 * The outcome of saving the draft of the Maintenance section, as the
 * server's `MaintenanceAction` names it: `on` when the switch is off (or
 * unset) before and on after.
 */
function maintenanceSave(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): 'on' | 'other' | undefined {
  if (section?.id !== MAINTENANCE_SECTION) return undefined;
  const turnsOn = stored?.[MAINTENANCE_ENABLED_KEY] !== true && draft[MAINTENANCE_ENABLED_KEY] === true;
  return turnsOn ? 'on' : 'other';
}

/**
 * What a draft of the Agentic Administration section widens, as the server's
 * `AgenticAdministrationAction` names it. A switch is widened when it was not
 * on and is on; a limit when the edited value is above the stored one (or the
 * stored one cannot be read, which errs toward asking).
 */
function agenticSave(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): 'widen' | 'widen_critical' | undefined {
  if (section?.id !== AGENTIC_SECTION) return undefined;
  const widened = Object.entries(draft).filter(([key, value]) => agenticWidens(key, value, stored?.[key]));
  if (widened.length === 0) return undefined;
  return widened.some(([key]) => AGENTIC_CRITICAL_KEYS.includes(key)) ? 'widen_critical' : 'widen';
}

/** Whether one edited key allows more than its stored value did. */
function agenticWidens(key: string, value: unknown, before: unknown): boolean {
  if (typeof value === 'boolean') return value && before !== true;
  if (typeof value !== 'number' || !AGENTIC_LIMIT_PREFIXES.some((prefix) => key.startsWith(prefix))) return false;
  return typeof before !== 'number' || value > before;
}

const AGENTIC_SECTION = 'agentic_administration';
const AGENTIC_CRITICAL_KEYS: readonly string[] = ['writes_enabled', 'critical_in_client'];
const AGENTIC_LIMIT_PREFIXES: readonly string[] = ['rate_limit_', 'pending_plans_'];

const MAINTENANCE_SECTION = 'maintenance';
const MAINTENANCE_ENABLED_KEY = 'maintenance_enabled';

/** View-only of the page (its item) or of the open section alone (its `level`). */
function writeFlags(
  pageWritable: boolean,
  section: AdminConfigSection | undefined,
): Pick<AdminConfigurationPageState, 'readOnly' | 'sectionReadOnly'> {
  const sectionRead = section?.level === 'read';
  return { readOnly: !pageWritable || sectionRead, sectionReadOnly: pageWritable && sectionRead };
}

/**
 * Strips blank rows out of every repeating field, matching the server's
 * tolerance.
 *
 * Both editors deliberately KEEP a blank row while editing — "Add entry" would
 * otherwise create a row that vanished on the same render — so dropping them is
 * this function's job, on the way out. It takes the field specs because a list
 * field is only recognisable from its declared element type; keying on the name,
 * the way `_links` is keyed, would have made the behaviour depend on what the
 * schema happened to call the field.
 */
export function cleanForSave(
  draft: Record<string, unknown>,
  fields: readonly AdminConfigField[],
): Record<string, unknown> {
  const byKey = new Map(fields.map((field) => [field.key, field]));
  const cleaned: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(draft)) {
    if (key.endsWith('_links') && Array.isArray(value)) {
      cleaned[key] = withoutBlankLinks(value as ConfigLink[]);
      continue;
    }
    const field = byKey.get(key);
    if (field !== undefined && listItemTypeFor(field) !== undefined && Array.isArray(value)) {
      cleaned[key] = withoutBlankListEntries(value);
      continue;
    }
    cleaned[key] = value;
  }
  return cleaned;
}

/**
 * The shared machinery behind BOTH admin schema-driven pages.
 *
 * Configuration and Features differ in exactly one thing — which sections they
 * show — and that difference is a server-declared `page` on the section. So this
 * takes the page id and everything else is common: the same section list query,
 * the same per-section values query, the same delta-only save, the same
 * server-declared unavailability.
 *
 * This is the one place in the admin port where a whole page's behaviour was
 * genuinely reusable, and it is reused rather than copied. The reference has two
 * files of ~500 lines each that share their state machine by duplication, and
 * their `MOVED_TO_FEATURES`/`FEATURES_SECTIONS` lists have to stay each other's
 * complement by hand.
 *
 * NOT exported. Its only two callers are the wrappers directly below it, and an
 * export with no importer is what the dead-code gate exists to catch — the page
 * id is not a knob a call site should be choosing, precisely because the two
 * pages partitioning the sections between them is the invariant this whole
 * mechanism protects.
 */
function useAdminConfigSectionsPage(
  belongs: (section: AdminConfigSection) => boolean,
  itemId: string,
): AdminConfigurationPageState {
  const access = useAdminWritable(itemId);
  const sectionsQuery = useAdminConfigSections();
  const sections = useMemo(
    () => (sectionsQuery.data ?? []).filter(belongs),
    [sectionsQuery.data, belongs],
  );
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined);

  // The FIRST AVAILABLE section is the default, not simply the first. Opening on
  // a pane that can only display a refusal reads as a broken page. A section
  // with a dedicated surface counts as available for this purpose (the test is
  // the SERVER-declared `managed_surface`, not this build's editor registry).
  const activeSection = useMemo((): AdminConfigSection | undefined => {
    if (selectedId !== undefined) {
      const chosen = sections.find((section) => section.id === selectedId);
      if (chosen !== undefined) return chosen;
    }
    return (
      sections.find((section) => section.unavailable_reason === undefined) ??
      sections.find((section) => (section.managed_surface ?? '') !== '') ??
      sections[0]
    );
  }, [sections, selectedId]);

  const one = useConfigSectionState(activeSection, access);

  // Edits belong to the section they were made in. Carrying them across would
  // send another section's keys, which the server refuses as unknown.
  const { reset } = one;
  const onSelectSection = useCallback(
    (sectionId: string) => {
      setSelectedId(sectionId);
      reset();
    },
    [reset],
  );

  // A deep link (`#<section id>`) selects the section.
  useAdminDeepLink(({ hash }) => {
    if (hash !== '') onSelectSection(hash);
  });

  return {
    ...one,
    sections,
    isLoadingSections: sectionsQuery.isLoading,
    sectionsError:
      sectionsQuery.error == null
        ? undefined
        : (configFailureReason(sectionsQuery.error) ?? 'load'),
    activeSection,
    onSelectSection,
  };
}

/** The state of one section's form: its values, its draft, its save and its guards. */
export type ConfigSectionState = Omit<
  AdminConfigurationPageState,
  'sections' | 'isLoadingSections' | 'sectionsError' | 'activeSection' | 'onSelectSection'
> & { readonly activeSection: AdminConfigSection | undefined; readonly reset: () => void };

/**
 * One section's form state. Every page that shows a section uses this: the
 * Configuration page (one section at a time) and the pages that host the
 * settings of their subject. `access.writable` is the page's own write level;
 * the section's `level` (the server's answer for its own permission pair) is
 * applied on top of it.
 */
export function useConfigSectionState(
  activeSection: AdminConfigSection | undefined,
  access: Pick<AdminWriteAccess, 'writable' | 'guard'>,
): ConfigSectionState {
  const [draft, setDraft] = useState<Record<string, unknown>>({});
  const [saveError, setSaveError] = useState<string | undefined>(undefined);
  const [savedAt, setSavedAt] = useState<number | undefined>(undefined);

  const isAvailable = activeSection !== undefined && (activeSection.unavailable_reason ?? '') === '';
  const valuesQuery = useAdminConfigValues(activeSection?.id, isAvailable);
  const serverValues = valuesQuery.data?.values;

  const values = useMemo(
    (): Readonly<Record<string, unknown>> => ({ ...serverValues, ...draft }),
    [serverValues, draft],
  );

  const saveMutation = access.guard(useSaveAdminConfigValues());

  const reset = useCallback(() => {
    setDraft({});
    setSaveError(undefined);
    setSavedAt(undefined);
  }, []);

  const onFieldChange = useCallback((key: string, next: unknown) => {
    setDraft((previous) => ({ ...previous, [key]: next }));
  }, []);

  const onDiscard = useCallback(() => {
    setDraft({});
    setSaveError(undefined);
  }, []);

  const onSave = useCallback((reason?: AdminReason) => {
    if (activeSection === undefined) return;
    setSaveError(undefined);
    saveMutation.mutate(
      {
        sectionId: activeSection.id,
        values: cleanForSave(draft, activeSection.fields ?? []),
        ...(reason === undefined ? {} : { reason }),
      },
      {
        onSuccess: () => {
          setDraft({});
          setSavedAt(Date.now());
        },
        onError: (error: unknown) => {
          setSaveError(configFailureReason(error) ?? 'save');
        },
      },
    );
  }, [activeSection, draft, saveMutation]);

  const valuesError = useMemo((): string | undefined => {
    const error = valuesQuery.error;
    if (error == null) return undefined;
    return configFailureReason(error) ?? 'load';
  }, [valuesQuery.error]);

  return {
    activeSection,
    reset,
    unavailableReason:
      activeSection?.unavailable_reason ??
      (configFailureStatus(valuesQuery.error) === 501
        ? configFailureReason(valuesQuery.error)
        : undefined),
    values,
    status: valuesQuery.data?.status,
    isLoadingValues: valuesQuery.isLoading && isAvailable,
    valuesError,
    onFieldChange,
    isDirty: Object.keys(draft).length > 0,
    isSaving: saveMutation.isPending,
    ...writeFlags(access.writable, activeSection),
    onSave,
    maintenanceSave: maintenanceSave(activeSection, serverValues, draft),
    agenticSave: agenticSave(activeSection, serverValues, draft),
    codingClientsSave: codingClientsWidens(activeSection, serverValues, draft),
    onDiscard,
    saveError,
    savedAt,
    onDismissSaved: useCallback(() => {
      setSavedAt(undefined);
    }, []),
    onDismissError: useCallback(() => {
      setSaveError(undefined);
    }, []),
  };
}

/**
 * Admin › Configuration: the sections that declare no page.
 *
 * The default — absence of `page` — belongs to Configuration rather than to
 * Features so that a section added on the server without thinking about
 * placement lands on the general page, not on the one that is about product
 * feature switches.
 */
export function useAdminConfigurationPage(homes: readonly SectionHome[] = ON_CONFIGURATION): AdminConfigurationPageState {
  const belongs = useCallback(
    (section: AdminConfigSection): boolean => {
      const place = homeOf(section);
      return !isOwnPage(place) && homes.includes(place);
    },
    [homes],
  );
  return useAdminConfigSectionsPage(belongs, ADMIN_ITEM.configuration);
}

const ON_CONFIGURATION: readonly SectionHome[] = ['configuration'];

/** The one `break_glass` section: its policy editor is on Security > Break-glass (issue 4200). */
function isBreakGlassPolicy(section: AdminConfigSection): boolean {
  return section.id === BREAK_GLASS_SECTION;
}

/** The id of the break-glass policy section, which Configuration lists as a link to its one editor. */
export const BREAK_GLASS_SECTION = 'break_glass';

/**
 * The state of the break-glass policy section alone, for its editor on the
 * Break-glass page. It is the same machine as the Configuration page's, over
 * the one section: Configuration keeps the row and links here.
 */
export function useAdminBreakGlassPolicy(): AdminConfigurationPageState {
  return useAdminConfigSectionsPage(isBreakGlassPolicy, ADMIN_ITEM.breakGlass);
}
