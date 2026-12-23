/** The manual sign-in: the person pastes the address the browser ended on. */
import { safeLine } from "./core/safe-text.ts";
import { SignInError } from "./failure.ts";

/**
 * The authorization code in a pasted redirect address. The address carries the
 * `state` and the issuer (`iss`, RFC 9207) that the sign-in checks, so a bare
 * code is not accepted: it could belong to somebody else's sign-in.
 */
export function codeFromPasted(input: string, expected: { state: string; issuer: string }): string {
  const value = input.trim();
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    throw new SignInError("Paste the whole address from the browser's address bar (it starts with http://127.0.0.1). It carries the state and the issuer that the sign-in checks.");
  }
  const error = url.searchParams.get("error");
  if (error) throw new SignInError(`Elitea authorization failed: ${safeLine(url.searchParams.get("error_description") ?? error, 300)}`);
  const state = url.searchParams.get("state");
  const iss = url.searchParams.get("iss");
  if (state === null || iss === null) {
    throw new SignInError("The pasted address has no state or issuer. Paste the whole address from the browser's address bar.");
  }
  if (iss !== expected.issuer) throw new SignInError("The pasted address is from another deployment (issuer mismatch).");
  if (state !== expected.state) throw new SignInError("The pasted address is from another sign-in (state mismatch). Start again with elitea login.");
  const code = url.searchParams.get("code");
  if (!code) throw new SignInError("The pasted address has no authorization code.");
  return code;
}
