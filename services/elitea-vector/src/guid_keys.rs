//! The GUID keys of ADR-0068 (story 12): `project_guid` on every point, and the
//! owner's GUID (`toolkit_guid`, or `agent_guid` for agent memory) on the
//! points that have an owner object.
//!
//! Two things live here. The filters that find the points that still lack a
//! key (they are pure, and tested without Qdrant), and the resolver through
//! which a new point learns its GUIDs from elitea-main.
//!
//! The number keys stay as they are: nothing here changes a vector, a text or
//! another payload key, and nothing is embedded again.

use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use qdrant_client::qdrant::{Condition, Filter};
use tonic::Status;

use crate::layout::{self, key, owner_guid_key};
use crate::pb;

/// The most points one `StampGuidKeys` call writes, whatever the caller asks.
pub const MAX_STAMP_POINTS: u32 = 5_000;
/// What a call writes when the caller names no limit.
pub const DEFAULT_STAMP_POINTS: u32 = 1_000;

/// The sources a collection family holds, in the order the work is listed.
#[must_use]
pub fn sources_of(family: layout::Family) -> &'static [pb::Source] {
    match family {
        layout::Family::Shared => &[
            pb::Source::ToolkitIndex,
            pb::Source::Deepwiki,
            pb::Source::Memory,
            pb::Source::AgentMemory,
        ],
        layout::Family::Inventory => &[pb::Source::Inventory],
    }
}

/// The points of `source` in `project_id` that lack a key or hold another
/// GUID: no `project_guid`, or another one; and, for a source with an owner,
/// no owner GUID.
///
/// A point whose owner no longer exists never gets an owner GUID, so it stays
/// in this set for ever. The caller counts those apart.
#[must_use]
pub fn lacking(project_id: i64, project_guid: &str, source: pb::Source) -> Filter {
    let mut complete = vec![Condition::matches(
        key::PROJECT_GUID,
        project_guid.to_owned(),
    )];
    if let Some(owner) = owner_guid_key(source) {
        complete.push(Condition::from(Filter::must_not([Condition::is_empty(
            owner,
        )])));
    }
    Filter::must([
        Condition::matches(key::PROJECT_ID, project_id.to_string()),
        Condition::matches(key::SOURCE, source_name(source)),
        Condition::from(Filter::must_not([Condition::from(Filter::must(complete))])),
    ])
}

/// The points of one group that the call would change: the group's points,
/// except those that already hold exactly the GUIDs the call writes.
///
/// `owner_guid` is empty for a group whose owner is gone, and then only the
/// project's key is checked.
///
/// # Errors
/// `INVALID_ARGUMENT` for a group that does not name its points the way its
/// source needs.
pub fn group_needs(
    project_id: i64,
    project_guid: &str,
    owner_guid: &str,
    group: &pb::GuidKeyGroup,
) -> Result<Filter, Status> {
    let source = pb::Source::try_from(group.source)
        .ok()
        .filter(|source| *source != pb::Source::Unspecified)
        .ok_or_else(|| Status::invalid_argument("group.source is required"))?;
    let mut must = vec![
        Condition::matches(key::PROJECT_ID, project_id.to_string()),
        Condition::matches(key::SOURCE, source_name(source)),
    ];
    if source == pb::Source::Memory {
        if group.toolkit_id <= 0 || !group.namespace_id.is_empty() {
            return Err(Status::invalid_argument(
                "a memory group names toolkit_id and no namespace_id",
            ));
        }
        must.push(Condition::matches(
            key::TOOLKIT_ID,
            group.toolkit_id.to_string(),
        ));
    } else {
        if group.toolkit_id != 0 {
            return Err(Status::invalid_argument(
                "toolkit_id belongs to a memory group",
            ));
        }
        layout::namespace_uuid(&group.namespace_id)?;
        must.push(Condition::matches(
            key::NAMESPACE_ID,
            group.namespace_id.clone(),
        ));
    }
    let mut complete = vec![Condition::matches(
        key::PROJECT_GUID,
        project_guid.to_owned(),
    )];
    if !owner_guid.is_empty() {
        let owner = owner_guid_key(source).ok_or_else(|| {
            Status::invalid_argument("this source has no owner object: owner_guid must be empty")
        })?;
        complete.push(Condition::matches(owner, owner_guid.to_owned()));
    }
    must.push(Condition::from(Filter::must_not([Condition::from(
        Filter::must(complete),
    )])));
    Ok(Filter::must(must))
}

/// The limit of one stamp call, after the default and the bound.
#[must_use]
pub const fn stamp_limit(requested: u32) -> u32 {
    if requested == 0 {
        DEFAULT_STAMP_POINTS
    } else if requested > MAX_STAMP_POINTS {
        MAX_STAMP_POINTS
    } else {
        requested
    }
}

