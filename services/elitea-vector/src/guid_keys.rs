//! The move of old points to the GUID keys (ADR-0068).
//!
//! A point that an earlier release wrote holds the project's NUMBER in the
//! payload key `project_id`. A memory point holds its toolkit's number in
//! `toolkit_id`. Its namespace is a hash of numbers. The platform now reads
//! `project_guid`, `toolkit_guid` and a namespace that is a hash of GUIDs, so
//! the upgrade moves every point. It never embeds anything again: a point
//! keeps its vector and its text.
//!
//! Two ways, by source:
//!
//! * A toolkit index keeps its namespace (the registry's index id holds no
//!   number). Its points get `project_guid` where they are.
//! * Every other source has a namespace that is a hash of numbers. Its points
//!   are COPIED, with vector and payload, under the new namespace, the project
//!   GUID and (memory) the toolkit GUID. The old points stay until the
//!   clean-up, so a return to the old platform finds its points as they were.
//!
//! The `owner` of a personal memory holds the person's number (`user:<number>`),
//! and the owner is part of the point id. So a memory group is the points of ONE
//! owner, and its copies get the owner `user:<GUID>` that the caller read from
//! its table of users. An owner that is neither `project` nor `user:<number>`
//! is refused: a point is never copied with an owner that was not mapped.
//!
//! This module holds what needs no Qdrant: the filters, the payload and the id
//! of a copy. The calls are in `service::guid_move`.

use std::collections::HashMap;

use elitea_object_ids::{ProjectId, ToolkitId, UserId};
use qdrant_client::Payload;
use qdrant_client::qdrant::value::Kind;
use qdrant_client::qdrant::{Condition, Filter, Value};
use tonic::Status;
use uuid::Uuid;

use crate::auth::{PROJECT_OWNER, user_owner};
use crate::layout::{self, Family, Space, key};
use crate::pb;

/// The payload keys of the release before the GUIDs.
pub mod old_key {
    /// The project's number, as decimal text.
    pub const PROJECT_ID: &str = "project_id";
    /// The memory toolkit's number, as decimal text.
    pub const TOOLKIT_ID: &str = "toolkit_id";
    /// The GUID of the agent of an agent-memory point. Nothing reads it now.
    pub const AGENT_GUID: &str = "agent_guid";
}

/// How many points a call that names no limit moves.
pub const DEFAULT_PAGE_POINTS: u32 = 128;
/// The most points one call moves, whatever the caller asks. It is the most one
/// upsert batch holds.
pub const MAX_PAGE_POINTS: u32 = 512;

/// The limit of one page, after the default and the bound.
#[must_use]
pub const fn page_limit(requested: u32) -> u32 {
    if requested == 0 {
        DEFAULT_PAGE_POINTS
    } else if requested > MAX_PAGE_POINTS {
        MAX_PAGE_POINTS
    } else {
        requested
    }
}

/// A number as the old payload holds it: canonical decimal text, at most 18
/// digits, no sign and no leading zero.
///
/// # Errors
/// `INVALID_ARGUMENT` for anything else.
pub fn number(text: &str, name: &str) -> Result<String, Status> {
    let canonical = !text.is_empty()
        && text.len() <= 18
        && text.bytes().all(|byte| byte.is_ascii_digit())
        && !text.starts_with('0');
    if canonical {
        Ok(text.to_owned())
    } else {
        Err(Status::invalid_argument(format!(
            "{name} must be a positive number in decimal text"
        )))
    }
}

/// The sources a collection family holds, in the order the work is listed.
#[must_use]
pub fn sources_of(family: Family) -> &'static [pb::Source] {
    match family {
        Family::Shared => &[
            pb::Source::ToolkitIndex,
            pb::Source::Deepwiki,
            pb::Source::Memory,
            pb::Source::AgentMemory,
        ],
        Family::Inventory => &[pb::Source::Inventory],
    }
}

/// The points that one group names: the points of one project number in one
/// source and namespace of one collection, and for memory of one owner.
#[derive(Clone, Debug)]
pub struct Group {
    /// The project's number.
    pub project_number: String,
    /// The source.
    pub source: pb::Source,
    /// The family of the source's collections.
    pub family: Family,
    /// The embedding space, so one collection.
    pub space: Space,
    /// The namespace the points hold now.
    pub old_namespace: Uuid,
    /// The owner the points hold now, for memory only. An empty text is the
    /// points with no owner.
    pub old_owner: Option<String>,
}

