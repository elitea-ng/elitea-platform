#!/usr/bin/env node
// The next version a stable release would cut from HEAD, read from local git
// only. publish.yml's pre-release step (nightly, dev) uses it when the
// semantic-release dry run returns no version.
//
// WHY. The dry run is not a pure function of the checked-out commit.
// semantic-release first runs `git push --dry-run HEAD:<branch>`, and when the
// remote branch has moved past HEAD it logs "The local branch main is behind
// the remote one, therefore a new version won't be published" and returns
// nothing. The step read that empty answer as "nothing releasable" and cut
// `<last>.<patch+1>`. On 2026-12-09 (run 48326812433) the scheduled run
// started late, #3372 merged 11 s after the run took its commit, and the
// nightly came out as 7.10.1-nightly while the four before it were
// 7.11.0-nightly.
//
// WHAT IT DOES. The same analysis as .releaserc.json (commit-analyzer with the
// conventionalcommits preset and its default release rules), over
// `<last stable tag>..HEAD`, where the last stable tag is the highest
// `vX.Y.Z` merged into HEAD, as semantic-release picks it:
//   - `type!:` or a `BREAKING CHANGE:` / `BREAKING-CHANGE:` footer: major;
//   - feat / FEAT: minor;
//   - fix / FIX / perf / a revert: patch;
//   - a commit that says `[skip release]` or `[release skip]` is ignored.
// No releasable commit gives the last version's patch + 1, which is what the
// step did before (a preview of the next patch).
//
// Prints `version=<X.Y.Z>`, `type=<major|minor|patch|none>`, `last=<X.Y.Z>`
// and `commits=<n>` lines, for $GITHUB_OUTPUT. Only the standard library.
//
//   node scripts/ci/next-prerelease-version.mjs
//   node --test scripts/ci/next-prerelease-version.test.mjs

import { execFileSync } from "node:child_process";
import path from "node:path";
import { fileURLToPath } from "node:url";

// conventional-changelog-conventionalcommits 8 parserOpts.
const HEADER = /^(\w*)(?:\((.*)\))?!?: (.*)$/;
const BREAKING_HEADER = /^(\w*)(?:\((.*)\))?!: (.*)$/;
const BREAKING_NOTE = /^BREAKING[ -]CHANGE:/m;
const REVERT = /^(?:Revert|revert:)\s"?([\s\S]+?)"?\s*This reverts commit (\w*)\./i;
// semantic-release's analyzeCommits preprocess.
const SKIP = /\[skip\s+release]|\[release\s+skip]/i;
const STABLE_TAG = /^v(\d+)\.(\d+)\.(\d+)$/;

const RANK = { none: 0, patch: 1, minor: 2, major: 3 };

/** The release type of one commit message. */
export function commitType(message) {
  const text = message.trim();
  if (!text || SKIP.test(text)) return "none";
  const header = text.split("\n", 1)[0];
  if (BREAKING_HEADER.test(header) || BREAKING_NOTE.test(text)) return "major";
  if (REVERT.test(text)) return "patch";
  const match = HEADER.exec(header);
  if (!match) return "none";
  const type = match[1];
  if (type === "feat" || type === "FEAT") return "minor";
  if (type === "fix" || type === "FIX" || type === "perf") return "patch";
  return "none";
}

/** The highest release type of a list of commit messages. */
export function releaseType(messages) {
  let best = "none";
  for (const message of messages) {
    const type = commitType(message);
    if (RANK[type] > RANK[best]) best = type;
    if (best === "major") break;
  }
  return best;
}

/** `X.Y.Z` after a `type` bump of `last`; `none` previews the next patch. */
export function bump(last, type) {
  const match = /^(\d+)\.(\d+)\.(\d+)$/.exec(last);
  if (!match) throw new Error(`last version ${JSON.stringify(last)} is not X.Y.Z`);
  const [major, minor, patch] = match.slice(1).map(Number);
  if (type === "major") return `${major + 1}.0.0`;
  if (type === "minor") return `${major}.${minor + 1}.0`;
  return `${major}.${minor}.${patch + 1}`;
}

/** The highest `vX.Y.Z` tag of a list, or null. */
export function lastStableTag(tags) {
  let best = null;
  let bestKey = null;
  for (const tag of tags) {
    const match = STABLE_TAG.exec(tag.trim());
    if (!match) continue;
    const key = match.slice(1).map(Number);
    if (!bestKey || key[0] > bestKey[0] || (key[0] === bestKey[0] && (key[1] > bestKey[1] || (key[1] === bestKey[1] && key[2] > bestKey[2])))) {
      best = tag.trim();
      bestKey = key;
    }
  }
  return best;
}

function git(args, cwd) {
  return execFileSync("git", args, { cwd, encoding: "utf8", maxBuffer: 256 * 1024 * 1024 });
}

/** Read the repository at `cwd` and compute the next version from HEAD. */
export function compute(cwd) {
  const tag = lastStableTag(git(["tag", "--merged", "HEAD"], cwd).split("\n"));
  const range = tag ? [`${tag}..HEAD`] : ["HEAD"];
  const messages = git(["log", "--format=%B%x00", ...range], cwd)
    .split("\0")
    .map((m) => m.trim())
    .filter(Boolean);
  const last = tag ? tag.slice(1) : "0.0.0";
  const type = releaseType(messages);
  return { version: bump(last, type), type, last, commits: messages.length };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const result = compute(process.cwd());
  for (const [key, value] of Object.entries(result)) process.stdout.write(`${key}=${value}\n`);
}
