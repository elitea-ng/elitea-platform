//! Records to Qdrant points.
//!
//! Every point has the named dense vector from the caller and, from its
//! text, the BM25 vector Qdrant computes. References are the deterministic
//! ids of [`crate::ids`], written as text: an entity holds its chunks, a
//! relation holds its two entities and its chunks, a chunk holds its
//! document.

use qdrant_client::Payload;
use qdrant_client::qdrant::{Document, NamedVectors, PointStruct, Vector};
use serde_json::{Map, Value, json};

use crate::error::Error;
use crate::ids::{ids_text, point_id, relation_key};
use crate::layout::{BM25, BM25_MODEL, DENSE, VIS_VERSION, key};
use crate::model::{ChunkIn, EntityIn, Graph, Kind, RelationIn, Scope};

/// Every point of a graph, chunks first, then entities, then relations.
///
/// # Errors
/// [`Error::Invalid`] when a record has no vector.
pub fn graph_points(scope: &Scope, graph: &Graph) -> Result<Vec<PointStruct>, Error> {
    let mut points =
        Vec::with_capacity(graph.chunks.len() + graph.entities.len() + graph.relations.len());
    for chunk in &graph.chunks {
        points.push(chunk_point(scope, chunk)?);
    }
    for entity in &graph.entities {
        points.push(entity_point(scope, entity)?);
    }
    for relation in &graph.relations {
        points.push(relation_point(scope, relation)?);
    }
    Ok(points)
}

fn common(scope: &Scope, kind: Kind, sources: &[String]) -> Map<String, Value> {
    let mut map = Map::new();
    map.insert(key::PROJECT.to_owned(), json!(scope.project));
    map.insert(key::NAMESPACE.to_owned(), json!(scope.namespace));
    map.insert(key::GENERATION.to_owned(), json!(scope.generation));
    map.insert(key::KIND.to_owned(), json!(kind.as_str()));
    map.insert(key::VIS.to_owned(), json!(VIS_VERSION));
    map.insert(key::RESTRICTED.to_owned(), json!(sources));
    map
}

fn point(
    id: String,
    vector: &[f32],
    text: &str,
    payload: Map<String, Value>,
) -> Result<PointStruct, Error> {
    if vector.is_empty() {
        return Err(Error::Invalid(format!("point {id} has no vector")));
    }
    let vectors = NamedVectors::default()
        .add_vector(DENSE, Vector::new_dense(vector.to_vec()))
        .add_vector(BM25, Document::new(text, BM25_MODEL));
    let payload = Payload::try_from(Value::Object(payload))
        .map_err(|error| Error::qdrant("payload", &error))?;
    Ok(PointStruct::new(id, vectors, payload))
}

/// The point of a chunk. Its one source is its document, when restricted.
///
/// # Errors
/// [`Error::Invalid`] when the chunk has no vector.
pub fn chunk_point(scope: &Scope, chunk: &ChunkIn) -> Result<PointStruct, Error> {
    let sources = if chunk.restricted {
        vec![chunk.document.clone()]
    } else {
        Vec::new()
    };
    let mut map = common(scope, Kind::Chunk, &sources);
    map.insert(key::DOCUMENT.to_owned(), json!(chunk.document));
    map.insert(key::TEXT.to_owned(), json!(chunk.text));
    point(
        point_id(scope, Kind::Chunk, &chunk.id).to_string(),
        &chunk.vector,
        &chunk.text,
        map,
    )
}

/// The point of an entity.
///
/// # Errors
/// [`Error::Invalid`] when the entity has no vector.
pub fn entity_point(scope: &Scope, entity: &EntityIn) -> Result<PointStruct, Error> {
    let text = format!("{} ({}) {}", entity.name, entity.kind, entity.description);
    let mut map = common(scope, Kind::Entity, &entity.restricted_sources);
    map.insert(key::NAME.to_owned(), json!(entity.name));
    map.insert(key::ENTITY_KIND.to_owned(), json!(entity.kind));
    map.insert(key::TEXT.to_owned(), json!(text));
    map.insert(
        key::CHUNK_IDS.to_owned(),
        json!(ids_text(scope, Kind::Chunk, &entity.chunk_ids)),
    );
    point(
        point_id(scope, Kind::Entity, &entity.id).to_string(),
        &entity.vector,
        &text,
        map,
    )
}

