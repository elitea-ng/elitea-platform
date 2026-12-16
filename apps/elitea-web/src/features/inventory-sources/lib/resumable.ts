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
 * `error` covers every run that failed or was stopped, and an Interrupted one
 * too: the engine answers a run whose engine stopped before it could record an
 * error as `error` with an "Interrupted: ..." message (issue 3923).
 */
const RESUMABLE: ReadonlySet<string> = new Set(['error']);

export function isResumable(status: string): boolean {
  return RESUMABLE.has(status.trim().toLowerCase());
}
