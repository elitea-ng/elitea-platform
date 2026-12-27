//! The filters: the scope of every read, and the visibility rule.
//!
//! # The rule
//!
//! Every point carries `restricted_sources`, an array of the restricted
//! documents it derives from. A reader has a set of readable documents. The
//! rule is: **every restricted source of the point is readable**, that is,
//! no element of the array lies outside the reader's set.
//!
//! Qdrant has no "all elements" condition, but it has the two halves of one.
//! A condition on an array field holds when AT LEAST ONE element satisfies
//! it, and `match: { except: [...] }` ("match except", a logical NOR over
//! the given values) holds for an element that is none of the given values.
//! So `except: <readable set>` on the array holds exactly when some element
//! is unreadable, and the same condition under `must_not` holds exactly when
//! none is. An empty array has no element, the inner condition is false, and
//! the point is visible: a point that derives from no restricted document is
//! public.
//!
//! Two edges are handled here. An empty reader set: `except` of nothing is
//! "any element at all", so it is written as `is_empty` on the array
//! instead, which holds for an empty array. And a point written without the
//! array at all (or without a null-safe marker) would also pass the
//! `must_not`; every point therefore carries `vis`, the version of the
//! visibility fields, and every filter requires it, so a point that lacks
//! its sources is never returned.

use qdrant_client::qdrant::r#match::MatchValue;
use qdrant_client::qdrant::{Condition, Filter, RepeatedStrings};

use crate::layout::{VIS_VERSION, key};
use crate::model::{Kind, Scope};

/// Who reads: the restricted documents that reader may read.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Reader {
    readable: Vec<String>,
}

impl Reader {
    /// A reader of these documents (sorted, without repeats).
    #[must_use]
    pub fn new(readable: impl IntoIterator<Item = String>) -> Self {
        let mut readable: Vec<String> = readable.into_iter().collect();
        readable.sort();
        readable.dedup();
        Self { readable }
    }

    /// A reader who may read no restricted document.
    #[must_use]
    pub fn outsider() -> Self {
        Self::default()
    }

    /// The readable documents, sorted.
    #[must_use]
    pub fn readable(&self) -> &[String] {
        &self.readable
    }
}

/// The filter of a read: the scope, the kinds, the visibility rule, and the
/// `extra` conditions of the caller (for example the ids of a hop). Every
/// condition of the scope and of the rule is in the filter itself, so a read
/// cannot leave one out by leaving out a part.
#[must_use]
pub fn build(scope: &Scope, reader: &Reader, kinds: &[Kind], extra: Vec<Condition>) -> Filter {
    let mut must = vec![
        Condition::matches_keyword(key::PROJECT, scope.project.clone()),
        Condition::matches_keyword(key::NAMESPACE, scope.namespace.clone()),
        Condition::matches_keyword(key::GENERATION, scope.generation.clone()),
        kind_condition(kinds),
        Condition::matches_keyword(key::VIS, VIS_VERSION),
    ];
    let mut must_not = Vec::new();
    if reader.readable.is_empty() {
        must.push(Condition::is_empty(key::RESTRICTED));
    } else {
        must_not.push(Condition::matches(
            key::RESTRICTED,
            MatchValue::ExceptKeywords(RepeatedStrings {
                strings: reader.readable.clone(),
            }),
        ));
    }
    must.extend(extra);
    Filter {
        must,
        must_not,
        ..Filter::default()
    }
}

fn kind_condition(kinds: &[Kind]) -> Condition {
    match kinds {
        [one] => Condition::matches_keyword(key::KIND, one.as_str()),
        many => Condition::matches(
            key::KIND,
            MatchValue::Keywords(RepeatedStrings {
                strings: many.iter().map(|kind| kind.as_str().to_owned()).collect(),
            }),
        ),
    }
}

/// The condition "the point is one of these ids".
#[must_use]
pub fn ids(ids: &[String]) -> Condition {
    Condition::has_id(ids.iter().cloned())
}

