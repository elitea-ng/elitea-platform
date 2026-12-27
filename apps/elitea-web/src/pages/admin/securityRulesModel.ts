/**
 * The pure half of Console › Security signals › Rules (ADR-0058 decision 5,
 * E5.13c, issue 2675): the editor's draft, its bounds, what a change weakens
 * and who may change a rule. The page components only render these.
 *
 * What weakens detection is the server's own rule (`rules.WeakeningChanges`):
 * turning the rule off, a higher threshold or a shorter window, and a higher
 * minimum confidence. The editor warns with the same kinds before a save; the
 * server judges again and raises `platform.control_disabled` for each.
 */
import { t } from '@/shared/i18n';

import { ADMIN_ACTION } from './adminItemIds';
import type { AdminConsole } from './api/adminConsoleApi';
import type { RuleDraft, SecuritySignalRule } from './api/securitySignalRulesApi';

/** The minimum confidences a rule may take, lowest first. */
export const RULE_CONFIDENCES = ['low', 'medium', 'high'] as const;

/** The change kinds of `platform.control_disabled` a rule change raises. */
export type WeakeningKind = 'rule_disabled' | 'rule_threshold_raised' | 'rule_confidence_raised';

/** The editor's fields as typed: text for the numbers, so a cleared field is "default". */
export interface RuleForm {
  readonly enabled: boolean;
  readonly threshold: string;
  readonly windowMinutes: string;
  readonly minConfidence: string;
}

/** The settings a rule runs with, in the units the server compares. */
interface Settings {
  readonly enabled: boolean;
  readonly threshold: number;
  readonly windowSeconds: number;
  readonly minConfidence: string;
}

function rank(confidence: string): number {
  return (RULE_CONFIDENCES as readonly string[]).indexOf(confidence);
}

/** The form a rule opens with: its stored override, blank where the default applies. */
export function formOf(rule: SecuritySignalRule): RuleForm {
  const stored = rule.override;
  return {
    enabled: rule.effective.enabled,
    threshold: stored?.threshold == null ? '' : String(stored.threshold),
    windowMinutes: stored?.window_seconds == null ? '' : String(stored.window_seconds / 60),
    minConfidence: stored?.min_confidence ?? '',
  };
}

function wholeNumber(raw: string): number | null | undefined {
  const trimmed = raw.trim();
  if (trimmed === '') return null;
  return /^\d{1,9}$/.test(trimmed) ? Number(trimmed) : undefined;
}

/**
 * The window `form` sends, in seconds: null for the default, undefined when
 * it is not whole minutes. A stored window the field still shows untouched is
 * sent as stored, so an override set in seconds through the API (90 s) is
 * neither refused nor rewritten by an edit of another field.
 */
function windowSecondsOf(rule: SecuritySignalRule, form: RuleForm): number | null | undefined {
  const stored = rule.override?.window_seconds;
  if (stored != null && form.windowMinutes.trim() === formOf(rule).windowMinutes) return stored;
  const minutes = wholeNumber(form.windowMinutes);
  return minutes === null || minutes === undefined ? minutes : minutes * 60;
}

/** The fields of `form` that the server would refuse (outside the rule's bounds), by name. */
export function formProblems(rule: SecuritySignalRule, form: RuleForm): ('threshold' | 'window')[] {
  const problems: ('threshold' | 'window')[] = [];
  const threshold = wholeNumber(form.threshold);
  const { bounds } = rule;
  if (threshold === undefined || (threshold !== null && (threshold < bounds.min_threshold || threshold > bounds.max_threshold))) {
    problems.push('threshold');
  }
  const seconds = windowSecondsOf(rule, form);
  if (seconds === undefined || (seconds !== null && (seconds < bounds.min_window_seconds || seconds > bounds.max_window_seconds))) {
    problems.push('window');
  }
  return problems;
}

/** The draft a valid form sends; call only when `formProblems` is empty. */
export function draftOf(rule: SecuritySignalRule, form: RuleForm): RuleDraft {
  return {
    enabled: form.enabled,
    threshold: wholeNumber(form.threshold) ?? null,
    windowSeconds: windowSecondsOf(rule, form) ?? null,
    minConfidence: form.minConfidence === '' ? null : form.minConfidence,
  };
}

/** Whether `form` differs from what the rule holds: an unchanged form has nothing to save. */
export function formChanged(rule: SecuritySignalRule, form: RuleForm): boolean {
  const held = formOf(rule);
  return (
    form.enabled !== held.enabled ||
    form.threshold.trim() !== held.threshold ||
    form.windowMinutes.trim() !== held.windowMinutes ||
    form.minConfidence !== held.minConfidence
  );
}

function settingsOf(rule: SecuritySignalRule, draft: RuleDraft): Settings {
  return {
    enabled: draft.enabled,
    threshold: draft.threshold ?? rule.defaults.threshold,
    windowSeconds: draft.windowSeconds ?? rule.defaults.window_seconds,
    minConfidence: draft.minConfidence ?? rule.defaults.min_confidence,
  };
}

function compare(before: Settings, after: Settings): WeakeningKind[] {
  const kinds: WeakeningKind[] = [];
  if (before.enabled && !after.enabled) kinds.push('rule_disabled');
  if (after.threshold > before.threshold || after.windowSeconds < before.windowSeconds) kinds.push('rule_threshold_raised');
  if (rank(after.minConfidence) > rank(before.minConfidence)) kinds.push('rule_confidence_raised');
  return kinds;
}

function inEffect(rule: SecuritySignalRule): Settings {
  const e = rule.effective;
  return { enabled: e.enabled, threshold: e.threshold, windowSeconds: e.window_seconds, minConfidence: e.min_confidence };
}

/** What saving `draft` would weaken, compared with the values in effect. */
export function draftWeakens(rule: SecuritySignalRule, draft: RuleDraft): WeakeningKind[] {
  return compare(inEffect(rule), settingsOf(rule, draft));
}

/** What a reset to the code defaults would weaken. */
export function resetWeakens(rule: SecuritySignalRule): WeakeningKind[] {
  const d = rule.defaults;
  return compare(inEffect(rule), { enabled: d.enabled, threshold: d.threshold, windowSeconds: d.window_seconds, minConfidence: d.min_confidence });
}

/**
 * Whether the caller sees the edit controls: a holder of the console action
 * `security_signals_manage` (`security.signals.manage`; the Security signals
 * item is read-level, so its level cannot say this). While the document is
 * unknown (pending or failed) they show and the server decides: failure must
 * not read as no access. Presentation only: the server stays the gate.
 */
export function rulesWritable(adminConsole: AdminConsole): boolean {
  return adminConsole.holdsAction(ADMIN_ACTION.securitySignalsManage) !== false;
}

/** A window in words: whole days, hours or minutes. */
export function windowText(seconds: number): string {
  if (seconds % 86_400 === 0) return t('pages.admin.securityRules.window.days', '{{count}} d', { count: seconds / 86_400 });
  if (seconds % 3600 === 0) return t('pages.admin.securityRules.window.hours', '{{count}} h', { count: seconds / 3600 });
  return t('pages.admin.securityRules.window.minutes', '{{count}} min', { count: Math.round(seconds / 60) });
}
