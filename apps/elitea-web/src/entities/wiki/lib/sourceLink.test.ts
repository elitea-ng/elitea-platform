/** Commit-pinned links to cited lines, per code host (issue 3983). */
import { describe, expect, it } from 'vitest';

import { buildSourceLink } from './sourceLink';

const SHA = '1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b';

describe('buildSourceLink', () => {
  it('GitHub: blob at the commit, #L45-L120, #L45 for one line, none without lines', () => {
    const base = { repository: 'acme/notes', providerType: 'github', commitHash: SHA, path: 'src/app.py' };
    expect(buildSourceLink({ ...base, startLine: 45, endLine: 120 })).toBe(
      `https://github.com/acme/notes/blob/${SHA}/src/app.py#L45-L120`,
    );
    expect(buildSourceLink({ ...base, startLine: 45, endLine: 45 })).toBe(
      `https://github.com/acme/notes/blob/${SHA}/src/app.py#L45`,
    );
    expect(buildSourceLink(base)).toBe(`https://github.com/acme/notes/blob/${SHA}/src/app.py`);
  });

  it('GitLab: /-/blob/ and #L45-120, on a self-hosted host when the repository is a URL', () => {
    expect(
      buildSourceLink({
        repository: 'https://git.example.com/group/sub/proj.git',
        providerType: 'gitlab',
        commitHash: SHA,
        path: 'lib/a b.rb',
        startLine: 45,
        endLine: 120,
      }),
    ).toBe(`https://git.example.com/group/sub/proj/-/blob/${SHA}/lib/a%20b.rb#L45-120`);
    expect(buildSourceLink({ repository: 'g/p', providerType: 'gitlab', commitHash: SHA, path: 'x.rb' })).toBe(
      `https://gitlab.com/g/p/-/blob/${SHA}/x.rb`,
    );
  });

  it('Bitbucket Cloud: /src/ and #lines-45:120', () => {
    const base = { repository: 'team/repo', providerType: 'bitbucket', commitHash: SHA, path: 'a/b.ts' };
    expect(buildSourceLink({ ...base, startLine: 45, endLine: 120 })).toBe(
      `https://bitbucket.org/team/repo/src/${SHA}/a/b.ts#lines-45:120`,
    );
    expect(buildSourceLink({ ...base, startLine: 7 })).toBe(
      `https://bitbucket.org/team/repo/src/${SHA}/a/b.ts#lines-7`,
    );
    expect(buildSourceLink(base)).toBe(`https://bitbucket.org/team/repo/src/${SHA}/a/b.ts`);
  });

  it('Azure DevOps: path, version GC<sha> and the line parameters', () => {
    const base = { repository: 'org/project/repo', providerType: 'ado_repos', commitHash: SHA, path: 'src/a.cs' };
    expect(buildSourceLink({ ...base, startLine: 45, endLine: 120 })).toBe(
      `https://dev.azure.com/org/project/_git/repo?path=/src/a.cs&version=GC${SHA}` +
        '&line=45&lineEnd=120&lineStartColumn=1&lineEndColumn=1',
    );
    expect(buildSourceLink(base)).toBe(`https://dev.azure.com/org/project/_git/repo?path=/src/a.cs&version=GC${SHA}`);
    expect(
      buildSourceLink({ ...base, repository: 'https://org.visualstudio.com/project/_git/repo', startLine: 3 }),
    ).toBe(
      `https://dev.azure.com/org/project/_git/repo?path=/src/a.cs&version=GC${SHA}` +
        '&line=3&lineEnd=3&lineStartColumn=1&lineEndColumn=1',
    );
    // Azure DevOps Server: its own host, the collection first in the path.
    expect(buildSourceLink({ ...base, repository: 'https://tfs.corp.example/Collection/proj/_git/repo' })).toBe(
      `https://tfs.corp.example/Collection/proj/_git/repo?path=/src/a.cs&version=GC${SHA}`,
    );
  });

  it('is null without a commit, for an unknown provider, or when the repository is incomplete', () => {
    const base = { repository: 'acme/notes', providerType: 'github', commitHash: SHA, path: 'a.py' };
    expect(buildSourceLink({ ...base, commitHash: undefined })).toBeNull();
    expect(buildSourceLink({ ...base, commitHash: 'main' })).toBeNull();
    expect(buildSourceLink({ ...base, providerType: 'artifact' })).toBeNull();
    expect(buildSourceLink({ ...base, providerType: undefined })).toBeNull();
    expect(buildSourceLink({ ...base, repository: 'notes' })).toBeNull();
    expect(buildSourceLink({ ...base, path: '' })).toBeNull();
    expect(buildSourceLink({ ...base, providerType: 'ado_repos', repository: 'project/repo' })).toBeNull();
  });
});
