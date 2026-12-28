//! Ingestion without a store: a source's documents into the graph.
//!
//! What one run does to the graph, over any [`ContentSource`] (ADR-0028):
//!
//! 1. select the source's documents as the SDK loader selected files
//!    ([`files`]), and compare each with the version the last completed run
//!    recorded: an unchanged document is skipped; a changed or deleted one
//!    first loses what it said ([`Graph::remove_file`]); a new or changed one
//!    is read ([`prepare`]);
//! 2. parse the documents to read ([`parse`], [`parse_files`]);
//! 3. add each document's file node and entities ([`assemble`]), then the
//!    relations once every document is in the graph, then the quality pass.
//!
//! [`ingest_documents`] is those steps over one source, without a model.
//! The Inventory engine's run (`elitea_inventory_engine::ingest::run`) adds
//! the clone, the model stage, communities, embeddings and the store's
//! transaction around the same functions; the desktop's local index adds its
//! own store around [`ingest_documents`].

pub mod files;
pub mod ids;
pub mod parse;

use crate::extract;
use crate::graph::Graph;
use crate::store::DocumentState;
use elitea_content_source::git::GitSource;
use elitea_content_source::{Acl, ContentSource};
use elitea_engine_core::errors::{EngineError, ErrorType};
use elitea_engine_core::stream::Context;
use files::{Selection, Skipped};
use std::collections::{BTreeMap, HashMap};
use std::path::Path;

/// What ingestion needs to know of a source: the name every citation
/// carries (`source_toolkit`) and which documents it selects. The engine's
/// git `Source` gives one with `Source::selection`; a source of another kind
/// builds its own.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SourceSelection {
    /// Keys every citation (`source_toolkit`) and the source's status.
    pub name: String,
    /// `None` (or empty) selects everything.
    pub whitelist: Option<Vec<String>>,
    pub blacklist: Option<Vec<String>>,
}

impl SourceSelection {
    /// A selection of every supported document, cited as `name`.
    #[must_use]
    pub fn all(name: impl Into<String>) -> Self {
        Self {
            name: name.into(),
            whitelist: None,
            blacklist: None,
        }
    }
}

/// How a run went.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Outcome {
    /// Files read this run (new or changed).
    pub documents_processed: usize,
    /// Files whose hash was unchanged.
    pub unchanged: usize,
    /// Files no longer in the source, whose entities were removed.
    pub removed_files: usize,
    /// `add_entity` calls (Python's `entities_added`, merges included):
    /// what this run extracted, NOT what the graph holds.
    pub entities_added: usize,
    /// `add_relation` calls that found both endpoints (Python's
    /// `relations_added`): a relation found twice, or by the parser and the
    /// model, is one edge in the graph, and the quality pass prunes some.
    pub relations_added: usize,
    /// The entities the stored graph holds of this source after the run
    /// ([`Graph::source_counts`]).
    pub entities_stored: usize,
    /// The edges the stored graph holds of this source after the run.
    pub relations_stored: usize,
    pub skipped_whitelist: usize,
    pub skipped_blacklist: usize,
    pub skipped_unsupported: usize,
    pub skipped_empty: usize,
    /// Files that are not UTF-8 text (the API read failed on them too).
    pub skipped_unreadable: usize,
    /// Every document the source has now, with its version.
    pub hashes: BTreeMap<String, String>,
    /// Every document the source has now, as the store keeps it.
    pub documents: BTreeMap<String, DocumentState>,
    /// Files a parser failed on (`path: error`); they still have their
    /// file node.
    pub parse_errors: Vec<String>,
    /// Files the model was not asked about (small, license, barrel).
    pub model_skipped: usize,
    /// Chunks whose model extraction (entities or facts) failed after
    /// every retry for a passing reason (a timeout, a busy or failing
    /// model); a chunk that fails the same way every time is not counted.
    pub failed_model_chunks: usize,
    /// Model answers (a chunk's entities or facts, a file's relations) that
    /// were unusable after every retry for a lasting reason: not JSON, JSON
    /// of the wrong form, or a refused request. Unlike
    /// [`Self::failed_model_chunks`] the file is not read again, so the run
    /// reports the count (`incomplete_warning`).
    pub unreadable_model_answers: usize,
    /// Items of model answers that were used but had items not of the form
    /// asked for; those items are left out, and the run reports the count.
    pub dropped_model_items: usize,
    /// Files with one or more such chunks, or whose model relation step
    /// failed. Each is recorded with [`INCOMPLETE_VERSION`], not the
    /// version read, so the next run reads it again instead of keeping a
    /// half-extracted file as current (#3925).
    pub failed_model_files: usize,
    /// Edges the quality pass removed.
    pub pruned_edges: usize,
    /// Communities detected.
    pub communities: usize,
    /// Entities embedded.
    pub embeddings_generated: usize,
}

