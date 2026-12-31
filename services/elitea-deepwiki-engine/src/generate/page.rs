//! `generate_page` (#3994 L7): one page of the newest version of a wiki
//! written again, for a page that failed or that a reader judges stale. The
//! worker child runs it, as it runs a generation: it clones, parses and
//! calls the model.
//!
//! The host hands it what the version recorded: the page's key and planner
//! id (`pages[].key`, `pages[].page_id` of the manifest), the version's
//! planner structure (`plan_key`), the repository overview and the commit.
//! In order:
//!
//! 1. the repository is fetched AT the version's commit, so the page
//!    describes the code the rest of the version describes;
//! 2. Phase 1 (discovery, the parsers, the code graph), and the cluster
//!    columns the version's index recorded; the page's context is retrieved
//!    from them as a generation retrieves it. APPROXIMATION: the graph's
//!    Phase 2 edges are not rebuilt (no embedding round for one page);
//! 3. the page is drafted with the generation's prompt and model;
//! 4. its heading sections replace the page's live sections under the
//!    wiki's publish lock, while the index still holds this version
//!    ([`crate::storage::page::replace_page_sections`]), and are embedded
//!    into the wiki's active vector generation (best effort; without vectors
//!    they are found lexically);
//! 5. the result carries the page under its own key, its manifest entry
//!    (`status`, `suggested_questions`), and any in-band error. The host
//!    uploads the page and updates the manifest entry; nothing else of the
//!    version changes.
//!
//! A page that fails again fails the call: the host keeps the page and the
//! manifest as they were.

use super::arguments::GenerateRequest;
use super::{join_failure, runtime, storage_failure, value_error};
use crate::config::Settings;
use crate::errors::EngineError;
use crate::graph::flags::Phase1cFlags;
use crate::graph::{builder, discover};
use crate::ingest::{self, Admitted};
use crate::llm::{ChatClient, EmbeddingClient, EmbeddingOptions, Transport, TransportSettings};
use crate::runner::Context;
use crate::storage::{self, WikiKey};
use crate::wiki::compose::{build_repo_identifier, normalize_wiki_id};
use crate::wiki::context::PluginMount;
use crate::wiki::expansion::ExpansionFlags;
use crate::wiki::index::{GraphFacts, PageIndex};
use crate::wiki::pages::{PageGenerator, PageSettings, generate_pages};
use crate::wiki::questions::suggested_questions;
use crate::wiki::retrieve::{CONTEXT_TOKEN_BUDGET, RetrievalContext};
use crate::wiki::search::SubstringSearch;
use crate::wiki::spec::{PageSpec, PageStatus, SectionSpec, WikiStructureSpec};
use serde_json::{Map, Value, json};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

/// The tool's name.
pub const GENERATE_PAGE: &str = "generate_page";

/// Connections one page keeps to the index database.
const POOL_CONNECTIONS: u32 = 2;

/// The page to write again, as the host read it from the version.
#[derive(Debug, Clone, PartialEq)]
pub struct PageTarget {
    /// The page's object key (`{wiki_id}/versions/{v}/wiki_pages/…`).
    pub page_key: String,
    /// `"{section}#{page}"`: its place in the plan.
    pub page_id: String,
    pub wiki_id: String,
    pub wiki_version_id: String,
    /// The version's commit, in full.
    pub commit_hash: String,
    pub wiki_title: String,
    pub section_name: String,
    pub spec: PageSpec,
    pub repository_context: String,
}

fn text(arguments: &Map<String, Value>, key: &str) -> String {
    arguments
        .get(key)
        .and_then(Value::as_str)
        .map(str::trim)
        .unwrap_or_default()
        .to_owned()
}

fn required(arguments: &Map<String, Value>, key: &str) -> Result<String, EngineError> {
    let value = text(arguments, key);
    if value.is_empty() {
        return Err(value_error(format!(
            "generate_page needs {key}; the host reads it from the wiki's manifest"
        )));
    }
    Ok(value)
}