impl Group {
    /// Reads a group from the protocol.
    ///
    /// # Errors
    /// `INVALID_ARGUMENT` for a number, a source, a space or a namespace that is
    /// not valid, and for an owner on a source that has none.
    pub fn from_proto(project_number: &str, group: &pb::OldKeyGroup) -> Result<Self, Status> {
        let source = pb::Source::try_from(group.source)
            .ok()
            .filter(|source| *source != pb::Source::Unspecified)
            .ok_or_else(|| Status::invalid_argument("group.source is required"))?;
        let family = Family::of(source)
            .ok_or_else(|| Status::invalid_argument("group.source is required"))?;
        let old_owner = if source == pb::Source::Memory {
            Some(group.owner.clone())
        } else if group.owner.is_empty() {
            None
        } else {
            return Err(Status::invalid_argument(
                "group.owner belongs to a memory group",
            ));
        };
        Ok(Self {
            project_number: number(project_number, "project_number")?,
            source,
            family,
            space: Space::from_proto(group.space.as_ref())?,
            old_namespace: layout::namespace_uuid(&group.namespace_id)?,
            old_owner,
        })
    }

    /// The payload value of the source.
    #[must_use]
    pub fn source_name(&self) -> &'static str {
        // The source was checked when the group was read.
        layout::source_keyword(self.source as i32).unwrap_or("")
    }

    /// The points of the group, chosen by the project's NUMBER and the old
    /// namespace. Never by a GUID.
    #[must_use]
    pub fn old_points(&self) -> Filter {
        Filter::must(self.old_conditions())
    }

    /// The points of the group that hold no project GUID.
    #[must_use]
    pub fn unmoved_points(&self) -> Filter {
        let mut must = self.old_conditions();
        must.push(Condition::is_empty(key::PROJECT_GUID));
        Filter::must(must)
    }

    fn old_conditions(&self) -> Vec<Condition> {
        let mut must = vec![
            Condition::matches(old_key::PROJECT_ID, self.project_number.clone()),
            Condition::matches(key::SOURCE, self.source_name().to_owned()),
            Condition::matches(
                key::NAMESPACE_ID,
                self.old_namespace.hyphenated().to_string(),
            ),
        ];
        match self.old_owner.as_deref() {
            None => {}
            Some("") => must.push(Condition::is_empty(key::OWNER)),
            Some(owner) => must.push(Condition::matches(key::OWNER, owner.to_owned())),
        }
        must
    }
}

/// The points of a source that the clean-up deletes, and the points whose
/// number keys it removes.
#[must_use]
pub const fn is_copied(source: pb::Source) -> bool {
    !matches!(source, pb::Source::ToolkitIndex | pb::Source::Unspecified)
}

/// The points of a project GUID that hold no number key. They are what an earlier
/// attempt of the upgrade copied: the platform that writes under a GUID alone is
/// not running while the upgrade works.
#[must_use]
pub fn copies_of(project: ProjectId) -> Filter {
    Filter::must([
        Condition::matches(key::PROJECT_GUID, project.to_string()),
        Condition::is_empty(old_key::PROJECT_ID),
    ])
}

/// The copies of a project in one source: its points under the project GUID that
/// hold no number key. The clean-up looks for them before it deletes the old
/// points of that source.
#[must_use]
pub fn copies_in(project: ProjectId, source: &str) -> Filter {
    Filter::must([
        Condition::matches(key::PROJECT_GUID, project.to_string()),
        Condition::matches(key::SOURCE, source.to_owned()),
        Condition::is_empty(old_key::PROJECT_ID),
    ])
}

/// The keys that a toolkit index's points lose in the clean-up.
#[must_use]
pub fn number_keys() -> Vec<String> {
    vec![
        old_key::PROJECT_ID.to_owned(),
        old_key::TOOLKIT_ID.to_owned(),
        old_key::AGENT_GUID.to_owned(),
    ]
}

/// Where the points of a group go.
#[derive(Clone, Debug)]
pub enum Target {
    /// The points stay and get `project_guid` (a toolkit index).
    InPlace,
    /// The points are copied under a new namespace.
    Copy {
        /// The new namespace.
        namespace: Uuid,
        /// The keys that only a memory point has.
        memory: Option<MemoryKeys>,
    },
}

/// The new keys of a memory group.
#[derive(Clone, Debug)]
pub struct MemoryKeys {
    /// The toolkit's old number.
    pub toolkit_number: String,
    /// The toolkit's GUID.
    pub toolkit: ToolkitId,
    /// The owner of the copies: `project` or `user:<GUID>`.
    pub owner: String,
}

