# Agents: tools on demand, Keep ready and Tools in requests (#4807)

**What changed.** When the tool descriptions of an agent are large for the model, a run sends a short list of the tools and the full description only when the model asks for it (ADR-0073). Two settings go with it: **Keep ready** on a toolkit or a module of an agent version (off by default), and **Tools in requests** on a model (**Automatic**, the default, or **Send all**). The module **Smart tools selection** is removed from the web app, the default modules and the docs. The stored name `lazy_tools_mode` stays in the contract as deprecated: it is accepted, kept and ignored, also in agent files and imports. The contract version stays 2.2, and the new fields are optional. The tenant migration `entity_tool_mapping.keep_ready` (a boolean, default false) is applied with the others; no table is rewritten.

**Who is affected.** Operators of a deployment with agents that have many tools, and anyone who used Smart tools selection. Agents with it stored run, open and save as before. Runs of agents with small tool sets send every description as before.

**What to do.** Nothing is required. To send every description always, set `worker.runtime.toolSurface` to `full`, or set **Tools in requests** of a model to **Send all**.
