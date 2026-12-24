//! The Qdrant layout of ADR-0031 decision 2: collection names, payload keys,
//! sources, namespaces and point ids.

use elitea_object_ids::ProjectId;
use tonic::Status;
use uuid::Uuid;

use crate::pb;

/// The prefix of the shared collections (toolkit indexes, `DeepWiki`,
/// memory): `emb_<slug>_<dimension>`.
pub const SHARED_PREFIX: &str = "emb_";
/// The prefix of the Inventory collections: `inv_<slug>_<dimension>`.
pub const INVENTORY_PREFIX: &str = "inv_";
/// The named dense vector of every point.
pub const DENSE_VECTOR: &str = "dense";
/// The named sparse vector that Qdrant fills with BM25 term weights.
pub const BM25_VECTOR: &str = "bm25";
/// The server-side BM25 model (Qdrant's built-in inference).
pub const BM25_MODEL: &str = "qdrant/bm25";
/// The largest dimension Qdrant accepts.
pub const MAX_DIMENSION: u32 = 65_536;

/// Payload keys.
pub mod key {
    pub const PROJECT_ID: &str = "project_id";
    pub const SOURCE: &str = "source";
    pub const NAMESPACE_ID: &str = "namespace_id";
    pub const GENERATION: &str = "generation";
    pub const DOCUMENT_KEY: &str = "document_key";
    pub const DOCUMENT_VERSION: &str = "document_version";
    pub const PARENT_ID: &str = "parent_id";
    pub const CHUNK_ID: &str = "chunk_id";
    pub const CHUNK_TYPE: &str = "chunk_type";
    pub const ACL: &str = "acl";
    pub const TEXT: &str = "text";
    pub const METADATA: &str = "metadata";
    /// Who owns a memory point: `user:<id>` or `project`. Stamped by the
    /// service from the token; no request can set, filter on or read it.
    pub const OWNER: &str = "owner";
    /// The memory toolkit a memory point belongs to. Named by the worker
    /// (the token binds a run, not a toolkit); stamped on every point and
    /// narrowed by on every memory operation; never a caller's filter key.
    pub const TOOLKIT_ID: &str = "toolkit_id";
    /// The GUID of the point's project (ADR-0068). Stamped by the service
    /// from what elitea-main answers for the verified project, or by the
    /// GUID job; no request can set, filter on or read it. A tenant index, as
    /// `project_id` is: the switch to GUIDs filters on it alone.
    pub const PROJECT_GUID: &str = "project_guid";
    /// The GUID of the toolkit that owns a `toolkit_index`, `inventory` or
    /// `memory` point. Same rules as `project_guid`.
    pub const TOOLKIT_GUID: &str = "toolkit_guid";
    /// The GUID of the agent that owns an `agent_memory` point. Same rules as
    /// `project_guid`.
    pub const AGENT_GUID: &str = "agent_guid";
}

/// The tenant key: the project's number. `project_guid` is a plain keyword
/// index for now: Qdrant's documentation does not say what two tenant indexes
/// on one collection do to the order of storage (its source keeps a set of
/// them for defragmentation, without saying which one wins). The switch to
/// GUIDs (#4474) drops the number's index first and may make this one the
/// tenant index.
pub const TENANT_KEYS: [&str; 1] = [key::PROJECT_ID];

/// The payload key of the GUID of the object that owns the points of a source,
/// or `None` for a source whose points belong to the project alone (`DeepWiki`:
/// a wiki is no object that moves to a GUID).
#[must_use]
pub const fn owner_guid_key(source: pb::Source) -> Option<&'static str> {
    match source {
        pb::Source::ToolkitIndex | pb::Source::Inventory | pb::Source::Memory => {
            Some(key::TOOLKIT_GUID)
        }
        pb::Source::AgentMemory => Some(key::AGENT_GUID),
        pb::Source::Deepwiki | pb::Source::Unspecified => None,
    }
}

/// The keyword-indexed payload keys, the tenant keys ([`TENANT_KEYS`])
/// excluded.
pub const KEYWORD_INDEXES: [&str; 13] = [
    key::PROJECT_GUID,
    key::SOURCE,
    key::NAMESPACE_ID,
    key::GENERATION,
    key::DOCUMENT_KEY,
    key::DOCUMENT_VERSION,
    key::PARENT_ID,
    key::CHUNK_TYPE,
    key::ACL,
    key::OWNER,
    key::TOOLKIT_ID,
    key::TOOLKIT_GUID,
    key::AGENT_GUID,
];

