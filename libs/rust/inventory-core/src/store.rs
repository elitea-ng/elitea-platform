//! A graph store, without the store: the [`GraphStore`] contract the
//! Inventory engine's PostgreSQL store and the desktop's local index both
//! implement, and the data either keeps beside the graph.
//!
//! The trait's methods return futures (`impl Future + Send`, as
//! `ContentSource` does), so it needs no `dyn` and no `async-trait`: a
//! caller is generic over the store.
//!
//! The `test-support` feature adds `store_conformance`, the suite every
//! implementation runs against itself, so two stores cannot drift apart
//! unnoticed (ADR-0029, "two retrieval stores must answer the same
//! retrieval goldens").

use crate::graph::Graph;
use elitea_content_source::Acl;
use elitea_object_ids::{ProjectId, ToolkitId};
use serde_json::{Map, Value};
use std::collections::BTreeMap;
use std::future::Future;
use uuid::Uuid;

/// Which graph: the platform project and the Inventory toolkit
/// (`application_id`), as the sub-application host sends them.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct GraphKey {
    pub project_id: ProjectId,
    /// The Inventory toolkit's id.
    pub application_id: ToolkitId,
}

/// A graph address that is not a pair of GUIDs; the message says which.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct InvalidKey(pub String);

impl std::fmt::Display for InvalidKey {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.0)
    }
}

impl std::error::Error for InvalidKey {}

impl GraphKey {
    /// The one graph of a store that holds a single graph (the desktop's
    /// index of one workspace folder).
    ///
    /// The ids are fixed GUIDs of this crate: they name no object of a
    /// platform, they only fill the key columns of the store.
    pub const LOCAL: Self = Self {
        project_id: ProjectId::from_uuid(Uuid::from_u128(1)),
        application_id: ToolkitId::from_uuid(Uuid::from_u128(1)),
    };

    /// A key from the project and the toolkit.
    ///
    /// # Errors
    ///
    /// [`InvalidKey`] for the nil GUID, which names no object.
    pub fn new(project_id: ProjectId, application_id: ToolkitId) -> Result<Self, InvalidKey> {
        if !project_id.is_valid() || !application_id.is_valid() {
            return Err(InvalidKey(
                "a graph is addressed by a project id and a toolkit id, and neither may be the nil GUID"
                    .to_owned(),
            ));
        }
        Ok(Self {
            project_id,
            application_id,
        })
    }

    /// The key of a call's `project_id` and `application_id` arguments:
    /// strings in the canonical GUID form (the host forwards what the
    /// request carried). A number or any other text names no graph.
    ///
    /// # Errors
    ///
    /// [`InvalidKey`] naming the missing or malformed argument.
    pub fn from_arguments(arguments: &Map<String, Value>) -> Result<Self, InvalidKey> {
        let text = |name: &str| -> Result<&str, InvalidKey> {
            match arguments.get(name) {
                Some(Value::String(text)) => Ok(text.as_str()),
                _ => Err(InvalidKey(format!(
                    "the call carries no GUID {name}, so it names no graph"
                ))),
            }
        };
        let malformed = |name: &str| {
            InvalidKey(format!(
                "the call's {name} is not a canonical GUID, so it names no graph"
            ))
        };
        let project_id = text("project_id")?
            .parse::<ProjectId>()
            .map_err(|_| malformed("project_id"))?;
        let application_id = text("application_id")?
            .parse::<ToolkitId>()
            .map_err(|_| malformed("application_id"))?;
        Self::new(project_id, application_id)
    }
}

/// What one source's status row says.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SourceStatus {
    /// The status key: the source toolkit's id, as text.
    pub toolkit_id: String,
    pub toolkit_name: String,
    pub toolkit_type: String,
    pub branch: Option<String>,
}

/// The counts a finished run records.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct RunCounts {
    pub entities: i64,
    pub relations: i64,
    pub documents: i64,
}

/// What the store keeps of one document of a source (ADR-0028): its
/// version, media type and readers.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DocumentState {
    pub version: String,
    pub mime: String,
    pub acl: Acl,
}

/// What a completed run commits.
#[derive(Debug, Clone)]
pub struct Completion<'a> {
    pub toolkit_id: &'a str,
    pub source_name: &'a str,
    /// Every document the source now has.
    pub documents: &'a BTreeMap<String, DocumentState>,
    pub counts: RunCounts,
    pub commit_sha: Option<&'a str>,
}