/// The owner that the copies of a memory group get. `old` is the owner the points
/// hold now and `user_guid` the GUID of the person, as the caller mapped it.
///
/// # Errors
/// `INVALID_ARGUMENT` when `old` cannot be read, when a personal owner comes
/// without the GUID of its person, or when another owner comes with one.
fn new_owner(old: &str, user_guid: &str) -> Result<String, Status> {
    if old == PROJECT_OWNER {
        return if user_guid.is_empty() {
            Ok(PROJECT_OWNER.to_owned())
        } else {
            Err(Status::invalid_argument(
                "user_guid belongs to a group of personal memory",
            ))
        };
    }
    let old_number = old.strip_prefix("user:").ok_or_else(|| {
        Status::invalid_argument("group.owner must be `project` or `user:<number>`")
    })?;
    number(old_number, "the user in group.owner")?;
    let user = user_guid
        .parse::<UserId>()
        .ok()
        .filter(|id| id.is_valid())
        .ok_or_else(|| Status::invalid_argument("user_guid must be a canonical lower-case GUID"))?;
    Ok(user_owner(user))
}

/// What one `RewriteKeys` call moves, after the request was checked.
#[derive(Clone, Debug)]
pub struct Plan {
    /// The points.
    pub group: Group,
    /// The project's GUID.
    pub project: ProjectId,
    /// Where they go.
    pub target: Target,
}

impl Plan {
    /// Reads a request.
    ///
    /// # Errors
    /// `INVALID_ARGUMENT` for a request that does not name its points and their
    /// new keys the way its source needs.
    pub fn from_request(request: &pb::RewriteKeysRequest) -> Result<Self, Status> {
        let group = request
            .group
            .as_ref()
            .ok_or_else(|| Status::invalid_argument("group is required"))?;
        let group = Group::from_proto(&request.project_number, group)?;
        let project = request
            .project_guid
            .parse::<ProjectId>()
            .ok()
            .filter(|id| id.is_valid())
            .ok_or_else(|| {
                Status::invalid_argument("project_guid must be a canonical lower-case GUID")
            })?;
        let target = Self::target(&group, request)?;
        Ok(Self {
            group,
            project,
            target,
        })
    }

    fn target(group: &Group, request: &pb::RewriteKeysRequest) -> Result<Target, Status> {
        let memory = group.source == pb::Source::Memory;
        if !memory && (!request.toolkit_number.is_empty() || !request.toolkit_guid.is_empty()) {
            return Err(Status::invalid_argument(
                "toolkit_number and toolkit_guid belong to a memory group",
            ));
        }
        if !memory && !request.user_guid.is_empty() {
            return Err(Status::invalid_argument(
                "user_guid belongs to a memory group",
            ));
        }
        if group.source == pb::Source::ToolkitIndex {
            return if request.new_namespace_id.is_empty() {
                Ok(Target::InPlace)
            } else {
                Err(Status::invalid_argument(
                    "a toolkit index keeps its namespace: new_namespace_id must be empty",
                ))
            };
        }
        let namespace = layout::namespace_uuid(&request.new_namespace_id)?;
        let memory = if let Some(old_owner) = &group.old_owner {
            let toolkit = request
                .toolkit_guid
                .parse::<ToolkitId>()
                .ok()
                .filter(|id| id.is_valid())
                .ok_or_else(|| {
                    Status::invalid_argument("toolkit_guid must be a canonical lower-case GUID")
                })?;
            Some(MemoryKeys {
                toolkit_number: number(&request.toolkit_number, "toolkit_number")?,
                toolkit,
                owner: new_owner(old_owner, &request.user_guid)?,
            })
        } else {
            None
        };
        Ok(Target::Copy { namespace, memory })
    }

    /// The points to move: the group's (for memory those of one owner), and for
    /// memory only those of the toolkit the request names.
    #[must_use]
    pub fn old_points(&self) -> Filter {
        let mut must = self.group.old_conditions();
        if let Target::Copy {
            memory: Some(memory),
            ..
        } = &self.target
        {
            must.push(Condition::matches(
                old_key::TOOLKIT_ID,
                memory.toolkit_number.clone(),
            ));
        }
        Filter::must(must)
    }

    /// The moved points: what the platform reads now.
    #[must_use]
    pub fn done_points(&self) -> Filter {
        match &self.target {
            Target::InPlace => {
                let mut must = self.group.old_conditions();
                must.push(Condition::matches(
                    key::PROJECT_GUID,
                    self.project.to_string(),
                ));
                Filter::must(must)
            }
            Target::Copy { namespace, memory } => {
                let mut must = vec![
                    Condition::matches(key::PROJECT_GUID, self.project.to_string()),
                    Condition::matches(key::SOURCE, self.group.source_name().to_owned()),
                    Condition::matches(key::NAMESPACE_ID, namespace.hyphenated().to_string()),
                ];
                if let Some(memory) = memory {
                    must.push(Condition::matches(
                        key::TOOLKIT_GUID,
                        memory.toolkit.to_string(),
                    ));
                    must.push(Condition::matches(key::OWNER, memory.owner.clone()));
                }
                Filter::must(must)
            }
        }
    }