/// The storage format of a collection's dense vectors.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum DenseDatatype {
    /// Half precision: half the memory, scores within ~1e-3 of float32.
    Float16,
    /// Full precision: the caller's vector as sent (normalised for cosine).
    Float32,
}

/// How the collections of one [`Family`] are made and searched.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct CollectionLayout {
    /// The collection name prefix; the name is `<prefix><slug>_<dimension>`.
    pub prefix: &'static str,
    /// The dense vectors' storage format.
    pub datatype: DenseDatatype,
    /// Whether the dense vectors have an int8 scalar-quantized copy in RAM
    /// (searched first, rescored against the originals).
    pub quantized: bool,
    /// Whether points carry the BM25 sparse vector `bm25`, so the family
    /// serves `HybridSearch`.
    pub bm25: bool,
    /// Whether a dense search is an exact scan of the scope (Qdrant
    /// `exact: true`) rather than an HNSW walk.
    pub exact_search: bool,
}

/// A family of collections: the sources that share one storage format.
///
/// Every operation resolves its collections from `(family, space)`, never
/// from the space alone, so a point of one family can never be written to,
/// read from, counted in or deleted from a collection of the other: the two
/// families have disjoint name prefixes.
///
/// | family      | sources                          | name                         | dense    | int8 | BM25 | search |
/// |-------------|----------------------------------|------------------------------|----------|------|------|--------|
/// | `Shared`    | toolkit index, `DeepWiki`, memory, agent memory | `emb_<slug>_<dimension>` | float16  | yes  | yes  | HNSW   |
/// | `Inventory` | inventory                        | `inv_<slug>_<dimension>`     | float32  | no   | no   | exact  |
///
/// Inventory is apart because its conformance suite pins cosine scores to
/// 1e-6: float16 storage and int8 quantization each move a score by more
/// than that, and an HNSW walk can miss a neighbour the exact ranking has.
/// Its graphs are small (hundreds to low thousands of entities per tenant),
/// so an exact scan of the tenant's points costs little, and the ranking is
/// then exactly the cosine ranking. It has no BM25 vector: it never asks for
/// hybrid search, which is refused for it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Family {
    /// Toolkit indexes, `DeepWiki`, memory and agent memory (ADR-0031
    /// decision 2).
    Shared,
    /// Inventory (ADR-0031 decision 7).
    Inventory,
}

impl Family {
    /// Every family.
    pub const ALL: [Self; 2] = [Self::Shared, Self::Inventory];

    /// How this family's collections are made and searched.
    #[must_use]
    pub const fn layout(self) -> CollectionLayout {
        match self {
            Self::Shared => CollectionLayout {
                prefix: SHARED_PREFIX,
                datatype: DenseDatatype::Float16,
                quantized: true,
                bm25: true,
                exact_search: false,
            },
            Self::Inventory => CollectionLayout {
                prefix: INVENTORY_PREFIX,
                datatype: DenseDatatype::Float32,
                quantized: false,
                bm25: false,
                exact_search: true,
            },
        }
    }

    /// The family of a source; `None` for an unset source.
    #[must_use]
    pub const fn of(source: pb::Source) -> Option<Self> {
        match source {
            pb::Source::ToolkitIndex
            | pb::Source::Deepwiki
            | pb::Source::Memory
            | pb::Source::AgentMemory => Some(Self::Shared),
            pb::Source::Inventory => Some(Self::Inventory),
            pb::Source::Unspecified => None,
        }
    }

    /// The family of a source as the protocol sends it.
    ///
    /// # Errors
    /// `INVALID_ARGUMENT` for an unset or unknown source.
    pub fn of_raw(source: i32) -> Result<Self, Status> {
        pb::Source::try_from(source)
            .ok()
            .and_then(Self::of)
            .ok_or_else(|| Status::invalid_argument("source is required"))
    }

    /// The family a collection name belongs to, by its prefix.
    #[must_use]
    pub fn of_collection(name: &str) -> Option<Self> {
        Self::ALL
            .into_iter()
            .find(|family| name.starts_with(family.layout().prefix))
    }
}

