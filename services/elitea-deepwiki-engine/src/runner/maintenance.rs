//! The index-deletion tools (ADR-0031 phase D0, issue #1243), and the
//! section index sync (issue #4013).
//!
//! * `delete_wiki_index` deletes one wiki's index: arguments `wiki_id` and
//!   the host's reserved [`crate::storage::PROJECT_ARG`].
//! * `delete_project_wikis` deletes every wiki of the project the host
//!   named, and nothing else.
//!
//! Both read the project from the reserved argument the host stamps from the
//! authenticated hop, exactly as `ask` does; a caller cannot name another
//! project. Neither streams: the work is one or a few database transactions.
//! The storage side is [`crate::storage::delete`].
//!
//! `delete_wiki_index` also deletes the wiki's vectors from elitea-vector
//! (its whole namespace), AFTER the rows' transaction committed, with the
//! invocation's callback bearer (`llm_settings`, which the host passes). It
//! fails when it cannot: no bearer, or elitea-vector refused; the rows are
//! gone by then, and a repeat of the tool deletes the vectors (both steps
//! are idempotent). `delete_project_wikis` deletes rows only: a project's
//! vectors are dropped by elitea-main's project deletion (elitea-vector
//! `DropProject`).
//!
//! `sync_wiki_sections` keeps a wiki's section index in step with the pages
//! the host reads from the bucket ([`crate::storage::section_sync`]). The
//! wiki is named as `ask` names it (`repo_config`,
//! `repo_identifier_override`; [`crate::ask::parse_wiki`]), never by an id
//! the caller picks. Without `pages` it only says what the index holds of
//! the wiki (its id, whether it is indexed, the version of its sections),
//! so the host knows which folder to list; with `pages` (`page_key`,
//! `fingerprint` and, for a page the engine asked for, `markdown`) and
//! `wiki_version_id` it syncs them. `llm_settings` carry the bearer that
//! drops a re-indexed page's old vectors. It makes no model call.

use crate::ask::embed::Embedder;
use crate::errors::{EngineError, ErrorType};
use crate::runner::StopSignal;
use crate::storage::build::PublishSettings;
use crate::storage::delete::{self, ProjectLimits, WikiDeletion};
use crate::storage::dense::DenseAccess;
use crate::storage::search::stored_precision;
use crate::storage::section_sync::{self, MAX_PAGES, PageState, SectionVectors, Vectors};
use crate::storage::{ProjectScope, StorageError, WikiKey};
use crate::wiki::sections::WikiSection;
use serde_json::{Map, Value, json};
use sqlx::postgres::PgPool;
use std::time::Duration;

/// The tools [`run`] serves.
pub const MAINTENANCE_TOOLS: [&str; 3] = [
    "delete_wiki_index",
    "delete_project_wikis",
    SYNC_WIKI_SECTIONS,
];

/// The section index sync (issue #4013).
pub const SYNC_WIKI_SECTIONS: &str = "sync_wiki_sections";

/// The longest page key and fingerprint a sync takes.
const MAX_KEY_CHARS: usize = 1_024;
const MAX_FINGERPRINT_CHARS: usize = 256;

fn storage_failure(action: &str, error: &StorageError) -> EngineError {
    tracing::error!(%error, "{action} failed");
    if let StorageError::Busy(message) = error {
        // A publish of the wiki holds it: retryable, and the caller must be
        // able to tell it from a failure of the database — by the code,
        // not the words (the host's spi.ClassifyBusy).
        return EngineError::new(ErrorType::Runtime, format!("{action} failed: {message}"))
            .with_code(crate::errors::codes::BUSY);
    }
    if let StorageError::Vector(message) = error {
        // elitea-vector's refusal: no statement in it.
        return EngineError::new(ErrorType::Runtime, format!("{action} failed: {message}"));
    }
    if let StorageError::Delete(message) = error {
        // Ours, and it quotes no statement: the caller needs to read it (a
        // project that still holds wikis after the rounds a deletion makes).
        return EngineError::new(ErrorType::Runtime, format!("{action} failed: {message}"));
    }
    EngineError::new(
        ErrorType::Runtime,
        format!("{action} failed: the index database refused it"),
    )
}