    /// The payload keys that `project_guid` alone is written as, for an in-place
    /// move.
    #[must_use]
    pub fn stamp(&self) -> Payload {
        let mut payload = Payload::new();
        payload.insert(key::PROJECT_GUID, self.project.to_string());
        payload
    }

    /// The payload of the copy of a point.
    ///
    /// The number keys and the keys of the release before are left out. The text,
    /// the metadata, the generation, the document keys, the chunk keys and the
    /// ACL are copied as they are. A memory point gets its new owner.
    #[must_use]
    pub fn copied_payload(&self, old: &HashMap<String, Value>) -> Payload {
        let mut payload = Payload::new();
        for (name, value) in old {
            if !is_replaced_key(name) {
                payload.insert(name.clone(), value.clone());
            }
        }
        payload.insert(key::PROJECT_GUID, self.project.to_string());
        if let Target::Copy { namespace, memory } = &self.target {
            payload.insert(key::NAMESPACE_ID, namespace.hyphenated().to_string());
            if let Some(memory) = memory {
                payload.insert(key::TOOLKIT_GUID, memory.toolkit.to_string());
                payload.insert(key::OWNER, memory.owner.clone());
            }
        }
        payload
    }

    /// The id of the copy of a point: the id the platform computes for it now.
    /// It differs from the old id, because the project is part of the name, so
    /// the old point is never overwritten. It is fixed, so a repeat writes the
    /// same point.
    ///
    /// `None` for an in-place move, which keeps the id.
    #[must_use]
    pub fn copied_id(&self, old: &HashMap<String, Value>) -> Option<Uuid> {
        let Target::Copy { namespace, memory } = &self.target else {
            return None;
        };
        // A memory point's identity is its owner and its toolkit, both in the
        // new form: a write by the same person computes the same id.
        let identity = memory
            .as_ref()
            .map(|memory| format!("{}@{}", memory.owner, memory.toolkit))
            .unwrap_or_default();
        let generation = text_of(old, key::GENERATION);
        Some(layout::point_id(
            self.project,
            self.group.source_name(),
            *namespace,
            (!generation.is_empty()).then_some(generation.as_str()),
            &text_of(old, key::DOCUMENT_KEY),
            &text_of(old, key::CHUNK_ID),
            &text_of(old, key::CHUNK_TYPE),
            &identity,
        ))
    }
}

/// The keys that a copy does not take from the old point: it is given its own.
fn is_replaced_key(name: &str) -> bool {
    matches!(
        name,
        old_key::PROJECT_ID
            | old_key::TOOLKIT_ID
            | old_key::AGENT_GUID
            | key::PROJECT_GUID
            | key::TOOLKIT_GUID
            | key::NAMESPACE_ID
    )
}

/// A string key of a payload; empty when the key is missing or no string.
#[must_use]
pub fn text_of<S: std::hash::BuildHasher>(
    payload: &HashMap<String, Value, S>,
    name: &str,
) -> String {
    match payload.get(name).and_then(|value| value.kind.as_ref()) {
        Some(Kind::StringValue(text)) => text.clone(),
        _ => String::new(),
    }
}

#[cfg(test)]
mod tests {
    use std::fmt::Write as _;

    use sha2::{Digest, Sha256};

    use super::*;

    const PROJECT: &str = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b";
    const TOOLKIT: &str = "1c1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5c";
    const OLD: &str = "2d2f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5d";
    const NEW: &str = "3e3f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5e";
    const USER: &str = "4f4f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5f";

    fn group(source: pb::Source) -> pb::OldKeyGroup {
        pb::OldKeyGroup {
            space: Some(pb::EmbeddingSpace {
                model_slug: "m".to_owned(),
                dimension: 3,
            }),
            source: source as i32,
            namespace_id: OLD.to_owned(),
            ..pb::OldKeyGroup::default()
        }
    }

    fn request(source: pb::Source) -> pb::RewriteKeysRequest {
        pb::RewriteKeysRequest {
            project_number: "7".to_owned(),
            project_guid: PROJECT.to_owned(),
            group: Some(group(source)),
            new_namespace_id: NEW.to_owned(),
            ..pb::RewriteKeysRequest::default()
        }
    }

