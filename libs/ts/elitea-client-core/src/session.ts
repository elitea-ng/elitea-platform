/**
 * The signed-in session of one deployment: a fresh access token on demand,
 * kept across processes by a token store.
 *
 * The session never leaves its deployment. A stored session names the origin
 * that issued it; asked for another origin, the session reads as signed out,
 * and the token is not handed out. Callers put the token into requests to
 * `origin` only (ApiClient does: its requests go to the origin it was made
 * for, and a redirect to another one is not followed with the credential).
 */
import { TokenError, refreshToken, type Credentials } from "./auth.ts";
import { fetchDiscovery } from "./discovery.ts";
import { normalizeOrigin } from "./origin.ts";
import type { TokenStore } from "./token-store.ts";

export interface TokenSessionOptions {
  store: TokenStore;
  /** The deployment the session belongs to. */
  origin: string;
  /** The token endpoint, or a function that finds it (default: the deployment's discovery document). */
  tokenEndpoint?: string | ((signal?: AbortSignal) => Promise<string>);
  /** The clock, in ms since the epoch (tests). */
  now?: () => number;
}

export class SignedOutError extends Error {
  constructor() {
    super("Not signed in to this deployment.");
    this.name = "SignedOutError";
  }
}

export class TokenSession {
  private readonly store: TokenStore;
  private readonly origin: string;
  private readonly endpoint: NonNullable<TokenSessionOptions["tokenEndpoint"]>;
  private readonly now: () => number;
  /** A refreshed session the store refused to take: the old refresh token is spent, so this one is the only good one. */
  private unsaved?: Credentials;

  constructor(options: TokenSessionOptions) {
    this.store = options.store;
    this.origin = normalizeOrigin(options.origin);
    this.now = options.now ?? Date.now;
    this.endpoint = options.tokenEndpoint ?? (async (signal) => {
      const discovery = await fetchDiscovery(this.origin, signal);
      if (!discovery.nativeAuth) throw new SignedOutError();
      return discovery.nativeAuth.tokenEndpoint;
    });
  }

  private async current(): Promise<Credentials | undefined> {
    if (this.unsaved) return this.unsaved;
    const stored = await this.store.read();
    return stored && normalizeOrigin(stored.origin) === this.origin ? stored.credentials : undefined;
  }

  /** Stores the credentials of a completed sign-in (replacing any session, of any deployment). */
  async signedIn(credentials: Credentials): Promise<void> {
    this.unsaved = undefined;
    await this.store.withLock(() => this.store.write({ origin: this.origin, credentials }));
  }

  /** True when a session of this deployment is stored (it may need a refresh). */
  async hasSession(): Promise<boolean> {
    return (await this.current()) !== undefined;
  }

  /** Forgets the session of this deployment. */
  async signedOut(): Promise<void> {
    this.unsaved = undefined;
    await this.store.withLock(async () => {
      if (await this.current()) await this.store.clear();
    });
  }

  /** The stored refresh token, for a revoke call; undefined when signed out. */
  async refreshTokenForRevoke(): Promise<string | undefined> {
    return (await this.current())?.refresh;
  }

  /**
   * A valid access token, or null when signed out. An expired token is
   * refreshed under the store's lock, after reading the session again: another
   * process may have refreshed while this one waited, and the refresh token it
   * spent is not this one's to spend. A dead session (`TokenError.sessionLost`)
   * is removed and the error is rethrown; any other failure keeps the session.
   */
  async accessToken(signal?: AbortSignal): Promise<string | null> {
    const first = await this.current();
    if (!first) return null;
    if (first.expires > this.now()) return first.access;
    return this.store.withLock(async () => {
      const latest = await this.current();
      if (!latest) return null;
      if (latest.expires > this.now()) return latest.access;
      const endpoint = typeof this.endpoint === "string" ? this.endpoint : await this.endpoint(signal);
      try {
        const next = await refreshToken(endpoint, latest.refresh, signal);
        // Extras the server did not send again (the device id) carry over.
        const merged = { ...latest, ...next };
        try {
          await this.store.write({ origin: this.origin, credentials: merged });
          this.unsaved = undefined;
        } catch {
          // The server has spent the old refresh token. Keep the new session in
          // this process, so the next call does not present the spent one, and
          // try to save it again at the next refresh.
          this.unsaved = merged;
        }
        return next.access;
      } catch (error) {
        if (error instanceof TokenError && error.sessionLost) await this.store.clear();
        throw error;
      }
    }, signal);
  }
}
