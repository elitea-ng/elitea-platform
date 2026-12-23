/**
 * Who the client is: the id it registered on the deployment, its version, and
 * the words its messages use to tell a person what to do next.
 *
 * Every client (the Pi extension, the `elitea` CLI) sets this once, at start-up,
 * before any request is made. The defaults are neutral and name no host.
 */
export interface ClientProfile {
  /** The native client id registered on the deployment (admin native_clients). */
  clientId: string;
  /** Sent as `X-Client-Version` on every request; the deployment's 426 gate reads it. */
  version: string;
  /** What this client is called in a message ("pi-elitea-ng"). */
  productName: string;
  /** The command that signs in again, as the person types it ("/login elitea", "elitea login"). */
  signInCommand: string;
  /** The action that updates this client ("pi update"). */
  updateHint: string;
  /** Prefix of the name of a conversation this client starts. */
  conversationLabel: string;
}

const DEFAULT_PROFILE: ClientProfile = {
  clientId: "elitea-client",
  version: "0.0.0",
  productName: "Elitea client",
  signInCommand: "the sign-in command",
  updateHint: "update this client",
  conversationLabel: "Elitea ask",
};

let current: ClientProfile = DEFAULT_PROFILE;

/** Sets the profile (the fields given replace the defaults; call once at start-up). */
export function configureClient(profile: Partial<ClientProfile>): void {
  current = { ...DEFAULT_PROFILE, ...profile };
}

export function clientProfile(): ClientProfile {
  return current;
}
