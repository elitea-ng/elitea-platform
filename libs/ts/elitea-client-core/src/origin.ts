/**
 * A deployment origin without its trailing slashes. The loop reads them once:
 * the pattern `/\/+$/` retries at every slash of a run that does not end the text.
 */
export function normalizeOrigin(origin: string): string {
  let end = origin.length;
  while (origin.charAt(end - 1) === "/") end -= 1;
  return origin.slice(0, end);
}
