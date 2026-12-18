/**
 * A link to cited lines on the code host, pinned to the commit the wiki was
 * generated from (issue 3983).
 *
 * PINNED, NOT BRANCH-RELATIVE. The line numbers in a citation are the lines at
 * the manifest's `commit_hash`; a link to the branch would open whatever the
 * file says today, and the range would point at different code. So a wiki with
 * no commit gets NO link (`null`), and so does a provider this file does not
 * know: a chip without a link is honest, a link to the wrong lines is not.
 *
 * The line-anchor syntax differs per host:
 *
 *   GitHub           …/blob/<sha>/<path>#L45-L120
 *   GitLab           …/-/blob/<sha>/<path>#L45-120
 *   Bitbucket Cloud  …/src/<sha>/<path>#lines-45:120
 *   Azure DevOps     …/_git/<repo>?path=/<path>&version=GC<sha>&line=45&lineEnd=120&lineStartColumn=1&lineEndColumn=1
 */
import { parseRepositoryIdentity } from './repoUrl';

export interface SourceLinkInput {
  /** The manifest's `repository`: `owner/repo`, or a URL on a self-hosted host. */
  readonly repository: string | null | undefined;
  /** The manifest's `provider_type`: github, gitlab, bitbucket or ado_repos. */
  readonly providerType: string | null | undefined;
  readonly commitHash: string | null | undefined;
  readonly path: string;
  readonly startLine?: number | undefined;
  readonly endLine?: number | undefined;
}

type Provider = 'github' | 'gitlab' | 'bitbucket' | 'ado';

const PUBLIC_HOSTS: Readonly<Record<Provider, string>> = {
  github: 'https://github.com',
  gitlab: 'https://gitlab.com',
  bitbucket: 'https://bitbucket.org',
  ado: 'https://dev.azure.com',
};

const PROVIDERS: Readonly<Record<string, Provider>> = {
  github: 'github',
  gitlab: 'gitlab',
  bitbucket: 'bitbucket',
  ado: 'ado',
  ado_repos: 'ado',
  azure_devops: 'ado',
};

const COMMIT = /^[0-9a-f]{7,64}$/i;

interface Target {
  readonly origin: string;
  /** Path segments of the repository, e.g. `['owner', 'repo']`. */
  readonly repo: readonly string[];
  readonly sha: string;
  /** Path segments of the file. */
  readonly file: readonly string[];
  readonly start: number | undefined;
  readonly end: number | undefined;
}

/** The host a repository URL names, else the provider's public one. */
function originOf(repository: string, provider: Provider): string {
  if (/^https?:\/\//i.test(repository)) {
    try {
      return new URL(repository).origin;
    } catch {
      return PUBLIC_HOSTS[provider];
    }
  }
  return PUBLIC_HOSTS[provider];
}

const encodePath = (segments: readonly string[]): string => segments.map(encodeURIComponent).join('/');

/** The end line, only when it is a real range (an end after the start). */
function rangeEnd(target: Target): number | undefined {
  return target.end !== undefined && target.start !== undefined && target.end > target.start ? target.end : undefined;
}

function githubLink(t: Target): string {
  const end = rangeEnd(t);
  const anchor = t.start === undefined ? '' : `#L${String(t.start)}${end === undefined ? '' : `-L${String(end)}`}`;
  return `${t.origin}/${encodePath(t.repo)}/blob/${t.sha}/${encodePath(t.file)}${anchor}`;
}

function gitlabLink(t: Target): string {
  const end = rangeEnd(t);
  const anchor = t.start === undefined ? '' : `#L${String(t.start)}${end === undefined ? '' : `-${String(end)}`}`;
  return `${t.origin}/${encodePath(t.repo)}/-/blob/${t.sha}/${encodePath(t.file)}${anchor}`;
}

function bitbucketLink(t: Target): string {
  const end = rangeEnd(t);
  const anchor = t.start === undefined ? '' : `#lines-${String(t.start)}${end === undefined ? '' : `:${String(end)}`}`;
  return `${t.origin}/${encodePath(t.repo)}/src/${t.sha}/${encodePath(t.file)}${anchor}`;
}

/**
 * Azure DevOps Services lives at dev.azure.com (a `*.visualstudio.com` URL is
 * the same service, under its old host); any other host is an Azure DevOps
 * Server, which keeps the collection as the first path segment.
 */
function adoOrigin(origin: string): string {
  const host = new URL(origin).hostname.toLowerCase();
  return host === 'dev.azure.com' || host.endsWith('.visualstudio.com') ? PUBLIC_HOSTS.ado : origin;
}

/**
 * Azure DevOps addresses a repository as organisation / project / repository.
 * A `*.visualstudio.com` URL carries the organisation in its host, and
 * `parseRepositoryIdentity` has already lifted it into the path.
 */
function adoLink(t: Target): string | null {
  if (t.repo.length < 3) return null;
  const [organization = '', project = '', ...rest] = t.repo;
  const base = `${adoOrigin(t.origin)}/${encodeURIComponent(organization)}/${encodeURIComponent(project)}/_git/${encodePath(rest)}`;
  const params = [`path=/${encodePath(t.file)}`, `version=GC${t.sha}`];
  if (t.start !== undefined) {
    const end = rangeEnd(t) ?? t.start;
    params.push(`line=${String(t.start)}`, `lineEnd=${String(end)}`, 'lineStartColumn=1', 'lineEndColumn=1');
  }
  return `${base}?${params.join('&')}`;
}

/**
 * The URL of `path` (and its lines) at the wiki's commit, or null when no
 * exact link can be made: an unknown provider (an artifact folder has no code
 * host), no commit, no repository, or no path.
 */
export function buildSourceLink(input: SourceLinkInput): string | null {
  const target = targetOf(input);
  if (target === null) return null;
  switch (target.provider) {
    case 'github':
      return githubLink(target);
    case 'gitlab':
      return gitlabLink(target);
    case 'bitbucket':
      return bitbucketLink(target);
    case 'ado':
      return adoLink(target);
  }
}

/** Everything a link needs, or null when one of the parts is missing. */
function targetOf(input: SourceLinkInput): (Target & { readonly provider: Provider }) | null {
  const provider = PROVIDERS[(input.providerType ?? '').toLowerCase()];
  const sha = (input.commitHash ?? '').trim();
  const repository = (input.repository ?? '').trim();
  const file = input.path.replace(/^\.\//, '').split('/').filter(Boolean);
  if (provider === undefined || !COMMIT.test(sha) || file.length === 0) return null;
  const repo = (parseRepositoryIdentity(repository).repository ?? '').split('/').filter(Boolean);
  if (repo.length < 2) return null;
  return {
    provider,
    origin: originOf(repository, provider),
    repo,
    sha,
    file,
    start: input.startLine,
    end: input.endLine,
  };
}