fn rows_json(deleted: &WikiDeletion) -> Value {
    json!({
        "nodes": deleted.rows.nodes,
        "edges": deleted.rows.edges,
        "embeddings": deleted.rows.embeddings,
        "statistics": deleted.rows.statistics,
        "sections": deleted.rows.sections,
        // The `wikis` row itself: 1 when there was one.
        "wikis": u64::from(deleted.existed),
    })
}

/// Run one maintenance tool. `build_stale_after` is the build sweep's
/// threshold: `delete_project_wikis` deletes only builds older than it.
///
/// # Errors
///
/// A `ValueError` for a missing project or wiki id; a `RuntimeError` for a
/// database failure (its text stays in the log: it can quote a statement)
/// or for a publish that held the wiki past the bounded wait (retry); the
/// stop line after a stop.
pub async fn run(
    tool: &str,
    arguments: &Map<String, Value>,
    pool: &PgPool,
    settings: &PublishSettings,
    build_stale_after: Duration,
    dense: DenseAccess,
    stop: &StopSignal,
) -> Result<Value, EngineError> {
    // A stop (the invocation was cancelled, or its reader went away) ends the
    // deletion at once: the work future is dropped, which cancels the
    // transaction in the database (`delete::CancelOnDrop`) instead of letting
    // it wait on a publish's lock for nobody.
    tokio::select! {
        result = run_tool(tool, arguments, pool, settings, build_stale_after, dense, stop) => result,
        () = stop.stopped() => Err(EngineError::cancelled()),
    }
}

async fn run_tool(
    tool: &str,
    arguments: &Map<String, Value>,
    pool: &PgPool,
    settings: &PublishSettings,
    build_stale_after: Duration,
    dense: DenseAccess,
    stop: &StopSignal,
) -> Result<Value, EngineError> {
    let project = ProjectScope::from_arguments(arguments)?;
    match tool {
        // Without a model transport the re-indexed sections are keyword
        // only; the native runner embeds them (`run_sync`).
        SYNC_WIKI_SECTIONS => {
            sync_sections(arguments, project, pool, dense, &|_| Embedder::None, stop).await
        }
        "delete_wiki_index" => {
            let wiki_id = required_wiki_id(arguments)?;
            let key = WikiKey::new(project, wiki_id.to_owned());
            // Refused before anything is deleted: the vectors would stay.
            let dense = dense.required().map_err(|why| {
                EngineError::new(
                    ErrorType::Runtime,
                    format!(
                        "Deleting the wiki's index failed: its vectors cannot be deleted: {why}"
                    ),
                )
            })?;
            let deleted = delete::delete_wiki(pool, &key, settings)
                .await
                .map_err(|e| storage_failure("Deleting the wiki's index", &e))?;
            let vectors = match &dense {
                Some(store) => {
                    store.delete_namespace(&key).await.map_err(|error| {
                        tracing::error!(%error, wiki = wiki_id, "deleting the wiki's vectors failed");
                        EngineError::new(
                            ErrorType::Runtime,
                            format!(
                                "Deleting the wiki's vectors failed (the index rows are deleted; retry): {}",
                                error.message
                            ),
                        )
                    })?;
                    "deleted"
                }
                None => "not_configured",
            };
            Ok(json!({
                "success": true,
                "wiki_id": wiki_id,
                // Anything removed counts, a `wikis` row or not: stray
                // statistics rows are a deletion too.
                "deleted": deleted.deleted(),
                "rows": rows_json(&deleted),
                "vectors": vectors,
            }))
        }
        "delete_project_wikis" => {
            let limits = ProjectLimits::new(build_stale_after);
            let deleted = delete::delete_project(pool, project, settings, &limits)
                .await
                .map_err(|e| storage_failure("Deleting the project's wiki indexes", &e))?;
            Ok(json!({
                "success": true,
                "project_id": project.id(),
                "wikis": deleted.wikis,
                "rows": {
                    "nodes": deleted.rows.nodes,
                    "edges": deleted.rows.edges,
                    "embeddings": deleted.rows.embeddings,
                    "statistics": deleted.rows.statistics,
                    "sections": deleted.rows.sections,
                },
                // What each deleted wiki lost, in the order of `wikis`.
                "per_wiki": deleted
                    .wikis
                    .iter()
                    .zip(&deleted.per_wiki)
                    .map(|(wiki, rows)| json!({
                        "wiki_id": wiki,
                        "nodes": rows.nodes,
                        "edges": rows.edges,
                        "embeddings": rows.embeddings,
                        "statistics": rows.statistics,
                        "sections": rows.sections,
                    }))
                    .collect::<Vec<_>>(),
                "builds": deleted.builds,
                "live_builds": deleted.live_builds,
            }))
        }
        other => Err(EngineError::new(
            ErrorType::Key,
            format!("Unknown tool: {other}"),
        )),
    }
}