/// The version recorded for a file whose model extraction failed in part
/// ([`Outcome::failed_model_files`]). No source gives it, so the next run
/// sees the file as changed: it removes what the file said and reads it
/// again. The file keeps its document row (and so its ACL) meanwhile.
pub const INCOMPLETE_VERSION: &str = "incomplete";

impl Outcome {
    /// Record `path` as not fully read ([`INCOMPLETE_VERSION`]) and count
    /// it in [`Outcome::failed_model_files`], once however many steps
    /// failed on it.
    pub fn mark_incomplete(&mut self, path: &str) {
        let Some(state) = self.documents.get_mut(path) else {
            return;
        };
        if state.version == INCOMPLETE_VERSION {
            return;
        }
        INCOMPLETE_VERSION.clone_into(&mut state.version);
        if let Some(hash) = self.hashes.get_mut(path) {
            INCOMPLETE_VERSION.clone_into(hash);
        }
        self.failed_model_files += 1;
    }
}

/// A selected file whose content changed (or is new): it is read this run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FileToRead {
    /// The document's key in its source (a repository path for git).
    pub path: String,
    pub text: String,
    /// The version of exactly the bytes read (a git file's or a local
    /// file's: the SHA-256 of them), as the fetch gave it.
    pub hash: String,
    pub mime: String,
    pub acl: Acl,
    /// The bytes the source fetched, for a file a parser reads
    /// ([`parse::language_of`]); empty for any other. The parser parses
    /// these, never the file again ([`parse::parse_tree`]), and
    /// [`parse_files`] empties them once parsed: only `text` is held
    /// through the model stage.
    pub bytes: Vec<u8>,
}

/// What reading one new or changed document gave.
enum Read {
    /// Its text, the version of exactly the bytes read, and those bytes.
    Text {
        text: String,
        version: String,
        bytes: Vec<u8>,
    },
    /// The bytes read are the version the last run recorded (the listing
    /// could not tell: a local folder lists a changed size or mtime, not a
    /// hash): nothing to read again.
    Same(String),
    Unsupported,
    Unreadable,
    Empty,
}

/// Fetch one document and extract its text. The version recorded is the
/// one of the bytes read now, not the listing's: the document may have
/// changed in between, and the next run must compare against what was
/// parsed. The bytes come back for the parser, which never reads the
/// document again ([`parse::parse_tree`]).
async fn read_document<S: ContentSource>(
    documents: &S,
    reference: &elitea_content_source::DocumentRef,
    previous: Option<&String>,
) -> Read {
    let Ok(document) = documents.fetch(&reference.key).await else {
        return Read::Unreadable;
    };
    let version = if document.reference.version.is_empty() {
        reference.version.clone()
    } else {
        document.reference.version
    };
    // A source whose listing gives the content's version (git) never gets
    // here with an unchanged one: the listing already matched.
    if previous == Some(&version) {
        return Read::Same(version);
    }
    // Extraction is CPU work (a PDF, a spreadsheet): off the runtime's
    // threads.
    let mime = reference.mime.clone();
    let bytes = document.bytes;
    let (extracted, bytes) =
        tokio::task::spawn_blocking(move || (elitea_doc_extract::extract(&mime, &bytes), bytes))
            .await
            .unwrap_or_else(|join| {
                (
                    elitea_doc_extract::Extracted::Unreadable(format!(
                        "extraction ended abnormally ({join})"
                    )),
                    Vec::new(),
                )
            });
    match extracted {
        elitea_doc_extract::Extracted::Text { text, .. } if text.is_empty() => Read::Empty,
        elitea_doc_extract::Extracted::Text { text, .. } => Read::Text {
            text,
            version,
            bytes,
        },
        elitea_doc_extract::Extracted::Unsupported => Read::Unsupported,
        elitea_doc_extract::Extracted::Unreadable(_) => Read::Unreadable,
    }
}

