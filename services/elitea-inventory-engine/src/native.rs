//! The native runner (`ELITEA_INVENTORY_RUNNER=native`): the engine itself,
//! over the PostgreSQL graph store.
//!
//! Every tool of both families: `run_ingestion` (clone, parsers, model,
//! communities, embeddings — `crate::ingest`), the status tools,
//! `remove_source_entities`, `import_graph` / `export_graph`
//! (`crate::transfer`), `smart_normalize_types` (a model maps the
//! graph's stray types onto the canonical set, written back to the store),
//! `investigate` (`crate::investigate`), and the read tools
//! (`crate::retrieval`). A tool the dispatch does not know is
//! refused by name, never answered empty (a test holds the tables to it).

// The reports are built line by line, as the Python handlers built them.
#![allow(clippy::format_push_string)]

use crate::config::Settings;
use crate::extract::{self, Model};
use crate::graph::Graph;
use crate::ingest::source::Source;
use crate::ingest::{self, ModelOptions, Outcome, RunOptions};
use crate::store::{self, GraphKey, sources};
use crate::tools;
use elitea_engine_core::errors::{EngineError, ErrorType, codes};
use elitea_engine_core::stream::{Context, StopSignal};
use elitea_inventory_core::store::GraphStore as _;
use elitea_model_client::chat::ChatClient;
use elitea_model_client::embeddings::{EmbeddingClient, EmbeddingOptions};
use elitea_model_client::settings::ModelSettings;
use elitea_model_client::transport::{Transport, TransportSettings};
use elitea_object_ids::{ProjectId, UserId};
use elitea_platform_rpc::Bearer;
use elitea_platform_rpc::internal_tools::{InternalToolClient, InvokeToolkit, ToolCallError};
use serde_json::{Map, Value, json};
use sqlx::postgres::PgPool;
use std::sync::Arc;
use std::time::Instant;

/// The model-transport settings name for this engine's CA file.
const CA_SETTING: &str = "ELITEA_INVENTORY_CALLBACK_CA_FILE";

/// The window setting named in a context-length refusal.
const EMBEDDING_CTX_SETTING: &str = "ELITEA_INVENTORY_EMBEDDING_CTX_LENGTH";

/// The engine over one store.
#[derive(Debug, Clone)]
pub struct NativeRunner {
    pool: PgPool,
    settings: Arc<Settings>,
    transport: Transport,
    /// elitea-vector (`ELITEA_INVENTORY_VECTOR_URL`), which holds the entity
    /// vectors; each invocation reaches it with its own bearer
    /// ([`NativeRunner::graphs`]).
    vector_client: Arc<elitea_vector_index::client::VectorClient>,
    views: Arc<crate::retrieval::ViewCache<store::PgGraphStore>>,
    /// The ingestion model calls in flight across this process
    /// (`ELITEA_INVENTORY_MODEL_CONCURRENCY`).
    model_calls: Arc<tokio::sync::Semaphore>,
    /// The clones Ask's file reads make at once across this process
    /// ([`FILE_CLONES`], #3974): questions over many sources share the
    /// scratch volume and the git hosts with ingestion.
    file_clones: Arc<tokio::sync::Semaphore>,
}

/// At most this many clones for Ask's file reads run at once in one engine;
/// a further read waits for one to finish (within its read time).
pub const FILE_CLONES: usize = 4;

fn invalid(message: impl Into<String>) -> EngineError {
    EngineError::new(ErrorType::Value, message.into())
}

/// A store failure as the host reads it. A deleted toolkit (the lease's
/// fence, migration 0007) carries its code, so the refusal is recognised
/// without reading the text.
fn store_error(error: &crate::store::StoreError) -> EngineError {
    let failure = EngineError::new(ErrorType::Runtime, error.to_string());
    match error {
        crate::store::StoreError::Deleted(_) => failure.with_code(codes::TOOLKIT_DELETED),
        crate::store::StoreError::Contended(_) => failure.with_code(codes::BUSY),
        _ => failure,
    }
}

/// The refusal every lease-holding write answers while a run holds the
/// graph: `code: busy`, so the host can tell it from a failure.
fn busy(message: &str) -> EngineError {
    EngineError::new(ErrorType::Runtime, message).with_code(codes::BUSY)
}

/// The stored graph, for a write that must not create one: a graph
/// deleted since the caller planned its work is a refusal (nothing is
/// saved), not an empty graph to write back.
///
/// # Errors
///
/// `FileNotFound` when no graph is stored; `Runtime` on a store failure.
pub async fn load_existing(pool: &PgPool, key: GraphKey) -> Result<Graph, EngineError> {
    match store::PgGraphStore::new(pool.clone()).load(key).await {
        Ok(Some((graph, _))) => Ok(graph),
        Ok(None) => Err(EngineError::new(
            ErrorType::FileNotFound,
            "no graph is stored for this Inventory toolkit (it was removed meanwhile); nothing was changed",
        )),
        Err(error) => Err(EngineError::new(ErrorType::Runtime, error.to_string())),
    }
}

/// How an `import_graph` failure reaches the caller. A document the
/// import cannot read and a refusal (an ingestion holds the lease, or the
/// graph has native ingestion state and `replace_ingestion_state` is
/// false) are the caller's to correct, so they are `ValueError`s; only a
/// store failure is a `RuntimeError`.
fn import_error(error: crate::transfer::TransferError) -> EngineError {
    use crate::transfer::TransferError;
    match error {
        TransferError::Document(_) | TransferError::Refused(_) => invalid(error.to_string()),
        TransferError::Store(error) => store_error(&error),
        TransferError::NotFound { .. } => EngineError::new(ErrorType::Runtime, error.to_string()),
    }
}

/// `run_ingestion`'s `full_rebuild`, read leniently: a full rebuild builds
/// the new graph and swaps it in, so turning it on by a `1` or `"yes"` is
/// safe, and reading those as off would silently run incrementally.
fn full_rebuild(params: &Map<String, Value>) -> bool {
    crate::retrieval::lenient_flag(params.get("full_rebuild"))
}

/// `run_ingestion`'s `confirm`, read STRICTLY: it lets a run past the
/// size guard (#3889), so only `true` (or the text `true`) turns it on. A
/// `1` or a `yes` is not a confirmation.
fn confirmed(params: &Map<String, Value>) -> bool {
    match params.get("confirm") {
        Some(Value::Bool(on)) => *on,
        Some(Value::String(text)) => text.trim().eq_ignore_ascii_case("true"),
        _ => false,
    }
}

/// The call's `project_id` alone (a project-wide tool names no toolkit): a
/// string in the canonical GUID form. A number or any other text names no
/// project.
fn project_id_of(arguments: &Map<String, Value>) -> Result<ProjectId, crate::store::StoreError> {
    let parsed = match arguments.get("project_id") {
        Some(Value::String(text)) => text.parse::<ProjectId>().ok(),
        _ => None,
    };
    parsed.filter(|id| id.is_valid()).ok_or_else(|| {
        crate::store::StoreError::InvalidKey(
            "the call carries no GUID project_id, so it names no project".to_owned(),
        )
    })
}

fn text_param<'a>(params: &'a Map<String, Value>, keys: &[&str]) -> Option<&'a str> {
    keys.iter()
        .find_map(|key| params.get(*key).and_then(Value::as_str))
        .map(str::trim)
        .filter(|text| !text.is_empty())
}

/// Whether this engine may clone `source`'s host (its git-host allowlist,
/// the check a clone makes first). A source whose clone target cannot be
/// derived is left to the clone, which names the problem.
fn clone_host_allowed(
    allowlist: &elitea_repo_ingest::egress::EgressPolicy,
    source: &Source,
) -> Result<(), String> {
    let Some(target) = source
        .repo_config()
        .ok()
        .and_then(|config| elitea_repo_ingest::providers::clone_target(&config).ok())
    else {
        return Ok(());
    };
    allowlist
        .admit(target)
        .map(drop)
        .map_err(|error| error.message)
}

/// The caller the host verified (`caller_user_id`, ADR-0028 D3): the GUID of a
/// user. Absent on an unsigned hop: such a caller sees project-wide documents
/// only.
///
/// # Errors
///
/// A value that is not the canonical GUID of a user: the call is refused, and
/// not answered as if it named nobody.
fn caller_of(arguments: &Map<String, Value>) -> Result<elitea_content_source::Caller, EngineError> {
    let user_id = match arguments.get("caller_user_id") {
        None | Some(Value::Null) => None,
        Some(id) => Some(
            id.as_str()
                .and_then(|text| text.parse::<UserId>().ok())
                .filter(|id| id.is_valid())
                .ok_or_else(|| invalid("caller_user_id must be the canonical GUID of a user"))?
                .to_string(),
        ),
    };
    Ok(elitea_content_source::Caller {
        user_id,
        ..elitea_content_source::Caller::default()
    })
}

fn json_format(params: &Map<String, Value>) -> bool {
    text_param(params, &["output_format"]).is_some_and(|f| f.eq_ignore_ascii_case("json"))
}

impl NativeRunner {
    /// A runner over `settings` (which name a database: `Settings` refuses
    /// `native` without one).
    ///
    /// # Errors
    ///
    /// The DSN does not parse, or the CA file cannot be read.
    pub fn new(settings: Settings) -> Result<Self, EngineError> {
        let dsn = settings
            .database_url
            .as_ref()
            .ok_or_else(|| invalid("the native runner needs ELITEA_INVENTORY_DATABASE_URL"))?;
        let pool = store::lazy_pool(dsn.expose(), settings.pool_size)
            .map_err(|e| invalid(e.to_string()))?;
        let transport = Transport::new(&TransportSettings {
            ca_file: settings.callback_ca_file.clone(),
            ca_file_setting: CA_SETTING,
            client_identity: settings.callback_identity.clone(),
            model_service: settings.model_service.clone(),
            user_agent: concat!("elitea-inventory-engine/", env!("CARGO_PKG_VERSION")),
            ..TransportSettings::default()
        })?;
        let model_calls = Arc::new(tokio::sync::Semaphore::new(
            settings
                .model_concurrency
                .clamp(1, tokio::sync::Semaphore::MAX_PERMITS),
        ));
        let views = Arc::new(crate::retrieval::ViewCache::new(store::PgGraphStore::new(
            pool.clone(),
        )));
        let vector_client = Arc::new(vector_client(&settings)?);
        Ok(Self {
            pool,
            vector_client,
            settings: Arc::new(settings),
            transport,
            views,
            model_calls,
            file_clones: Arc::new(tokio::sync::Semaphore::new(FILE_CLONES)),
        })
    }

    /// Vector access with the invocation's callback `bearer` (its
    /// `llm_settings.api_key`); `None` for an empty one.
    fn vectors_with(&self, bearer: &str) -> Option<store::vectors::EntityVectors> {
        let bearer = bearer.trim();
        (!bearer.is_empty()).then(|| {
            store::vectors::EntityVectors::new((*self.vector_client).clone(), bearer.to_owned())
        })
    }