    /// The move of the memory of `owner`; `user_guid` is what the caller mapped.
    fn memory_request_of(owner: &str, user_guid: &str) -> pb::RewriteKeysRequest {
        pb::RewriteKeysRequest {
            toolkit_number: "12".to_owned(),
            toolkit_guid: TOOLKIT.to_owned(),
            user_guid: user_guid.to_owned(),
            group: Some(pb::OldKeyGroup {
                owner: owner.to_owned(),
                ..group(pb::Source::Memory)
            }),
            ..request(pb::Source::Memory)
        }
    }

    fn memory_request() -> pb::RewriteKeysRequest {
        memory_request_of("user:7", USER)
    }

    fn string(text: &str) -> Value {
        Value::from(text.to_owned())
    }

    fn old_point() -> HashMap<String, Value> {
        HashMap::from([
            (old_key::PROJECT_ID.to_owned(), string("7")),
            (old_key::TOOLKIT_ID.to_owned(), string("12")),
            (old_key::AGENT_GUID.to_owned(), string("x")),
            (key::NAMESPACE_ID.to_owned(), string(OLD)),
            (key::SOURCE.to_owned(), string("memory")),
            (key::OWNER.to_owned(), string("user:7")),
            (key::GENERATION.to_owned(), string("g1")),
            (key::DOCUMENT_KEY.to_owned(), string("doc")),
            (key::CHUNK_ID.to_owned(), string("0")),
            (key::CHUNK_TYPE.to_owned(), string("memory")),
            (key::TEXT.to_owned(), string("a memory")),
        ])
    }

    fn field_keys(filter: &Filter) -> Vec<String> {
        filter
            .must
            .iter()
            .filter_map(|condition| match &condition.condition_one_of {
                Some(qdrant_client::qdrant::condition::ConditionOneOf::Field(field)) => {
                    Some(field.key.clone())
                }
                _ => None,
            })
            .collect()
    }

    #[test]
    fn a_group_is_chosen_by_the_number_and_the_old_namespace_and_never_by_a_guid() {
        let plan = Plan::from_request(&request(pb::Source::Deepwiki)).expect("valid");
        assert_eq!(
            field_keys(&plan.old_points()),
            ["project_id", "source", "namespace_id"]
        );
        let text = format!("{:?}", plan.old_points());
        assert!(text.contains(OLD) && !text.contains(NEW) && !text.contains(PROJECT));
    }

    #[test]
    fn a_memory_group_is_narrowed_by_the_owner_and_the_toolkit_number() {
        let plan = Plan::from_request(&memory_request()).expect("valid");
        assert_eq!(
            field_keys(&plan.old_points()),
            [
                "project_id",
                "source",
                "namespace_id",
                "owner",
                "toolkit_id"
            ]
        );
        assert_eq!(
            field_keys(&plan.done_points()),
            [
                "project_guid",
                "source",
                "namespace_id",
                "toolkit_guid",
                "owner"
            ]
        );
        // The old points are found by the number, the copies by the GUID.
        let new_owner = format!("user:{USER}");
        let (old, done) = (
            format!("{:?}", plan.old_points()),
            format!("{:?}", plan.done_points()),
        );
        assert!(old.contains("user:7") && !old.contains(USER));
        assert!(done.contains(&new_owner) && !done.contains("user:7"));
    }

    #[test]
    fn an_owner_is_mapped_or_refused_and_never_dropped() {
        let owner_of = |owner: &str, user_guid: &str| {
            Plan::from_request(&memory_request_of(owner, user_guid)).map(|plan| {
                let payload: HashMap<String, Value> = plan.copied_payload(&old_point()).into();
                text_of(&payload, key::OWNER)
            })
        };
        assert_eq!(
            owner_of("user:7", USER).expect("a person"),
            format!("user:{USER}")
        );
        assert_eq!(owner_of("project", "").expect("shared"), "project");
        for (owner, user_guid) in [
            // No mapping, and a mapping that is no GUID of a user.
            ("user:7", ""),
            ("user:7", "7"),
            ("user:7", "4F4F8C1E-6C1A-4D8E-9B1A-2F6D1C3E4A5F"),
            ("user:7", "00000000-0000-0000-0000-000000000000"),
            // An owner that cannot be read.
            ("", USER),
            ("", ""),
            ("user:", USER),
            ("user:0", USER),
            ("user:07", USER),
            ("user:x", USER),
            ("7", USER),
            ("Project", ""),
            // Shared memory belongs to no person.
            ("project", USER),
        ] {
            assert_eq!(
                owner_of(owner, user_guid).expect_err("refused").code(),
                tonic::Code::InvalidArgument,
                "{owner:?} {user_guid:?}"
            );
        }
    }