/// Step 4a: list the source's documents, select them as the SDK loader
/// selected files, compare each version with the last completed run's,
/// read and extract the new and changed ones, and remove what changed or
/// deleted documents said. Returns the counts so far and the documents to
/// read.
///
/// Any [`ContentSource`] (ADR-0028): a git checkout lists its files; a
/// document that is not text is extracted (`elitea-doc-extract`) when this
/// build can, and skipped as unsupported otherwise.
///
/// # Errors
///
/// The source cannot be listed, or a stop was requested.
pub async fn prepare<S: ContentSource>(
    graph: &mut Graph,
    source: &SourceSelection,
    documents: &S,
    previous: &BTreeMap<String, String>,
    context: &Context,
) -> Result<(Outcome, Vec<FileToRead>), EngineError> {
    let selection = Selection {
        whitelist: source.whitelist.clone(),
        blacklist: source.blacklist.clone(),
    };
    let listed = documents
        .list()
        .await
        .map_err(|error| EngineError::new(ErrorType::Runtime, error.to_string()))?;
    let mut outcome = Outcome::default();
    let mut to_read = Vec::new();
    for reference in &listed {
        context.checkpoint()?;
        let path = &reference.key;
        match selection.admit_document(path, &reference.mime) {
            Err(Skipped::Whitelist) => outcome.skipped_whitelist += 1,
            Err(Skipped::Blacklist) => outcome.skipped_blacklist += 1,
            Err(Skipped::UnsupportedExtension) => outcome.skipped_unsupported += 1,
            Ok(()) => {
                if reference.size == 0 {
                    outcome.skipped_empty += 1;
                    continue;
                }
                let state = DocumentState {
                    version: reference.version.clone(),
                    mime: reference.mime.clone(),
                    acl: reference.acl.clone(),
                };
                if previous.get(path) == Some(&reference.version) {
                    outcome.unchanged += 1;
                    outcome
                        .hashes
                        .insert(path.clone(), reference.version.clone());
                    outcome.documents.insert(path.clone(), state);
                    continue;
                }
                let (text, version, bytes) =
                    match read_document(documents, reference, previous.get(path)).await {
                        Read::Text {
                            text,
                            version,
                            bytes,
                        } => (text, version, bytes),
                        Read::Same(version) => {
                            outcome.unchanged += 1;
                            outcome.hashes.insert(path.clone(), version.clone());
                            outcome
                                .documents
                                .insert(path.clone(), DocumentState { version, ..state });
                            continue;
                        }
                        Read::Unsupported => {
                            outcome.skipped_unsupported += 1;
                            continue;
                        }
                        Read::Unreadable => {
                            outcome.skipped_unreadable += 1;
                            continue;
                        }
                        Read::Empty => {
                            outcome.skipped_empty += 1;
                            continue;
                        }
                    };
                let state = DocumentState {
                    version: version.clone(),
                    ..state
                };
                outcome.hashes.insert(path.clone(), version.clone());
                outcome.documents.insert(path.clone(), state);
                to_read.push(FileToRead {
                    path: path.clone(),
                    text,
                    hash: version,
                    mime: reference.mime.clone(),
                    acl: reference.acl.clone(),
                    bytes: if parse::language_of(path).is_some() {
                        bytes
                    } else {
                        Vec::new()
                    },
                });
            }
        }
    }
    for gone in previous
        .keys()
        .filter(|path| !outcome.hashes.contains_key(*path))
    {
        graph.remove_file(&source.name, gone);
        outcome.removed_files += 1;
    }
    for file in &to_read {
        if previous.contains_key(&file.path) {
            graph.remove_file(&source.name, &file.path);
        }
    }
    Ok((outcome, to_read))
}

