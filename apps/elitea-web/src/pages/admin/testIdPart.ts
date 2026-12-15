/**
 * A value as one segment of a test id: the app's ids are lower-case kebab
 * (`scripts/check-testid-namespace.mjs`), and a run-time value such as a
 * response kind (`throttle_user`) or a channel (`email_digest`) is snake.
 */
export function testIdPart(value: string): string {
  return value.toLowerCase().replaceAll('_', '-');
}