/// One embedding space: a model slug and a dimension.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Space {
    slug: String,
    dimension: u32,
}

impl Space {
    /// Validates a requested space.
    ///
    /// # Errors
    /// `INVALID_ARGUMENT` for a missing space, a bad slug or a bad dimension.
    pub fn from_proto(space: Option<&pb::EmbeddingSpace>) -> Result<Self, Status> {
        let space = space.ok_or_else(|| Status::invalid_argument("space is required"))?;
        Self::new(&space.model_slug, space.dimension)
    }

    /// Validates a space.
    ///
    /// # Errors
    /// `INVALID_ARGUMENT` for a bad slug or dimension.
    pub fn new(slug: &str, dimension: u32) -> Result<Self, Status> {
        if !valid_slug(slug) {
            return Err(Status::invalid_argument(
                "space.model_slug must match ^[a-z0-9][a-z0-9-]{0,62}$",
            ));
        }
        if dimension == 0 || dimension > MAX_DIMENSION {
            return Err(Status::invalid_argument(
                "space.dimension must be 1 to 65536",
            ));
        }
        Ok(Self {
            slug: slug.to_owned(),
            dimension,
        })
    }

    /// The name of this space's collection in `family`:
    /// `<prefix><slug>_<dimension>` (see [`Family`]).
    #[must_use]
    pub fn collection(&self, family: Family) -> String {
        format!("{}{}_{}", family.layout().prefix, self.slug, self.dimension)
    }

    /// The model slug.
    #[must_use]
    pub fn slug(&self) -> &str {
        &self.slug
    }

    /// The dimension.
    #[must_use]
    pub fn dimension(&self) -> u32 {
        self.dimension
    }

    /// Parses a collection name back into its family and space. A name this
    /// service did not make gives `None`.
    #[must_use]
    pub fn from_collection(name: &str) -> Option<(Family, Self)> {
        let family = Family::of_collection(name)?;
        let rest = name.strip_prefix(family.layout().prefix)?;
        let (slug, dimension) = rest.rsplit_once('_')?;
        let parsed = dimension.parse::<u32>().ok()?;
        if parsed.to_string() != dimension {
            return None;
        }
        Self::new(slug, parsed).ok().map(|space| (family, space))
    }

    /// The protocol form.
    #[must_use]
    pub fn to_proto(&self) -> pb::EmbeddingSpace {
        pb::EmbeddingSpace {
            model_slug: self.slug.clone(),
            dimension: self.dimension,
        }
    }
}

fn valid_slug(slug: &str) -> bool {
    let bytes = slug.as_bytes();
    !bytes.is_empty()
        && bytes.len() <= 63
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && bytes
            .iter()
            .all(|byte| byte.is_ascii_lowercase() || byte.is_ascii_digit() || *byte == b'-')
}

/// The payload value of a source.
///
/// # Errors
/// `INVALID_ARGUMENT` for an unset or unknown source.
pub fn source_keyword(source: i32) -> Result<&'static str, Status> {
    match pb::Source::try_from(source) {
        Ok(pb::Source::ToolkitIndex) => Ok("toolkit_index"),
        Ok(pb::Source::Deepwiki) => Ok("deepwiki"),
        Ok(pb::Source::Inventory) => Ok("inventory"),
        Ok(pb::Source::Memory) => Ok("memory"),
        Ok(pb::Source::AgentMemory) => Ok("agent_memory"),
        Ok(pb::Source::Unspecified) | Err(_) => Err(Status::invalid_argument("source is required")),
    }
}

/// The source of a payload value; an unknown value gives `Unspecified`.
#[must_use]
pub fn source_from_keyword(keyword: &str) -> pb::Source {
    match keyword {
        "toolkit_index" => pb::Source::ToolkitIndex,
        "deepwiki" => pb::Source::Deepwiki,
        "inventory" => pb::Source::Inventory,
        "memory" => pb::Source::Memory,
        "agent_memory" => pb::Source::AgentMemory,
        _ => pb::Source::Unspecified,
    }
}