/// Step 4b: parse the files to read, one batch per language, from the
/// bytes [`prepare`] fetched. The bytes are dropped once parsed (each
/// file's `bytes` is left empty): only the text goes on to the model stage,
/// as before the parsers took bytes.
///
/// A stop is noticed between files, inside each language's parse
/// ([`parse::parse_tree`]): the files not read yet are not parsed, and the
/// stop is returned.
///
/// # Errors
///
/// A stop was requested (before, during or right after the parse).
pub fn parse_files(
    source: &SourceSelection,
    root: &Path,
    to_read: &mut [FileToRead],
    context: &Context,
) -> Result<BTreeMap<String, parse::FileExtraction>, EngineError> {
    let drop_bytes = |to_read: &mut [FileToRead]| {
        for file in to_read {
            file.bytes = Vec::new();
        }
    };
    if let Err(stopped) = context.checkpoint() {
        drop_bytes(to_read);
        return Err(stopped);
    }
    if !to_read.is_empty() {
        context.thinking(format!("[extract] Parsing {} files", to_read.len()));
    }
    let stopped = || context.checkpoint().is_err();
    let parsed = {
        let files: Vec<(&str, &[u8])> = to_read
            .iter()
            .map(|file| (file.path.as_str(), file.bytes.as_slice()))
            .collect();
        parse::parse_tree(root, &files, &stopped)
    };
    drop_bytes(to_read);
    context.checkpoint()?;
    Ok(parsed
        .into_iter()
        .filter_map(|(path, result)| {
            let hash = &to_read.iter().find(|file| file.path == path)?.hash;
            let extraction = parse::extract(&path, &result, &source.name, hash);
            Some((path, extraction))
        })
        .collect())
}

/// What step 4c added for one file: the entities a model relation step
/// is offered, as `(id, name, type)`.
pub type FileEntities = BTreeMap<String, Vec<(String, String, String)>>;

/// Step 4c: add each file's file node, parser entities and model entities
/// (in that order, path order), every type through the graph's
/// normaliser (`KnowledgeGraph.add_entity`). Returns the parser relations
/// to add once every file is in the graph, and each file's entities. A
/// file the model read only in part is recorded as incomplete
/// ([`INCOMPLETE_VERSION`]).
///
/// # Errors
///
/// A stop was requested.
#[allow(clippy::implicit_hasher)]
pub fn assemble(
    graph: &mut Graph,
    source: &SourceSelection,
    to_read: &[FileToRead],
    parsed: &BTreeMap<String, parse::FileExtraction>,
    modelled: &HashMap<String, extract::ModelExtraction>,
    outcome: &mut Outcome,
    context: &Context,
) -> Result<(Vec<parse::PendingRelation>, FileEntities), EngineError> {
    let mut relations = Vec::new();
    let mut per_file = FileEntities::new();
    let unparsed = parse::FileExtraction::default();
    for file in to_read {
        context.checkpoint()?;
        let extraction = parsed.get(&file.path).unwrap_or(&unparsed);
        if let Some(error) = &extraction.error {
            outcome.parse_errors.push(format!("{}: {error}", file.path));
        }
        let mut entities: Vec<&parse::ParsedEntity> = extraction.entities.iter().collect();
        if let Some(model) = modelled.get(&file.path) {
            entities.extend(model.entities.iter());
            outcome.failed_model_chunks += model.failed_chunks;
            outcome.unreadable_model_answers += model.unreadable_chunks;
            outcome.dropped_model_items += model.dropped_items;
            if model.failed_chunks > 0 {
                outcome.mark_incomplete(&file.path);
            }
        }
        let owned: Vec<parse::ParsedEntity> = entities.iter().map(|e| (*e).clone()).collect();
        let node = files::file_node(&file.path, &file.text, &source.name, parse::counts(&owned));
        let mut offered = Vec::with_capacity(entities.len() + 1);
        let node_type = extract::types::normalize_graph(node.entity_type);
        graph.add_entity(
            &node.id,
            &node.name,
            &node_type,
            Some(&node.citation),
            Some(&node.properties),
        );
        offered.push((node.id.clone(), node.name.clone(), node_type));
        outcome.entities_added += 1;
        for entity in &entities {
            let kind = extract::types::normalize_graph(&entity.entity_type);
            graph.add_entity(
                &entity.id,
                &entity.name,
                &kind,
                Some(&entity.citation),
                Some(&entity.properties),
            );
            offered.push((entity.id.clone(), entity.name.clone(), kind));
            outcome.entities_added += 1;
        }
        relations.extend(extraction.relations.iter().cloned());
        relations.extend(parse::file_edges(&node.id, &file.path, &owned));
        per_file.insert(file.path.clone(), offered);
        outcome.documents_processed += 1;
        if outcome.documents_processed.is_multiple_of(10) {
            context.thinking(format!(
                "[progress] 📄 Processed {} files | 📊 {} entities",
                outcome.documents_processed, outcome.entities_added
            ));
        }
    }
    Ok((relations, per_file))
}

