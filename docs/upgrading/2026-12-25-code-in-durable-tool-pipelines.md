# Code nodes in saved pipeline tools of saved Agents

- **What changed.**
  - **A saved Agent may call a saved pipeline tool that holds a Code node**, as the Agent of the started run and as the
    Agent of a Map item or Parallel branch. Before, a Map item or Parallel branch with such an Agent was refused before
    the run with `graph.fanout.agent_tool_pipeline_unsupported` (cause `fanout_agent_tool_pipeline_code`). That refusal is
    no longer raised for a Code node; it is still raised for an Agent node in the pipeline tool and for a pipeline
    reached through another Agent.
  - The Code node's own limits, package rules, secrets and network rules do not change. The Worker asks Main for the
    `code_recovery` purpose only, plus `code_debug`, `code_workspace` or `platform_broker` when a Code node of the
    pipeline declares them.
- **What to do.** Nothing. No migration, no setting.
