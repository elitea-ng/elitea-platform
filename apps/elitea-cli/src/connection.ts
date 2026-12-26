/** Opening the stored session of a deployment for the commands that use it. */
import { join } from "node:path";
import { ApiClient } from "./core/api.ts";
import { normalizeOrigin } from "./core/origin.ts";
import { FileTokenStore } from "./core/token-store.ts";
import { TokenSession } from "./core/session.ts";
import { OVERRIDE_CODE, readBinding, BINDING_DIRECTORY, BINDING_FILE } from "./core/binding.ts";
import { ApiError } from "./core/api.ts";
import { isOldNumberId, parseObjectId } from "./core/ids.ts";
import { ProjectResolver, type ProjectOverride, type Resolution } from "./core/projects.ts";
import { NotSignedIn } from "./failure.ts";
import type { Runtime } from "./io.ts";
import { SESSION_FILE, UsageError, configDir, namedOrigin } from "./paths.ts";
import { apiKeyOf } from "./secrets.ts";

export function storeOf(rt: Pick<Runtime, "env">): FileTokenStore {
  return new FileTokenStore(join(configDir(rt.env), SESSION_FILE));
}

/** Where a command gets its credential: the stored session, or the key of `ELITEA_API_KEY`. */
export interface Credential {
  accessToken(signal?: AbortSignal): Promise<string | null>;
}

export interface Connection {
  origin: string;
  /** True when this run named the deployment (--url or the environment), so a hint must repeat it. */
  named: boolean;
  /** True when the credential is `ELITEA_API_KEY`: there is no session, and nothing is read from or written to the session file. */
  keyed: boolean;
  session: Credential;
  api: ApiClient;
}

/** The session of the named deployment, or of the one that was signed in to last. Throws NotSignedIn without one. */
export async function connect(rt: Runtime, flagUrl: string | undefined, options: { minValidMs?: number } = {}): Promise<Connection> {
  const key = apiKeyOf(rt.env);
  if (key !== undefined) {
    // The key is the credential of a pipeline that names its deployment. It is never sent to an address
    // the session file chose, and the session file is neither read nor written.
    const named = namedOrigin(flagUrl, rt.env);
    if (!named) throw new UsageError("ELITEA_API_KEY needs the deployment it is for: set ELITEA_URL (or pass --url).");
    const credential: Credential = { accessToken: async () => key };
    return { origin: named, named: true, keyed: true, session: credential, api: new ApiClient(named, async () => key) };
  }
  const store = storeOf(rt);
  const named = namedOrigin(flagUrl, rt.env);
  const stored = await store.read();
  const origin = named ?? (stored ? normalizeOrigin(stored.origin) : undefined);
  if (!origin) throw new NotSignedIn();
  if (!stored || normalizeOrigin(stored.origin) !== origin) {
    throw new NotSignedIn(
      stored
        ? `Not signed in to ${origin} (the stored sign-in is for ${normalizeOrigin(stored.origin)}). Run: elitea login --url ${origin}`
        : `Not signed in to ${origin}. Run: elitea login --url ${origin}`,
    );
  }
  const now = options.minValidMs ? () => Date.now() + options.minValidMs! : undefined;
  const session = new TokenSession({ store, origin, ...(now ? { now } : {}) });
  const api = new ApiClient(origin, () => session.accessToken(rt.signal));
  return { origin, named: named !== undefined, keyed: false, session, api };
}

/** `--project <id>`, else the repository's `.elitea/project.json`. The flag wins. */
export function projectOverride(rt: Runtime, flag: string | undefined): () => Promise<ProjectOverride | null> {
  return async () => {
    if (flag !== undefined) {
      const id = parseObjectId(flag.trim());
      if (id === null) {
        throw new UsageError(
          isOldNumberId(flag.trim())
            ? `--project ${flag.trim()} is an old project number, which the platform no longer accepts. Choose the project again with its GUID: --project <project id> (the project id is on the project's page in the web app).`
            : "--project needs a project id (a GUID)",
        );
      }
      return { projectId: id, source: "flag", label: "--project" };
    }
    const binding = await readBinding(rt.cwd);
    return binding ? { projectId: binding.projectId, source: "binding", label: `${BINDING_DIRECTORY}/${BINDING_FILE}` } : null;
  };
}

/** Where the project came from, in words. */
export function sourceNote(resolution: Resolution): string {
  switch (resolution.source) {
    case "flag": return "--project";
    case "binding": return `${BINDING_DIRECTORY}/${BINDING_FILE} of this repository`;
    case "personal": return "your personal project";
    case "selection": return "your saved choice";
    case "session": return "chosen in this session";
    default: return "the first project you can use";
  }
}

export async function resolveProject(rt: Runtime, connection: Connection, flag: string | undefined): Promise<Resolution & { project: NonNullable<Resolution["project"]> }> {
  const resolver = new ProjectResolver(() => connection.api, configDir(rt.env), connection.origin, { override: projectOverride(rt, flag), chooseAgain: "Choose the project again with --project <project id> (a GUID) for one command. To keep the choice, set it in the repository's .elitea/project.json; the old saved file is then no longer read." });
  const resolution = await resolver.current(rt.signal);
  if (resolution.project === null) {
    throw new ApiError("not-found", "You have no project that can be used. Open the web app once to create your personal project, or ask an administrator to add you to one.");
  }
  return resolution as Resolution & { project: NonNullable<Resolution["project"]> };
}

export { OVERRIDE_CODE };
