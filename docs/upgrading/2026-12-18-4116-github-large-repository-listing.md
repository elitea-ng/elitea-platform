# GitHub toolkit: file listings on large repositories (#4116)

**What changed.** The native GitHub toolkit's file listings no longer fail on
a large repository.

- **Get files from directory** finds the folder one tree level at a time
  (`GET /repos/{owner}/{repo}/git/trees/{sha}`, not recursive) and reads only
  that folder's tree recursively. It used to read the whole repository's
  recursive tree and filter it, so on a repository whose tree was over the
  8 MiB response limit (elitea-platform: 8,771,766 bytes, 27,964 files) every
  folder failed. A path that is not a folder on the branch is now a not-found
  error with a sentence naming the path (code `github.resource.not_found`),
  where it used to be an empty list.
- **Tree answers stream.** A `git/trees` answer is parsed as it arrives, one
  entry at a time; only the listed paths are kept. The limits apply to the
  listing (10,000 files, 200,000 characters), not to GitHub's raw bytes. The
  8 MiB response cap is gone for tree reads; a 128 MiB ceiling per answer
  remains as a guard against a broken or endless answer. Memory per listing
  is the listed paths plus one entry and a few body chunks.
- **GitHub truncation.** When GitHub marks a recursive tree `truncated`, the
  listing reads that tree one level and each sub-folder recursively, as deep
  as needed, at most 256 tree reads and 5 minutes per listing (each read 120
  seconds, 30 seconds without data). Past those it says the tree is too large
  to read in one listing, without a file count. A folder on the path whose
  own level GitHub cuts is told as such, not as the folder being too large.
  A submodule path is told as a submodule. A tree answer without its `tree`
  array, or with a string over 64 KiB, is an invalid response, never an
  empty list.
- **Over the limits.** **List files in main branch**, **List files in bot
  branch**, and a folder over the limits refuse with a sentence that names
  the file count and suggests **Get files from directory** or **Search code**,
  never a cut list.
- **Error category.** A GitHub answer or output over a limit
  (`github.response.resource_exhausted`, `github.output.resource_exhausted`)
  is now category `unsupported` with its own sentence, no longer
  `invalid_input` ("tool execution rejected invalid input"), and is not
  retried. This covers every GitHub read tool: file reads, the diff tools,
  commit, pull request, issue, workflow and project reads.

Other GitHub reads keep their response caps (2 MiB for a file, a commit or
pull request file page, a comparison): their size follows what one call asks
for, not the size of the repository.

Tool names, argument schemas and the per-repository GitHub App tokens are
unchanged.

**Operators.** No configuration, migration or API change. A folder listing
now makes one request per path level plus one; a whole-branch listing whose
tree GitHub truncates makes more (at most 256).