impl PageTarget {
    /// The page `arguments` name, found in the plan they carry.
    ///
    /// # Errors
    ///
    /// A `ValueError` for a missing field, a plan that does not parse, or a
    /// page id the plan does not hold.
    pub fn parse(arguments: &Map<String, Value>) -> Result<Self, EngineError> {
        let page_key = required(arguments, "page_key")?;
        let page_id = required(arguments, "page_id")?;
        let plan = match arguments.get("plan") {
            Some(Value::String(raw)) => serde_json::from_str::<Value>(raw).ok(),
            Some(value @ Value::Object(_)) => Some(value.clone()),
            _ => None,
        }
        .ok_or_else(|| {
            value_error(
                "this wiki version keeps no plan (it was generated before pages could be regenerated); generate the wiki again",
            )
        })?;
        let plan: WikiStructureSpec = serde_json::from_value(plan)
            .map_err(|e| value_error(format!("the version's plan does not parse: {e}")))?;
        let (section_index, page_index) = page_id
            .split_once('#')
            .and_then(|(s, p)| Some((s.parse::<usize>().ok()?, p.parse::<usize>().ok()?)))
            .ok_or_else(|| value_error(format!("'{page_id}' is not a page id")))?;
        let section = plan
            .sections
            .get(section_index)
            .ok_or_else(|| value_error(format!("the plan holds no page {page_id}")))?;
        let spec = section
            .pages
            .get(page_index)
            .cloned()
            .ok_or_else(|| value_error(format!("the plan holds no page {page_id}")))?;
        Ok(Self {
            page_key,
            page_id,
            wiki_id: required(arguments, "wiki_id")?,
            wiki_version_id: required(arguments, "wiki_version_id")?,
            commit_hash: required(arguments, "commit_hash")?,
            wiki_title: plan.wiki_title.clone(),
            section_name: section.section_name.clone(),
            spec,
            repository_context: text(arguments, "repository_context"),
        })
    }

    /// The plan of this one page: what [`generate_pages`] drafts.
    #[must_use]
    pub fn structure(&self) -> WikiStructureSpec {
        WikiStructureSpec {
            wiki_title: self.wiki_title.clone(),
            overview: String::new(),
            sections: vec![SectionSpec {
                section_name: self.section_name.clone(),
                section_order: 0,
                description: String::new(),
                rationale: String::new(),
                pages: vec![self.spec.clone()],
            }],
            total_pages: 1,
        }
    }

    /// The manifest entry fields the host updates once the page landed.
    #[must_use]
    pub fn manifest_entry(&self) -> Value {
        json!({
            "key": self.page_key,
            "page_id": self.page_id,
            "status": "ok",
            "suggested_questions": suggested_questions(&self.spec),
        })
    }
}

/// Run `generate_page`.
///
/// # Errors
///
/// A refused argument set, source or setting; a clone, parse or model
/// failure; the page failing again; the stop line.
pub async fn generate_page(
    arguments: &Map<String, Value>,
    settings: &Settings,
    context: &Context,
    job: &super::Job<'_>,
) -> Result<Value, EngineError> {
    let request = GenerateRequest::parse(arguments)?;
    let target = PageTarget::parse(arguments)?;
    let phase1c = Phase1cFlags::from_env().map_err(|e| value_error(e.to_string()))?;
    let exclude_tests = match request.exclude_tests {
        Some(choice) => choice,
        None => ExpansionFlags::from_env()?.exclude_tests,
    };
    let Some(url) = settings.database_url.as_ref() else {
        return Err(value_error(format!(
            "The native engine needs {}: a page is indexed in PostgreSQL",
            storage::DSN_ENV
        )));
    };
    let dense = storage::dense::DenseAccess::resolve(settings.vector.as_ref(), arguments)
        .index()
        .cloned();
    let pool = storage::worker_pool(url.expose(), POOL_CONNECTIONS)
        .map_err(|error| value_error(error.to_string()))?;
    let outcome = run(
        &request,
        &target,
        settings,
        context,
        job,
        &pool,
        dense,
        (phase1c, exclude_tests),
    )
    .await;
    pool.close().await;
    outcome
}