fn required_wiki_id(arguments: &Map<String, Value>) -> Result<&str, EngineError> {
    arguments
        .get("wiki_id")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|id| !id.is_empty())
        .ok_or_else(|| EngineError::new(ErrorType::Value, "wiki_id is required"))
}

/// The pages of a sync request, refused when one is not a markdown page of
/// the wiki (`{wiki_id}/….md`): the host names the wiki's pages only.
fn pages_of(arguments: &Map<String, Value>, wiki_id: &str) -> Result<Vec<PageState>, EngineError> {
    let refused = |why: String| EngineError::new(ErrorType::Value, why);
    let pages = arguments
        .get("pages")
        .and_then(Value::as_array)
        .ok_or_else(|| refused("pages is required (a list)".to_owned()))?;
    if pages.len() > MAX_PAGES {
        return Err(refused(format!(
            "a sync takes at most {MAX_PAGES} pages, not {}",
            pages.len()
        )));
    }
    let prefix = format!("{wiki_id}/");
    pages
        .iter()
        .map(|page| {
            let field = |name: &str| page.get(name).and_then(Value::as_str);
            let page_key = field("page_key").unwrap_or_default();
            if !page_key.starts_with(&prefix)
                || std::path::Path::new(page_key)
                    .extension()
                    .is_none_or(|extension| extension != "md")
                || page_key.chars().count() > MAX_KEY_CHARS
            {
                return Err(refused(format!(
                    "{page_key:?} is not a page of wiki {wiki_id}"
                )));
            }
            let fingerprint = field("fingerprint").unwrap_or_default();
            if fingerprint.is_empty() || fingerprint.chars().count() > MAX_FINGERPRINT_CHARS {
                return Err(refused(format!(
                    "page {page_key} has no usable fingerprint"
                )));
            }
            Ok(PageState {
                page_key: page_key.to_owned(),
                fingerprint: fingerprint.to_owned(),
                markdown: field("markdown").map(str::to_owned),
            })
        })
        .collect()
}

/// `sync_wiki_sections` with the embedder of the wiki's model:
/// `embedder(model)` is called once, with the model the wiki's vectors were
/// made with, when a page's sections change; its vectors are written with
/// the sections. A model that refuses (a budget, an outage) leaves the
/// sections keyword only, which is logged and does not fail the sync.
///
/// # Errors
///
/// As [`run`].
pub async fn run_sync(
    arguments: &Map<String, Value>,
    pool: &PgPool,
    dense: DenseAccess,
    embedder: &(dyn Fn(&str) -> Embedder + Sync),
    stop: &StopSignal,
) -> Result<Value, EngineError> {
    let project = ProjectScope::from_arguments(arguments)?;
    tokio::select! {
        result = sync_sections(arguments, project, pool, dense, embedder, stop) => result,
        () = stop.stopped() => Err(EngineError::cancelled()),
    }
}