/// `_run_graph_quality_pass`: remove self-loops, `related_to` edges into a
/// node with more than 50 of them, and `related_to` edges into a short or
/// generic code-named entity. Returns how many edges went.
pub fn quality_pass(graph: &mut Graph) -> usize {
    const HUB_THRESHOLD: usize = 50;
    const GENERIC: [&str; 31] = [
        "get", "set", "context", "page", "api", "data", "test", "name", "url", "login", "user",
        "response", "request", "result", "value", "config", "error", "status", "type", "id", "key",
        "list", "item", "index", "base", "default", "main", "run", "init", "setup", "start",
    ];
    let relation = |edge: &serde_json::Map<String, serde_json::Value>| {
        edge.get("relation_type")
            .or_else(|| edge.get("type"))
            .and_then(serde_json::Value::as_str)
            .unwrap_or_default()
            .to_lowercase()
    };
    let mut pruned = graph.retain_edges(|source, target, _| source != target);
    let mut related_in: HashMap<String, usize> = HashMap::new();
    for (_, target, edge) in graph.edges() {
        if relation(edge) == "related_to" {
            *related_in.entry(target.to_owned()).or_default() += 1;
        }
    }
    let hubs: std::collections::HashSet<String> = related_in
        .into_iter()
        .filter(|(_, count)| *count > HUB_THRESHOLD)
        .map(|(id, _)| id)
        .collect();
    pruned += graph
        .retain_edges(|_, target, edge| !(hubs.contains(target) && relation(edge) == "related_to"));
    let generic_targets: std::collections::HashSet<String> = graph
        .nodes()
        .filter(|(_, node)| {
            let kind = node
                .get("type")
                .and_then(serde_json::Value::as_str)
                .unwrap_or_default()
                .to_lowercase();
            let name = node
                .get("name")
                .and_then(serde_json::Value::as_str)
                .unwrap_or_default();
            let name = elitea_engine_core::pystr::strip(&name.to_lowercase()).to_owned();
            matches!(
                kind.as_str(),
                "function" | "variable" | "constant" | "import" | "class" | "method"
            ) && (GENERIC.contains(&name.as_str())
                || (elitea_engine_core::pystr::split_whitespace(&name).count() <= 1
                    && name.chars().count() <= 10))
        })
        .map(|(id, _)| id.to_owned())
        .collect();
    pruned += graph.retain_edges(|_, target, edge| {
        !(relation(edge) == "related_to" && generic_targets.contains(target))
    });
    pruned
}

/// The run's document steps over any [`ContentSource`], without a model:
/// update `graph` with the documents of `documents` that `source` selects,
/// given the versions of the last completed run, and return what changed.
///
/// In the Python pipeline's order: every selected document is listed and
/// compared first ([`prepare`]); the documents to read are parsed and each
/// adds its file node and its entities ([`assemble`]); and only when every
/// document is in the graph are the relations added — a relation names its
/// ends, which may be declared in a later document or an earlier run.
///
/// The parsers parse the bytes `documents` fetched, never the files again
/// ([`parse::parse_tree`]); `root` is where a tree source's keys are paths
/// under.
///
/// # Errors
///
/// The source cannot be listed, or a stop was requested.
pub async fn ingest_documents<S: ContentSource>(
    graph: &mut Graph,
    source: &SourceSelection,
    documents: &S,
    root: &Path,
    previous: &BTreeMap<String, String>,
    context: &Context,
) -> Result<Outcome, EngineError> {
    let (mut outcome, mut to_read) = prepare(graph, source, documents, previous, context).await?;
    let parsed = parse_files(source, root, &mut to_read, context)?;
    let (relations, _) = assemble(
        graph,
        source,
        &to_read,
        &parsed,
        &HashMap::new(),
        &mut outcome,
        context,
    )?;
    add_parser_relations(graph, &relations, source, &mut outcome, context);
    outcome.pruned_edges += quality_pass(graph);
    Ok(outcome)
}

