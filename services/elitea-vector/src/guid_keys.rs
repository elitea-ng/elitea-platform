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
use elitea_object_ids::{ProjectId, ToolkitId};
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

/// Every point of `source` in `project_id`: what a listing of the project's
/// groups reads. It filters on the project's NUMBER, as every read does.
#[must_use]
pub fn project_points(project_id: ProjectId, source: pb::Source) -> Filter {
    Filter::must([
        Condition::matches(key::PROJECT_ID, project_id.to_string()),
        Condition::matches(key::SOURCE, source_name(source)),
    ])
}

/// The conditions that choose one group: the project's number, the source and
/// the namespace (or, for memory, the toolkit's number). Never a GUID.
fn group_selector(
    project_id: ProjectId,
    group: &pb::GuidKeyGroup,
) -> Result<(pb::Source, Vec<Condition>), Status> {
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
    Ok((source, must))
}

/// The points of one group that the call would change: those that do not hold
/// exactly the GUIDs the call writes, and that it may write. A point that holds
/// another `project_guid` is not one of them (see [`group_conflicts`]).
///
/// `owner_guid` is empty for a group whose owner is gone, and then only the
/// project's key is checked. A wrong owner GUID is not "present": it is
/// replaced.
///
/// # Errors
/// `INVALID_ARGUMENT` for a group that does not name its points the way its
/// source needs.
pub fn group_needs(
    project_id: ProjectId,
    project_guid: &str,
    owner_guid: &str,
    group: &pb::GuidKeyGroup,
) -> Result<Filter, Status> {
    let (source, mut must) = group_selector(project_id, group)?;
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
    // Only a point without a project GUID, or with this one, is written.
    must.push(Condition::from(Filter::should([
        Condition::is_empty(key::PROJECT_GUID),
        Condition::matches(key::PROJECT_GUID, project_guid.to_owned()),
    ])));
    Ok(Filter::must(must))
}

/// The points of one group that hold a `project_guid` other than
/// `project_guid`. A project number that was used by another project leaves
/// such points; they are never overwritten, only counted.
///
/// # Errors
/// As [`group_needs`].
pub fn group_conflicts(
    project_id: ProjectId,
    project_guid: &str,
    group: &pb::GuidKeyGroup,
) -> Result<Filter, Status> {
    let (_, mut must) = group_selector(project_id, group)?;
    must.push(Condition::from(Filter::must_not([
        Condition::is_empty(key::PROJECT_GUID),
        Condition::matches(key::PROJECT_GUID, project_guid.to_owned()),
    ])));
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
    pub project_id: ProjectId,
    /// The source of the points.
    pub source: i32,
    /// The namespace, for every source but memory.
    pub namespace_id: String,
    /// The memory toolkit's number, for memory.
    pub toolkit_id: ToolkitId,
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
                project_id: question.project_id.as_i64(),
                source: question.source,
                namespace_id: question.namespace_id.clone(),
                toolkit_id: question.toolkit_id.as_i64(),
            })
            .await?;
        Ok(ObjectGuids {
            project_guid: answer.project_guid,
            owner_guid: answer.owner_guid,
        })
    }
}

/// How long a write waits before asking for its GUIDs again.
pub const RESOLVE_RETRY_DELAYS: [Duration; 2] =
    [Duration::from_millis(100), Duration::from_millis(400)];