/// Validates a namespace id: a UUID in canonical, lower-case text form.
///
/// # Errors
/// `INVALID_ARGUMENT` for anything else.
pub fn namespace_uuid(namespace_id: &str) -> Result<Uuid, Status> {
    Uuid::parse_str(namespace_id)
        .ok()
        .filter(|uuid| uuid.hyphenated().to_string() == namespace_id)
        .ok_or_else(|| Status::invalid_argument("namespace_id must be a canonical lower-case UUID"))
}

/// Validates a GUID given by the administrator caller: a UUID in canonical,
/// lower-case text form.
///
/// # Errors
/// `INVALID_ARGUMENT` for anything else.
pub fn guid(value: &str, name: &str) -> Result<String, Status> {
    Uuid::parse_str(value)
        .ok()
        .filter(|uuid| uuid.hyphenated().to_string() == value && !uuid.is_nil())
        .map(|_| value.to_owned())
        .ok_or_else(|| {
            Status::invalid_argument(format!("{name} must be a canonical lower-case UUID"))
        })
}

/// Validates a generation. Empty means "no generation".
///
/// # Errors
/// `INVALID_ARGUMENT` for more than 128 bytes or a byte outside
/// `[A-Za-z0-9._:-]`.
pub fn generation(value: &str) -> Result<Option<&str>, Status> {
    if value.is_empty() {
        return Ok(None);
    }
    if value.len() > 128
        || !value
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'_' | b':' | b'-'))
    {
        return Err(Status::invalid_argument(
            "generation must be 1 to 128 bytes of [A-Za-z0-9._:-]",
        ));
    }
    Ok(Some(value))
}

/// The point id: `UUIDv5` under the namespace UUID of (project, source,
/// generation, document key, chunk id, chunk type), every part
/// length-prefixed (`<byte length>:<bytes>`), so no choice of parts can
/// collide with another whatever bytes they hold.
///
/// The chunk type is part of the identity for every chunk, with no list of
/// "sibling" types: one passage can be stored as several chunks of one
/// `chunk_id` (the proposal chunker's `document`, `title`, `summary` and
/// `propositions`), and a point's identity must tell them apart.
///
/// The project is part of the name although ADR-0031 lists only
/// (`namespace_id`, `generation`, `document_key`, `chunk_id`): a namespace id is a
/// caller's argument, and without the project a caller in project B that
/// names project A's namespace would compute A's point ids and overwrite A's
/// points. With it, ids of two projects never collide.
///
/// The source is part of the name for the same reason one level down: a
/// token is admitted for its own sources only, and without the source a
/// `deepwiki` writer naming a toolkit index's namespace id would compute that
/// index's point ids and overwrite its points.
///
/// Ids are never recomputed to find existing points: documents are replaced
/// by deleting on the (document key, namespace) filter and upserting anew,
/// and an unchanged document is not rewritten. Points written under an
/// earlier id rule therefore coexist harmlessly with new ones.
#[must_use]
#[allow(
    clippy::too_many_arguments,
    reason = "each part is a separate identity input; a struct would only rename them"
)]
pub fn point_id(
    project_id: ProjectId,
    source: &str,
    namespace: Uuid,
    generation: Option<&str>,
    document_key: &str,
    chunk_id: &str,
    chunk_type: &str,
    owner: &str,
) -> Uuid {
    let mut name = String::new();
    let mut parts = vec![
        project_id.to_string(),
        source.to_owned(),
        generation.unwrap_or("").to_owned(),
        document_key.to_owned(),
        chunk_id.to_owned(),
        chunk_type.to_owned(),
    ];
    // A memory point's owner is part of its identity: without it two users
    // writing the same key into one namespace would compute one id, and the
    // second would overwrite the first's point. Other sources pass "" and
    // keep the ids they always had.
    if !owner.is_empty() {
        parts.push(owner.to_owned());
    }
    for part in &parts {
        name.push_str(&part.len().to_string());
        name.push(':');
        name.push_str(part);
    }
    Uuid::new_v5(&namespace, name.as_bytes())
}

/// Whether `value` holds an ASCII control character (a chunk id or type is a
/// short label, never binary).
#[must_use]
pub fn has_control_character(value: &str) -> bool {
    value.chars().any(char::is_control)
}

#[cfg(test)]
mod tests {
    use super::*;

    const P1: ProjectId = ProjectId::from_i64(1);
    const P2: ProjectId = ProjectId::from_i64(2);

