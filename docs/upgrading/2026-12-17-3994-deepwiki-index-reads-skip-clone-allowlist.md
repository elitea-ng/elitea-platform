# DeepWiki index reads are not put to the git-host allowlist (#3994 R5b)

**What changed.** The DeepWiki host no longer checks the git-host allowlist
(`GIT_ALLOWLIST`) for the `wikis_query` tools that only read the index a
generation built: `search_wiki`, `read_wiki_page`, `search_code` and
`search_symbols`. They never clone. Since the facade sends them the wiki's
code toolkit without its credential (#4015), the check found no base URL and
took the repository's owner segment (`acme` of `acme/notes`) as the clone
host, so every such call was refused with "The clone destination … is not on
the git-host allowlist". Generation and every other tool are checked as
before.

**Who is affected.** Deployments with a restrictive `GIT_ALLOWLIST` (anything
but `*`): agents, chats and the DeepWiki page's search got that refusal from
the four index tools.

**What to do.** Nothing. The DeepWiki host must be from this release.
