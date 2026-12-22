/**
 * PKCE (RFC 7636) and state generation for the Elitea native sign-in flow.
 *
 * The Elitea authorize endpoint requires a 43-character base64url S256
 * challenge; both the verifier and the challenge are 43 characters from
 * 32 random bytes.
 */
import { createHash, randomBytes, randomUUID } from "node:crypto";

export interface PkceChallenge {
  verifier: string;
  challenge: string;
}

export function generatePkce(): PkceChallenge {
  const verifier = randomBytes(32).toString("base64url");
  const challenge = createHash("sha256").update(verifier).digest("base64url");
  return { verifier, challenge };
}

export function generateState(): string {
  return randomUUID();
}