/// A stored graph for reading ([`GraphStore::load_view`]).
#[derive(Debug, Clone)]
pub struct GraphRead {
    /// The graph, no node carrying an `embedding`.
    pub graph: Graph,
    pub revision: i64,
    /// Which incarnation of the graph this is ([`GraphStamp`]).
    pub incarnation: String,
    /// The entities that have a non-empty vector, in node order.
    pub embedded: Vec<String>,
}

/// What identifies one state of a stored graph: which incarnation of it
/// (a graph deleted and created again is a new one) and which revision
/// within that incarnation. A revision alone is not enough: a re-created
/// graph starts again at revision 1, so a reader that cached the deleted
/// graph's revision 1 would serve it for the new graph. Equal stamps mean
/// an unchanged graph, on this replica or another.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GraphStamp {
    /// Opaque; empty for a store whose revisions never repeat (the local
    /// index numbers every write from one counter).
    pub incarnation: String,
    pub revision: i64,
}

/// A similarity ranking: `(entity id, cosine similarity)` best first, or
/// numpy's message when an entity's vector has another width than the
/// query's (Python's `semantic_search` raised it, the wrapper printed it).
pub type Ranking = std::result::Result<Vec<(String, f64)>, String>;

/// Where graphs are kept, by [`GraphKey`], with the ingestion state of
/// their sources.
///
/// Every method is one atomic step; [`GraphStore::complete`] is the one
/// that commits a run, and commits all of it or nothing.
pub trait GraphStore: Send + Sync {
    /// A storage failure.
    type Error: std::error::Error + Send + Sync + 'static;
    /// The right to ingest into one graph, held until dropped.
    type Lease: Send;

