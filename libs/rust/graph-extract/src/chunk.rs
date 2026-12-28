//! Extraction of entities, relations and claims from one chunk of prose or a
//! ticket.
//!
//! One model call per chunk. The answer is one JSON object (the schema is
//! [`ANSWER_SCHEMA`](crate::prompts::ANSWER_SCHEMA)); it is repaired and
//! read as the model wrote it, and then tidied here: names and types are
//! normalised, a repeat inside the chunk is dropped, and a relation or claim
//! that names an entity the model forgot to list gets that entity (type
//! `other`), so no record points at nothing. Every record carries the chunk
//! and the document it was read from.

use crate::ask::{Model, Unanswered, ask_checked};
use crate::normalise::{self, OTHER, name_key};
use crate::prompts;
use crate::record::{Claim, Endpoint, Entity, Extraction, Origin, Relation};
use serde_json::{Map, Value};
use std::future::Future;

/// The most characters of a name, a relation type and a description kept.
const MAX_NAME: usize = 200;
const MAX_TYPE: usize = 64;
const MAX_TEXT: usize = 1000;
/// The most records of each kind read from one answer.
const MAX_ITEMS: usize = 100;
/// The weight of a relation the model gave none for, on its 1 to 10 scale.
const DEFAULT_WEIGHT: f64 = 5.0;

/// One chunk to read.
#[derive(Debug, Clone, Copy)]
pub struct Passage<'a> {
    /// The caller's id of the document the chunk belongs to.
    pub document: &'a str,
    /// The caller's id of the chunk, unique inside the document.
    pub chunk: &'a str,
    /// The document's title, for the model.
    pub title: &'a str,
    /// The chunk's text.
    pub text: &'a str,
}

/// Extract from one chunk. A chunk without text is not sent to the model.
///
/// `extra_types` are the index's own entity types, offered after the default
/// ones. `attempts` is how many times a failed call is tried
/// ([`ask_checked`]): an answer that is not JSON, or is JSON of the wrong
/// form ([`check_form`]), is a failed attempt.
///
/// # Errors
///
/// [`Unanswered`], as [`ask_checked`] gives it.
pub async fn extract<E, A, AF, C, P, PF>(
    model: &Model<A, C, P>,
    passage: &Passage<'_>,
    extra_types: &[String],
    attempts: u32,
) -> Result<Extraction, Unanswered<E>>
where
    A: Fn(String) -> AF,
    AF: Future<Output = Result<String, E>>,
    C: Fn(E) -> Unanswered<E>,
    P: Fn(u32) -> PF,
    PF: Future<Output = Result<(), E>>,
{
    if passage.text.trim().is_empty() {
        return Ok(Extraction::default());
    }
    let prompt = prompts::build(passage.title, passage.text, extra_types);
    let answer = ask_checked(model, &prompt, attempts, check_form).await?;
    let origin = Origin::new(passage.document, passage.chunk);
    Ok(read_answer(&answer, &origin, extra_types))
}

/// The lists an answer holds.
const LISTS: [&str; 3] = ["entities", "relations", "claims"];

/// Whether `object` is the content of an answer: it has at least one of the
/// [`LISTS`], and each it has is a list (or `null`, nothing).
fn is_content(object: &Map<String, Value>) -> bool {
    let mut present = LISTS.iter().filter_map(|key| object.get(*key)).peekable();
    present.peek().is_some() && present.all(|value| value.is_array() || value.is_null())
}

/// The form of an answer: an empty list (nothing found), or an object whose
/// lists are lists. The first object with any of the [`LISTS`] is the one
/// [`read_answer`] reads. An answer that wrapped its content in a copy of the
/// schema (`{"type": "object", "properties": {"entities": [...]}}`) is
/// unwrapped when it is the only object and holds none of the lists itself.
///
/// # Errors
///
/// The reason the form is wrong.
pub fn check_form(answer: Vec<Value>) -> Result<Vec<Value>, String> {
    if answer.is_empty() {
        return Ok(answer);
    }
    let first = answer
        .iter()
        .filter_map(Value::as_object)
        .find(|object| LISTS.iter().any(|key| object.contains_key(*key)));
    match first {
        Some(object) if is_content(object) => Ok(answer),
        Some(_) => Err("a list of the answer is not a list".to_owned()),
        None => match answer.as_slice() {
            [Value::Object(object)] if matches!(object.get("properties"), Some(Value::Object(inner)) if is_content(inner)) => {
                Ok(object.get("properties").cloned().into_iter().collect())
            }
            _ => Err("the answer has none of entities, relations and claims".to_owned()),
        },
    }
}

/// The records in a model's answer (as [`ask_checked`] lists it): the first
/// object that has `entities`, `relations` or `claims`. An answer without
/// one reads as nothing.
#[must_use]
pub fn read_answer(answer: &[Value], origin: &Origin, extra_types: &[String]) -> Extraction {
    let Some(object) = answer.iter().filter_map(Value::as_object).find(|object| {
        ["entities", "relations", "claims"]
            .iter()
            .any(|key| object.contains_key(*key))
    }) else {
        return Extraction::default();
    };
    let mut entities = read_entities(object, origin, extra_types);
    let relations = read_relations(object, origin, &mut entities);
    let claims = read_claims(object, origin, &mut entities);
    Extraction {
        entities,
        relations,
        claims,
    }
}