    /// The graph store with this invocation's vector access: the bearer the
    /// platform minted for it (`params.llm_settings.api_key`, or
    /// `openai_api_key`; `elitea_vector_index::callback_bearer`, shared with
    /// `DeepWiki`). Without one (a call that did not come through the
    /// platform's facade) a write publishes no vector generation and the
    /// first ranking backfills it.
    fn graphs(&self, params: &Map<String, Value>) -> store::PgGraphStore {
        let bearer = elitea_vector_index::callback_bearer(params).unwrap_or_default();
        self.views
            .store()
            .clone()
            .with_vectors(self.vectors_with(&bearer))
    }

    /// Run `tool` of the `inventory` / `inventory_search` family.
    ///
    /// # Errors
    ///
    /// An unknown family or tool, a malformed call, a tool not served
    /// natively yet, or the tool's own failure.
    pub async fn run(
        &self,
        tool: &str,
        arguments: &Map<String, Value>,
        context: &Context,
    ) -> Result<Value, EngineError> {
        let family = arguments
            .get("family")
            .and_then(Value::as_str)
            .filter(|name| !name.is_empty())
            .unwrap_or("inventory");
        let Some(table) = tools::family(family) else {
            return Err(invalid(format!(
                "Unknown toolkit: {family}. Expected: inventory or inventory_search"
            )));
        };
        if !table.contains(&tool) {
            let mut available: Vec<&str> = table.to_vec();
            available.sort_unstable();
            return Err(invalid(format!(
                "Unknown tool: {tool}. Available: {}",
                available.join(", ")
            )));
        }
        let empty = Map::new();
        let params = arguments
            .get("params")
            .and_then(Value::as_object)
            .unwrap_or(&empty);
        if family == tools::PLATFORM_FAMILY {
            context.thinking(format!("Running {tool}"));
            return self.platform_tools(tool, arguments, params, context).await;
        }
        let key = GraphKey::from_arguments(arguments).map_err(|e| invalid(e.to_string()))?;
        context.thinking(format!("Running {tool}"));
        match tool {
            "run_ingestion" => self.run_ingestion(key, params, context).await,
            "get_sources_status" => self.sources_status(key, params).await,
            "get_ingestion_status" => self.ingestion_status(key, params).await,
            "get_index_status" => self.index_status(key, params).await,
            "investigate" => {
                self.investigate(key, params, &caller_of(arguments)?, context)
                    .await
            }
            _ if tools::reads_source_files(family, tool) => {
                self.read_source_files(tool, key, params, &caller_of(arguments)?, context)
                    .await
            }
            "remove_source_entities" => self.remove_source(key, params).await,
            "smart_normalize_types" => self.smart_normalize(key, params, context).await,
            "import_graph" => self.import_graph(key, params, context).await,
            "export_graph" => self.export_graph(key, params, context).await,
            other => {
                self.read(other, family, key, params, &caller_of(arguments)?)
                    .await
            }
        }
    }

    /// `delete_project_graphs`: every toolkit's graph of the project
    /// ([`delete::delete_project`]), answered as a structured result.
    async fn delete_project_graphs(
        &self,
        project_id: ProjectId,
        json: bool,
    ) -> Result<Value, EngineError> {
        use crate::store::delete;
        let done = delete::delete_project(&self.pool, project_id)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?;
        for &(application_id, _) in &done.by_toolkit {
            self.views.forget(GraphKey {
                project_id,
                application_id,
            });
        }
        // A toolkit a write holds is NOT a failure of the call: what was
        // deleted stays deleted, and the answer says which toolkits are
        // left and that the deletion is not complete, so the host can
        // report that as such and the platform can call again.
        let busy = done
            .busy
            .iter()
            .map(ToString::to_string)
            .collect::<Vec<_>>()
            .join(", ");
        let mut text = format!(
            "Deleted the Inventory graphs of {} toolkit(s) of project {project_id}: {} entities, {} relations, {} sources, {} documents.",
            done.deleted.len(),
            done.removed.entities,
            done.removed.relations,
            done.removed.sources,
            done.removed.documents
        );
        if !done.complete() {
            text.push_str(&format!(
                " An ingestion is running on toolkit(s) {busy}; their graphs were not deleted. Stop it and delete the project's graphs again."
            ));
        }
        Ok(crate::retrieval::answer(if json {
            elitea_engine_core::pyjson::dumps(&json!({
                "project_id": project_id,
                "complete": done.complete(),
                "toolkits": done.deleted,
                "busy_toolkits": done.busy,
                "by_toolkit": done
                    .by_toolkit
                    .iter()
                    .map(|(toolkit_id, removed)| json!({
                        "toolkit_id": toolkit_id,
                        "entities": removed.entities,
                        "relations": removed.relations,
                        "sources": removed.sources,
                        "documents": removed.documents,
                    }))
                    .collect::<Vec<_>>(),
                "entities": done.removed.entities,
                "relations": done.removed.relations,
                "sources": done.removed.sources,
                "documents": done.removed.documents,
            }))
        } else {
            text
        }))
    }

    /// The `platform` tools (issue #1244, the host's gRPC platform service): the platform deleting what
    /// a deleted toolkit or project left behind.
    async fn platform_tools(
        &self,
        tool: &str,
        arguments: &Map<String, Value>,
        params: &Map<String, Value>,
        context: &Context,
    ) -> Result<Value, EngineError> {
        use crate::store::delete::{self, GraphDeletion};
        let json = json_format(params);
        if tool == tools::DELETE_PROJECT_GRAPHS {
            let project_id = project_id_of(arguments).map_err(|e| invalid(e.to_string()))?;
            context.checkpoint()?;
            return self.delete_project_graphs(project_id, json).await;
        }
        let key = GraphKey::from_arguments(arguments).map_err(|e| invalid(e.to_string()))?;
        context.checkpoint()?;
        match delete::delete_graph(&self.pool, key)
            .await
            .map_err(|e| store_error(&e))?
        {
            // The code is what the host acts on (retry); the text is for
            // a reader.
            GraphDeletion::Busy => Err(EngineError::new(
                ErrorType::Runtime,
                "an ingestion of this Inventory toolkit is running; stop it and delete the graph again",
            )
            .with_code(codes::BUSY)),
            GraphDeletion::Deleted { removed } => {
                // This replica's cached view of the graph goes with it (the
                // stamp's incarnation covers every other replica's).
                self.views.forget(key);
                // "deleted" when ANY row went — a source status or a
                // document version without a graph row is still something
                // the toolkit left — and "nothing to delete" only when none
                // did.
                let deleted = !removed.is_empty();
                let text = if deleted {
                    format!(
                        "Deleted the Inventory graph of toolkit {} in project {}: {} entities, {} relations, {} sources, {} documents.",
                        key.application_id,
                        key.project_id,
                        removed.entities,
                        removed.relations,
                        removed.sources,
                        removed.documents
                    )
                } else {
                    format!(
                        "Toolkit {} in project {} has no Inventory graph; nothing to delete.",
                        key.application_id, key.project_id
                    )
                };
                Ok(crate::retrieval::answer(if json {
                    elitea_engine_core::pyjson::dumps(&json!({
                        "deleted": deleted,
                        "project_id": key.project_id,
                        "application_id": key.application_id,
                        "entities": removed.entities,
                        "relations": removed.relations,
                        "sources": removed.sources,
                        "documents": removed.documents,
                    }))
                } else {
                    text
                }))
            }
        }
    }

    /// `remove_source_entities`: the source's citations, its contribution
    /// to every edge (an edge only it found goes) and the entities only it
    /// cited go; its status and file hashes too. Under the
    /// ingestion lease, so it cannot interleave with a run.
    ///
    /// The Python handler matched the toolkit id against citations that
    /// carry the source NAME (so it almost never matched), deleted shared
    /// entities outright when it did, and left the source's status behind.
    async fn remove_source(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
    ) -> Result<Value, EngineError> {
        let (toolkit_id, name) = Self::source_identity(params)?;
        let graphs = self.graphs(params);
        let Some(_lease) = graphs.lease(key).await.map_err(|e| store_error(&e))? else {
            return Err(busy(
                "an ingestion of this Inventory toolkit is running; remove the source when it finishes",
            ));
        };
        let mut graph = graphs
            .load(key)
            .await
            .map_err(|e| store_error(&e))?
            .map(|(graph, _)| graph)
            .unwrap_or_default();
        let removed = graph.remove_source(&name);
        graphs
            .remove_source(key, &graph, &toolkit_id, &name)
            .await
            .map_err(|e| store_error(&e))?;
        Ok(crate::retrieval::answer(format!(
            "Removed {removed} entities from toolkit {toolkit_id}"
        )))
    }

    /// `import_graph`: the operator's `import-graph` as a tool. The Go
    /// host read the document from the toolkit's bucket into
    /// `graph_document` (it overwrites any caller value); the import is
    /// [`crate::transfer::import_graph`], under the ingestion lease.
    async fn import_graph(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        context: &Context,
    ) -> Result<Value, EngineError> {
        use crate::transfer;
        let Some(text) = params.get("graph_document").and_then(Value::as_str) else {
            return Err(invalid(
                "import_graph needs the graph document the host reads from the toolkit's bucket; run the tool through the platform",
            ));
        };
        let name = text_param(params, &["artifact_name"]).unwrap_or("graph.json");
        context.thinking(format!("Importing {name}"));
        context.checkpoint()?;
        let replace = crate::retrieval::flag(params.get("replace_ingestion_state"));
        let report = transfer::import_graph_into(&self.graphs(params), key, text, replace)
            .await
            .map_err(import_error)?;
        if json_format(params) {
            return Ok(crate::retrieval::answer(elitea_engine_core::pyjson::dumps(
                &json!({
                    "stored": true,
                    "entities": report.entities,
                    "relations": report.relations,
                    "revision": report.revision,
                    "embeddings_model": report.embeddings_model,
                }),
            )));
        }
        Ok(crate::retrieval::answer(format!(
            "Imported {} entities and {} relations from {name} (revision {}).{}",
            report.entities,
            report.relations,
            report.revision,
            report.embeddings_model.map_or_else(String::new, |model| format!(
                " The graph was embedded with {model}: semantic search needs that embedding model configured."
            ))
        )))
    }