    #[test]
    fn a_group_without_an_owner_is_the_points_that_hold_none() {
        let ownerless = Group::from_proto("7", &group(pb::Source::Memory)).expect("valid");
        let filter = format!("{:?}", ownerless.old_points());
        assert!(filter.contains("IsEmpty") && filter.contains("owner"));
        // Only a memory group has an owner.
        let wiki = pb::OldKeyGroup {
            owner: "user:7".to_owned(),
            ..group(pb::Source::Deepwiki)
        };
        assert!(Group::from_proto("7", &wiki).is_err());
    }

    #[test]
    fn a_request_must_name_its_points_and_keys_the_way_its_source_needs() {
        let bad = [
            // A toolkit index keeps its namespace.
            request(pb::Source::ToolkitIndex),
            // Every other source needs the new namespace.
            pb::RewriteKeysRequest {
                new_namespace_id: String::new(),
                ..request(pb::Source::Inventory)
            },
            // Only memory has a toolkit.
            pb::RewriteKeysRequest {
                toolkit_number: "12".to_owned(),
                ..request(pb::Source::Inventory)
            },
            // Only memory has an owner.
            pb::RewriteKeysRequest {
                user_guid: USER.to_owned(),
                ..request(pb::Source::Inventory)
            },
            // Memory needs both forms of its toolkit.
            request(pb::Source::Memory),
            pb::RewriteKeysRequest {
                toolkit_guid: String::new(),
                ..memory_request()
            },
            pb::RewriteKeysRequest {
                toolkit_number: "012".to_owned(),
                ..memory_request()
            },
            // The project, the source and the namespaces must be valid.
            pb::RewriteKeysRequest {
                project_number: "0".to_owned(),
                ..request(pb::Source::Deepwiki)
            },
            pb::RewriteKeysRequest {
                project_guid: PROJECT.to_uppercase(),
                ..request(pb::Source::Deepwiki)
            },
            pb::RewriteKeysRequest {
                group: None,
                ..request(pb::Source::Deepwiki)
            },
            request(pb::Source::Unspecified),
            pb::RewriteKeysRequest {
                new_namespace_id: "not-a-uuid".to_owned(),
                ..request(pb::Source::Deepwiki)
            },
        ];
        for one in bad {
            assert!(Plan::from_request(&one).is_err(), "{one:?}");
        }
        let in_place = pb::RewriteKeysRequest {
            new_namespace_id: String::new(),
            ..request(pb::Source::ToolkitIndex)
        };
        let plan = Plan::from_request(&in_place).expect("valid");
        assert!(matches!(plan.target, Target::InPlace));
        assert_eq!(
            field_keys(&plan.done_points()),
            ["project_id", "source", "namespace_id", "project_guid"]
        );
    }

    #[test]
    fn the_numbers_are_canonical_decimal_text() {
        assert_eq!(number("7", "n").expect("ok"), "7");
        assert_eq!(
            number("123456789012345678", "n").expect("ok"),
            "123456789012345678"
        );
        for bad in [
            "",
            "0",
            "07",
            "-1",
            "+1",
            "1.0",
            "a",
            "1234567890123456789",
            " 1",
        ] {
            assert!(number(bad, "n").is_err(), "{bad:?}");
        }
    }

    #[test]
    fn a_copy_has_the_new_keys_and_none_of_the_old_ones_and_keeps_the_rest() {
        let plan = Plan::from_request(&memory_request()).expect("valid");
        let payload: HashMap<String, Value> = plan.copied_payload(&old_point()).into();
        assert_eq!(text_of(&payload, key::PROJECT_GUID), PROJECT);
        assert_eq!(text_of(&payload, key::NAMESPACE_ID), NEW);
        assert_eq!(text_of(&payload, key::TOOLKIT_GUID), TOOLKIT);
        assert_eq!(text_of(&payload, key::OWNER), format!("user:{USER}"));
        for gone in [
            old_key::PROJECT_ID,
            old_key::TOOLKIT_ID,
            old_key::AGENT_GUID,
        ] {
            assert!(!payload.contains_key(gone), "{gone}");
        }
        for kept in [
            key::SOURCE,
            key::GENERATION,
            key::DOCUMENT_KEY,
            key::CHUNK_ID,
            key::CHUNK_TYPE,
            key::TEXT,
        ] {
            assert_eq!(
                text_of(&payload, kept),
                text_of(&old_point(), kept),
                "{kept}"
            );
        }
        // A source without a toolkit gets no toolkit GUID.
        let wiki = Plan::from_request(&request(pb::Source::Deepwiki)).expect("valid");
        let payload: HashMap<String, Value> = wiki.copied_payload(&old_point()).into();
        assert!(!payload.contains_key(key::TOOLKIT_GUID));
    }