/// The payload value of a source.
fn source_name(source: pb::Source) -> String {
    // A source reaching here was checked by the caller.
    layout::source_keyword(source as i32)
        .unwrap_or("")
        .to_owned()
}

/// The GUIDs elitea-main answers for one namespace. An empty value is an
/// object that does not exist (or, for the owner, a source that has none).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ObjectGuids {
    /// The project's GUID.
    pub project_guid: String,
    /// The owner's GUID.
    pub owner_guid: String,
}

/// What a new point's GUIDs are asked of.
#[derive(Clone, Debug, Hash, PartialEq, Eq)]
pub struct GuidQuestion {
    /// The verified project.
    pub project_id: i64,
    /// The source of the points.
    pub source: i32,
    /// The namespace, for every source but memory.
    pub namespace_id: String,
    /// The memory toolkit's number, for memory.
    pub toolkit_id: i64,
}

/// Where a new point learns its GUIDs: elitea-main's database is the only
/// authority, never the payload of a request.
#[async_trait]
pub trait GuidResolver: Send + Sync {
    /// The GUIDs of `question`.
    ///
    /// # Errors
    /// Any failure to ask. A write goes on without the keys, and the job adds
    /// them.
    async fn resolve(&self, question: &GuidQuestion) -> Result<ObjectGuids, Status>;
}

#[async_trait]
impl GuidResolver for crate::auth::GrpcIntrospector {
    async fn resolve(&self, question: &GuidQuestion) -> Result<ObjectGuids, Status> {
        let answer = self
            .resolve_object_guids(pb::ResolveObjectGuidsRequest {
                project_id: question.project_id,
                source: question.source,
                namespace_id: question.namespace_id.clone(),
                toolkit_id: question.toolkit_id,
            })
            .await?;
        Ok(ObjectGuids {
            project_guid: answer.project_guid,
            owner_guid: answer.owner_guid,
        })
    }
}

/// A resolver that knows nothing: points are written without GUID keys and the
/// job adds them. What a service starts with before one is configured.
pub struct NoGuids;

#[async_trait]
impl GuidResolver for NoGuids {
    async fn resolve(&self, _: &GuidQuestion) -> Result<ObjectGuids, Status> {
        Ok(ObjectGuids::default())
    }
}

/// A cache in front of a resolver. A full answer is kept for [`Self::HIT`], an
/// answer that lacks an object for [`Self::MISS`], so an object created a
/// moment later is seen soon. A failure is not kept.
pub struct CachingGuids {
    inner: Arc<dyn GuidResolver>,
    cache: moka::future::Cache<GuidQuestion, ObjectGuids>,
}

impl CachingGuids {
    /// How long a full answer is kept.
    pub const HIT: Duration = Duration::from_secs(300);
    /// How long an answer with a missing object is kept.
    pub const MISS: Duration = Duration::from_secs(15);

    /// A cache of up to 10 000 answers over `inner`.
    #[must_use]
    pub fn new(inner: Arc<dyn GuidResolver>) -> Self {
        Self {
            inner,
            cache: moka::future::Cache::builder()
                .max_capacity(10_000)
                .expire_after(Expiry)
                .build(),
        }
    }
}

struct Expiry;

impl moka::Expiry<GuidQuestion, ObjectGuids> for Expiry {
    fn expire_after_create(
        &self,
        question: &GuidQuestion,
        value: &ObjectGuids,
        _: std::time::Instant,
    ) -> Option<Duration> {
        let owner_wanted = pb::Source::try_from(question.source)
            .ok()
            .and_then(owner_guid_key)
            .is_some();
        let complete =
            !value.project_guid.is_empty() && (!owner_wanted || !value.owner_guid.is_empty());
        Some(if complete {
            CachingGuids::HIT
        } else {
            CachingGuids::MISS
        })
    }
}

#[async_trait]
impl GuidResolver for CachingGuids {
    async fn resolve(&self, question: &GuidQuestion) -> Result<ObjectGuids, Status> {
        self.cache
            .try_get_with_by_ref(question, self.inner.resolve(question))
            .await
            .map_err(|error| (*error).clone())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicUsize, Ordering};

    const PROJECT: &str = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b";
    const TOOLKIT: &str = "1c1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5c";
    const NAMESPACE: &str = "2d2f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5d";

    fn group(source: pb::Source, namespace: &str, toolkit: i64) -> pb::GuidKeyGroup {
        pb::GuidKeyGroup {
            source: source as i32,
            namespace_id: namespace.to_owned(),
            toolkit_id: toolkit,
            points: 0,
        }
    }

