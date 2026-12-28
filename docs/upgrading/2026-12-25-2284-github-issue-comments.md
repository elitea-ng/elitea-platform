# GitHub: `get_issue` returns a window of comments, file listings take `repo_name` (issue 2284)

**What changed.** The GitHub toolkit's `get_issue` now returns the comment thread: `comments` is a list of up
to 30 comments from `comments_offset` (0 by default), each with `body`, `user`, `created_at`, `url` and
`author_association`, and `comments_total` holds the number of comments that `comments` used to hold. A
`comments_note` names the offset that reads the next ones. `list_files_in_main_branch`,
`list_files_in_bot_branch` and `get_files_from_directory` take an optional `repo_name` and list that
repository at its default branch.

**Who is affected.** A pipeline or agent that reads the `comments` field of `get_issue` as a number. It reads
`comments_total` now.

**What to do.** Change such a mapping from `comments` to `comments_total`. Roll the Worker together with Main
as usual.
