---
date: 2026-12-18
---
## The GitHub toolkit opens draft pull requests and reads CI results and reviews

**Create pull request** has a new **draft** option that opens the pull request as a draft. A new toolkit setting, **Always Draft Pull Requests**, makes every pull request the toolkit opens a draft, even when the agent asks for a ready one. The tool's answer then says that the setting made it a draft. A person marks the pull request ready for review on GitHub. See [Draft pull requests](/integrations/toolkits/github_toolkit#draft-pull-requests).

Four new read-only tools let an agent see what CI and reviewers said about a change. **Get check runs for ref** and **Get combined status for ref** read the checks and commit statuses of a branch, tag or commit. **List pull request reviews** and **List pull request review comments** read a pull request's reviews and its inline comments, with the file and line of each. See [Reading CI results and reviews](/integrations/toolkits/github_toolkit#reading-ci-results-and-reviews).