    #[test]
    fn a_group_is_chosen_by_project_source_and_namespace_and_never_by_a_guid() {
        let filter = group_needs(
            7,
            PROJECT,
            TOOLKIT,
            &group(pb::Source::ToolkitIndex, NAMESPACE, 0),
        )
        .expect("valid");
        let text = format!("{filter:?}");
        // The project number and the namespace choose the points: the GUIDs
        // only decide which of them still need a write.
        assert!(
            text.contains("project_id") && text.contains("namespace_id"),
            "{text}"
        );
        assert!(text.contains("source"), "{text}");
        let keys: Vec<_> = filter
            .must
            .iter()
            .filter_map(|condition| match &condition.condition_one_of {
                Some(qdrant_client::qdrant::condition::ConditionOneOf::Field(field)) => {
                    Some(field.key.clone())
                }
                _ => None,
            })
            .collect();
        assert_eq!(keys, ["project_id", "source", "namespace_id"]);
    }

    #[test]
    fn a_group_must_name_its_points_the_way_its_source_needs() {
        let bad = [
            group(pb::Source::Unspecified, NAMESPACE, 0),
            group(pb::Source::Memory, "", 0),
            group(pb::Source::Memory, NAMESPACE, 5),
            group(pb::Source::ToolkitIndex, "", 0),
            group(pb::Source::ToolkitIndex, "not-a-uuid", 0),
            group(pb::Source::ToolkitIndex, NAMESPACE, 5),
        ];
        for one in bad {
            assert!(group_needs(7, PROJECT, "", &one).is_err(), "{one:?}");
        }
        assert!(group_needs(7, PROJECT, "", &group(pb::Source::Memory, "", 5)).is_ok());
    }

    #[test]
    fn deepwiki_has_no_owner_and_refuses_one() {
        let wiki = group(pb::Source::Deepwiki, NAMESPACE, 0);
        assert!(group_needs(7, PROJECT, "", &wiki).is_ok());
        assert!(group_needs(7, PROJECT, TOOLKIT, &wiki).is_err());
    }

    #[test]
    fn the_work_filter_always_names_the_project_number_and_the_source() {
        for source in [
            pb::Source::ToolkitIndex,
            pb::Source::Deepwiki,
            pb::Source::Inventory,
            pb::Source::Memory,
            pb::Source::AgentMemory,
        ] {
            let filter = lacking(7, PROJECT, source);
            assert_eq!(filter.must.len(), 3, "{source:?}");
            let text = format!("{filter:?}");
            assert!(
                text.contains("project_id") && text.contains("source"),
                "{text}"
            );
            assert_eq!(
                text.contains("toolkit_guid") || text.contains("agent_guid"),
                owner_guid_key(source).is_some(),
                "{source:?}: only a source with an owner asks for an owner key"
            );
        }
    }

    #[test]
    fn stamp_limits_have_a_default_and_a_bound() {
        assert_eq!(stamp_limit(0), DEFAULT_STAMP_POINTS);
        assert_eq!(stamp_limit(7), 7);
        assert_eq!(stamp_limit(u32::MAX), MAX_STAMP_POINTS);
    }

    struct Counting {
        calls: AtomicUsize,
        answer: Result<ObjectGuids, Status>,
    }

    #[async_trait]
    impl GuidResolver for Counting {
        async fn resolve(&self, _: &GuidQuestion) -> Result<ObjectGuids, Status> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            self.answer.clone()
        }
    }

    fn question() -> GuidQuestion {
        GuidQuestion {
            project_id: 7,
            source: pb::Source::ToolkitIndex as i32,
            namespace_id: NAMESPACE.to_owned(),
            toolkit_id: 0,
        }
    }

    #[tokio::test]
    async fn an_answer_is_asked_once_and_a_failure_is_not_kept() {
        let full = ObjectGuids {
            project_guid: PROJECT.to_owned(),
            owner_guid: TOOLKIT.to_owned(),
        };
        let counting = Arc::new(Counting {
            calls: AtomicUsize::new(0),
            answer: Ok(full.clone()),
        });
        let cached = CachingGuids::new(counting.clone());
        assert_eq!(cached.resolve(&question()).await.expect("answer"), full);
        assert_eq!(cached.resolve(&question()).await.expect("cached"), full);
        assert_eq!(counting.calls.load(Ordering::SeqCst), 1);

        let failing = Arc::new(Counting {
            calls: AtomicUsize::new(0),
            answer: Err(Status::unavailable("down")),
        });
        let cached = CachingGuids::new(failing.clone());
        assert!(cached.resolve(&question()).await.is_err());
        assert!(cached.resolve(&question()).await.is_err());
        assert_eq!(
            failing.calls.load(Ordering::SeqCst),
            2,
            "a failure is asked again"
        );
    }
}
