# Release notes are held under GitHub's size limit (#3650)

**What changes.**

- GitHub refuses a release body over 125,000 characters. The 2026-12-13
  nightly failed on it: the notes listed the 317 commits since v7.10.0.
- `publish.yml` now holds the notes of a nightly or dev pre-release to
  100,000 characters (`scripts/ci/cap-release-notes.mjs`). A longer list is
  cut at a whole line and ends with a line that counts what was left out and
  links the compare view from the last release to this commit.
- A stable release gets the same budget through `releaseBodyTemplate` in
  `.releaserc.json`; the link there compares the two release tags.
- The 25,000 characters left are for the sections the desktop and blueprint
  jobs append to the same release.

**What you do.** Nothing. Notes under the budget are published unchanged.