#[allow(clippy::too_many_arguments, clippy::too_many_lines)] // one phase after the other
async fn run(
    request: &GenerateRequest,
    target: &PageTarget,
    settings: &Settings,
    context: &Context,
    job: &super::Job<'_>,
    pool: &sqlx::PgPool,
    dense: Option<storage::dense::DenseIndex>,
    (phase1c, exclude_tests): (Phase1cFlags, bool),
) -> Result<Value, EngineError> {
    context.checkpoint()?;
    context.thinking(format!("Regenerating the page {}", target.spec.page_name));
    let transport = Transport::new(&TransportSettings::from(&settings.model))?;
    let chat = ChatClient::new(transport.clone(), request.model.clone());
    let embeddings = EmbeddingClient::new(
        transport,
        request.model.clone(),
        request.embedding_model.clone(),
        EmbeddingOptions::from(&settings.model),
    );

    // The repository at the version's commit.
    let admitted = match ingest::admit_source(&request.repo_config, &settings.ingest.git_allowlist)?
    {
        Admitted::Git(admitted) => admitted.at_commit(&target.commit_hash)?,
        Admitted::Artifact(_) => {
            return Err(value_error(
                "one page of a wiki generated from an artifact folder cannot be regenerated; generate the wiki again",
            ));
        }
    };
    let repository = admitted.target().repo_identifier().to_owned();
    let branch = admitted.target().branch().to_owned();
    let cancel = Arc::new(AtomicBool::new(false));
    let stop = context.stop_signal();
    let flag = Arc::clone(&cancel);
    let watcher = tokio::spawn(async move {
        stop.stopped().await;
        flag.store(true, Ordering::Release);
    });
    let cloned =
        ingest::ingest_admitted(admitted, settings.ingest.limits, job.scratch, cancel).await;
    watcher.abort();
    context.checkpoint()?;
    let cloned = cloned?;
    let wiki_id = normalize_wiki_id(&build_repo_identifier(
        &repository,
        &branch,
        Some(cloned.identity.commit()),
    ));
    if wiki_id != target.wiki_id {
        return Err(value_error(format!(
            "the toolkit's repository is wiki {wiki_id}, not {}; regenerate the page from its own wiki",
            target.wiki_id
        )));
    }
    let key = WikiKey::new(request.project, wiki_id.clone());
    let indexed = storage::page::live_wiki(pool, &key)
        .await
        .map_err(|e| storage_failure("reading the wiki", &e))?;
    if indexed.is_none() {
        return Err(value_error(format!(
            "wiki '{wiki_id}' is not in the index; generate it first"
        )));
    }
    context.thinking(format!(
        "Repository fetched at commit {}",
        cloned.identity.short_commit()
    ));

    // Phase 1, and the version's cluster columns.
    let root = std::fs::canonicalize(&cloned.path)
        .map_err(|e| runtime(format!("The checkout cannot be read: {e}")))?;
    let root_text = root
        .to_str()
        .ok_or_else(|| runtime("The checkout path is not UTF-8"))?
        .to_owned();
    let walk_root = root_text.clone();
    let discovery = tokio::task::spawn_blocking(move || discover::discover_files(&walk_root))
        .await
        .map_err(|e| join_failure(&e))?;
    let graph = tokio::task::spawn_blocking(move || {
        builder::try_build_index_graph_parsed(&root_text, &discovery, &phase1c)
            .map(|(graph, _report, _phase1c)| graph)
    })
    .await
    .map_err(|e| join_failure(&e))?
    .map_err(|failure| runtime(format!("Repository indexing failed: {failure}")))?;
    context.checkpoint()?;
    let clusters = storage::page::live_clusters(pool, &key)
        .await
        .map_err(|e| storage_failure("reading the cluster columns", &e))?;
    let facts = GraphFacts::from_graph(&graph);
    let page_index = Arc::new(PageIndex::from_graph(&graph, &clusters, facts));
    drop(graph);
    drop(clusters);

    // The page, as a generation drafts it.
    let thinking = context.clone();
    let generator = Arc::new(PageGenerator {
        retrieval: RetrievalContext {
            index: Arc::clone(&page_index),
            search: Arc::new(SubstringSearch::new(Arc::clone(&page_index))),
            repo_root: Some(root.clone()),
            flags: ExpansionFlags { exclude_tests },
            budget: CONTEXT_TOKEN_BUDGET,
            plugin_mount: PluginMount::new(Some(root.clone())),
        },
        chat,
        settings: PageSettings::new(repository.clone()).with_record(wiki_id.clone()),
        stop: context.stop_signal(),
        thinking: Some(Arc::new(move |text: String| thinking.thinking(text))),
        admission: crate::llm::refusal_text::AdmissionStreak::default(),
    });
    let drafted =
        generate_pages(generator, &target.structure(), &target.repository_context).await?;
    let page = drafted
        .pages
        .into_iter()
        .next()
        .ok_or_else(|| runtime("Page generation produced no page"))?;
    if page.status == PageStatus::Failed {
        let why = drafted
            .page_errors
            .values()
            .next()
            .cloned()
            .unwrap_or_else(|| "the model did not write the page".to_owned());
        return Err(runtime(format!(
            "Page generation failed again for {}: {why}",
            target.spec.page_name
        )));
    }

    // Its sections, under the publish lock, then their vectors.
    context.checkpoint()?;
    let mut errors: Vec<String> = Vec::new();
    let sections = crate::wiki::sections::split_page(&target.page_key, &page.content);
    match storage::page::replace_page_sections(
        pool,
        &key,
        &target.wiki_version_id,
        &target.page_key,
        &sections,
        &settings.publish,
    )
    .await
    {
        Ok(replaced) => {
            context.thinking(format!(
                "Re-indexed {} sections of the page",
                replaced.sections
            ));
            if let Some(error) = embed_sections(
                &key,
                &sections,
                &replaced,
                &embeddings,
                dense.as_ref(),
                context,
            )
            .await?
            {
                errors.push(error);
            }
        }
        Err(error) => {
            tracing::warn!(%error, "the regenerated page's sections were not indexed");
            errors.push(format!(
                "The page was regenerated but its sections could not be indexed for wiki search: {error}"
            ));
        }
    }
    Ok(json!({
        "success": true,
        "result": format!("Regenerated the page {}", target.spec.page_name),
        "wiki_id": wiki_id,
        "wiki_version_id": target.wiki_version_id,
        "commit_hash": cloned.identity.commit(),
        "artifacts": [{
            "name": target.page_key,
            "type": "text/markdown",
            "data": page.content,
        }],
        "page": target.manifest_entry(),
        "errors": errors,
    }))
}

