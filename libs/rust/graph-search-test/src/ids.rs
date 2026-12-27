//! Deterministic point ids: UUID v5 over the scope, the kind and the key.
//!
//! The generation is part of the name, so a new generation writes new points
//! beside the old ones and the switch is the generation the readers filter
//! on. The same record always has the same id: a load can be repeated.

use uuid::Uuid;

use crate::model::{Kind, Scope};

/// The namespace of every id of this layout. Fixed for good: changing it
/// changes every id.
const NAMESPACE: Uuid = Uuid::from_u128(0x6f1d_4a52_8b3c_5e07_9a41_c2d7_0b8e_13f6);

const SEPARATOR: char = '\u{1f}';

/// The id of the point of `kind` with the caller's `key`: an entity's id, a
/// chunk's id, or [`relation_key`].
#[must_use]
pub fn point_id(scope: &Scope, kind: Kind, key: &str) -> Uuid {
    let name = format!(
        "{}{SEPARATOR}{}{SEPARATOR}{}{SEPARATOR}{}{SEPARATOR}{key}",
        scope.project,
        scope.namespace,
        scope.generation,
        kind.as_str()
    );
    Uuid::new_v5(&NAMESPACE, name.as_bytes())
}

/// The key of a relation: its two entities and its type, so that the same
/// fact written twice is one point.
#[must_use]
pub fn relation_key(source: &str, kind: &str, target: &str) -> String {
    format!("{source}{SEPARATOR}{kind}{SEPARATOR}{target}")
}

/// The ids of several points of one kind, as the text payloads hold them.
#[must_use]
pub fn ids_text(scope: &Scope, kind: Kind, keys: &[String]) -> Vec<String> {
    keys.iter()
        .map(|key| point_id(scope, kind, key).to_string())
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn scope(generation: &str) -> Scope {
        Scope {
            project: "p".to_owned(),
            namespace: "n".to_owned(),
            generation: generation.to_owned(),
        }
    }

    #[test]
    fn the_same_record_has_the_same_id() {
        assert_eq!(
            point_id(&scope("g1"), Kind::Entity, "a"),
            point_id(&scope("g1"), Kind::Entity, "a")
        );
    }

    #[test]
    fn the_id_depends_on_scope_kind_and_key() {
        let base = point_id(&scope("g1"), Kind::Entity, "a");
        assert_ne!(base, point_id(&scope("g2"), Kind::Entity, "a"));
        assert_ne!(base, point_id(&scope("g1"), Kind::Chunk, "a"));
        assert_ne!(base, point_id(&scope("g1"), Kind::Entity, "b"));
        let mut other = scope("g1");
        other.project = "q".to_owned();
        assert_ne!(base, point_id(&other, Kind::Entity, "a"));
    }

    #[test]
    fn the_id_is_a_version_5_uuid() {
        let id = point_id(&scope("g1"), Kind::Relation, "x");
        assert_eq!(id.get_version_num(), 5);
    }

    #[test]
    fn a_relation_key_keeps_its_parts_apart() {
        assert_ne!(relation_key("ab", "c", "d"), relation_key("a", "bc", "d"));
    }
}