/// [`ingest_documents`] over the checked-out tree `root` (a
/// [`GitSource`]), as a synchronous call (its own current-thread runtime)
/// for callers outside one.
///
/// # Errors
///
/// The tree cannot be listed, or a stop was requested.
pub fn ingest_tree(
    graph: &mut Graph,
    source: &SourceSelection,
    root: &Path,
    previous: &BTreeMap<String, String>,
    context: &Context,
) -> Result<Outcome, EngineError> {
    let runtime = tokio::runtime::Builder::new_current_thread()
        .build()
        .map_err(|error| EngineError::new(ErrorType::Runtime, error.to_string()))?;
    runtime.block_on(ingest_documents(
        graph,
        source,
        &GitSource::new(root),
        root,
        previous,
        context,
    ))
}

/// Add the parser relations of [`assemble`] once every document is in the
/// graph.
pub fn add_parser_relations(
    graph: &mut Graph,
    relations: &[parse::PendingRelation],
    source: &SourceSelection,
    outcome: &mut Outcome,
    context: &Context,
) {
    if !relations.is_empty() {
        context.thinking(format!(
            "[relations] 🔗 Adding {} parser-extracted relationships...",
            relations.len()
        ));
    }
    outcome.relations_added += parse::add_relations(graph, relations, &source.name, "parser");
}

#[cfg(test)]
mod tests {
    use super::*;
    use elitea_engine_core::stream::StopSignal;

    fn file(path: &str, text: &str) -> FileToRead {
        FileToRead {
            path: path.to_owned(),
            text: text.to_owned(),
            hash: "h".to_owned(),
            mime: "text/x-python".to_owned(),
            acl: Acl::Project,
            bytes: text.as_bytes().to_vec(),
        }
    }

    fn context() -> (Context, StopSignal) {
        let (sender, receiver) = tokio::sync::mpsc::unbounded_channel();
        std::mem::forget(receiver);
        let stop = StopSignal::default();
        (Context::new(sender, stop.clone()), stop)
    }

    /// The raw bytes live only as long as the parse: the model stage that
    /// follows holds the text alone, as before the parsers took bytes.
    #[test]
    fn the_bytes_are_dropped_once_parsed() {
        let (context, _) = context();
        let mut to_read = vec![
            file("a.py", "class A:\n    pass\n"),
            file("b.py", "def b():\n    return 1\n"),
        ];
        let parsed = parse_files(
            &SourceSelection::all("repo"),
            Path::new("/r"),
            &mut to_read,
            &context,
        )
        .unwrap_or_else(|error| panic!("{error:?}"));
        assert!(!parsed["a.py"].entities.is_empty(), "{parsed:?}");
        assert!(to_read.iter().all(|file| file.bytes.is_empty()));
        assert!(to_read.iter().all(|file| !file.text.is_empty()));
    }

