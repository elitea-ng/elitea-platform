//! Which tools the sidecar serves, per toolkit family.
//!
//! The legacy plugin's routing table (provenance:
//! `tests/fixtures/PROVENANCE.md`): the `inventory` family (ingestion, graph
//! management, retrieval, presets, cache, status, maintenance, and — since
//! descriptor revision `legacy-v2` — graph transfer) and the
//! `inventory_search` family the agent surfaces call (since `legacy-v3`, with
//! the source file reads, and since `legacy-v4` with `get_index_status`); `get_subgraph` (the
//! canvas's bounded neighbourhood, #3970) is this engine's own. The five tools the descriptor advertises and no
//! implementation ever served (`delta_update` and four never-routed ones) are
//! not here: the Go host refuses them before the socket (`DeferredTools` in
//! `internal/apps/inventory/run`). `tests/descriptor.rs` holds this table to
//! the descriptor the host serves.

/// The `inventory` family.
pub const INVENTORY_TOOLS: [&str; 30] = [
    "run_ingestion",
    "remove_source_entities",
    "list_ingested_sources",
    "list_graphs",
    "load_graph",
    "get_graph_info",
    "search_graph",
    "get_entity",
    "get_entity_content",
    "impact_analysis",
    "get_related_entities",
    "get_cross_source_relations",
    "get_stats",
    "list_entities_by_type",
    "list_entities_by_layer",
    "list_entities_by_source",
    "list_presets",
    "get_preset_info",
    "get_cache_stats",
    "cleanup_cache",
    "get_ingestion_status",
    "get_sources_status",
    "get_entities_by_ids",
    "get_entity_neighbors",
    "get_subgraph",
    "normalize_types",
    "rebuild_indices",
    "smart_normalize_types",
    "import_graph",
    "export_graph",
];

/// The `inventory_search` family. `read_file`, `search_code` and
/// `get_entity_content` (descriptor revision `legacy-v3`, #4008) read the
/// toolkit's source files directly, as Ask's tools of the same names do.
pub const SEARCH_TOOLS: [&str; 10] = [
    "search_knowledge_graph",
    "get_entity_details",
    "get_related_entities",
    "query_graph",
    "list_entity_types",
    "investigate",
    "read_file",
    "search_code",
    "get_entity_content",
    "get_index_status",
];

/// The `platform` family (issue #1244): the two deletions the platform
/// makes through the host's gRPC platform service. They are NOT toolkit
/// tools: the host's admission table and the descriptor name neither, so no
/// toolkit offers them to a user or an agent, and the engine's socket is the
/// host's alone. `delete_graph` deletes one toolkit's graph (the platform
/// calls it when an Inventory toolkit is deleted), `delete_project_graphs`
/// every graph of the project (project deletion).
pub const PLATFORM_TOOLS: [&str; 2] = [DELETE_GRAPH, DELETE_PROJECT_GRAPHS];

/// The family's name, as the host sends it.
pub const PLATFORM_FAMILY: &str = "platform";
/// Delete one `(project_id, application_id)` graph.
pub const DELETE_GRAPH: &str = "delete_graph";
/// Delete every graph of `project_id`.
pub const DELETE_PROJECT_GRAPHS: &str = "delete_project_graphs";

/// The tools of a family, or `None` for a family that does not exist.
#[must_use]
pub fn family(name: &str) -> Option<&'static [&'static str]> {
    match name {
        "inventory" => Some(&INVENTORY_TOOLS),
        "inventory_search" => Some(&SEARCH_TOOLS),
        PLATFORM_FAMILY => Some(&PLATFORM_TOOLS),
        _ => None,
    }
}

/// Whether `tool` of `family` reads the toolkit's source files directly
/// (#4008): `read_file` and `search_code`, and the search family's
/// `get_entity_content`, which reads the cited lines. The `inventory`
/// family's `get_entity_content` stays the graph-only location.
#[must_use]
pub fn reads_source_files(family: &str, tool: &str) -> bool {
    matches!(tool, "read_file" | "search_code")
        || (family == "inventory_search" && tool == "get_entity_content")
}

/// Whether any family routes `tool` — what the socket admits.
#[must_use]
pub fn serves(tool: &str) -> bool {
    INVENTORY_TOOLS.contains(&tool)
        || SEARCH_TOOLS.contains(&tool)
        || PLATFORM_TOOLS.contains(&tool)
}

#[cfg(test)]
mod reads_source_files_tests {
    use super::reads_source_files;

    /// #4008: only the search family's `get_entity_content` reads the
    /// sources; the ingestion family's answers the location, as before.
    #[test]
    fn only_the_search_familys_entity_content_reads_sources() {
        assert!(reads_source_files("inventory_search", "get_entity_content"));
        assert!(!reads_source_files("inventory", "get_entity_content"));
        assert!(reads_source_files("inventory_search", "read_file"));
        assert!(reads_source_files("inventory_search", "search_code"));
        assert!(!reads_source_files(
            "inventory_search",
            "get_entity_details"
        ));
    }
}