/// Embed the page's sections into the wiki's active vector generation, when
/// the wiki's vectors were made with this request's model. `Some` is an
/// in-band error; only a stop is returned as one.
async fn embed_sections(
    key: &WikiKey,
    sections: &[crate::wiki::sections::WikiSection],
    replaced: &storage::page::Replaced,
    embeddings: &EmbeddingClient,
    dense: Option<&storage::dense::DenseIndex>,
    context: &Context,
) -> Result<Option<String>, EngineError> {
    let (Some(dense), Some(generation), Some(model), Some(dimension)) = (
        dense,
        replaced.active_generation.as_deref(),
        replaced.embedding_model.as_deref(),
        replaced.embedding_dim.and_then(|d| usize::try_from(d).ok()),
    ) else {
        return Ok(None);
    };
    if model != embeddings.model() || sections.is_empty() {
        return Ok(None);
    }
    let texts: Vec<String> = sections
        .iter()
        .map(crate::wiki::sections::WikiSection::embedding_text)
        .collect();
    let vectors = match embeddings
        .embed_documents(&texts, &context.stop_signal())
        .await
    {
        Ok(vectors) => vectors,
        Err(error) if error == EngineError::cancelled() => return Err(error),
        Err(error) => {
            return Ok(Some(format!(
                "The page's sections could not be embedded, so wiki search matches its words only: {}",
                crate::generate::person_text(&error)
            )));
        }
    };
    let ids: Vec<String> = sections
        .iter()
        .map(crate::wiki::sections::WikiSection::id)
        .collect();
    let points: Vec<(&str, &[f32])> = ids
        .iter()
        .map(String::as_str)
        .zip(vectors.iter().map(Vec::as_slice))
        .collect();
    let space = match storage::dense::Space::new(model, dimension) {
        Ok(space) => space,
        Err(error) => return Ok(Some(error.to_string())),
    };
    // A section the page no longer has keeps its old point until the next
    // generation replaces the vector generation; a search keeps a dense hit
    // only when the index holds its section, so the orphan is never read.
    Ok(dense
        .upsert_sections(key, generation, &space, &points)
        .await
        .err()
        .map(|error| {
            format!(
                "The page's section vectors could not be stored, so wiki search may match its words only: {error}"
            )
        }))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn plan() -> Value {
        json!({
            "wiki_title": "Notes",
            "overview": "o",
            "total_pages": 2,
            "sections": [{
                "section_name": "Core", "section_order": 0, "description": "", "rationale": "",
                "pages": [
                    {"page_name": "Store", "page_order": 0, "description": "d",
                     "content_focus": "NoteStore and the SQLite schema", "rationale": "r",
                     "retrieval_query": "how are notes stored", "target_symbols": ["NoteStore"]},
                    {"page_name": "Auth", "page_order": 1, "description": "d",
                     "content_focus": "tokens", "rationale": "r"},
                ],
            }],
        })
    }

    fn args(extra: Value) -> Map<String, Value> {
        let mut arguments = json!({
            "page_key": "w/versions/V/wiki_pages/core/store.md",
            "page_id": "0#0",
            "wiki_id": "w",
            "wiki_version_id": "V",
            "commit_hash": "a".repeat(40),
            "plan": plan().to_string(),
            "repository_context": "ctx",
        })
        .as_object()
        .cloned()
        .unwrap_or_default();
        if let Value::Object(extra) = extra {
            arguments.extend(extra);
        }
        arguments
    }

    #[test]
    fn the_target_is_found_in_the_plan_by_its_page_id() {
        let target = PageTarget::parse(&args(json!({}))).unwrap();
        assert_eq!(target.spec.page_name, "Store");
        assert_eq!(target.section_name, "Core");
        let structure = target.structure();
        assert_eq!(structure.sections.len(), 1);
        assert_eq!(structure.sections[0].pages[0].page_name, "Store");
        let entry = target.manifest_entry();
        assert_eq!(entry["status"], "ok");
        assert_eq!(entry["page_id"], "0#0");
        assert_eq!(entry["suggested_questions"][0], "How are notes stored?");
        let second = PageTarget::parse(&args(json!({"page_id": "0#1", "plan": plan()}))).unwrap();
        assert_eq!(second.spec.page_name, "Auth");
    }

    #[test]
    fn a_missing_plan_or_page_is_refused() {
        for (bad, says) in [
            (json!({"plan": null}), "keeps no plan"),
            (json!({"page_id": "0#9"}), "holds no page 0#9"),
            (json!({"page_id": "x"}), "is not a page id"),
            (json!({"commit_hash": ""}), "needs commit_hash"),
            (json!({"plan": "{"}), "keeps no plan"),
        ] {
            let error = PageTarget::parse(&args(bad.clone())).err();
            assert!(
                error.as_ref().is_some_and(|e| e.message.contains(says)),
                "{bad}: {error:?}"
            );
        }
    }
}