    /// A stopped run parses nothing more and says so (the files not read
    /// yet are not parsed: `parse_tree` asks before each read); the bytes
    /// are dropped all the same.
    #[test]
    fn a_stopped_parse_returns_the_stop() {
        let (context, stop) = context();
        let mut to_read: Vec<FileToRead> = (0..50)
            .map(|n| file(&format!("m{n}.py"), "class A:\n    pass\n"))
            .collect();
        stop.request();
        let parsed = parse_files(
            &SourceSelection::all("repo"),
            Path::new("/r"),
            &mut to_read,
            &context,
        );
        assert!(parsed.is_err(), "a stopped parse is not a result");
        assert!(to_read.iter().all(|file| file.bytes.is_empty()));

        // Asked before each read: stopped after the second ask, the rest
        // fail unread.
        let asked = std::sync::atomic::AtomicUsize::new(0);
        let stop_after_two = || asked.fetch_add(1, std::sync::atomic::Ordering::SeqCst) >= 2;
        let bytes = b"class A:\n    pass\n".as_slice();
        let files: Vec<(String, &[u8])> = (0..20).map(|n| (format!("m{n}.py"), bytes)).collect();
        let refs: Vec<(&str, &[u8])> = files.iter().map(|(p, b)| (p.as_str(), *b)).collect();
        let results = parse::parse_tree(Path::new("/r"), &refs, &stop_after_two);
        // (The first ask is parse_tree's own, before the language.)
        let parsed = results.values().filter(|r| r.errors.is_empty()).count();
        assert_eq!(parsed, 1, "{results:?}");
        assert_eq!(results.len(), 20);
    }

    /// #3925: a file the model read only in part was recorded with the
    /// version read, so every later run kept it as unchanged and never
    /// read it again. It is recorded as incomplete (its ACL kept), and
    /// counted; a file read in full keeps its version.
    #[test]
    fn a_file_with_failed_model_chunks_is_not_recorded_as_read() {
        let (context, _) = context();
        let to_read = vec![file("docs/a.md", "a\n"), file("docs/b.md", "b\n")];
        let mut outcome = Outcome::default();
        for read in &to_read {
            outcome.hashes.insert(read.path.clone(), "v1".to_owned());
            outcome.documents.insert(
                read.path.clone(),
                DocumentState {
                    version: "v1".to_owned(),
                    mime: read.mime.clone(),
                    acl: Acl::Project,
                },
            );
        }
        let modelled: HashMap<String, extract::ModelExtraction> = [
            (
                "docs/a.md".to_owned(),
                extract::ModelExtraction {
                    entities: Vec::new(),
                    failed_chunks: 2,
                    unreadable_chunks: 0,
                    dropped_items: 0,
                },
            ),
            ("docs/b.md".to_owned(), extract::ModelExtraction::default()),
        ]
        .into_iter()
        .collect();
        assemble(
            &mut Graph::default(),
            &SourceSelection::all("repo"),
            &to_read,
            &BTreeMap::new(),
            &modelled,
            &mut outcome,
            &context,
        )
        .unwrap_or_else(|error| panic!("{error:?}"));
        assert_eq!(
            (outcome.failed_model_files, outcome.failed_model_chunks),
            (1, 2)
        );
        assert_eq!(outcome.documents["docs/a.md"].version, INCOMPLETE_VERSION);
        assert_eq!(outcome.hashes["docs/a.md"], INCOMPLETE_VERSION);
        assert_eq!(outcome.documents["docs/a.md"].acl, Acl::Project);
        assert_eq!(outcome.documents["docs/b.md"].version, "v1");
        assert_eq!(outcome.documents_processed, 2, "both are in the graph");
        // A later step failing on the same file counts it once.
        outcome.mark_incomplete("docs/a.md");
        outcome.mark_incomplete("docs/b.md");
        assert_eq!(outcome.failed_model_files, 2);
        assert_eq!(outcome.documents["docs/b.md"].version, INCOMPLETE_VERSION);
    }

    /// The parse is keyed by the relative path on every OS, whatever the
    /// root's separator: a key left absolute (`C:\…\src\m.py`) gave
    /// citations no chunk covers, and the graph signal found nothing (#1828).
    #[test]
    fn parse_keys_are_the_relative_paths() {
        let bytes = b"class A:\n    pass\n".as_slice();
        let files = [("src/m.py", bytes)];
        let never = || false;
        let dir = std::env::temp_dir();
        for root in [dir.as_path(), Path::new("/r"), Path::new("/r/")] {
            let results = parse::parse_tree(root, &files, &never);
            assert_eq!(
                results.keys().collect::<Vec<_>>(),
                ["src/m.py"],
                "{}",
                root.display()
            );
        }
    }
}
