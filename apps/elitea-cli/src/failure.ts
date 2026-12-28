/**
 * What went wrong, as a message for a person and an exit code for a script.
 * Every text that can come from a server is made safe before it is returned,
 * and nothing here ever holds a token.
 */
import { ApiError, errorText } from "./core/api.ts";
import { TokenError } from "./core/auth.ts";
import { DiscoveryError } from "./core/discovery.ts";
import { SignedOutError } from "./core/session.ts";
import { TokenStoreError } from "./core/token-store.ts";
import { safeText } from "./core/safe-text.ts";
import { UsageError } from "./paths.ts";

/** Exit codes. A script can tell "sign in again" (3) from "try again" (5). */
export const EXIT = {
  ok: 0,
  /** The run failed or stopped, or an answer could not be read. */
  failed: 1,
  /** The command line is wrong. */
  usage: 2,
  /** Not signed in, or the sign-in ended: run `elitea login`. */
  signedOut: 3,
  /** This deployment or this client version cannot do it (no browser sign-in, client not registered, too old). */
  unsupported: 4,
  /** A bad moment: no network, a busy server, a lock held by another terminal. Nothing is lost. */
  temporary: 5,
  /** The run is not finished: parked for a person, or still working when the wait ended. */
  pending: 6,
  /** A command that checks or writes files refused: a problem in a file, drift, a published or live version. */
  refused: 7,
  /** Interrupted with Ctrl-C. */
  interrupted: 130,
} as const;

export interface Failure {
  code: number;
  /** A stable word for `--json`. */
  kind: string;
  message: string;
}

export const NOT_SIGNED_IN = "Not signed in. Run: elitea login --url <your deployment>";

/** There is no session for the deployment this run talks to. */
export class NotSignedIn extends Error {
  constructor(message = NOT_SIGNED_IN) {
    super(message);
    this.name = "NotSignedIn";
  }
}

/** This deployment or client version cannot do what was asked (no native client registered, client too old). */
export class Unsupported extends Error {
  constructor(message: string) {
    super(message);
    this.name = "Unsupported";
  }
}

/** A sign-in that did not complete for a reason that is not the server's refusal (a wrong pasted address, a timeout). */
export class SignInError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "SignInError";
  }
}

/** A refusal of the check or the apply: the files or the server's state do not allow it. Exit 7. */
export class Refused extends Error {
  constructor(message: string) {
    super(message);
    this.name = "Refused";
  }
}

/** A message, an exit code and a kind for any error a command can end with. */
export function failureOf(error: unknown): Failure {
  if (error instanceof NotSignedIn) return { code: EXIT.signedOut, kind: "signed_out", message: safeText(error.message, 500) };
  if (error instanceof Unsupported) return { code: EXIT.unsupported, kind: "unsupported", message: safeText(error.message, 1_000) };
  if (error instanceof SignInError) return { code: EXIT.failed, kind: "sign_in", message: safeText(error.message, 1_000) };
  if (error instanceof Refused) return { code: EXIT.refused, kind: "refused", message: safeText(error.message, 1_000) };
  if (error instanceof UsageError) return { code: EXIT.usage, kind: "usage", message: safeText(error.message, 1_000) };
  if (error instanceof TokenError) {
    const message = safeText(error.message, 1_000);
    switch (error.kind) {
      case "invalid_grant":
      case "device_revoked":
        return { code: EXIT.signedOut, kind: "signed_out", message };
      case "upgrade_required":
      case "client_unregistered":
        return { code: EXIT.unsupported, kind: error.kind, message };
      case "rate_limited":
      case "transient":
        return { code: EXIT.temporary, kind: "temporary", message };
      default:
        return { code: EXIT.failed, kind: "rejected", message };
    }
  }
  if (error instanceof SignedOutError) {
    return { code: EXIT.unsupported, kind: "no_native_sign_in", message: NO_BROWSER_SIGN_IN };
  }
  if (error instanceof DiscoveryError) {
    const unreachable = error.status === undefined || error.status >= 500 || error.status === 429;
    return unreachable
      ? { code: EXIT.temporary, kind: "temporary", message: `${safeText(error.message, 300)}. Check the address and the network, then try again.` }
      : { code: EXIT.unsupported, kind: "not_a_deployment", message: `${safeText(error.message, 300)}. Is this the address of an Elitea deployment?` };
  }
  if (error instanceof TokenStoreError) {
    return error.kind === "locked"
      ? { code: EXIT.temporary, kind: "temporary", message: safeText(error.message, 300) }
      : { code: EXIT.failed, kind: "store", message: safeText(error.message, 300) };
  }
  if (error instanceof ApiError) {
    const message = errorText(error);
    switch (error.kind) {
      case "unauthenticated":
        return { code: EXIT.signedOut, kind: "signed_out", message: `${message}. Run: elitea login` };
      case "upgrade-required":
        return { code: EXIT.unsupported, kind: "upgrade_required", message };
      case "rate-limit":
      case "server":
      case "transport":
        return { code: EXIT.temporary, kind: "temporary", message };
      case "bad-input":
        // A bad --project flag or binding file names itself; anything else is a refused request.
        return { code: error.code === "project_override" ? EXIT.usage : EXIT.failed, kind: "bad_request", message };
      default:
        return { code: EXIT.failed, kind: error.kind.replace("-", "_"), message };
    }
  }
  if (error instanceof Error && error.message === "Login cancelled") return { code: EXIT.interrupted, kind: "interrupted", message: "Cancelled." };
  return { code: EXIT.failed, kind: "error", message: errorText(error) };
}

export const NO_BROWSER_SIGN_IN =
  "This deployment does not offer sign-in to command-line tools: no native client is registered on it (or coding clients are switched off). " +
  "An administrator has to register the client `elitea-cli`; see the documentation page for the elitea command line.";
