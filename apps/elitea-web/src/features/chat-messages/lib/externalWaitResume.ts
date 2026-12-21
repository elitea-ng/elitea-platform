/**
 * lib/externalWaitResume.ts — the lines that say how a "wait for CI" ended
 * (ADR-0045 Amendment 1, story C3, issue 4122), pure.
 *
 * Main writes `meta.external_wait_resumes` on the response when the resume is
 * admitted: one entry per wait, in order. The answer shows one line per entry.
 */
import { z } from 'zod';

import { t } from '@/shared/i18n';

const STATUSES = ['completed', 'timed_out', 'superseded', 'no_checks', 'unavailable', 'resumed_early'] as const;

const count = z.number().int().nonnegative();

const ResumeSchema = z.object({
  wait_id: z.string().max(64),
  status: z.enum(STATUSES),
  outcome: z.enum(['success', 'failure', 'pending']).nullable().optional(),
  resumed_by: z.enum(['condition', 'timeout', 'person']).optional(),
  person_id: z.number().int().nullable().optional(),
  person_name: z.string().max(256).nullable().optional(),
  counts: z.record(z.string(), count).nullable().optional(),
  waited_minutes: count.optional(),
  continued_automatically: z.boolean().optional(),
  pr_number: z.number().int().positive().nullable().optional(),
  new_sha: z.string().max(64).nullable().optional(),
});
export type ExternalWaitResume = z.infer<typeof ResumeSchema>;

/** The valid entries of `meta.external_wait_resumes`, in order; `[]` for anything else. An entry that does not fit is skipped. */
export function readExternalWaitResumes(value: unknown): readonly ExternalWaitResume[] {
  if (!Array.isArray(value)) return [];
  return value.slice(0, 16).flatMap((entry: unknown) => {
    const parsed = ResumeSchema.safeParse(entry);
    return parsed.success ? [parsed.data] : [];
  });
}

/** `45` -> "45 min", `360` -> "6 h", `90` -> "1 h 30 min". */
export function formatWaited(minutes: number | undefined): string {
  const total = minutes ?? 0;
  const hours = Math.floor(total / 60);
  const rest = total % 60;
  if (hours === 0) return t('features.chatMessages.externalWait.minutes', '{{n}} min', { n: String(rest) });
  if (rest === 0) return t('features.chatMessages.externalWait.hours', '{{n}} h', { n: String(hours) });
  return t('features.chatMessages.externalWait.hoursMinutes', '{{h}} h {{m}} min', { h: String(hours), m: String(rest) });
}

function earlyLine(resume: ExternalWaitResume): string {
  const name = resume.person_name?.trim() || t('features.chatMessages.externalWait.aParticipant', 'a participant');
  const pending = resume.counts?.['pending'] ?? 0;
  if (pending === 0) return t('features.chatMessages.externalWait.resumedEarlyNone', 'Continued by {{name}} before CI finished.', { name });
  return pending === 1
    ? t('features.chatMessages.externalWait.resumedEarlyOne', 'Continued by {{name}} before CI finished: 1 check still running.', { name })
    : t('features.chatMessages.externalWait.resumedEarly', 'Continued by {{name}} before CI finished: {{pending}} checks still running.', { name, pending: String(pending) });
}

function completedLine(resume: ExternalWaitResume): string {
  if (!resume.counts) return t('features.chatMessages.externalWait.completedPlain', 'CI finished. Continuing.');
  return t('features.chatMessages.externalWait.completed', 'CI finished: {{failed}} failed, {{passed}} passed. Continuing.', {
    failed: String((resume.counts['failure'] ?? 0) + (resume.counts['cancelled'] ?? 0)),
    passed: String((resume.counts['success'] ?? 0) + (resume.counts['skipped'] ?? 0)),
  });
}

/** One line for one resume, in the reader's language. */
export function externalWaitResumeLine(resume: ExternalWaitResume): string {
  switch (resume.status) {
    case 'completed':
      return completedLine(resume);
    case 'timed_out':
      return t('features.chatMessages.externalWait.timedOut', 'Stopped waiting after {{duration}} (timed out). Continuing.', { duration: formatWaited(resume.waited_minutes) });
    case 'superseded':
      return t('features.chatMessages.externalWait.superseded', 'The pull request has a new commit. Continuing.');
    case 'no_checks':
      return t('features.chatMessages.externalWait.noChecksAppeared', 'No CI checks appeared. Continuing.');
    case 'unavailable':
      return t('features.chatMessages.externalWait.statusUnavailable', 'Could not read CI status. Continuing.');
    case 'resumed_early':
      return earlyLine(resume);
  }
}