    /// `export_graph`: the stored graph as `graph.json`, returned as an
    /// artifact the host uploads to the toolkit's bucket; the answer is a
    /// summary (counts, revision, size, bucket), never the document.
    async fn export_graph(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        context: &Context,
    ) -> Result<Value, EngineError> {
        use crate::transfer::{self, TransferError};
        context.thinking("Exporting the stored graph");
        let report = transfer::export_report(&self.pool, key, &crate::clock::now_iso())
            .await
            .map_err(|error| match error {
                TransferError::NotFound { .. } => {
                    EngineError::new(ErrorType::FileNotFound, error.to_string())
                }
                other => EngineError::new(ErrorType::Runtime, other.to_string()),
            })?;
        if let Some(refusal) =
            transfer::export_size_refusal(&report.document, crate::MAX_EXPORT_DOCUMENT_BYTES)
        {
            return Err(invalid(refusal));
        }
        let (summary, text) = transfer::export_summary(
            &transfer::export_bucket(params),
            report.entities,
            report.relations,
            Some(report.revision),
            report.document.len(),
        );
        let result = if json_format(params) {
            elitea_engine_core::pyjson::dumps(&summary)
        } else {
            text
        };
        // The document goes to the bucket only: the host uploads the
        // artifact and leaves it out of the terminal body (run.ExportTool).
        Ok(json!({
            "success": true,
            "result": result,
            "artifacts": [{"name": transfer::EXPORT_ARTIFACT, "type": "application/json", "data": report.document}],
        }))
    }

    /// `smart_normalize_types` (`crate::retrieval::admin_tools`): the
    /// toolkit's model maps the types that qualify onto the canonical set,
    /// one batch at a time, through a forced call of Python's structured-
    /// output tool; unless `dry_run`, the mapping is applied to the stored
    /// graph under the ingestion lease and saved in one transaction.
    ///
    /// A batch the model cannot answer refuses the run, nothing written.
    async fn smart_normalize(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        context: &Context,
    ) -> Result<Value, EngineError> {
        use crate::retrieval::admin_tools::{self as admin, Applied, SmartStep};
        context.thinking("Loading graph and analyzing types...");
        let stored = self
            .views
            .view(key)
            .await
            .map_err(|e| store_error(&e))?
            .unwrap_or_default();
        let plan = match admin::smart_plan(&stored.graph, params)? {
            SmartStep::Answer(text) => return Ok(crate::retrieval::answer(text)),
            SmartStep::Map(plan) => plan,
        };
        context.thinking(format!(
            "Found {} types to normalize...",
            plan.candidates.len()
        ));
        let model_name = Self::model_name(params).ok_or_else(|| {
            invalid("no LLM model is configured for this Inventory toolkit; set llm_model in the toolkit configuration")
        })?;
        let settings = Self::model_settings(params, &model_name)?;
        let client = ChatClient::new(self.transport.clone(), settings);
        let stop = context.stop_signal();
        let batches: Vec<Vec<String>> = plan.batches().collect();
        let mut mappings = indexmap::IndexMap::new();
        for (index, batch) in batches.iter().enumerate() {
            context.checkpoint()?;
            context.thinking(format!(
                "Processing batch {}/{} ({} types)...",
                index + 1,
                batches.len(),
                batch.len()
            ));
            let pairs = ask_batch(
                &client,
                &stop,
                &model_name,
                batch,
                (index + 1, batches.len()),
            )
            .await?;
            admin::merge_batch(&mut mappings, batch, pairs);
        }
        context.thinking(format!("Generated {} type mappings...", mappings.len()));
        if plan.dry_run {
            return Ok(crate::retrieval::answer(admin::smart_report(
                &plan,
                &mappings,
                None,
                &model_name,
            )));
        }
        context.checkpoint()?;
        context.thinking("Applying type mappings to graph...");
        let graphs = self.graphs(params);
        let Some(_lease) = graphs.lease(key).await.map_err(|e| store_error(&e))? else {
            return Err(busy(
                "an ingestion of this Inventory toolkit is running; normalise the types when it finishes",
            ));
        };
        // The graph as stored now, not as planned: a run may have saved since.
        let mut graph = load_existing(&self.pool, key).await?;
        let entities_normalized = admin::apply_mappings(&mut graph, &mappings);
        graphs
            .save(key, &graph)
            .await
            .map_err(|e| store_error(&e))?;
        let applied = Applied {
            types_after: admin::graph_entity_types(&graph).len(),
            entities_normalized,
        };
        Ok(crate::retrieval::answer(admin::smart_report(
            &plan,
            &mappings,
            Some(applied),
            &model_name,
        )))
    }

    /// The chat model: `llm_model` (either spelling), else
    /// `llm_settings.model_name`. The params are the host's merge, where a
    /// non-empty tool-level `llm_model` overrides the toolkit's (#3970), and
    /// elitea-main mints `llm_settings.model_name` from the same choice.
    fn model_name(params: &Map<String, Value>) -> Option<String> {
        text_param(params, &["llm_model", "toolkit_configuration_llm_model"])
            .map(str::to_owned)
            .or_else(|| {
                params
                    .get("llm_settings")
                    .and_then(|s| s.get("model_name"))
                    .and_then(Value::as_str)
                    .filter(|m| !m.is_empty())
                    .map(str::to_owned)
            })
    }

