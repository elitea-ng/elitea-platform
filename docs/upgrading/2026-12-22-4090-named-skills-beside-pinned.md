# A message can name five skills beside the five pinned ones

What changed: the skills pinned to a conversation no longer count toward the five skills that one message can name with `~name` or pick. A turn can now carry up to ten skills. A skill that is both pinned and named is applied once, as named, and a pinned skill gives way to a named skill of the same name. The limit of 64 KiB of skill text stays, for pinned and named skills together. A refusal (`project_skills_limit`, `project_skills_too_large`) says how many skills to remove, or which skill is the largest. A `skills` list with more than five entries is still answered with 400, now with the error `project_skills_limit`. The model still loads a skill from the catalogue only while the turn uses fewer than five.

Who is affected: people who pin skills to conversations, and API clients that read the text of these refusals. The error codes do not change.

What to do: nothing. Upgrade elitea-main and the worker in either order: a worker of an earlier release applies all the skills that elitea-main sends. While old elitea-main replicas still run, a message that reaches one of them has the old limit.