/// The vectors of `sections` in the wiki's space, or `None` (logged) when
/// the wiki has no vectors or the model gave none.
async fn embed_sections(
    pool: &PgPool,
    key: &WikiKey,
    sections: &[WikiSection],
    embedder: &(dyn Fn(&str) -> Embedder + Sync),
    stop: &StopSignal,
) -> Result<Option<SectionVectors>, EngineError> {
    if sections.is_empty() {
        return Ok(None);
    }
    let space = match section_sync::index_space(pool, key).await {
        Ok(Some(space)) => space,
        Ok(None) => return Ok(None),
        Err(error) => {
            tracing::warn!(wiki = key.wiki_id(), %error, "the wiki's vector space is unreadable; the re-indexed sections are searched by keyword");
            return Ok(None);
        }
    };
    let texts: Vec<String> = sections.iter().map(WikiSection::embedding_text).collect();
    let Some(vectors) = embedder(&space.model).documents(&texts, stop).await? else {
        tracing::warn!(
            wiki = key.wiki_id(),
            "the re-indexed sections were not embedded; they are searched by keyword"
        );
        return Ok(None);
    };
    if vectors.len() != sections.len() {
        tracing::warn!(
            wiki = key.wiki_id(),
            "the model returned another number of vectors; the re-indexed sections are searched by keyword"
        );
        return Ok(None);
    }
    Ok(Some(SectionVectors {
        generation: space.generation,
        space: space.space,
        vectors: sections
            .iter()
            .zip(vectors)
            .map(|(section, vector)| (section.id(), stored_precision(&vector)))
            .collect(),
    }))
}

async fn sync_sections(
    arguments: &Map<String, Value>,
    project: ProjectScope,
    pool: &PgPool,
    dense: DenseAccess,
    embedder: &(dyn Fn(&str) -> Embedder + Sync),
    stop: &StopSignal,
) -> Result<Value, EngineError> {
    // No repository: no wiki, nothing to sync (the question itself reports
    // the missing repository).
    let Ok((wiki_id, _)) = crate::ask::parse_wiki(arguments) else {
        return Ok(json!({"success": true, "state": "no_wiki", "stale": [], "reindexed": []}));
    };
    let wiki_id = wiki_id.as_str();
    let key = WikiKey::new(project, wiki_id.to_owned());
    if !arguments.contains_key("pages") {
        let probe = section_sync::probe(pool, &key)
            .await
            .map_err(|e| storage_failure("Reading the wiki's section index", &e))?;
        return Ok(json!({
            "success": true,
            "wiki_id": wiki_id,
            "state": if probe.indexed { "indexed" } else { "no_index" },
            "indexed_version": probe.version,
            "stale": [],
            "reindexed": [],
        }));
    }
    let version = arguments
        .get("wiki_version_id")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .trim();
    let pages = pages_of(arguments, wiki_id)?;
    let vectors = match &dense {
        DenseAccess::Ready(index) => Vectors::Store(index),
        DenseAccess::Off => Vectors::Off,
        DenseAccess::Missing(why) => Vectors::Missing(why),
    };
    // Embedded before the lock: a model call never holds the wiki.
    let fresh = if matches!(vectors, Vectors::Store(_)) {
        let changed = section_sync::changed_sections(pool, &key, version, &pages)
            .await
            .map_err(|e| storage_failure("Syncing the wiki's section index", &e))?;
        embed_sections(pool, &key, &changed, embedder, stop).await?
    } else {
        None
    };
    // `complete`: the pages are the version's whole listing (the host's
    // compare step), so a page the index holds and the listing does not is
    // gone from the wiki.
    let complete = arguments.get("complete").and_then(Value::as_bool) == Some(true)
        && pages.iter().all(|page| page.markdown.is_none());
    let synced = if complete {
        section_sync::sync_listing(pool, &key, version, &pages, vectors).await
    } else {
        section_sync::sync_pages(pool, &key, version, &pages, vectors, fresh.as_ref()).await
    }
    .map_err(|e| storage_failure("Syncing the wiki's section index", &e))?;
    Ok(json!({
        "success": true,
        "wiki_id": wiki_id,
        "state": synced.state.status(),
        "indexed_version": synced.indexed_version,
        "stale": synced.stale,
        "reindexed": synced.reindexed,
        "unchanged": synced.unchanged,
        "pages_removed": synced.pages_removed,
        "sections_written": synced.sections_written,
        "sections_removed": synced.sections_removed,
        "vectors_written": synced.vectors_written,
        "vectors_dropped": synced.vectors_dropped,
    }))
}