    /// The source a `remove_source_entities` call names: the expanded
    /// `source` object (the facade's) as `(status key, citation name)`, else
    /// a bare `toolkit_id` / `source_toolkit`, which names both.
    fn source_identity(params: &Map<String, Value>) -> Result<(String, String), EngineError> {
        if let Some(source) = params.get("source").and_then(Value::as_object) {
            // A toolkit id is the canonical GUID text; a number names nothing.
            let id = match source.get("toolkit_id") {
                Some(Value::String(text)) => text.clone(),
                _ => String::new(),
            };
            let name = source
                .get("name")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|name| !name.is_empty())
                .map_or_else(|| format!("toolkit_{id}"), str::to_owned);
            return Ok((id, name));
        }
        let id = text_param(params, &["toolkit_id", "source_toolkit"])
            .ok_or_else(|| invalid("remove_source_entities needs the source toolkit"))?
            .to_owned();
        Ok((id.clone(), id))
    }

    /// `semantic_search` for an investigation, when the graph has vectors:
    /// the query is embedded with the model the graph was built with, so
    /// the two compare (in that model's query format,
    /// [`crate::embed::query_text`]), and elitea-vector ranks the entities
    /// (`store::vectors::rank`: Qdrant's exact cosine similarity over the
    /// graph's published vectors, which is scale-free: unnormalised vectors
    /// rank as normalised ones), with the invocation's bearer.
    fn ranker(
        &self,
        view: &crate::retrieval::view::GraphView,
        settings: &ModelSettings,
        key: GraphKey,
        stop: &StopSignal,
    ) -> Option<crate::investigate::Embed> {
        crate::retrieval::semantic::stamped_model(view)
            .filter(|_| crate::retrieval::semantic::has_embeddings(view))
            .map(|model| {
                let client = EmbeddingClient::new(
                    self.transport.clone(),
                    settings.clone(),
                    model,
                    EmbeddingOptions {
                        ctx_setting: EMBEDDING_CTX_SETTING,
                        ..EmbeddingOptions::default()
                    },
                );
                let (stop, graphs) = (
                    stop.clone(),
                    self.views
                        .store()
                        .clone()
                        .with_vectors(self.vectors_with(settings.api_key.expose())),
                );
                let embed: crate::investigate::Embed = Arc::new(move |query: String| {
                    let (client, stop, graphs) = (client.clone(), stop.clone(), graphs.clone());
                    Box::pin(async move {
                        let text = crate::embed::query_text(client.model(), &query);
                        let vector: Vec<f64> = client
                            .embed_query(&text, &stop)
                            .await?
                            .into_iter()
                            .map(f64::from)
                            .collect();
                        graphs
                            .rank(key, &vector, crate::retrieval::semantic::DEFAULT_MIN_SCORE)
                            .await
                            .map_err(|e| {
                                EngineError::new(
                                    ErrorType::Runtime,
                                    format!("the graph store failed: {e}"),
                                )
                            })
                    })
                });
                embed
            })
    }

    /// The investigation's model: the toolkit's, through the gateway, and
    /// its summarisation policy (the client reports usage, so the count
    /// scales).
    ///
    /// The agent's turns stream (issue #3975): each fragment of the model's
    /// text reaches the invocation as an answer token while the call is in
    /// flight (`ChatClient::chat`, which streams unless the model's
    /// `streaming` setting is off, and then hands the whole text over at
    /// once). The summaries go through `complete` and stream nothing.
    fn chat_model(
        &self,
        settings: &ModelSettings,
        context: &Context,
    ) -> crate::investigate::ChatModel {
        let client = Arc::new(ChatClient::new(self.transport.clone(), settings.clone()));
        let stop = context.stop_signal();
        let turns: crate::investigate::Chat = {
            let (client, stop, context) = (Arc::clone(&client), stop.clone(), context.clone());
            Arc::new(move |request| {
                let (client, stop, context) = (Arc::clone(&client), stop.clone(), context.clone());
                Box::pin(async move {
                    let mut on_text = |fragment: &str| context.token(fragment);
                    client.chat(&request, &stop, &mut on_text).await
                })
            })
        };
        crate::investigate::ChatModel {
            name: settings.model_name.clone(),
            chat: Arc::new(move |request| {
                let (client, stop) = (Arc::clone(&client), stop.clone());
                Box::pin(async move { client.complete(&request, &stop).await })
            }),
            turns: Some(turns),
            policy: elitea_conversation::Policy::for_model(
                &settings.model_name,
                settings.provider == elitea_model_client::settings::Provider::Anthropic,
                true,
            ),
        }
    }

    /// `investigate`: the model agent (`crate::investigate`) over the
    /// graph's view and its source toolkits.
    async fn investigate(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        caller: &elitea_content_source::Caller,
        context: &Context,
    ) -> Result<Value, EngineError> {
        use crate::investigate::{self as agent, Question, SourceToolkit};
        let Some(question) = Question::from_params(params) else {
            return Ok(crate::retrieval::answer(agent::missing_question()));
        };
        let model_name = Self::model_name(params).ok_or_else(|| {
                invalid("no LLM model is configured for this Inventory toolkit; set llm_model in the toolkit configuration")
            })?;
        let settings = Self::model_settings(params, &model_name)?;
        let stored = self
            .views
            .view(key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?
            .unwrap_or_default();
        // The agent reads only what the caller may (ADR-0028 D3).
        let view = stored.for_caller(caller).map_or(stored, Arc::new);
        let document = sources::status_document(&self.pool, key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?;
        let toolkits: Vec<SourceToolkit> = document["sources"]
            .as_object()
            .into_iter()
            .flat_map(|rows| rows.values())
            .map(|row| SourceToolkit {
                toolkit_id: row["toolkit_id"].as_str().unwrap_or_default().to_owned(),
                name: row["toolkit_name"].as_str().unwrap_or_default().to_owned(),
                kind: row["toolkit_type"].as_str().unwrap_or_default().to_owned(),
            })
            .collect();
        let stop = context.stop_signal();
        let call_source = source_caller(
            InternalToolClient::new(self.transport.platform_channel()?),
            &settings,
            key.project_id,
        );
        // The sources' files (#3974): every source the facade expanded,
        // checked out on first read and removed when this call returns.
        let files = self.source_files(key, params, caller, &view, &stop);
        let embed = self.ranker(&view, &settings, key, &stop);
        let model = self.chat_model(&settings, context);
        let reach = agent::Reach {
            toolkits,
            call_source,
            files: files.map(Arc::new),
        };
        let result =
            agent::investigate(&question, view, &model, &reach, embed.as_ref(), &stop).await?;
        agent::report_usage(&result, context);
        Ok(crate::retrieval::answer(agent::report(
            &result,
            json_format(params),
        )))
    }

    /// `read_file` / `search_code` / `get_entity_content` of the
    /// `inventory_search` family (#4008): one read over the sources this call
    /// carries, with Ask's reader, arguments, scope, ACL and limits, its text
    /// in the untrusted envelope. The checkout lives for this call only and
    /// is removed when it returns: nothing is stored. A read the reader
    /// refuses (a missing or hidden file, a source that cannot be fetched, no
    /// source at all) is answered in band, as Ask's tool answers it, so an
    /// agent reads the reason. A `get_entity_content` call that carries no
    /// source answers the entity's location, as the graph-only tool does.
    async fn read_source_files(
        &self,
        tool: &str,
        key: GraphKey,
        params: &Map<String, Value>,
        caller: &elitea_content_source::Caller,
        context: &Context,
    ) -> Result<Value, EngineError> {
        let stored = self
            .views
            .view(key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?
            .unwrap_or_default();
        // Only what the caller may see (ADR-0028 D3), as in investigate.
        let view = stored.for_caller(caller).map_or(stored, Arc::new);
        let stop = context.stop_signal();
        let files = self.source_files(key, params, caller, &view, &stop);
        if files.is_none() && tool == "get_entity_content" {
            return self.read(tool, "inventory", key, params, caller).await;
        }
        let answered = crate::investigate::direct_file_call(files.as_ref(), &view, tool, params)
            .await
            .ok_or_else(|| invalid(format!("Unknown tool: {tool}")))?;
        // Dropped here, before the answer is returned: the clone is removed.
        drop(files);
        let text = match answered {
            Ok(text) => text,
            Err(error) if error == EngineError::cancelled() => return Err(error),
            Err(error) => format!("Error: {}", error.message),
        };
        Ok(crate::retrieval::answer(text))
    }

    /// The sources an `investigate`, `read_file`, `search_code` or (search
    /// family) `get_entity_content` call carries (`expanded_sources`, #3974,
    /// #4008), read on demand: each is
    /// cloned the first time it is read, through the path a run clones with,
    /// into a scratch directory removed when the returned value drops. `None`
    /// when the call carries no source. Only those tools read the field:
    /// elitea-main writes it for them alone (dropping any caller's copy), so
    /// on any other tool it could only be a caller's, and no other tool reads
    /// files.
    fn source_files(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        caller: &elitea_content_source::Caller,
        view: &crate::retrieval::view::GraphView,
        stop: &StopSignal,
    ) -> Option<crate::files::SourceFiles> {
        let (ingest, stop) = (self.settings.ingest.clone(), stop.clone());
        let clones = Arc::clone(&self.file_clones);
        let opener: crate::files::Opener = Arc::new(move |source: Source| {
            let (ingest, stop, clones) = (ingest.clone(), stop.clone(), Arc::clone(&clones));
            Box::pin(async move {
                let _clone = tokio::select! {
                    permit = clones.acquire_owned() => permit.map_err(|_| EngineError::cancelled())?,
                    () = stop.stopped() => return Err(EngineError::cancelled()),
                };
                let (scratch, root) = ingest::checkout(&ingest, &source, key, &stop).await?;
                crate::files::Checkout::open(root, source.active_branch(), scratch).await
            })
        });
        let allowlist = &self.settings.ingest.git_allowlist;
        crate::files::SourceFiles::from_params(
            params,
            &self.settings.source_types,
            opener,
            caller.clone(),
            view,
            crate::files::Limits::default(),
        )
        .map(|files| files.refusing(|source| clone_host_allowed(allowlist, source)))
    }

    /// A read tool over the graph's current view (an empty graph when the
    /// toolkit has none yet, as the Python wrapper started one).
    async fn read(
        &self,
        tool: &str,
        family: &str,
        key: GraphKey,
        params: &Map<String, Value>,
        caller: &elitea_content_source::Caller,
    ) -> Result<Value, EngineError> {
        let stored = self
            .views
            .view(key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?
            .unwrap_or_default();
        let filtered = stored.for_caller(caller);
        let call = crate::retrieval::Call {
            tool,
            family,
            params,
            view: filtered.as_ref().unwrap_or(&stored),
        };
        crate::retrieval::dispatch(&call).unwrap_or_else(|| {
            Err(EngineError::new(
                ErrorType::FileNotFound,
                format!(
                    "'{tool}' has no handler in the native Inventory engine; this is a defect of the engine's tool table, not of the request"
                ),
            ))
        })
    }

    fn model_settings(
        params: &Map<String, Value>,
        model_name: &str,
    ) -> Result<ModelSettings, EngineError> {
        let mut llm_settings = params
            .get("llm_settings")
            .and_then(Value::as_object)
            .cloned()
            .unwrap_or_default();
        llm_settings.insert("model_name".to_owned(), json!(model_name));
        // The extractors make one blocking call each (ChatOpenAI's default).
        llm_settings.insert("streaming".to_owned(), json!(false));
        if !llm_settings.contains_key("organization") {
            for alias in ["openai_organization", "project_id"] {
                if let Some(project) = llm_settings.get(alias).cloned().filter(|v| !v.is_null()) {
                    llm_settings.insert("organization".to_owned(), project);
                    break;
                }
            }
        }
        ModelSettings::from_llm_settings(&Value::Object(llm_settings))
    }

    /// The estimate of a run of `source` (#3889): the clone, the selection
    /// and the chunker, no model.
    async fn estimate_run(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        source: &Source,
        context: &Context,
    ) -> Result<ingest::estimate::Estimate, EngineError> {
        ingest::estimate::estimate(
            &self.graphs(params),
            key,
            source,
            &self.settings.ingest,
            full_rebuild(params),
            context,
        )
        .await
    }

    /// Whether a run could take the graph's lease now. `false` while
    /// another run holds it; the refusal of a deleted toolkit is returned.
    /// The lease is released at once: the run takes its own.
    async fn lease_is_free(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
    ) -> Result<bool, EngineError> {
        let Some(lease) = self
            .graphs(params)
            .lease(key)
            .await
            .map_err(|e| ingest::store_error(&e))?
        else {
            return Ok(false);
        };
        lease.release().await.map_err(|e| ingest::store_error(&e))?;
        Ok(true)
    }

    async fn run_ingestion(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
        context: &Context,
    ) -> Result<Value, EngineError> {
        let started = Instant::now();
        let source = Source::parse(params.get("source"), &self.settings.source_types)?;
        let threshold = self.settings.confirm_threshold;
        if crate::retrieval::lenient_flag(params.get("estimate_only")) {
            // The estimate alone (#3889): no model, no lease, nothing written.
            let estimate = self.estimate_run(key, params, &source, context).await?;
            let result = if json_format(params) {
                elitea_engine_core::pyjson::dumps(&estimate.document(&source, threshold))
            } else {
                estimate.text(&source, threshold)
            };
            return Ok(json!({"success": true, "result": result, "artifacts": []}));
        }
        let llm_model = text_param(params, &["llm_model", "toolkit_configuration_llm_model"])
            .ok_or_else(|| {
                invalid("no LLM model is configured for this Inventory toolkit; set llm_model in the toolkit configuration")
            })?;
        // The guard (#3889): a run above the threshold that nobody confirmed
        // is refused with its numbers, before the lease and before any model
        // call. The source's status is not touched. The estimate is a whole
        // clone, so a run the lease refuses anyway skips it, and `run_in`
        // answers that refusal below.
        if !confirmed(params) && self.lease_is_free(key, params).await? {
            let estimate = self.estimate_run(key, params, &source, context).await?;
            if threshold.exceeded_by(&estimate) {
                return Err(invalid(estimate.refusal(&source, threshold)));
            }
        }
        let chat_settings = Self::model_settings(params, llm_model)?;
        // The live progress (#3924) counts every model answer's tokens.
        let progress = ingest::progress::Progress::default();
        let model: Model = extract::gateway_model_with_usage(
            ChatClient::new(self.transport.clone(), chat_settings.clone()),
            context.stop_signal(),
            progress.usage(),
        )
        .limited(Arc::clone(&self.model_calls), context.stop_signal());
        let embeddings = text_param(
            params,
            &["embedding_model", "toolkit_configuration_embedding_model"],
        )
        .map(|name| {
            context.thinking(format!("Embedding entities with {name}"));
            EmbeddingClient::new(
                self.transport.clone(),
                chat_settings.clone(),
                name,
                EmbeddingOptions {
                    ctx_setting: EMBEDDING_CTX_SETTING,
                    ..EmbeddingOptions::default()
                },
            )
        });
        let options = RunOptions {
            model: Some(ModelOptions {
                // Extraction checkpoints (#3907) are reused by the same model only.
                model_key: llm_model.to_owned(),
                ..ModelOptions::new(model)
            }),
            embeddings,
            full_rebuild: full_rebuild(params),
            progress,
        };
        let outcome = ingest::run_in(
            &self.graphs(params),
            key,
            &source,
            &self.settings.ingest,
            &options,
            context,
        )
        .await;
        if outcome
            .as_ref()
            .is_err_and(|e| *e == EngineError::cancelled())
        {
            return outcome.map(|_| Value::Null);
        }
        let seconds = started.elapsed().as_secs_f64();
        let timing = Timing {
            seconds,
            phases: options.progress.phase_seconds(),
        };
        Ok(json!({
            "success": true,
            "result": report(&source.name, source.kind.name(), outcome.as_ref(), &timing, json_format(params)),
            "artifacts": [],
        }))
    }

    async fn sources_status(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
    ) -> Result<Value, EngineError> {
        let document = sources::live_status_document(&self.pool, key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?;
        let summary = status_summary(&document);
        let result = if json_format(params) {
            elitea_engine_core::pyjson::dumps(&summary)
        } else {
            status_text(&summary)
        };
        Ok(json!({"success": true, "result": result}))
    }

    /// `get_index_status`: the commit, branch and time each source was last
    /// indexed at. The stored status only: no model, no source, no
    /// credential.
    async fn index_status(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
    ) -> Result<Value, EngineError> {
        let document = sources::live_status_document(&self.pool, key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?;
        let result = index_status_result(&document);
        let text = if json_format(params) {
            elitea_engine_core::pyjson::dumps(&result)
        } else {
            index_status_text(&result)
        };
        Ok(json!({"success": true, "result": text}))
    }

    async fn ingestion_status(
        &self,
        key: GraphKey,
        params: &Map<String, Value>,
    ) -> Result<Value, EngineError> {
        let document = sources::live_status_document(&self.pool, key)
            .await
            .map_err(|e| EngineError::new(ErrorType::Runtime, e.to_string()))?;
        let running = document["sources"].as_object().is_some_and(|sources| {
            sources
                .values()
                .any(|s| s["status"] == json!("in_progress"))
        });
        // The run's invocation, so that a viewer that did not start it (a
        // reloaded tab, a second user) can stop it (#3924). Absent, the
        // status still answers: only Stop needs it.
        let invocation = if running {
            sources::running_invocation(&self.pool, key)
                .await
                .unwrap_or_else(|error| {
                    tracing::debug!(%error, "the running ingestion's invocation was not found");
                    None
                })
        } else {
            None
        };
        let result = ingestion_status_result(key, &document, invocation.as_ref());
        let text = if json_format(params) {
            elitea_engine_core::pyjson::dumps(&result)
        } else {
            ingestion_status_text(&result)
        };
        Ok(json!({"success": true, "result": text}))
    }
}

/// The `get_index_status` document over the stored status `document`: one
/// row per source with the commit, branch and time of its last COMPLETED run
/// (all null until one completes), the status of the latest run, and whether
/// a run is in progress now. The graph describes `commit_sha`, not the branch
/// as it is today.
fn index_status_result(document: &Value) -> Value {
    let sources: Vec<Value> = document["sources"]
        .as_object()
        .map(|sources| {
            sources
                .values()
                .map(|source| {
                    json!({
                        "source": source["toolkit_name"],
                        "toolkit_id": source["toolkit_id"],
                        "status": source["status"],
                        "running": source["status"] == json!("in_progress"),
                        "commit_sha": source["commit_sha"],
                        "indexed_at": source["indexed_at"],
                        "indexed_branch": source["indexed_branch"],
                    })
                })
                .collect()
        })
        .unwrap_or_default();
    json!({"sources": sources, "total_sources": sources.len()})
}

/// The text `get_index_status` writes.
fn index_status_text(result: &Value) -> String {
    let sources = result["sources"].as_array().map_or(&[][..], Vec::as_slice);
    if sources.is_empty() {
        return "No sources have been indexed yet. If an agent's Inventory search toolkit was just imported, its Inventory Toolkit field may be empty: select one. Until then, use the GitHub tools.\n".to_owned();
    }
    let mut out = String::from("# Index status\n\n");
    for source in sources {
        let name = source["source"].as_str().unwrap_or("?");
        match source["commit_sha"].as_str().filter(|c| !c.is_empty()) {
            Some(commit) => {
                let short: String = commit.chars().take(12).collect();
                let branch = source["indexed_branch"]
                    .as_str()
                    .map_or_else(|| "branch not recorded".to_owned(), |b| format!("branch {b}"));
                let time = source["indexed_at"]
                    .as_str()
                    .map_or_else(|| "time not recorded".to_owned(), |t| format!("{t} UTC"));
                out.push_str(&format!(
                    "- **{name}**: indexed at commit {short} ({branch}, {time})\n"
                ));
                out.push_str(&format!("  - Full commit: {commit}\n"));
            }
            None if source["status"] == json!("completed") => out.push_str(&format!(
                "- **{name}**: completed, but its commit was not recorded; treat the graph as of unknown age\n"
            )),
            None => out.push_str(&format!(
                "- **{name}**: no completed run yet; the graph holds nothing of it\n"
            )),
        }
        if source["running"] == json!(true) {
            out.push_str("  - A run is in progress; the commit above is the previous run's.\n");
        } else if source["status"] == json!("error") {
            out.push_str(
                "  - The latest run failed; the commit above is the last completed run's.\n",
            );
        }
    }
    out.push_str(
        "\nThe graph describes the commit above, not the branch as it is now. Compare it with the commit you work on, and read the file itself before you rely on the graph for code that changed since.\n",
    );
    out
}

/// The `get_ingestion_status` document over the stored status `document`:
/// the running source (one per graph, the lease) with its live progress
/// (#3924) and, when the host's store names it, its `invocation_id` and
/// whether a stop was asked for (`stop_requested`).
fn ingestion_status_result(
    key: GraphKey,
    document: &Value,
    invocation: Option<&sources::RunningInvocation>,
) -> Value {
    let running: Vec<&Value> = document["sources"]
        .as_object()
        .map(|sources| {
            sources
                .values()
                .filter(|s| s["status"] == json!("in_progress"))
                .collect()
        })
        .unwrap_or_default();
    let current = running.first().map(|source| {
        json!({
            "task_id": format!("{}/{}/{}", key.project_id, key.application_id, source["toolkit_id"].as_str().unwrap_or_default()),
            "project_id": key.project_id,
            "application_id": key.application_id,
            "toolkit_id": source["toolkit_id"],
            "toolkit_name": source["toolkit_name"],
            "started_at": source["started_at"],
            "progress_message": source["progress_message"],
            "progress": source["progress"],
            "heartbeat_at": source["heartbeat_at"],
            "invocation_id": invocation.map(|i| i.invocation_id.as_str()),
            "stop_requested": invocation.is_some_and(|i| i.stop_requested),
        })
    });
    // One ingestion per graph (the lease): that is the slot count.
    let active = usize::from(current.is_some());
    json!({
        "has_active_ingestion": current.is_some(),
        "current_ingestion": current,
        "max_parallel": 1,
        "active_count": active,
        "available_slots": 1 - active,
        "all_active_ingestions": current.iter().collect::<Vec<_>>(),
    })
}

/// The text `get_ingestion_status` writes.
fn ingestion_status_text(result: &Value) -> String {
    let active = result["active_count"].as_u64().unwrap_or(0);
    let Some(current) = result["current_ingestion"].as_object() else {
        return format!("No active ingestion for this toolkit.\n\nSlots: {active}/1 in use\n");
    };
    let field = |k: &str| {
        current
            .get(k)
            .and_then(Value::as_str)
            .unwrap_or("unknown")
            .to_owned()
    };
    let mut out = format!(
        "# Active Ingestion\n\n**Task ID:** {}\n**Source Toolkit:** {}\n**Started:** {}\n",
        field("task_id"),
        field("toolkit_id"),
        field("started_at")
    );
    if let Some(progress) = current.get("progress_message").and_then(Value::as_str) {
        out.push_str(&format!("**Progress:** {progress}\n"));
    }
    let progress = current.get("progress").unwrap_or(&Value::Null);
    if let (Some(prompt), Some(completion)) = (
        progress["prompt_tokens"].as_u64(),
        progress["completion_tokens"].as_u64(),
    ) {
        out.push_str(&format!(
            "**Tokens:** {prompt} in, {completion} out ({} calls)\n",
            progress["calls"].as_u64().unwrap_or(0)
        ));
    }
    if current.get("stop_requested") == Some(&json!(true)) {
        out.push_str("**Stopping:** a stop was requested; the run ends at its next step.\n");
    }
    if let Some(eta) = progress["eta_seconds"].as_u64() {
        out.push_str(&format!("**Time left in this step:** about {eta} s\n"));
    }
    out.push_str(&format!("\nSlots: {active}/1 in use\n"));
    out
}

/// The elitea-vector client of `settings` (`ELITEA_INVENTORY_VECTOR_URL`,
/// required by the native runner): mutual TLS with the callback CA and
/// client certificate, connected on first use.
///
/// # Errors
///
/// No URL, a certificate file that cannot be read, or a client that cannot
/// be built.
fn vector_client(
    settings: &Settings,
) -> Result<elitea_vector_index::client::VectorClient, EngineError> {
    use elitea_vector_index::client::{ClientConfig, VectorClient};
    let endpoint = settings.vector_service.clone().ok_or_else(|| {
        invalid(format!(
            "the native runner needs {}",
            crate::config::VECTOR_SERVICE_SETTING
        ))
    })?;
    let read = |path: &std::path::Path, setting: &str| {
        std::fs::read(path).map_err(|error| {
            invalid(format!(
                "{setting} ({}) cannot be read: {error}",
                path.display()
            ))
        })
    };
    let plaintext = endpoint.starts_with("http://");
    let mut config = ClientConfig::new(endpoint);
    // A loopback http:// endpoint (tests) carries no TLS material.
    config.allow_insecure = plaintext;
    if !plaintext {
        if let Some(ca) = &settings.callback_ca_file {
            config.ca_pem = Some(read(ca, CA_SETTING)?);
        }
        if let Some(identity) = &settings.callback_identity {
            config.identity_pem = Some((
                read(&identity.cert_file, identity.cert_file_setting)?,
                read(&identity.key_file, identity.key_file_setting)?,
            ));
        }
        config.server_name.clone_from(&settings.vector_server_name);
    }
    VectorClient::connect_lazy(&config)
        .map_err(|error| invalid(format!("the elitea-vector client: {error}")))
}

/// A saved toolkit's tool as a source-tool caller:
/// `elitea.runtime.v1.InternalToolService/InvokeToolkit` on the platform
/// listener (#1359 U5), with the invocation's bearer. elitea-main runs its
/// `test_tool` route (`POST
/// /api/v2/elitea_core/test_tool/prompt_lib/{project}/{toolkit}`) in process:
/// it reloads the toolkit's own settings and credentials and applies the
/// user's permissions; the engine sends only the tool and its arguments.
/// Exactly `request_id`, `tool_name`, `tool_params` and
/// `toolkit_config.toolkit_id`: the platform's investigate grant
/// (`material.SourceToolGate`) admits that shape and nothing more, so no
/// model choice (`llm_model`) rides on it. The answer is the route's JSON;
/// a refusal carries its HTTP status and `{"ok": false, "error"}` body.
pub(crate) fn source_caller(
    client: InternalToolClient,
    settings: &ModelSettings,
    project_id: ProjectId,
) -> crate::investigate::SourceCall {
    let bearer = Bearer::new(settings.api_key.expose());
    Arc::new(
        move |toolkit_id: String, tool: String, arguments: Map<String, Value>| {
            let (client, bearer) = (client.clone(), bearer.clone());
            Box::pin(async move {
                let failed = |reason: String| {
                    EngineError::new(
                        ErrorType::Runtime,
                        format!("the source tool call failed: {reason}"),
                    )
                };
                let bearer = bearer
                    .ok_or_else(|| failed("the invocation's bearer is unusable".to_owned()))?;
                let invoke = InvokeToolkit {
                    project_id,
                    request_id: format!("investigate-{toolkit_id}-{tool}"),
                    tool_params: serde_json::to_vec(&arguments)
                        .map_err(|e| failed(e.to_string()))?
                        .into(),
                    toolkit_id,
                    tool_name: tool,
                };
                let answer = tokio::time::timeout(
                    std::time::Duration::from_secs(90),
                    client.invoke_toolkit(&bearer, invoke),
                )
                .await
                .map_err(|_| failed("no answer within 90 seconds".to_owned()))?;
                let (status, answer): (u16, Value) = match answer {
                    Ok(result) => (200, serde_json::from_slice(&result).unwrap_or(Value::Null)),
                    Err(ToolCallError::Refused(refusal)) => (
                        refusal.http_status,
                        serde_json::from_slice(&refusal.body).unwrap_or(Value::Null),
                    ),
                    Err(error) => return Err(failed(error.to_string())),
                };
                if answer["ok"] == json!(true) {
                    return Ok(match &answer["result"] {
                        Value::String(text) => text.clone(),
                        Value::Null if answer["truncated"] == json!(true) => {
                            "The tool's answer was too large to return.".to_owned()
                        }
                        other => elitea_engine_core::pyjson::dumps(other),
                    });
                }
                let reason = answer["error"].as_str().unwrap_or("no reason given");
                Err(EngineError::new(
                    ErrorType::Runtime,
                    format!("the source tool answered {status}: {reason}"),
                ))
            })
        },
    )
}

/// One smart-normalisation batch through the model: Python's prompt, its
/// structured-output tool forced, the reply as `(original, canonical)`
/// pairs. `position` is `(batch, of)`, for the refusal.
async fn ask_batch(
    client: &ChatClient,
    stop: &StopSignal,
    model_name: &str,
    batch: &[String],
    position: (usize, usize),
) -> Result<Vec<(String, String)>, EngineError> {
    use crate::retrieval::admin_tools as admin;
    use elitea_model_client::chat::{
        ChatMessage, ChatRequest, Sampling, ToolChoice, ToolDefinition,
    };
    let (tool_name, description, schema) = admin::mapping_tool();
    let mut request = ChatRequest::new(vec![ChatMessage::User(admin::smart_prompt(batch))]);
    request.tools = vec![ToolDefinition {
        name: tool_name.to_owned(),
        description: description.to_owned(),
        parameters: schema,
    }];
    request.tool_choice = Some(ToolChoice::Function(tool_name.to_owned()));
    request.sampling = Sampling::Deterministic;
    request.max_tokens = Some(4096);
    let refuse = |reason: String| {
        EngineError::new(
            ErrorType::Runtime,
            format!(
                "smart_normalize_types: batch {} of {} got no usable type mapping from {model_name} ({reason}); nothing was changed",
                position.0, position.1
            ),
        )
    };
    let response = client.complete(&request, stop).await.map_err(|e| {
        if e == EngineError::cancelled() {
            e
        } else {
            refuse(e.message)
        }
    })?;
    let reply = mapping_reply(&response).map_err(refuse)?;
    admin::mappings_from_reply(&reply).map_err(refuse)
}

/// A smart-normalisation batch's reply: the forced tool call's arguments,
/// or, from a model that answered in text instead, that text as JSON (a
/// fenced block is unwrapped).
fn mapping_reply(response: &elitea_model_client::chat::ChatResponse) -> Result<Value, String> {
    use crate::retrieval::admin_tools::MAPPING_TOOL;
    if let Some(call) = response
        .tool_calls
        .iter()
        .find(|call| call.name == MAPPING_TOOL)
    {
        return call
            .parsed_arguments()
            .map(Value::Object)
            .map_err(|e| e.message);
    }
    let text = response.content.trim();
    let text = text
        .strip_prefix("```json")
        .or_else(|| text.strip_prefix("```"))
        .and_then(|rest| rest.trim_end().strip_suffix("```"))
        .unwrap_or(text);
    serde_json::from_str::<Value>(text.trim())
        .ok()
        .filter(Value::is_object)
        .ok_or_else(|| {
            "the answer is neither a TypeMappingResponse call nor a JSON object".to_owned()
        })
}

/// How long a run took: in all, and per step (#3980).
struct Timing {
    seconds: f64,
    /// [`ingest::progress::Progress::phase_seconds`].
    phases: Value,
}

/// `_ingestion_report`, from the run's outcome (or its failure).
fn report(
    name: &str,
    kind: &str,
    outcome: Result<&Outcome, &EngineError>,
    timing: &Timing,
    as_json: bool,
) -> String {
    let seconds = timing.seconds;
    let errors: Vec<String> = match outcome {
        Ok(outcome) => outcome.parse_errors.clone(),
        Err(error) => vec![error.message.clone()],
    };
    // `IngestionResult.source`: the source name the pipeline ran.
    let _ = kind;
    let source = name.to_owned();
    if as_json {
        let empty = Outcome::default();
        let counts = outcome.unwrap_or(&empty);
        return elitea_engine_core::pyjson::dumps(&json!({
            "success": outcome.is_ok(),
            "source": source,
            "documents_processed": counts.documents_processed,
            // Python's keys: this run's extraction, merges included.
            "entities_added": counts.entities_added,
            "relations_added": counts.relations_added,
            // What the graph holds of the source (get_sources_status).
            "entities_in_graph": counts.entities_stored,
            "relations_in_graph": counts.relations_stored,
            // Files the model read only in part, and their failed chunks:
            // the next run reads those files again (#3925).
            "failed_files": counts.failed_model_files,
            "failed_chunks": counts.failed_model_chunks,
            // Model answers that stayed unusable (not JSON, the wrong
            // form, refused) and were left out; the file is not read again.
            "unreadable_answers": counts.unreadable_model_answers,
            // Items of used answers that were not of the form asked for.
            "dropped_items": counts.dropped_model_items,
            "errors": errors.iter().take(10).collect::<Vec<_>>(),
            "duration_seconds": seconds,
            // Each step's seconds, in run order (#3980).
            "phase_seconds": timing.phases,
        }));
    }
    let Ok(outcome) = outcome else {
        let mut lines = vec![format!("Ingestion failed for {name}"), String::new()];
        lines.push("Errors:".to_owned());
        lines.extend(errors.iter().take(10).map(|e| format!("- {e}")));
        return lines.join("\n");
    };
    // Entities and Relations are the stored graph's (what get_stats and
    // get_sources_status count); the extraction line is this run's add
    // calls, before duplicates merged and the quality pass pruned.
    let mut output = format!(
        "# Ingestion Complete: {name}\n\n**Source:** {source}\n**Documents:** {}\n**Entities:** {}\n**Relations:** {}\n**Extracted this run:** {} entities, {} relations (before duplicates merged)\n**Duration:** {seconds:.1}s\n",
        outcome.documents_processed,
        outcome.entities_stored,
        outcome.relations_stored,
        outcome.entities_added,
        outcome.relations_added
    );
    if let Some(phases) = timing.phases.as_object().filter(|p| !p.is_empty()) {
        let steps: Vec<String> = phases
            .iter()
            .map(|(phase, took)| format!("{phase} {:.1}s", took.as_f64().unwrap_or(0.0)))
            .collect();
        output.push_str(&format!("**Steps:** {}\n", steps.join(" · ")));
    }
    if let Some(warning) = ingest::incomplete_warning(outcome) {
        output.push_str(&format!("\n**Warning:** {warning}\n"));
    }
    if !errors.is_empty() {
        output.push_str(&format!("\n**Warnings/Errors ({}):**\n", errors.len()));
        for error in errors.iter().take(5) {
            output.push_str(&format!("- {error}\n"));
        }
        if errors.len() > 5 {
            output.push_str(&format!("... and {} more\n", errors.len() - 5));
        }
    }
    output
}

/// `SourceStatusManager.get_status_summary` over the stored document.
fn status_summary(document: &Value) -> Value {
    let sources: Vec<Value> = document["sources"]
        .as_object()
        .map(|sources| sources.values().cloned().collect())
        .unwrap_or_default();
    let mut counts = Map::new();
    for state in ["pending", "in_progress", "completed", "error"] {
        counts.insert(state.to_owned(), json!(0));
    }
    let (mut entities, mut relations) = (0i64, 0i64);
    for source in &sources {
        let state = source["status"].as_str().unwrap_or("pending");
        if let Some(Value::Number(n)) = counts.get(state) {
            let next = n.as_i64().unwrap_or(0) + 1;
            counts.insert(state.to_owned(), json!(next));
        }
        entities += source["entities_count"].as_i64().unwrap_or(0);
        relations += source["relations_count"].as_i64().unwrap_or(0);
    }
    json!({
        "total_sources": sources.len(),
        "status_counts": counts,
        "total_entities": entities,
        "total_relations": relations,
        "sources": sources,
        "last_modified": document["last_modified"],
    })
}

/// The text `_tool_get_sources_status` writes.
fn status_text(summary: &Value) -> String {
    if summary["total_sources"] == json!(0) {
        return "No sources have been ingested yet. Use run_ingestion to add data from a toolkit."
            .to_owned();
    }
    let count = |state: &str| summary["status_counts"][state].as_i64().unwrap_or(0);
    let mut out = format!("# Source Status ({} sources)\n\n", summary["total_sources"]);
    out.push_str(&format!(
        "**Completed:** {} | **In Progress:** {} | **Error:** {} | **Pending:** {}\n\n",
        count("completed"),
        count("in_progress"),
        count("error"),
        count("pending")
    ));
    out.push_str(&format!(
        "**Total Entities:** {} | **Total Relations:** {}\n\n## Sources\n\n",
        summary["total_entities"], summary["total_relations"]
    ));
    for source in summary["sources"].as_array().into_iter().flatten() {
        let text = |key: &str, default: &str| match &source[key] {
            Value::String(s) => s.clone(),
            Value::Null => default.to_owned(),
            other => other.to_string(),
        };
        let icon = match source["status"].as_str().unwrap_or("pending") {
            "completed" => "OK",
            "in_progress" => "...",
            "error" => "ERR",
            "pending" => "---",
            _ => "?",
        };
        out.push_str(&format!(
            "- [{icon}] **{}** (ID: {}, Type: {})\n  - Status: {}\n  - Last Updated: {}\n  - Entities: {}, Relations: {}\n",
            text("toolkit_name", "Unknown"),
            text("toolkit_id", "?"),
            text("toolkit_type", "?"),
            text("status", "unknown"),
            text("last_updated", "never"),
            text("entities_count", "0"),
            text("relations_count", "0"),
        ));
        if let Some(error) = source["error_message"].as_str().filter(|e| !e.is_empty()) {
            // A completed row's message is a warning (#3925: files the
            // model read only in part).
            let label = if source["status"] == "completed" {
                "Warning"
            } else {
                "Error"
            };
            out.push_str(&format!("  - {label}: {error}\n"));
        }
        if let Some(branch) = source["branch"].as_str().filter(|b| !b.is_empty()) {
            out.push_str(&format!("  - Branch: {branch}\n"));
        }
        if let Some(commit) = source["commit_sha"].as_str().filter(|c| !c.is_empty()) {
            let short: String = commit.chars().take(12).collect();
            out.push_str(&format!(
                "  - Indexed commit: {short} (branch {}, {} UTC)\n",
                source["indexed_branch"].as_str().unwrap_or("unknown"),
                source["indexed_at"].as_str().unwrap_or("time unknown"),
            ));
        }
        if source["status"] == json!("in_progress")
            && let Some(progress) = source["progress_message"]
                .as_str()
                .filter(|p| !p.is_empty())
        {
            out.push_str(&format!("  - Progress: {progress}\n"));
        }
        out.push('\n');
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use elitea_object_ids::ToolkitId;

    /// The caller is the GUID of a user or nobody; anything else is refused (#4677).
    #[test]
    fn the_caller_is_a_user_guid_and_an_unreadable_one_is_refused() {
        let caller = |arguments: Value| caller_of(arguments.as_object().expect("object"));
        assert_eq!(caller(json!({})).expect("nobody").user_id, None);
        let id = "00000000-0000-0000-0000-000000000042";
        assert_eq!(
            caller(json!({"caller_user_id": id}))
                .expect("a user")
                .user_id
                .as_deref(),
            Some(id)
        );
        for bad in [
            json!(42),
            json!("42"),
            json!(""),
            json!("0B6A3C9E-7F1D-4C52-9A8E-2D4F6B1C3E57"),
            json!("00000000-0000-0000-0000-000000000000"),
        ] {
            assert!(
                caller(json!({"caller_user_id": bad.clone()})).is_err(),
                "{bad}"
            );
        }
    }

    /// #3970: the model an `investigate` answers with is the merged
    /// parameters' `llm_model` (a non-empty tool argument overrides the
    /// configuration's in the host's merge), then the other spelling, and
    /// only then the callback block's `model_name` — which elitea-main mints
    /// from the same choice.
    #[test]
    fn the_chosen_llm_model_wins_over_the_callback_block() {
        let model =
            |params: Value| NativeRunner::model_name(params.as_object().unwrap_or(&Map::new()));
        let block = json!({"model_name": "configured"});
        assert_eq!(
            model(json!({"llm_model": "chosen", "llm_settings": block})).as_deref(),
            Some("chosen")
        );
        assert_eq!(
            model(json!({"toolkit_configuration_llm_model": "chosen", "llm_settings": block}))
                .as_deref(),
            Some("chosen")
        );
        for absent in [json!({"llm_model": "  "}), json!({})] {
            let mut params = absent;
            params["llm_settings"] = block.clone();
            assert_eq!(model(params).as_deref(), Some("configured"));
        }
        assert_eq!(model(json!({})), None);
    }

    #[test]
    fn confirm_is_read_strictly() {
        for on in [json!(true), json!("true"), json!(" TRUE ")] {
            let params = json!({ "confirm": on });
            let params = params.as_object().cloned().unwrap_or_default();
            assert!(confirmed(&params), "{params:?}");
        }
        for off in [
            json!(false),
            json!(1),
            json!("yes"),
            json!("1"),
            json!("on"),
            json!(null),
            json!({}),
        ] {
            let params = json!({ "confirm": off });
            let params = params.as_object().cloned().unwrap_or_default();
            assert!(!confirmed(&params), "{params:?}");
        }
        assert!(!confirmed(&Map::new()));
    }

    #[test]
    fn full_rebuild_is_lenient_and_replace_ingestion_state_is_strict() {
        for on in [
            json!(true),
            json!(1),
            json!(2.5),
            json!("true"),
            json!(" TRUE "),
            json!("1"),
            json!("yes"),
            json!("On"),
        ] {
            let params = json!({ "full_rebuild": on });
            let params = params.as_object().cloned().unwrap_or_default();
            assert!(full_rebuild(&params), "{params:?}");
        }
        for off in [
            json!(false),
            json!(0),
            json!(0.0),
            json!("false"),
            json!("0"),
            json!("no"),
            json!("off"),
            json!(""),
            json!(null),
            json!([]),
            json!({}),
        ] {
            let params = json!({"full_rebuild": off});
            let params = params.as_object().cloned().unwrap_or_default();
            assert!(!full_rebuild(&params), "{params:?}");
        }
        assert!(!full_rebuild(&Map::new()));
        // The destructive flag stays strict: 1 and "yes" do not delete state.
        for value in [json!(1), json!("1"), json!("yes"), json!("on")] {
            assert!(!crate::retrieval::flag(Some(&value)), "{value}");
        }
    }

    #[test]
    fn import_refusals_are_the_callers_to_correct() {
        use crate::transfer::TransferError;
        for (error, wanted) in [
            (TransferError::Document("bad".into()), ErrorType::Value),
            (
                TransferError::Refused("an ingestion of this Inventory toolkit is running".into()),
                ErrorType::Value,
            ),
            (
                TransferError::Refused("already has native ingestion state".into()),
                ErrorType::Value,
            ),
            (
                TransferError::NotFound {
                    project_id: ProjectId::from_test_number(1),
                    application_id: ToolkitId::from_test_number(2),
                },
                ErrorType::Runtime,
            ),
        ] {
            let mapped = import_error(error);
            assert_eq!(mapped.error_type, wanted, "{}", mapped.message);
        }
    }

    /// The tools `run` answers itself, before the read dispatch.
    const RUN_TOOLS: [&str; 12] = [
        "import_graph",
        "export_graph",
        "run_ingestion",
        "get_sources_status",
        "get_ingestion_status",
        "get_index_status",
        "investigate",
        "read_file",
        "search_code",
        "get_entity_content",
        "remove_source_entities",
        "smart_normalize_types",
    ];

    #[test]
    fn every_admitted_tool_is_served_natively() {
        let view = crate::retrieval::view::GraphView::default();
        let params = Map::new();
        for (family, table) in [
            ("inventory", &tools::INVENTORY_TOOLS[..]),
            ("inventory_search", &tools::SEARCH_TOOLS[..]),
        ] {
            for tool in table {
                let call = crate::retrieval::Call {
                    tool,
                    family,
                    params: &params,
                    view: &view,
                };
                assert!(
                    RUN_TOOLS.contains(tool) || crate::retrieval::dispatch(&call).is_some(),
                    "{family}/{tool} would be refused as not native yet"
                );
            }
        }
    }

    #[test]
    fn a_mapping_reply_is_the_tool_call_or_json_text() {
        use elitea_model_client::chat::{ChatResponse, ToolCall};
        let call = ChatResponse {
            content: "ignored".to_owned(),
            tool_calls: vec![ToolCall {
                id: "c1".to_owned(),
                name: "TypeMappingResponse".to_owned(),
                arguments: r#"{"mappings": []}"#.to_owned(),
            }],
            ..ChatResponse::default()
        };
        assert_eq!(mapping_reply(&call), Ok(json!({"mappings": []})));
        let fenced = ChatResponse {
            content: "```json\n{\"mappings\": [1]}\n```".to_owned(),
            ..ChatResponse::default()
        };
        assert_eq!(mapping_reply(&fenced), Ok(json!({"mappings": [1]})));
        let prose = ChatResponse {
            content: "I think widget is a fact".to_owned(),
            ..ChatResponse::default()
        };
        assert!(mapping_reply(&prose).is_err());
    }

    fn timed(seconds: f64) -> Timing {
        Timing {
            seconds,
            phases: Value::Null,
        }
    }

    // #3980: the report carries each step's seconds.
    #[test]
    fn reports_time_each_step() {
        let outcome = Outcome::default();
        let timing = Timing {
            seconds: 9.0,
            phases: json!({"extract": 6.0, "communities": 2.5}),
        };
        let text = report("repo", "github", Ok(&outcome), &timing, false);
        assert!(
            text.contains("**Steps:** extract 6.0s · communities 2.5s\n"),
            "{text}"
        );
        let as_json: Value =
            serde_json::from_str(&report("repo", "github", Ok(&outcome), &timing, true))
                .unwrap_or_default();
        assert_eq!(as_json["phase_seconds"]["communities"], json!(2.5));
    }

    #[test]
    fn reports_follow_the_python_text() {
        let outcome = Outcome {
            documents_processed: 3,
            entities_added: 9,
            relations_added: 4,
            entities_stored: 7,
            relations_stored: 3,
            ..Outcome::default()
        };
        let text = report("repo", "github", Ok(&outcome), &timed(1.25), false);
        // The counts are the stored graph's; the extraction is labelled.
        assert!(
            text.starts_with("# Ingestion Complete: repo\n\n**Source:** repo\n**Documents:** 3\n**Entities:** 7\n**Relations:** 3\n**Extracted this run:** 9 entities, 4 relations (before duplicates merged)\n"),
            "{text}"
        );
        assert!(text.contains("**Duration:** 1.2s"));
        let failed = report(
            "repo",
            "github",
            Err(&invalid("clone refused")),
            &timed(0.0),
            false,
        );
        assert_eq!(
            failed,
            "Ingestion failed for repo\n\nErrors:\n- clone refused"
        );
        let as_json: Value =
            serde_json::from_str(&report("repo", "github", Ok(&outcome), &timed(2.0), true))
                .unwrap_or_default();
        assert_eq!(as_json["entities_added"], json!(9));
        assert_eq!(as_json["entities_in_graph"], json!(7));
        assert_eq!(as_json["relations_in_graph"], json!(3));
        assert_eq!(as_json["success"], json!(true));
        assert_eq!(as_json["failed_files"], json!(0));
        assert_eq!(as_json["failed_chunks"], json!(0));
        assert!(!text.contains("**Warning:**"), "{text}");
    }

    #[test]
    fn a_run_with_failed_files_reports_them() {
        let outcome = Outcome {
            documents_processed: 5,
            failed_model_files: 2,
            failed_model_chunks: 3,
            ..Outcome::default()
        };
        let text = report("repo", "github", Ok(&outcome), &timed(1.0), false);
        assert!(
            text.contains("**Warning:** Completed with 2 files failed: the model failed on part of them after every retry. The next run reads them again."),
            "{text}"
        );
        let as_json: Value =
            serde_json::from_str(&report("repo", "github", Ok(&outcome), &timed(1.0), true))
                .unwrap_or_default();
        assert_eq!(as_json["failed_files"], json!(2));
        assert_eq!(as_json["failed_chunks"], json!(3));
        let document = json!({"sources": {"5": {
            "toolkit_id": "5", "toolkit_name": "repo", "toolkit_type": "github",
            "status": "completed", "error_message": "Completed with 2 files failed"
        }}});
        let status = status_text(&status_summary(&document));
        assert!(
            status.contains("  - Warning: Completed with 2 files failed\n"),
            "{status}"
        );
    }

    #[test]
    fn a_run_with_unreadable_answers_reports_them() {
        let outcome = Outcome {
            documents_processed: 5,
            unreadable_model_answers: 4,
            dropped_model_items: 3,
            ..Outcome::default()
        };
        let text = report("repo", "github", Ok(&outcome), &timed(1.0), false);
        assert!(text.contains("Items left out: 3."), "{text}");
        assert!(
            text.contains("**Warning:** Completed with a warning. Model answers left out: 4."),
            "{text}"
        );
        let as_json: Value =
            serde_json::from_str(&report("repo", "github", Ok(&outcome), &timed(1.0), true))
                .unwrap_or_default();
        assert_eq!(as_json["unreadable_answers"], json!(4));
        assert_eq!(as_json["dropped_items"], json!(3));
        // Both kinds say both things, the failed files first.
        let both = Outcome {
            failed_model_files: 1,
            unreadable_model_answers: 2,
            ..Outcome::default()
        };
        let warning = ingest::incomplete_warning(&both).unwrap_or_default();
        assert!(
            warning.starts_with("Completed with 1 file failed"),
            "{warning}"
        );
        assert!(warning.contains("Model answers left out: 2."), "{warning}");
        assert_eq!(ingest::incomplete_warning(&Outcome::default()), None);
    }

    #[test]
    fn status_text_and_summary_follow_the_python_manager() {
        let document = json!({"sources": {"5": {
            "toolkit_id": "5", "toolkit_name": "repo", "toolkit_type": "github", "status": "error",
            "last_updated": "2026-10-08T00:00:00.000000", "entities_count": 3, "relations_count": 1,
            "error_message": "boom", "branch": "main"
        }}, "last_modified": "2026-10-08T00:00:00.000000"});
        let summary = status_summary(&document);
        assert_eq!(summary["status_counts"]["error"], json!(1));
        let text = status_text(&summary);
        assert!(text.contains("# Source Status (1 sources)"));
        assert!(text.contains("- [ERR] **repo** (ID: 5, Type: github)"));
        assert!(text.contains("  - Error: boom\n  - Branch: main\n"));
        assert_eq!(
            status_text(&status_summary(&json!({"sources": {}}))),
            "No sources have been ingested yet. Use run_ingestion to add data from a toolkit."
        );
    }

    /// The indexed commit is the last COMPLETED run's: a running or failed
    /// latest run says so beside it and does not replace it.
    #[test]
    fn the_index_status_names_the_last_completed_commit() {
        let document = json!({"sources": {
            "5": {"toolkit_id": "5", "toolkit_name": "repo", "status": "in_progress",
                  "commit_sha": "0123456789abcdef0123456789abcdef01234567",
                  "indexed_at": "2026-12-20T08:00:00.000000", "indexed_branch": "main"},
            "6": {"toolkit_id": "6", "toolkit_name": "docs", "status": "error",
                  "commit_sha": null, "indexed_at": null, "indexed_branch": null},
            "7": {"toolkit_id": "7", "toolkit_name": "web", "status": "completed",
                  "commit_sha": "fedcba9876543210fedcba9876543210fedcba98",
                  "indexed_at": "2026-12-20T09:00:00.000000", "indexed_branch": "develop"}
        }});
        let result = index_status_result(&document);
        assert_eq!(result["total_sources"], json!(3));
        assert_eq!(result["sources"][0]["running"], json!(true));
        assert_eq!(
            result["sources"][0]["commit_sha"],
            json!("0123456789abcdef0123456789abcdef01234567")
        );
        assert_eq!(result["sources"][1]["commit_sha"], Value::Null);
        let text = index_status_text(&result);
        assert!(
            text.contains("**repo**: indexed at commit 0123456789ab (branch main, 2026-12-20T08:00:00.000000 UTC)"),
            "{text}"
        );
        assert!(text.contains("A run is in progress; the commit above is the previous run's."));
        assert!(text.contains("**docs**: no completed run yet"), "{text}");
        assert!(text.contains("**web**: indexed at commit fedcba987654 (branch develop"));
        assert_eq!(
            index_status_text(&index_status_result(&json!({"sources": {}}))),
            "No sources have been indexed yet. If an agent's Inventory search toolkit was just imported, its Inventory Toolkit field may be empty: select one. Until then, use the GitHub tools.\n"
        );
        let unrecorded = index_status_text(&index_status_result(&json!({"sources": {
            "8": {"toolkit_id": "8", "toolkit_name": "old", "status": "completed",
                  "commit_sha": null, "indexed_at": null, "indexed_branch": null},
            "9": {"toolkit_id": "9", "toolkit_name": "failed", "status": "error",
                  "commit_sha": "0123456789abcdef", "indexed_at": null, "indexed_branch": null}
        }})));
        assert!(
            unrecorded.contains("**old**: completed, but its commit was not recorded"),
            "{unrecorded}"
        );
        assert!(
            unrecorded.contains("(branch not recorded, time not recorded)"),
            "{unrecorded}"
        );
    }

    #[test]
    fn the_sources_status_text_names_the_indexed_commit() {
        let document = json!({"sources": {"5": {
            "toolkit_id": "5", "toolkit_name": "repo", "toolkit_type": "github", "status": "completed",
            "last_updated": "2026-12-20T09:00:00.000000", "entities_count": 3, "relations_count": 1,
            "branch": "main", "commit_sha": "0123456789abcdef0123456789abcdef01234567",
            "indexed_at": "2026-12-20T08:00:00.000000", "indexed_branch": "main"
        }}});
        let text = status_text(&status_summary(&document));
        assert!(
            text.contains(
                "  - Indexed commit: 0123456789ab (branch main, 2026-12-20T08:00:00.000000 UTC)\n"
            ),
            "{text}"
        );
    }

    /// #3924: the running source's live progress and invocation are in
    /// `current_ingestion`, where the web reads them.
    #[test]
    fn the_ingestion_status_carries_the_live_progress_and_the_invocation() {
        let progress = json!({
            "phase": "extract", "files_total": 40, "files_done": 12, "files_failed": 1,
            "current_files": ["src/a.py"], "calls": 30, "prompt_tokens": 9000,
            "completion_tokens": 1200, "eta_seconds": 70
        });
        let document = json!({"sources": {
            "5": {"toolkit_id": "5", "toolkit_name": "repo", "status": "in_progress",
                  "started_at": "2026-12-16T10:00:00.000000",
                  "progress_message": "Extracting entities: 12/40 files",
                  "progress": progress, "heartbeat_at": "2026-12-16T10:05:00.000000"},
            "6": {"toolkit_id": "6", "toolkit_name": "docs", "status": "completed"}
        }});
        let key = GraphKey::new(
            ProjectId::from_test_number(7),
            ToolkitId::from_test_number(70),
        )
        .expect("key");
        let result = ingestion_status_result(
            key,
            &document,
            Some(&sources::RunningInvocation {
                invocation_id: "inv-1".to_owned(),
                stop_requested: true,
            }),
        );
        let current = &result["current_ingestion"];
        assert_eq!(result["has_active_ingestion"], json!(true));
        assert_eq!(current["toolkit_id"], json!("5"));
        assert_eq!(current["progress"], progress);
        assert_eq!(current["heartbeat_at"], json!("2026-12-16T10:05:00.000000"));
        assert_eq!(current["invocation_id"], json!("inv-1"));
        assert_eq!(current["stop_requested"], json!(true));
        let text = ingestion_status_text(&result);
        assert!(
            text.contains("**Progress:** Extracting entities: 12/40 files\n"),
            "{text}"
        );
        assert!(
            text.contains("**Tokens:** 9000 in, 1200 out (30 calls)\n"),
            "{text}"
        );
        assert!(text.contains("about 70 s"), "{text}");

        let summary = status_summary(&document);
        assert!(status_text(&summary).contains("  - Progress: Extracting entities: 12/40 files\n"));

        let idle = ingestion_status_result(key, &json!({"sources": {}}), None);
        assert_eq!(idle["current_ingestion"], Value::Null);
        assert_eq!(
            ingestion_status_text(&idle),
            "No active ingestion for this toolkit.\n\nSlots: 0/1 in use\n"
        );
    }
}

#[cfg(test)]
mod source_caller_tests {
    use super::*;
    use elitea_object_ids::ToolkitId;
    use elitea_platform_rpc::testing::{FakeInternalTools, serve};

    fn settings() -> ModelSettings {
        ModelSettings::from_llm_settings(&json!({
            "api_base": "https://elitea-platform.invalid/llm/v1",
            "api_key": "callback-bearer",
            "organization": "7",
            "model_name": "m",
        }))
        .expect("settings")
    }

    fn call(fake: FakeInternalTools) -> crate::investigate::SourceCall {
        source_caller(
            InternalToolClient::new(serve(None, Some(fake))),
            &settings(),
            ProjectId::from_test_number(7),
        )
    }

    /// The id of a source toolkit, in canonical GUID text.
    fn toolkit() -> String {
        ToolkitId::from_test_number(5).to_string()
    }

    fn arguments() -> Map<String, Value> {
        json!({"file_path": "docs/refunds.md"})
            .as_object()
            .cloned()
            .expect("object")
    }

    #[tokio::test]
    async fn progress_is_skipped_and_the_result_is_the_tools_text() {
        let fake = FakeInternalTools::new("callback-bearer").with_invoke_result(
            &["queued", "running"],
            r##"{"ok": true, "result": "# Refund policy", "truncated": false}"##,
        );
        let answer = call(fake.clone())(toolkit(), "read_file".to_owned(), arguments())
            .await
            .expect("an answer");
        assert_eq!(answer, "# Refund policy");
        let calls = fake.calls();
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].bearer, "callback-bearer");
        assert_eq!(calls[0].project_id, ProjectId::from_test_number(7));
        assert_eq!(calls[0].scope, toolkit(), "the toolkit id");
        assert_eq!(calls[0].name, "read_file");
        assert_eq!(
            serde_json::from_slice::<Value>(&calls[0].arguments).expect("json"),
            json!({"file_path": "docs/refunds.md"})
        );

        // A dropped answer and a structured one keep their texts.
        let fake = FakeInternalTools::new("callback-bearer")
            .with_invoke_result(&[], r#"{"ok": true, "result": null, "truncated": true}"#);
        let answer = call(fake)(toolkit(), "t".to_owned(), Map::new())
            .await
            .expect("an answer");
        assert_eq!(answer, "The tool's answer was too large to return.");
        let fake = FakeInternalTools::new("callback-bearer")
            .with_invoke_result(&[], r#"{"ok": true, "result": {"a": 1}}"#);
        let answer = call(fake)(toolkit(), "t".to_owned(), Map::new())
            .await
            .expect("an answer");
        assert_eq!(answer, r#"{"a": 1}"#);
    }

    #[tokio::test]
    async fn a_refusal_names_its_status_and_reason() {
        let fake = FakeInternalTools::new("callback-bearer")
            .refusing(403, r#"{"ok": false, "error": "not your toolkit"}"#);
        let error = call(fake)(toolkit(), "read_file".to_owned(), arguments())
            .await
            .expect_err("refused");
        assert_eq!(
            error.message,
            "the source tool answered 403: not your toolkit"
        );

        let fake = FakeInternalTools::new("callback-bearer")
            .with_invoke_result(&[], r#"{"ok": false, "error": "tool failed"}"#);
        let error = call(fake)(toolkit(), "read_file".to_owned(), arguments())
            .await
            .expect_err("not ok");
        assert_eq!(error.message, "the source tool answered 200: tool failed");

        // No platform: the hop, never a refusal, and never the bearer.
        let unreachable = source_caller(
            InternalToolClient::new(
                tonic::transport::Endpoint::from_static("http://127.0.0.1:9").connect_lazy(),
            ),
            &settings(),
            ProjectId::from_test_number(7),
        );
        let error = unreachable(toolkit(), "t".to_owned(), Map::new())
            .await
            .expect_err("unreachable");
        assert!(
            error.message.starts_with("the source tool call failed:")
                && !error.message.contains("callback-bearer"),
            "{}",
            error.message
        );
    }
}