/// The objects of the answer's list `key`; anything else in it is skipped.
fn items<'a>(object: &'a Map<String, Value>, key: &str) -> Vec<&'a Map<String, Value>> {
    object
        .get(key)
        .and_then(Value::as_array)
        .map(|list| {
            list.iter()
                .filter_map(Value::as_object)
                .take(MAX_ITEMS)
                .collect()
        })
        .unwrap_or_default()
}

/// The trimmed text of a field, cut to `max` characters; empty when it is
/// missing or not text.
fn text(object: &Map<String, Value>, key: &str, max: usize) -> String {
    object
        .get(key)
        .and_then(Value::as_str)
        .map(|value| value.trim().chars().take(max).collect::<String>())
        .unwrap_or_default()
}

fn read_entities(
    object: &Map<String, Value>,
    origin: &Origin,
    extra_types: &[String],
) -> Vec<Entity> {
    let mut entities = Vec::new();
    for item in items(object, "entities") {
        let name = text(item, "name", MAX_NAME);
        if name_key(&name).is_empty() {
            continue;
        }
        let kind = normalise::kind(&text(item, "type", MAX_TYPE), extra_types);
        let description = text(item, "description", MAX_TEXT);
        add_entity(&mut entities, name, kind, description, origin);
    }
    entities
}

/// Add an entity, or lengthen the description of the one with the same name
/// and type that is there.
fn add_entity(
    entities: &mut Vec<Entity>,
    name: String,
    kind: String,
    description: String,
    origin: &Origin,
) {
    let key = name_key(&name);
    if let Some(known) = entities
        .iter_mut()
        .find(|known| known.kind == kind && name_key(&known.name) == key)
    {
        if description.chars().count() > known.description.chars().count() {
            known.description = description;
        }
        return;
    }
    entities.push(Entity {
        name,
        kind,
        description,
        origin: origin.clone(),
    });
}

/// The entity of the chunk a name stands for: the first one listed under
/// that name, else a new one of type `other`. `None` for an empty name.
fn endpoint(entities: &mut Vec<Entity>, name: &str, origin: &Origin) -> Option<Endpoint> {
    let key = name_key(name);
    if key.is_empty() {
        return None;
    }
    if let Some(known) = entities.iter().find(|known| name_key(&known.name) == key) {
        return Some(Endpoint {
            name: known.name.clone(),
            kind: known.kind.clone(),
        });
    }
    let name: String = name.trim().chars().take(MAX_NAME).collect();
    add_entity(
        entities,
        name.clone(),
        OTHER.to_owned(),
        String::new(),
        origin,
    );
    Some(Endpoint {
        name,
        kind: OTHER.to_owned(),
    })
}

/// The model's 1 to 10 strength as 0.1 to 1.0.
fn weight_of(item: &Map<String, Value>) -> f64 {
    item.get("weight")
        .and_then(Value::as_f64)
        .unwrap_or(DEFAULT_WEIGHT)
        .clamp(1.0, 10.0)
        / 10.0
}

fn read_relations(
    object: &Map<String, Value>,
    origin: &Origin,
    entities: &mut Vec<Entity>,
) -> Vec<Relation> {
    let mut relations: Vec<Relation> = Vec::new();
    for item in items(object, "relations") {
        let source = endpoint(entities, &text(item, "source", MAX_NAME), origin);
        let target = endpoint(entities, &text(item, "target", MAX_NAME), origin);
        let (Some(source), Some(target)) = (source, target) else {
            continue;
        };
        if source == target {
            continue;
        }
        let kind = normalise::relation_kind(&text(item, "type", MAX_TYPE));
        let description = text(item, "description", MAX_TEXT);
        let weight = weight_of(item);
        if let Some(known) = relations
            .iter_mut()
            .find(|known| known.source == source && known.target == target && known.kind == kind)
        {
            known.weight = known.weight.max(weight);
            if description.chars().count() > known.description.chars().count() {
                known.description = description;
            }
            continue;
        }
        relations.push(Relation {
            source,
            target,
            kind,
            description,
            weight,
            origin: origin.clone(),
        });
    }
    relations
}

fn read_claims(
    object: &Map<String, Value>,
    origin: &Origin,
    entities: &mut Vec<Entity>,
) -> Vec<Claim> {
    let mut claims: Vec<Claim> = Vec::new();
    for item in items(object, "claims") {
        let statement = text(item, "text", MAX_TEXT);
        let key = name_key(&statement);
        if key.is_empty() || claims.iter().any(|known| name_key(&known.text) == key) {
            continue;
        }
        let subject = endpoint(entities, &text(item, "subject", MAX_NAME), origin);
        claims.push(Claim {
            text: statement,
            subject,
            origin: origin.clone(),
        });
    }
    claims
}