    #[test]
    fn a_memory_points_owner_is_part_of_its_id_and_other_sources_keep_theirs() {
        let namespace = Uuid::from_u128(7);
        let args = |owner: &str| {
            point_id(
                P1,
                "memory",
                namespace,
                Some("g"),
                "k",
                "v1",
                "memory",
                owner,
            )
        };
        assert_ne!(
            args("user:1"),
            args("user:2"),
            "two users never share an id"
        );
        assert_ne!(args("user:1"), args("project"));
        assert_eq!(args("user:1"), args("user:1"));
        // No owner: the id every other source has always had.
        assert_eq!(
            point_id(
                P1,
                "toolkit_index",
                namespace,
                None,
                "d",
                "0",
                "document",
                ""
            ),
            point_id(
                P1,
                "toolkit_index",
                namespace,
                None,
                "d",
                "0",
                "document",
                ""
            )
        );
    }

    #[test]
    fn collection_names_round_trip() {
        let space = Space::new("text-embedding-3-small", 1536).expect("space");
        assert_eq!(
            space.collection(Family::Shared),
            "emb_text-embedding-3-small_1536"
        );
        assert_eq!(
            space.collection(Family::Inventory),
            "inv_text-embedding-3-small_1536"
        );
        for family in Family::ALL {
            assert_eq!(
                Space::from_collection(&space.collection(family)),
                Some((family, space.clone()))
            );
        }
        assert_eq!(Space::from_collection("other_x_3"), None);
        assert_eq!(Space::from_collection("emb_x_03"), None);
        assert_eq!(Space::from_collection("inv_x_03"), None);
        assert_eq!(Space::from_collection("emb_x"), None);
    }

    #[test]
    fn every_source_has_one_family_and_inventory_is_float32_exact_without_bm25() {
        for source in [
            pb::Source::ToolkitIndex,
            pb::Source::Deepwiki,
            pb::Source::Memory,
            pb::Source::AgentMemory,
        ] {
            assert_eq!(Family::of(source), Some(Family::Shared), "{source:?}");
        }
        assert_eq!(Family::of(pb::Source::Inventory), Some(Family::Inventory));
        assert_eq!(Family::of(pb::Source::Unspecified), None);
        assert_eq!(
            Family::of_raw(99).expect_err("unknown").code(),
            tonic::Code::InvalidArgument
        );

        let shared = Family::Shared.layout();
        assert_eq!(shared.datatype, DenseDatatype::Float16);
        assert!(shared.quantized && shared.bm25 && !shared.exact_search);
        let inventory = Family::Inventory.layout();
        assert_eq!(inventory.datatype, DenseDatatype::Float32);
        assert!(!inventory.quantized && !inventory.bm25 && inventory.exact_search);
        // Disjoint prefixes: no name belongs to two families.
        assert!(!SHARED_PREFIX.starts_with(INVENTORY_PREFIX));
        assert!(!INVENTORY_PREFIX.starts_with(SHARED_PREFIX));
    }

    #[test]
    fn slugs_and_dimensions_are_validated() {
        for slug in ["", "A", "-a", "a_b", "a/b", &"a".repeat(64)] {
            assert!(Space::new(slug, 3).is_err(), "{slug}");
        }
        assert!(Space::new("a", 0).is_err());
        assert!(Space::new("a", MAX_DIMENSION + 1).is_err());
        assert!(Space::new("qwen3-embedding-4b", 2560).is_ok());
    }

    #[test]
    fn the_owner_key_follows_the_source() {
        assert_eq!(
            owner_guid_key(pb::Source::ToolkitIndex),
            Some("toolkit_guid")
        );
        assert_eq!(owner_guid_key(pb::Source::Inventory), Some("toolkit_guid"));
        assert_eq!(owner_guid_key(pb::Source::Memory), Some("toolkit_guid"));
        assert_eq!(owner_guid_key(pb::Source::AgentMemory), Some("agent_guid"));
        assert_eq!(owner_guid_key(pb::Source::Deepwiki), None);
        assert_eq!(owner_guid_key(pb::Source::Unspecified), None);
    }

    #[test]
    fn guids_must_be_canonical_and_not_nil() {
        let ok = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b";
        assert_eq!(guid(ok, "g").expect("valid"), ok);
        for bad in [
            "",
            "0B0F8C1E-6C1A-4D8E-9B1A-2F6D1C3E4A5B",
            "0b0f8c1e6c1a4d8e9b1a2f6d1c3e4a5b",
            "00000000-0000-0000-0000-000000000000",
            "x",
        ] {
            assert!(guid(bad, "g").is_err(), "{bad}");
        }
    }