    #[test]
    fn a_copy_has_the_id_the_platform_computes_and_never_the_old_one() {
        let plan = Plan::from_request(&memory_request()).expect("valid");
        let old = old_point();
        let project: ProjectId = PROJECT.parse().expect("project");
        let new = Uuid::parse_str(NEW).expect("namespace");
        // What a memory write computes today: the owner with the user's GUID and
        // the toolkit GUID are the identity.
        let expected = layout::point_id(
            project,
            "memory",
            new,
            Some("g1"),
            "doc",
            "0",
            "memory",
            &format!("user:{USER}@{TOOLKIT}"),
        );
        assert_eq!(plan.copied_id(&old), Some(expected));
        // The old id: the number, the old namespace and the toolkit number.
        let old_id = legacy_point_id(
            "7",
            Uuid::parse_str(OLD).expect("old"),
            &["memory", "g1", "doc", "0", "memory", "user:7@12"],
        );
        assert_ne!(old_id, expected);
        // Two people never share a copy.
        let other = Plan::from_request(&memory_request_of("user:8", PROJECT)).expect("valid");
        assert_ne!(other.copied_id(&old), Some(expected));
        let wiki = Plan::from_request(&request(pb::Source::Deepwiki)).expect("valid");
        assert!(wiki.copied_id(&old).is_some());
        let in_place = Plan::from_request(&pb::RewriteKeysRequest {
            new_namespace_id: String::new(),
            ..request(pb::Source::ToolkitIndex)
        })
        .expect("valid");
        assert_eq!(in_place.copied_id(&old), None);
    }

    /// The id of a point before the switch: the same name as
    /// [`layout::point_id`], with the project's decimal number in it. `parts` are
    /// the source, the generation, the document key, the chunk id, the chunk type
    /// and, for memory, the identity.
    fn legacy_point_id(project_number: &str, namespace: Uuid, parts: &[&str]) -> Uuid {
        let mut name = String::new();
        for part in std::iter::once(&project_number).chain(parts) {
            name.push_str(&part.len().to_string());
            name.push(':');
            name.push_str(part);
        }
        Uuid::new_v5(&namespace, name.as_bytes())
    }

    #[test]
    fn the_old_point_id_formula_is_pinned() {
        // Pinned values: the id of a toolkit index point of project 7 before the
        // switch, and the id of the same point with the project's GUID in the
        // name. The same values are pinned in Go. If the first changes, an old
        // point can no longer be recognised.
        let namespace = Uuid::from_u128(7);
        let parts = ["toolkit_index", "g", "doc", "0", "document"];
        let old = legacy_point_id("7", namespace, &parts);
        assert_eq!(old.to_string(), "f4679146-b1f8-5904-8769-386b56372e68");
        let project: ProjectId = PROJECT.parse().expect("project");
        let new = layout::point_id(
            project,
            "toolkit_index",
            namespace,
            Some("g"),
            "doc",
            "0",
            "document",
            "",
        );
        assert_eq!(new.to_string(), "7e16d7be-c502-5153-8ddb-5c8173c61a4d");
        assert_eq!(new, legacy_point_id(PROJECT, namespace, &parts));
    }

    fn pinned(root: &str, name: &str) -> String {
        Uuid::new_v5(&Uuid::parse_str(root).expect("root"), name.as_bytes())
            .hyphenated()
            .to_string()
    }

    /// The memory namespace of the release before the switch: the first 16
    /// bytes of `SHA-256("elitea.memory.namespace.v4\0" || toolkit number as
    /// i64 big-endian || len(label) as u64 big-endian || label)`, with the
    /// version 8 and the variant bits set.
    fn legacy_memory_namespace(toolkit_number: i64, label: &str) -> String {
        let mut hasher = Sha256::new();
        hasher.update(b"elitea.memory.namespace.v4\0");
        hasher.update(toolkit_number.to_be_bytes());
        hasher.update(
            u64::try_from(label.len())
                .expect("short label")
                .to_be_bytes(),
        );
        hasher.update(label.as_bytes());
        let digest = hasher.finalize();
        let mut bytes = [0_u8; 16];
        bytes.copy_from_slice(&digest[..16]);
        bytes[6] = (bytes[6] & 0x0f) | 0x80;
        bytes[8] = (bytes[8] & 0x3f) | 0x80;
        let mut hex = String::new();
        for byte in bytes {
            let _ = write!(hex, "{byte:02x}");
        }
        format!(
            "{}-{}-{}-{}-{}",
            &hex[0..8],
            &hex[8..12],
            &hex[12..16],
            &hex[16..20],
            &hex[20..32]
        )
    }