/// The GUIDs of a new point's namespace, asked up to three times.
///
/// `Ok(None)`: the caller's elitea-main does not know the question
/// (`UNIMPLEMENTED`, an older server during a rolling upgrade). The write goes
/// on without the keys, and the next pass adds them: the status is complete
/// only for a comparison made after that rollout (see `--since`).
///
/// # Errors
/// `UNAVAILABLE` for any other failure after the last try. The write fails and
/// its caller retries it: a write must never replace a point that holds its
/// keys with one that does not.
pub async fn resolve_for_write(
    resolver: &dyn GuidResolver,
    question: &GuidQuestion,
    delays: &[Duration],
) -> Result<Option<ObjectGuids>, Status> {
    let mut tries = 0;
    loop {
        match resolver.resolve(question).await {
            Ok(guids) => return Ok(Some(guids)),
            Err(status) if status.code() == tonic::Code::Unimplemented => return Ok(None),
            Err(status) => {
                let Some(delay) = delays.get(tries) else {
                    return Err(Status::unavailable(format!(
                        "the GUIDs of the new points could not be read from the platform: {}",
                        status.message()
                    )));
                };
                tries += 1;
                tokio::time::sleep(*delay).await;
            }
        }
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

    const P7: ProjectId = ProjectId::from_i64(7);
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
            P7,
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
            assert!(group_needs(P7, PROJECT, "", &one).is_err(), "{one:?}");
        }
        assert!(group_needs(P7, PROJECT, "", &group(pb::Source::Memory, "", 5)).is_ok());
    }

    #[test]
    fn deepwiki_has_no_owner_and_refuses_one() {
        let wiki = group(pb::Source::Deepwiki, NAMESPACE, 0);
        assert!(group_needs(P7, PROJECT, "", &wiki).is_ok());
        assert!(group_needs(P7, PROJECT, TOOLKIT, &wiki).is_err());
    }

    #[test]
    fn a_wrong_guid_is_replaced_but_another_projects_guid_is_only_counted() {
        let one = group(pb::Source::ToolkitIndex, NAMESPACE, 0);
        let needs = format!(
            "{:?}",
            group_needs(P7, PROJECT, TOOLKIT, &one).expect("valid")
        );
        // The owner must MATCH the GUID that is sent: a present but wrong key is
        // work. The write is limited to a point with no project GUID or this one.
        assert!(
            needs.contains(TOOLKIT) && needs.contains(PROJECT),
            "{needs}"
        );
        let conflicts = format!("{:?}", group_conflicts(P7, PROJECT, &one).expect("valid"));
        assert!(
            conflicts.contains("project_guid") && conflicts.contains(PROJECT),
            "{conflicts}"
        );
        assert!(group_conflicts(P7, PROJECT, &group(pb::Source::Memory, "", 0)).is_err());
    }

    #[test]
    fn the_listing_filter_names_the_project_number_and_the_source() {
        let filter = project_points(P7, pb::Source::Inventory);
        assert_eq!(filter.must.len(), 2);
        let text = format!("{filter:?}");
        assert!(
            text.contains("project_id") && text.contains("source"),
            "{text}"
        );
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
            project_id: P7,
            source: pb::Source::ToolkitIndex as i32,
            namespace_id: NAMESPACE.to_owned(),
            toolkit_id: ToolkitId::default(),
        }
    }

    #[tokio::test]
    async fn a_write_retries_a_short_while_then_fails_and_only_an_old_server_goes_on() {
        let delays = [Duration::from_millis(1), Duration::from_millis(1)];
        let down = Counting {
            calls: AtomicUsize::new(0),
            answer: Err(Status::unavailable("down")),
        };
        let error = resolve_for_write(&down, &question(), &delays)
            .await
            .expect_err("a failure fails the write");
        assert_eq!(error.code(), tonic::Code::Unavailable);
        assert_eq!(down.calls.load(Ordering::SeqCst), 3, "three tries");

        let old = Counting {
            calls: AtomicUsize::new(0),
            answer: Err(Status::unimplemented("old main")),
        };
        assert_eq!(
            resolve_for_write(&old, &question(), &delays)
                .await
                .expect("goes on"),
            None
        );
        assert_eq!(
            old.calls.load(Ordering::SeqCst),
            1,
            "no retry for an old server"
        );

        let full = ObjectGuids {
            project_guid: PROJECT.to_owned(),
            owner_guid: String::new(),
        };
        let fine = Counting {
            calls: AtomicUsize::new(0),
            answer: Ok(full.clone()),
        };
        assert_eq!(
            resolve_for_write(&fine, &question(), &delays)
                .await
                .expect("ok"),
            Some(full)
        );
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