    #[test]
    fn namespaces_must_be_canonical() {
        assert!(namespace_uuid("0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b").is_ok());
        assert!(namespace_uuid("0B0F8C1E-6C1A-4D8E-9B1A-2F6D1C3E4A5B").is_err());
        assert!(namespace_uuid("0b0f8c1e6c1a4d8e9b1a2f6d1c3e4a5b").is_err());
        assert!(namespace_uuid("x").is_err());
    }

    #[test]
    fn generations_are_bounded() {
        assert_eq!(generation("").expect("empty"), None);
        assert_eq!(generation("build-1").expect("ok"), Some("build-1"));
        assert!(generation("a b").is_err());
        assert!(generation(&"a".repeat(129)).is_err());
    }

    #[test]
    fn point_ids_are_stable_and_project_bound() {
        let namespace = Uuid::from_u128(7);
        let t = "toolkit_index";
        let a = point_id(P1, t, namespace, Some("g"), "doc", "0", "document", "");
        assert_eq!(
            a,
            point_id(P1, t, namespace, Some("g"), "doc", "0", "document", "")
        );
        assert_ne!(
            a,
            point_id(P2, t, namespace, Some("g"), "doc", "0", "document", "")
        );
        assert_ne!(
            a,
            point_id(
                P1,
                "deepwiki",
                namespace,
                Some("g"),
                "doc",
                "0",
                "document",
                ""
            )
        );
        assert_ne!(
            a,
            point_id(P1, t, namespace, None, "doc", "0", "document", "")
        );
        // Length prefixes keep the parts apart.
        assert_ne!(
            point_id(P1, t, namespace, None, "ab", "c", "t", ""),
            point_id(P1, t, namespace, None, "a", "bc", "t", "")
        );
        assert_ne!(
            point_id(P1, t, namespace, None, "d", "ab", "c", ""),
            point_id(P1, t, namespace, None, "d", "a", "bc", "")
        );
    }

    #[test]
    fn every_chunk_type_of_one_passage_has_its_own_point_id() {
        let namespace = Uuid::from_u128(7);
        let id = |chunk_type: &str| {
            point_id(
                P1,
                "toolkit_index",
                namespace,
                None,
                "doc",
                "3",
                chunk_type,
                "",
            )
        };
        let types = [
            "document",
            "title",
            "summary",
            "propositions",
            "keywords",
            "code",
            "",
            "anything",
        ];
        let ids: std::collections::BTreeSet<_> = types.iter().map(|t| id(t)).collect();
        assert_eq!(ids.len(), types.len(), "no type list, every type distinct");
    }

    #[test]
    fn a_unit_separator_in_a_part_cannot_forge_another_identity() {
        let namespace = Uuid::from_u128(7);
        let t = "toolkit_index";
        // The old separator-joined form made these equal.
        assert_ne!(
            point_id(
                P1,
                t,
                namespace,
                None,
                "doc",
                "3\u{1f}title",
                "document",
                ""
            ),
            point_id(P1, t, namespace, None, "doc", "3", "title", "")
        );
    }

    #[test]
    fn control_characters_are_detected() {
        assert!(has_control_character("a\u{1f}b"));
        assert!(has_control_character("a\nb"));
        assert!(!has_control_character("chunk-3 é"));
    }

    #[test]
    fn agent_memory_is_served_and_round_trips_its_keyword() {
        assert_eq!(
            source_keyword(pb::Source::AgentMemory as i32).expect("served"),
            "agent_memory"
        );
        assert_eq!(source_from_keyword("agent_memory"), pb::Source::AgentMemory);
    }

    #[test]
    fn inventory_is_served() {
        assert_eq!(
            source_keyword(pb::Source::Inventory as i32).expect("served"),
            "inventory"
        );
        assert_eq!(source_from_keyword("inventory"), pb::Source::Inventory);
        assert!(source_keyword(0).is_err());
        assert_eq!(
            source_keyword(pb::Source::Deepwiki as i32).expect("ok"),
            "deepwiki"
        );
    }
}
