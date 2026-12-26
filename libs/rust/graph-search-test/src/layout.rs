//! The layout of the test collection: names, payload keys, indexes, and the
//! two guards (a test name, an explicit address).
//!
//! One collection holds one embedding space (one vector size) with three
//! kinds of point. The vectors are the product's: a named dense vector, and
//! a BM25 sparse vector that Qdrant computes from the text.

use crate::error::Error;

/// The prefix every collection of this tool starts with. The tool refuses any
/// other name, so it cannot touch a product collection (`emb_`, `inv_`).
pub const TEST_PREFIX: &str = "graphtest_";

/// The longest collection name.
const MAX_NAME: usize = 64;

/// The named dense vector.
pub const DENSE: &str = "dense";
/// The named sparse BM25 vector.
pub const BM25: &str = "bm25";
/// The BM25 model Qdrant runs (the product's).
pub const BM25_MODEL: &str = "qdrant/bm25";

/// Payload keys.
pub mod key {
    /// The tenant (indexed as one).
    pub const PROJECT: &str = "project";
    /// The index inside the project.
    pub const NAMESPACE: &str = "namespace";
    /// The generation.
    pub const GENERATION: &str = "generation";
    /// `entity`, `relation` or `chunk`.
    pub const KIND: &str = "kind";
    /// The version of the visibility fields; a point without it is never
    /// returned, so a point written without its sources reads as hidden.
    pub const VIS: &str = "vis";
    /// The restricted documents the point derives from (an array; empty when
    /// it derives from none).
    pub const RESTRICTED: &str = "restricted_sources";
    /// The text that was embedded and indexed.
    pub const TEXT: &str = "text";
    /// A chunk's document.
    pub const DOCUMENT: &str = "document";
    /// An entity's name.
    pub const NAME: &str = "name";
    /// An entity's type.
    pub const ENTITY_KIND: &str = "entity_kind";
    /// A relation's type.
    pub const RELATION_KIND: &str = "relation_kind";
    /// The point ids of the entities of a relation (an array of two).
    pub const ENTITY_IDS: &str = "entity_ids";
    /// The point id of a relation's source entity.
    pub const SOURCE_ID: &str = "source_id";
    /// The point id of a relation's target entity.
    pub const TARGET_ID: &str = "target_id";
    /// The name of a relation's source entity.
    pub const SOURCE_NAME: &str = "source_name";
    /// The name of a relation's target entity.
    pub const TARGET_NAME: &str = "target_name";
    /// The point ids of the chunks an entity or a relation refers to.
    pub const CHUNK_IDS: &str = "chunk_ids";
}

/// The value of [`key::VIS`] that this version writes and requires.
pub const VIS_VERSION: &str = "1";

/// The keyword indexes, the tenant key apart: every key a filter names.
pub const KEYWORD_INDEXES: [&str; 6] = [
    key::NAMESPACE,
    key::GENERATION,
    key::KIND,
    key::VIS,
    key::RESTRICTED,
    key::ENTITY_IDS,
];

/// The name of a test collection: it starts with [`TEST_PREFIX`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TestCollection(String);

impl TestCollection {
    /// A test collection of this name.
    ///
    /// # Errors
    /// [`Error::Refused`] when the name does not start with [`TEST_PREFIX`],
    /// has nothing after it, is longer than 64 bytes, or holds anything but
    /// lower-case letters, digits and `_`.
    pub fn new(name: &str) -> Result<Self, Error> {
        let Some(rest) = name.strip_prefix(TEST_PREFIX) else {
            return Err(Error::Refused(format!(
                "the collection name must start with {TEST_PREFIX}"
            )));
        };
        let allowed = |c: char| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '_';
        if rest.is_empty() || name.len() > MAX_NAME || !name.chars().all(allowed) {
            return Err(Error::Refused(format!(
                "the collection name is {TEST_PREFIX} and 1 to {} of a-z, 0-9 and _",
                MAX_NAME - TEST_PREFIX.len()
            )));
        }
        Ok(Self(name.to_owned()))
    }

    /// The name.
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

/// The address of a Qdrant, given by the caller. There is no default and the
/// tool reads no environment variable by itself: whoever runs it names the
/// server.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Address(String);

impl Address {
    /// The address `url`, for example `http://127.0.0.1:6334`.
    ///
    /// # Errors
    /// [`Error::Refused`] when it is empty, holds whitespace or a user name
    /// and password, or is not an `http://` or `https://` URL.
    pub fn explicit(url: &str) -> Result<Self, Error> {
        let url = url.trim();
        let rest = url
            .strip_prefix("http://")
            .or_else(|| url.strip_prefix("https://"))
            .unwrap_or("");
        if rest.is_empty() || rest.contains(char::is_whitespace) || rest.contains('@') {
            return Err(Error::Refused(
                "the Qdrant address must be given as http(s)://host:port, without credentials"
                    .to_owned(),
            ));
        }
        Ok(Self(url.to_owned()))
    }

    /// The URL.
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_a_test_name_is_accepted() {
        assert!(TestCollection::new("graphtest_small_1").is_ok());
        for name in [
            "emb_model_1024",
            "inv_model_1024",
            "graphtest_",
            "graphtest_UPPER",
            "graphtest_a-b",
            "Graphtest_a",
            "",
            "xgraphtest_a",
        ] {
            assert!(
                matches!(TestCollection::new(name), Err(Error::Refused(_))),
                "{name} must be refused"
            );
        }
    }

    #[test]
    fn a_long_name_is_refused() {
        let name = format!("{TEST_PREFIX}{}", "a".repeat(MAX_NAME));
        assert!(matches!(TestCollection::new(&name), Err(Error::Refused(_))));
    }

    #[test]
    fn an_address_must_be_a_plain_url() {
        assert_eq!(
            Address::explicit(" http://127.0.0.1:6334 ")
                .expect("address")
                .as_str(),
            "http://127.0.0.1:6334"
        );
        for url in [
            "",
            "   ",
            "127.0.0.1:6334",
            "http://",
            "http://user:pw@host:6334",
            "http://a b:6334",
            "ftp://host",
        ] {
            assert!(
                matches!(Address::explicit(url), Err(Error::Refused(_))),
                "{url:?} must be refused"
            );
        }
    }
}
