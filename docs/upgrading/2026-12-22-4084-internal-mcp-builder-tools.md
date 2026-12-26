# The internal ELITEA MCP lists two more builder tools and a version update takes toolkits

What changed: the `applications` category of the internal ELITEA MCP server (`/app/<project GUID>/mcp/elitea_core/applications`) lists 10 tools instead of 8. `get_elitea_core_builder_reference` returns the pipeline authoring reference and `post_elitea_core_validate_pipeline` checks pipeline YAML; both run the same code and need the same permissions as `get_pipeline_docs` and `validate_pipeline_yaml` of the builder category. `put_elitea_core_version` accepts `tools`, a list of `{"toolkit_id": "<toolkit GUID>", "selected_tools": [...]}` entries that adds toolkits to the version (existing links stay). The agent types a write accepts are unchanged: `openai` (and the alias `agent`) and `pipeline`; any other value is refused with a message that names them. The tool `get_elitea_core_run_progress` of the previous platform has no counterpart. The OpenAPI contract is unchanged.

Who is affected: clients and agents that read `tools/list` of this category and compare it to a fixed list, and callers that sent `tools` to `put_elitea_core_version` and got `unsupported update field: tools`.

What to do: nothing is required. A caller that sends `tools` now also needs the permission `models.applications.tool.patch` in the project; give it to the role if that caller is expected to link toolkits.
