---
date: 2026-12-25
---
## Agent files can be planned and applied by key

An agent file can now carry a `key`, the stable name of the agent in its project, and a toolkit entry can point at an existing toolkit with `ref`. Two new routes read a file and say what applying it would do (`agent_file_plan`), or write it as a draft (`agent_file_apply`). Apply never publishes, never changes a published version, a toolkit that exists, the risk tier, the owner or a tag, and never carries a credential. It refuses a version that a webhook, a schedule or an old trigger runs, unless you allow it for an agent at the low risk tier, and it refuses when the version was saved in the product after the last apply. The export now writes the key; an agent that has none gets one derived from its name, marked in the file. An export can also give the file of one agent without the files of the agents it attaches (`include_nested=false`). This is available through the API now; the command line follows. See [Agent file format](/reference/agent-file-format#apply-a-file-to-a-project).
