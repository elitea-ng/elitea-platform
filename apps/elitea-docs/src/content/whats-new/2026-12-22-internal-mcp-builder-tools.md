---
date: 2026-12-22
---

## The Agent & Pipeline Builder can read the pipeline reference, validate YAML and add toolkits to a version

The internal ELITEA MCP server now lists `get_elitea_core_builder_reference` and `post_elitea_core_validate_pipeline` next to the other agent and pipeline tools, so a builder can load the authoring reference and check pipeline YAML before it saves. `put_elitea_core_version` also takes `tools` to add toolkits of the project to a draft version; a toolkit that is not in the project is refused.