    /// Take the ingestion lease of `key`, or `None` while another holder
    /// has it: two runs on one graph would each replace it with their own
    /// copy, the later erasing the earlier.
    fn lease(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Option<Self::Lease>, Self::Error>> + Send;

    /// The stored graph and its revision, or `None` when there is none.
    /// Nodes and edges come back in the order they were stored.
    fn load(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Option<(Graph, i64)>, Self::Error>> + Send;

    /// The stored graph as a reader needs it ([`GraphRead`]): the graph
    /// [`GraphStore::load`] returns without the entity vectors (the bulk of
    /// its bytes), and the ids of the entities that have one. A reader
    /// that only asks whether and how many entities are embedded
    /// ([`GraphStore::rank`] does the comparing) never holds a vector.
    fn load_view(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Option<GraphRead>, Self::Error>> + Send;

    /// The stored graph's revision, or `None` when there is no graph: a
    /// cheap check of whether a cached copy is still current.
    fn revision(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Option<i64>, Self::Error>> + Send;

    /// The stored graph's [`GraphStamp`], or `None` when there is no graph:
    /// what a cache compares to know that its copy is still the graph. The
    /// default is the revision with no incarnation, right for a store whose
    /// revisions never repeat.
    fn stamp(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Option<GraphStamp>, Self::Error>> + Send {
        async move {
            Ok(self.revision(key).await?.map(|revision| GraphStamp {
                incarnation: String::new(),
                revision,
            }))
        }
    }

    /// The version of every document the source's last completed run read,
    /// by key.
    fn document_versions(
        &self,
        key: GraphKey,
        source_name: &str,
    ) -> impl Future<Output = Result<BTreeMap<String, String>, Self::Error>> + Send;

    /// Every restricted document of the graph: `(source name, key, acl)`.
    fn restricted_documents(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Vec<(String, String, Acl)>, Self::Error>> + Send;

    /// The source is `in_progress` from now; its previous counts stay until
    /// the run finishes.
    fn start(
        &self,
        key: GraphKey,
        status: &SourceStatus,
    ) -> impl Future<Output = Result<(), Self::Error>> + Send;

    /// The run ended in `error`, saying why.
    fn fail(
        &self,
        key: GraphKey,
        toolkit_id: &str,
        error: &str,
    ) -> impl Future<Output = Result<(), Self::Error>> + Send;

    /// Commit a completed run in ONE transaction: the graph, the source's
    /// document versions, and its `completed` status. A failure leaves the
    /// previous graph, versions and status in place. Returns the graph's
    /// new revision.
    fn complete(
        &self,
        key: GraphKey,
        graph: &Graph,
        completion: &Completion<'_>,
    ) -> impl Future<Output = Result<i64, Self::Error>> + Send;

    /// [`GraphStore::complete`], with `warning` on the `completed` status
    /// (its `error_message`) in the same transaction: the run completed,
    /// but not everything was read (#3925). A store that keeps no warning
    /// commits as `complete` does.
    fn complete_with_warning(
        &self,
        key: GraphKey,
        graph: &Graph,
        completion: &Completion<'_>,
        warning: &str,
    ) -> impl Future<Output = Result<i64, Self::Error>> + Send {
        let _ = warning;
        self.complete(key, graph, completion)
    }

    /// The `sources_status.json` document of the graph:
    /// `{sources: {toolkit_id: {...}}, last_modified}`.
    fn status_document(
        &self,
        key: GraphKey,
    ) -> impl Future<Output = Result<Value, Self::Error>> + Send;

    /// The graph's entities whose vector is at least `min_score` similar to
    /// `vector`, best first, ties by entity id. A zero query vector ranks
    /// nothing; a vector of another width than the graph's is numpy's
    /// message.
    fn rank(
        &self,
        key: GraphKey,
        vector: &[f64],
        min_score: f64,
    ) -> impl Future<Output = Result<Ranking, Self::Error>> + Send;

    /// Delete the graph and its sources' state; `true` when there was a
    /// graph.
    ///
    /// This is the bare delete, atomic on its own. A caller that must not
    /// race an ingestion takes the [`GraphStore::lease`] first.
    fn delete(&self, key: GraphKey) -> impl Future<Output = Result<bool, Self::Error>> + Send;

    /// Replace the graph with `graph` in one transaction (its revision
    /// moves), leaving the sources' status and document versions alone: the
    /// write of an administrative edit such as type normalisation. Returns
    /// the new revision. The caller holds the [`GraphStore::lease`].
    fn save(
        &self,
        key: GraphKey,
        graph: &Graph,
    ) -> impl Future<Output = Result<i64, Self::Error>> + Send;

    /// Commit a source's removal in ONE transaction: `graph` (already
    /// without the source), and the source's status row and document
    /// versions gone. Returns the new revision. The caller holds the
    /// [`GraphStore::lease`].
    fn remove_source(
        &self,
        key: GraphKey,
        graph: &Graph,
        toolkit_id: &str,
        source_name: &str,
    ) -> impl Future<Output = Result<i64, Self::Error>> + Send;

    /// Store an imported graph in one transaction: refused
    /// ([`Imported::HasIngestionState`]) while the graph has native
    /// ingestion state, unless `replace_state`, which deletes that state
    /// with the old graph. The caller holds the [`GraphStore::lease`].
    fn import(
        &self,
        key: GraphKey,
        graph: &Graph,
        replace_state: bool,
    ) -> impl Future<Output = Result<Imported, Self::Error>> + Send;
}

/// What [`GraphStore::import`] did.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Imported {
    /// The graph was saved at this revision.
    Saved { revision: i64 },
    /// Nothing was written: native ingestion state exists for the graph
    /// (source status rows, document versions) and replacing it was not
    /// asked for.
    HasIngestionState { sources: i64, documents: i64 },
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn keys_are_canonical_guids_from_strings() {
        let key = |arguments: Value| {
            GraphKey::from_arguments(arguments.as_object().unwrap_or(&Map::new()))
        };
        let project = "0b6a3c9e-7f1d-4c52-9a8e-2d4f6b1c3e57";
        let toolkit = "5e0f2c14-9d3a-4b68-8c71-a3b4d5e6f708";
        let ok = key(json!({"project_id": project, "application_id": toolkit})).ok();
        assert_eq!(
            ok.map(|key| (key.project_id.to_string(), key.application_id.to_string())),
            Some((project.to_owned(), toolkit.to_owned()))
        );
        for refused in [
            json!({"project_id": project}),
            json!({"project_id": "x", "application_id": toolkit}),
            json!({"project_id": 3, "application_id": toolkit}),
            json!({"project_id": "3", "application_id": toolkit}),
            json!({"project_id": project.to_uppercase(), "application_id": toolkit}),
            json!({"project_id": format!(" {project}"), "application_id": toolkit}),
            json!({"project_id": "00000000-0000-0000-0000-000000000000", "application_id": toolkit}),
            json!({"project_id": project, "application_id": null}),
        ] {
            assert!(key(refused.clone()).is_err(), "{refused}");
        }
        assert_eq!(
            GraphKey::new(GraphKey::LOCAL.project_id, GraphKey::LOCAL.application_id).ok(),
            Some(GraphKey::LOCAL)
        );
        assert!(GraphKey::new(ProjectId::default(), GraphKey::LOCAL.application_id).is_err());
    }
}