    /// The namespace formulas of the four sources, before and after the switch.
    /// The same values are pinned in Go (`vectorguids/namespaces_test.go`), where
    /// the upgrade computes them: the two languages must agree to the character.
    #[test]
    fn the_namespaces_of_both_formulas_are_pinned_and_agree_with_the_engines() {
        const INVENTORY: &str = "634fdd4c-7b6b-5648-80b0-46de40560443";
        const DEEPWIKI: &str = "5669574f-401d-4878-a59e-0c34ecc43970";
        let agent_root = Uuid::new_v5(&Uuid::NAMESPACE_URL, b"https://elitea.ai/ns/agent-memory");
        assert_eq!(
            agent_root.to_string(),
            "69ed2747-e517-5e63-bc96-de8b97d5d76a"
        );
        assert_eq!(
            pinned(INVENTORY, "7/12"),
            "61022cdb-2ce9-59d9-b99f-a09b768b240e"
        );
        assert_eq!(
            pinned(INVENTORY, &format!("{PROJECT}/{TOOLKIT}")),
            "dddf8a4e-1eee-52a5-a26b-10089e8125c5"
        );
        assert_eq!(
            pinned(DEEPWIKI, "7/octo-repo"),
            "d2573875-878f-59e6-b922-71fca8e54c52"
        );
        assert_eq!(
            pinned(DEEPWIKI, &format!("{PROJECT}/octo-repo")),
            "813d6d97-691a-5cf7-829f-7d6fd3549400"
        );
        assert_eq!(
            pinned(&agent_root.to_string(), "7/21"),
            "df3758d7-fc8d-54dd-a28d-fbc8ec29b555"
        );
        assert_eq!(
            pinned(
                &agent_root.to_string(),
                &format!("{PROJECT}/a0a0a0a0-1111-4222-8333-444455556666")
            ),
            "96837dcd-2dc9-528e-9a2c-4b8f9e91cc84"
        );
        assert_eq!(
            legacy_memory_namespace(12, "default"),
            "69bebc3d-aca9-8053-a7e8-b366c5c96d3f"
        );
        let toolkit: ToolkitId = TOOLKIT.parse().expect("toolkit");
        assert_eq!(
            elitea_vector_index::memory::namespace_id(toolkit, "default"),
            "42816a91-1f2a-845d-ab03-2284676c676c"
        );
        // The shared helper the engines use for the first three.
        assert_eq!(
            elitea_vector_index::ids::namespace_v5(
                Uuid::parse_str(INVENTORY).expect("root").into_bytes(),
                &format!("{PROJECT}/{TOOLKIT}")
            ),
            pinned(INVENTORY, &format!("{PROJECT}/{TOOLKIT}"))
        );
    }

    #[test]
    fn page_limits_have_a_default_and_a_bound() {
        assert_eq!(page_limit(0), DEFAULT_PAGE_POINTS);
        assert_eq!(page_limit(7), 7);
        assert_eq!(page_limit(u32::MAX), MAX_PAGE_POINTS);
        assert_eq!(
            usize::try_from(MAX_PAGE_POINTS).expect("fits"),
            crate::service::MAX_BATCH_POINTS
        );
    }

    #[test]
    fn the_filters_of_a_purge_and_of_the_clean_up_name_the_keys_they_mean() {
        let project: ProjectId = PROJECT.parse().expect("project");
        let purge = format!("{:?}", copies_of(project));
        assert!(purge.contains("project_guid") && purge.contains("project_id"));
        assert!(purge.contains(PROJECT));
        let group = Group::from_proto("7", &group(pb::Source::ToolkitIndex)).expect("valid");
        assert_eq!(
            field_keys(&group.unmoved_points()),
            ["project_id", "source", "namespace_id"]
        );
        assert!(format!("{:?}", group.unmoved_points()).contains("IsEmpty"));
        assert_eq!(
            field_keys(&copies_in(PROJECT.parse().expect("project"), "deepwiki")),
            ["project_guid", "source"]
        );
        assert_eq!(number_keys(), ["project_id", "toolkit_id", "agent_guid"]);
        assert!(is_copied(pb::Source::Memory) && is_copied(pb::Source::Deepwiki));
        assert!(!is_copied(pb::Source::ToolkitIndex));
    }
}