/// The point of a relation.
///
/// # Errors
/// [`Error::Invalid`] when the relation has no vector.
pub fn relation_point(scope: &Scope, relation: &RelationIn) -> Result<PointStruct, Error> {
    let source = point_id(scope, Kind::Entity, &relation.source).to_string();
    let target = point_id(scope, Kind::Entity, &relation.target).to_string();
    let mut map = common(scope, Kind::Relation, &relation.restricted_sources);
    map.insert(key::RELATION_KIND.to_owned(), json!(relation.kind));
    map.insert(key::TEXT.to_owned(), json!(relation.sentence));
    map.insert(key::SOURCE_ID.to_owned(), json!(source));
    map.insert(key::TARGET_ID.to_owned(), json!(target));
    map.insert(key::SOURCE_NAME.to_owned(), json!(relation.source_name));
    map.insert(key::TARGET_NAME.to_owned(), json!(relation.target_name));
    map.insert(key::ENTITY_IDS.to_owned(), json!([source, target]));
    map.insert(
        key::CHUNK_IDS.to_owned(),
        json!(ids_text(scope, Kind::Chunk, &relation.chunk_ids)),
    );
    let id = point_id(
        scope,
        Kind::Relation,
        &relation_key(&relation.source, &relation.kind, &relation.target),
    )
    .to_string();
    point(id, &relation.vector, &relation.sentence, map)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn scope() -> Scope {
        Scope {
            project: "p".to_owned(),
            namespace: "n".to_owned(),
            generation: "g1".to_owned(),
        }
    }

    fn payload_json(point: PointStruct) -> Value {
        Value::from(Payload::from(point.payload))
    }

    fn relation() -> RelationIn {
        RelationIn {
            source: "a".to_owned(),
            target: "b".to_owned(),
            source_name: "Alpha".to_owned(),
            target_name: "Beta".to_owned(),
            kind: "feeds".to_owned(),
            sentence: "Alpha feeds Beta".to_owned(),
            vector: vec![1.0, 0.0],
            chunk_ids: vec!["c1".to_owned()],
            restricted_sources: vec!["d9".to_owned()],
        }
    }

    #[test]
    fn a_relation_refers_to_its_entities_and_chunks_by_point_id() {
        let json = payload_json(relation_point(&scope(), &relation()).expect("point"));
        let a = point_id(&scope(), Kind::Entity, "a").to_string();
        let b = point_id(&scope(), Kind::Entity, "b").to_string();
        let c1 = point_id(&scope(), Kind::Chunk, "c1").to_string();
        assert_eq!(json[key::SOURCE_ID], json!(a));
        assert_eq!(json[key::ENTITY_IDS], json!([a, b]));
        assert_eq!(json[key::CHUNK_IDS], json!([c1]));
        assert_eq!(json[key::RESTRICTED], json!(["d9"]));
        assert_eq!(json[key::VIS], json!(VIS_VERSION));
        assert_eq!(json[key::GENERATION], json!("g1"));
    }

    #[test]
    fn the_same_record_gives_the_same_point_id() {
        let first = relation_point(&scope(), &relation()).expect("point");
        let second = relation_point(&scope(), &relation()).expect("point");
        assert_eq!(first.id, second.id);
    }

    #[test]
    fn a_public_chunk_has_an_empty_array_and_a_restricted_one_its_document() {
        let mut chunk = ChunkIn {
            id: "c".to_owned(),
            document: "d1".to_owned(),
            text: "text".to_owned(),
            vector: vec![1.0],
            restricted: false,
        };
        let json = payload_json(chunk_point(&scope(), &chunk).expect("point"));
        assert_eq!(json[key::RESTRICTED], json!([]));
        chunk.restricted = true;
        let json = payload_json(chunk_point(&scope(), &chunk).expect("point"));
        assert_eq!(json[key::RESTRICTED], json!(["d1"]));
        assert_eq!(json[key::DOCUMENT], json!("d1"));
    }

    #[test]
    fn a_record_without_a_vector_is_refused() {
        let mut relation = relation();
        relation.vector.clear();
        assert!(matches!(
            relation_point(&scope(), &relation),
            Err(Error::Invalid(_))
        ));
    }
}
