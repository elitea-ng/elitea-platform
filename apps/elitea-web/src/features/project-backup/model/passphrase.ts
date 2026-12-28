/** The check of a passphrase and its confirmation, before anything is sent (issue 3920). */
export type PassphraseProblem = 'short' | 'mismatch';

/**
 * What is wrong with a passphrase typed twice, or undefined when it is fine.
 * An empty passphrase is fine here: whether one is required is the form's rule.
 * The length counts characters as typed; the server has the last word.
 */
export function passphraseProblem(passphrase: string, confirmation: string, minLength: number): PassphraseProblem | undefined {
  if (passphrase === '') return undefined;
  if (Array.from(passphrase).length < minLength) return 'short';
  return passphrase === confirmation ? undefined : 'mismatch';
}