/// The condition "an entity of the point is one of these ids" (a hop).
#[must_use]
pub fn touches(entity_ids: &[String]) -> Condition {
    Condition::matches(
        key::ENTITY_IDS,
        MatchValue::Keywords(RepeatedStrings {
            strings: entity_ids.to_vec(),
        }),
    )
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;

    use qdrant_client::qdrant::condition::ConditionOneOf;

    use super::*;

    fn scope() -> Scope {
        Scope {
            project: "p".to_owned(),
            namespace: "n".to_owned(),
            generation: "g".to_owned(),
        }
    }

    /// A model of the Qdrant semantics this crate relies on (documented at
    /// <https://qdrant.tech/documentation/concepts/filtering/>): a condition
    /// on an array holds when any element satisfies it; `except` holds for an
    /// element outside the list; `is_empty` holds for a missing, null or empty
    /// field; `must_not` holds when none of its conditions holds.
    fn holds(condition: &Condition, point_sources: &[&str], vis: bool) -> Option<bool> {
        match condition.condition_one_of.as_ref()? {
            ConditionOneOf::IsEmpty(_) => Some(point_sources.is_empty()),
            ConditionOneOf::Field(field) => {
                let value = field.r#match.as_ref()?.match_value.as_ref()?;
                match (field.key.as_str(), value) {
                    (key::RESTRICTED, MatchValue::ExceptKeywords(list)) => Some(
                        point_sources
                            .iter()
                            .any(|source| !list.strings.iter().any(|item| item == source)),
                    ),
                    (key::VIS, MatchValue::Keyword(version)) => Some(vis && version == VIS_VERSION),
                    // The scope and kind conditions hold for the points of the model.
                    _ => Some(true),
                }
            }
            _ => None,
        }
    }

    fn visible(filter: &Filter, point_sources: &[&str], vis: bool) -> bool {
        filter
            .must
            .iter()
            .all(|c| holds(c, point_sources, vis).unwrap_or(true))
            && filter
                .must_not
                .iter()
                .all(|c| !holds(c, point_sources, vis).unwrap_or(false))
    }

    #[test]
    fn a_point_is_visible_exactly_when_its_sources_are_a_subset_of_the_readable_set() {
        let docs = ["a", "b", "c"];
        for reader_mask in 0..8_u32 {
            let readable: BTreeSet<&str> = docs
                .iter()
                .enumerate()
                .filter(|(i, _)| ((reader_mask >> i) & 1) == 1)
                .map(|(_, d)| *d)
                .collect();
            let reader = Reader::new(readable.iter().map(|d| (*d).to_owned()));
            let filter = build(&scope(), &reader, &[Kind::Relation], Vec::new());
            for point_mask in 0..8_u32 {
                let sources: Vec<&str> = docs
                    .iter()
                    .enumerate()
                    .filter(|(i, _)| ((point_mask >> i) & 1) == 1)
                    .map(|(_, d)| *d)
                    .collect();
                let expected = sources.iter().all(|s| readable.contains(s));
                assert_eq!(
                    visible(&filter, &sources, true),
                    expected,
                    "reader {readable:?}, point {sources:?}"
                );
            }
        }
    }

    #[test]
    fn a_point_without_the_version_marker_is_never_visible() {
        let filter = build(
            &scope(),
            &Reader::new(["a".to_owned()]),
            &[Kind::Chunk],
            Vec::new(),
        );
        assert!(!visible(&filter, &[], false));
        let filter = build(&scope(), &Reader::outsider(), &[Kind::Chunk], Vec::new());
        assert!(!visible(&filter, &[], false));
    }

    #[test]
    fn an_empty_reader_set_is_written_as_is_empty_never_as_except_of_nothing() {
        let filter = build(&scope(), &Reader::outsider(), &[Kind::Chunk], Vec::new());
        assert_eq!(filter.must_not.len(), 0);
        assert!(
            filter
                .must
                .iter()
                .any(|c| matches!(c.condition_one_of, Some(ConditionOneOf::IsEmpty(_))))
        );
    }

    #[test]
    fn the_scope_is_in_every_filter() {
        let filter = build(
            &scope(),
            &Reader::outsider(),
            &[Kind::Entity, Kind::Relation],
            Vec::new(),
        );
        let keys: Vec<String> = filter
            .must
            .iter()
            .filter_map(|c| match &c.condition_one_of {
                Some(ConditionOneOf::Field(field)) => Some(field.key.clone()),
                _ => None,
            })
            .collect();
        for needed in [
            key::PROJECT,
            key::NAMESPACE,
            key::GENERATION,
            key::KIND,
            key::VIS,
        ] {
            assert!(keys.iter().any(|k| k == needed), "{needed} is missing");
        }
    }

    #[test]
    fn extra_conditions_are_added_not_substituted() {
        let extra = vec![touches(&["x".to_owned()])];
        let filter = build(&scope(), &Reader::outsider(), &[Kind::Relation], extra);
        assert_eq!(filter.must.len(), 7);
    }
}
