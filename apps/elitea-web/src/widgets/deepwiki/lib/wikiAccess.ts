/**
 * Whether the caller may read this wiki at all (ADR-0056 A5.3, issue 2833).
 *
 * The enforcement is #2833's; this is only the READING of its answer, so the
 * workspace can say "you can't read this wiki's source" today rather than
 * showing a generic load failure. Two shapes are read: a refusal (403) of the
 * wiki LISTING, and a listed wiki marked `status: "restricted"` (the facade
 * lists such a wiki without its title or pages). A page read refused on its
 * own is not read here: the reader shows its load failure, as before.
 */
import { EliteaApiError } from '@/shared/api/generated/mutator';

/** A 403 from the API: the caller is known and is refused. */
export function isAccessRefusal(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 403;
}

/** A listed wiki the caller cannot read. */
export function isRestrictedManifest(manifest: unknown): boolean {
  return typeof manifest === 'object' && manifest !== null && (manifest as { status?: unknown }).status === 'restricted';
}
