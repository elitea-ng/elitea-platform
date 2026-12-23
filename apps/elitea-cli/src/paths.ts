/** Where the command line keeps its files, and which deployment a command talks to. */
import { homedir } from "node:os";
import { join } from "node:path";

export type Env = Record<string, string | undefined>;

/**
 * The directory of the session and the saved choices. `ELITEA_CONFIG_DIR` wins;
 * then `%APPDATA%\elitea` on Windows and `$XDG_CONFIG_HOME/elitea` (or
 * `~/.config/elitea`) elsewhere. All of these are inside the person's own
 * profile; the files in it are created readable by the owner only.
 */
export function configDir(env: Env, platform: NodeJS.Platform = process.platform): string {
  const given = env.ELITEA_CONFIG_DIR?.trim();
  if (given) return given;
  if (platform === "win32") return join(env.APPDATA?.trim() || join(homedir(), "AppData", "Roaming"), "elitea");
  return join(env.XDG_CONFIG_HOME?.trim() || join(homedir(), ".config"), "elitea");
}

export const SESSION_FILE = "session.json";

export class UsageError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "UsageError";
  }
}

const LOOPBACK = /^(localhost|127(\.\d{1,3}){3}|\[::1\])$/i;

/**
 * The origin of a deployment, from `--url`, `ELITEA_URL` or `ELITEA_ORIGIN`.
 * Only an origin is taken: no user name, path, query or fragment. A token is
 * sent to this address, so plain http is refused unless it is this machine
 * (or `ELITEA_ALLOW_HTTP=1`, for a test deployment on a trusted network).
 */
export function parseOrigin(input: string, env: Env = {}): string {
  let url: URL;
  try {
    url = new URL(input.trim());
  } catch {
    throw new UsageError(`"${input.slice(0, 80)}" is not a deployment address. Use the address of the deployment, for example https://elitea.example.com`);
  }
  if (url.protocol !== "https:" && url.protocol !== "http:") throw new UsageError("The deployment address must start with https://");
  if (url.username || url.password) throw new UsageError("The deployment address must not hold a user name or password.");
  if ((url.pathname !== "/" && url.pathname !== "") || url.search || url.hash) {
    throw new UsageError("Give the origin of the deployment only (scheme, host and port), without a path, query or fragment.");
  }
  if (url.protocol === "http:" && !LOOPBACK.test(url.hostname) && env.ELITEA_ALLOW_HTTP !== "1") {
    throw new UsageError("This deployment address uses plain http, which would send your sign-in unprotected. Use https (ELITEA_ALLOW_HTTP=1 allows http on a trusted test network).");
  }
  return url.origin;
}

/** The address named for this run: the flag, then the environment; undefined when neither names one. */
export function namedOrigin(flag: string | undefined, env: Env): string | undefined {
  const raw = flag?.trim() || env.ELITEA_URL?.trim() || env.ELITEA_ORIGIN?.trim();
  return raw ? parseOrigin(raw, env) : undefined;
}
