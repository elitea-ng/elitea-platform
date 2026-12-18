# GitHub toolkit results name the author's association (#3866)

**What changed.** The GitHub toolkit's issue and pull-request reads now include
GitHub's `author_association` field, as GitHub sends it (`OWNER`, `MEMBER`,
`COLLABORATOR`, `CONTRIBUTOR`, `FIRST_TIME_CONTRIBUTOR`, `FIRST_TIMER`,
`MANNEQUIN`, `NONE`), or `null` when GitHub sends none:

- **Get issue**, **Get issues** and **Search issues**: on each issue;
- **List open pull requests** and **Get pull request**: on each pull request,
  and on each comment **Get pull request** returns.

A value that is not one upper-case word (at most 64 bytes) fails the call as
an invalid GitHub response instead of reaching the model. Tool names and
argument schemas are unchanged.

**Who is affected.** Agents that read these results see one more field. An
agent, pipeline or test that compares a result to an exact JSON value must
allow the new key. No configuration, migration or API change.

The recipe that uses the field to keep outsiders' issues from steering an
agent is in the docs: Factory agents, "Untrusted issue text".
