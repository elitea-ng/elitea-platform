/**
 * Whether a source's last run can be resumed (issue 3926).
 *
 * A run that failed or was interrupted kept what it had extracted, file by
 * file (issue 3907), so a new run of the same source sends only the
 * unfinished files to the model. A resume is that new run: an ordinary run,
 * never a full rebuild. The engine cannot continue the old run by itself,
 * because elitea-main issues the source credentials and the model token for
 * each run.
 *
 * `interrupted` is the reading of a run whose engine stopped before it could
 * record an error (issue 3923); `error` is every other failed or stopped run.
 */
const RESUMABLE: ReadonlySet<string> = new Set(['error', 'interrupted']);

export function isResumable(status: string): boolean {
  return RESUMABLE.has(status.trim().toLowerCase());
}
