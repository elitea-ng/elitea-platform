//! The calls that move old points to the GUID keys (ADR-0068).
//!
//! They are for the administrator identity only, and they are used by the
//! upgrade (`elitea-migrate`) and by its clean-up after the keep time. What a
//! call decides is in [`crate::guid_keys`]; here are the Qdrant calls.

use std::collections::BTreeMap;

use elitea_object_ids::ProjectId;
use qdrant_client::qdrant::{
    Condition, CountPointsBuilder, DeletePayloadPointsBuilder, DeletePointsBuilder, Document,
    FacetCountsBuilder, Filter, NamedVectors, PointId, PointStruct, RetrievedPoint,
    ScrollPointsBuilder, SetPayloadPointsBuilder, Vector, VectorsSelector, facet_value,
    vector_output, with_vectors_selector,
};
use tonic::{Request, Response, Status};
use uuid::Uuid;

use super::{MAX_LISTED_NAMESPACES, VectorService, point_id_text};
use crate::fanout::fan_out;
use crate::guid_keys::{self, Group, Plan, Target, old_key};
use crate::layout::{BM25_MODEL, BM25_VECTOR, DENSE_VECTOR, Family, Space, key};
use crate::pb;
use crate::store::unavailable;

impl VectorService {
    pub(super) async fn old_key_projects(
        &self,
        request: Request<pb::ListOldKeyProjectsRequest>,
    ) -> Result<Response<pb::ListOldKeyProjectsResponse>, Status> {
        let caller = self.auth.authenticate(&request).await?;
        caller.require_admin()?;
        let mut collections = Vec::new();
        for family in Family::ALL {
            collections.extend(self.store.ready_targets(family).await?);
        }
        let found = fan_out(collections, |collection: String| async move {
            // A collection made by this release has no index on the old key.
            self.store
                .ensure_keyword_index(&collection, old_key::PROJECT_ID)
                .await?;
            let facet = FacetCountsBuilder::new(&collection, old_key::PROJECT_ID)
                .limit(MAX_LISTED_NAMESPACES)
                .exact(true);
            let response = crate::metrics::qdrant("facet", self.store.client().facet(facet))
                .await
                .map_err(|error| unavailable("facet", &error))?;
            let truncated = response.hits.len() as u64 >= MAX_LISTED_NAMESPACES;
            let mut found = Vec::new();
            for hit in response.hits {
                if let Some(facet_value::Variant::StringValue(value)) =
                    hit.value.and_then(|value| value.variant)
                    && let Ok(number) = guid_keys::number(&value, "project_id")
                {
                    found.push((number, hit.count));
                }
            }
            Ok((found, truncated))
        })
        .await?;
        let mut projects: BTreeMap<String, u64> = BTreeMap::new();
        let mut truncated = false;
        for (entries, cut) in found {
            truncated |= cut;
            for (number, count) in entries {
                *projects.entry(number).or_default() += count;
            }
        }
        Ok(Response::new(pb::ListOldKeyProjectsResponse {
            projects: projects
                .into_iter()
                .map(|(project_number, points)| pb::OldKeyProject {
                    project_number,
                    points,
                })
                .collect(),
            truncated,
        }))
    }

    pub(super) async fn old_key_groups(
        &self,
        request: Request<pb::ListOldKeyGroupsRequest>,
    ) -> Result<Response<pb::ListOldKeyGroupsResponse>, Status> {
        let caller = self.auth.authenticate(&request).await?;
        caller.require_admin()?;
        let number = guid_keys::number(&request.into_inner().project_number, "project_number")?;
        let mut queries: Vec<(String, pb::Source)> = Vec::new();
        for family in Family::ALL {
            for collection in self.store.ready_targets(family).await? {
                for source in guid_keys::sources_of(family) {
                    queries.push((collection.clone(), *source));
                }
            }
        }
        let found = fan_out(queries, |(collection, source): (String, pb::Source)| {
            let number = number.clone();
            async move {
                // The filter reads the old key: without the index every project
                // would scan the whole collection.
                self.store
                    .ensure_keyword_index(&collection, old_key::PROJECT_ID)
                    .await?;
                let filter = Filter::must([
                    Condition::matches(old_key::PROJECT_ID, number),
                    Condition::matches(
                        key::SOURCE,
                        crate::layout::source_keyword(source as i32)?.to_owned(),
                    ),
                ]);
                let facet = FacetCountsBuilder::new(&collection, key::NAMESPACE_ID)
                    .filter(filter.clone())
                    .limit(MAX_LISTED_NAMESPACES)
                    .exact(true);
                let response = crate::metrics::qdrant("facet", self.store.client().facet(facet))
                    .await
                    .map_err(|error| unavailable("facet", &error))?;
                // A full answer may be a cut one: the caller must not read it
                // as the whole project.
                let mut truncated = response.hits.len() as u64 >= MAX_LISTED_NAMESPACES;
                let mut groups = Vec::new();
                for hit in response.hits {
                    if let Some(facet_value::Variant::StringValue(namespace_id)) =
                        hit.value.and_then(|value| value.variant)
                        && let Some((_, space)) = Space::from_collection(&collection)
                    {
                        let group = pb::OldKeyGroup {
                            space: Some(space.to_proto()),
                            source: source as i32,
                            namespace_id,
                            points: hit.count,
                            owner: String::new(),
                        };
                        if source == pb::Source::Memory {
                            let (owned, cut) = self.owners_of(&collection, &filter, group).await?;
                            truncated |= cut;
                            groups.extend(owned);
                        } else {
                            groups.push(group);
                        }
                    }
                }
                Ok((groups, truncated))
            }
        })
        .await?;
        let mut groups = Vec::new();
        let mut truncated = false;
        for (listed, cut) in found {
            truncated |= cut;
            groups.extend(listed);
        }
        groups.sort_by(|left, right| {
            let by = |group: &pb::OldKeyGroup| {
                (
                    group
                        .space
                        .as_ref()
                        .map(|space| (space.model_slug.clone(), space.dimension)),
                    group.source,
                    group.namespace_id.clone(),
                    group.owner.clone(),
                )
            };
            by(left).cmp(&by(right))
        });
        Ok(Response::new(pb::ListOldKeyGroupsResponse {
            groups,
            truncated,
        }))
    }

    pub(super) async fn rewrite_keys_call(
        &self,
        request: Request<pb::RewriteKeysRequest>,
    ) -> Result<Response<pb::RewriteKeysResponse>, Status> {
        let caller = self.auth.authenticate(&request).await?;
        let identity = caller.require_admin()?.to_owned();
        let request = request.into_inner();
        let plan = Plan::from_request(&request)?;
        let cursor = cursor_of(&request.cursor)?;
        // The collection is opened through the store, which also puts the GUID
        // indexes on a collection that an earlier release made.
        let Some(collection) = self
            .store
            .existing(plan.group.family, &plan.group.space)
            .await?
        else {
            return Ok(Response::new(pb::RewriteKeysResponse::default()));
        };
        if request.check_only {
            return Ok(Response::new(pb::RewriteKeysResponse {
                old_points: self.count_where(&collection, &plan.old_points()).await?,
                done_points: self.count_where(&collection, &plan.done_points()).await?,
                ..pb::RewriteKeysResponse::default()
            }));
        }
        let limit = guid_keys::page_limit(request.limit);
        let (written, next) = self.rewrite_page(&plan, &collection, cursor, limit).await?;
        if written > 0 {
            tracing::info!(
                project_guid = %plan.project,
                source = plan.group.source_name(),
                identity,
                written,
                "points moved to the GUID keys"
            );
        }
        Ok(Response::new(pb::RewriteKeysResponse {
            written,
            next_cursor: next.map_or_else(String::new, |id| point_id_text(Some(id))),
            ..pb::RewriteKeysResponse::default()
        }))
    }

    pub(super) async fn purge_key_copies_call(
        &self,
        request: Request<pb::PurgeKeyCopiesRequest>,
    ) -> Result<Response<pb::PurgeKeyCopiesResponse>, Status> {
        let caller = self.auth.authenticate(&request).await?;
        let identity = caller.require_admin()?.to_owned();
        let project = caller.project(&request.into_inner().project_guid)?;
        let collections = self.ready_collections().await?;
        self.delete_filter(&collections, &guid_keys::copies_of(project))
            .await?;
        tracing::info!(
            project_id = %project,
            identity,
            "the copies of an earlier attempt deleted"
        );
        Ok(Response::new(pb::PurgeKeyCopiesResponse {
            collections: super::count_u32(collections.len()),
        }))
    }

    pub(super) async fn drop_old_keys_call(
        &self,
        request: Request<pb::DropOldKeysRequest>,
    ) -> Result<Response<pb::DropOldKeysResponse>, Status> {
        let caller = self.auth.authenticate(&request).await?;
        let identity = caller.require_admin()?.to_owned();
        let request = request.into_inner();
        let group = request
            .group
            .as_ref()
            .ok_or_else(|| Status::invalid_argument("group is required"))?;
        let group = Group::from_proto(&request.project_number, group)?;
        let Some(collection) = self.store.existing(group.family, &group.space).await? else {
            return Ok(Response::new(pb::DropOldKeysResponse::default()));
        };
        if guid_keys::is_copied(group.source) {
            if !request.project_guid.is_empty() {
                let project = request
                    .project_guid
                    .parse::<ProjectId>()
                    .ok()
                    .filter(|id| id.is_valid())
                    .ok_or_else(|| {
                        Status::invalid_argument("project_guid must be a canonical lower-case GUID")
                    })?;
                let copies = self
                    .count_where(
                        &collection,
                        &guid_keys::copies_in(project, group.source_name()),
                    )
                    .await?;
                if copies == 0 {
                    return Err(Status::failed_precondition(
                        "the project has no copied points in this source; the old points stay",
                    ));
                }
            }
            self.delete_filter(std::slice::from_ref(&collection), &group.old_points())
                .await?;
        } else {
            // A toolkit index point that never got a project GUID belonged to a
            // project that was gone at the upgrade: it is of no use. The others
            // are live points that lose their number keys.
            self.delete_filter(std::slice::from_ref(&collection), &group.unmoved_points())
                .await?;
            self.remove_number_keys(&collection, &group.old_points())
                .await?;
        }
        tracing::info!(
            project_number = group.project_number,
            source = group.source_name(),
            identity,
            "the old points of a group cleaned up"
        );
        Ok(Response::new(pb::DropOldKeysResponse { collections: 1 }))
    }
}

impl VectorService {
    /// A memory group as one group per owner: the owner is part of the new keys,
    /// so each owner is moved on its own. The points whose owner is missing or is
    /// no text are the last group, with an empty owner: the caller reports them
    /// and never moves them. The second value says that the list was cut.
    async fn owners_of(
        &self,
        collection: &str,
        filter: &Filter,
        group: pb::OldKeyGroup,
    ) -> Result<(Vec<pb::OldKeyGroup>, bool), Status> {
        let mut filter = filter.clone();
        filter.must.push(Condition::matches(
            key::NAMESPACE_ID,
            group.namespace_id.clone(),
        ));
        let facet = FacetCountsBuilder::new(collection, key::OWNER)
            .filter(filter)
            .limit(MAX_LISTED_NAMESPACES)
            .exact(true);
        let response = crate::metrics::qdrant("facet", self.store.client().facet(facet))
            .await
            .map_err(|error| unavailable("facet", &error))?;
        let truncated = response.hits.len() as u64 >= MAX_LISTED_NAMESPACES;
        let mut left = group.points;
        let mut groups = Vec::with_capacity(response.hits.len());
        for hit in response.hits {
            if let Some(facet_value::Variant::StringValue(owner)) =
                hit.value.and_then(|value| value.variant)
                && !owner.is_empty()
            {
                left = left.saturating_sub(hit.count);
                groups.push(pb::OldKeyGroup {
                    points: hit.count,
                    owner,
                    ..group.clone()
                });
            }
        }
        if left > 0 {
            groups.push(pb::OldKeyGroup {
                points: left,
                ..group
            });
        }
        Ok((groups, truncated))
    }

    /// Every collection of every family, each opened through the store.
    async fn ready_collections(&self) -> Result<Vec<String>, Status> {
        let mut collections = Vec::new();
        for family in Family::ALL {
            collections.extend(self.store.ready_targets(family).await?);
        }
        Ok(collections)
    }

    /// Deletes the points `filter` selects in each collection.
    async fn delete_filter(&self, collections: &[String], filter: &Filter) -> Result<(), Status> {
        for collection in collections {
            crate::metrics::qdrant(
                "delete_points",
                self.store.client().delete_points(
                    DeletePointsBuilder::new(collection)
                        .points(filter.clone())
                        .wait(true),
                ),
            )
            .await
            .map_err(|error| unavailable("delete_points", &error))?;
        }
        Ok(())
    }

    /// Removes the number keys from the points `filter` selects.
    async fn remove_number_keys(&self, collection: &str, filter: &Filter) -> Result<(), Status> {
        crate::metrics::qdrant(
            "delete_payload",
            self.store.client().delete_payload(
                DeletePayloadPointsBuilder::new(collection, guid_keys::number_keys())
                    .points_selector(filter.clone())
                    .wait(true),
            ),
        )
        .await
        .map_err(|error| unavailable("delete_payload", &error))?;
        Ok(())
    }

    /// The exact number of points of `collection` that match `filter`.
    async fn count_where(&self, collection: &str, filter: &Filter) -> Result<u64, Status> {
        let counted = crate::metrics::qdrant(
            "count",
            self.store.client().count(
                CountPointsBuilder::new(collection)
                    .filter(filter.clone())
                    .exact(true),
            ),
        )
        .await
        .map_err(|error| unavailable("count", &error))?;
        Ok(counted.result.map_or(0, |result| result.count))
    }

    /// Moves one page of the plan's points, from `cursor`; the number written
    /// and where the next page starts (`None` at the end).
    async fn rewrite_page(
        &self,
        plan: &Plan,
        collection: &str,
        cursor: Option<PointId>,
        limit: u32,
    ) -> Result<(u64, Option<PointId>), Status> {
        let copy = matches!(plan.target, Target::Copy { .. });
        let mut scroll = ScrollPointsBuilder::new(collection)
            .filter(plan.old_points())
            .limit(limit)
            .with_payload(copy);
        // A copy needs the dense vector and the payload of each point. The
        // sparse BM25 vector is made again from the text, as a write makes it.
        scroll = if copy {
            scroll.with_vectors(with_vectors_selector::SelectorOptions::Include(
                VectorsSelector {
                    names: vec![DENSE_VECTOR.to_owned()],
                },
            ))
        } else {
            scroll.with_vectors(false)
        };
        if let Some(cursor) = cursor {
            scroll = scroll.offset(cursor);
        }
        let page = crate::metrics::qdrant("scroll", self.store.client().scroll(scroll))
            .await
            .map_err(|error| unavailable("scroll", &error))?;
        let written = if copy {
            self.copy_points(plan, collection, page.result).await?
        } else {
            self.stamp_points(plan, collection, page.result).await?
        };
        Ok((written, page.next_page_offset))
    }

    /// Writes `project_guid` onto the points, where they are. The write applies
    /// the plan's filter again, so a point deleted in between is skipped.
    async fn stamp_points(
        &self,
        plan: &Plan,
        collection: &str,
        points: Vec<RetrievedPoint>,
    ) -> Result<u64, Status> {
        let ids: Vec<PointId> = points.into_iter().filter_map(|point| point.id).collect();
        if ids.is_empty() {
            return Ok(0);
        }
        let count = ids.len() as u64;
        crate::metrics::qdrant(
            "set_payload",
            self.store.client().set_payload(
                SetPayloadPointsBuilder::new(collection, plan.stamp())
                    .points_selector(Filter::must([
                        Condition::from(plan.old_points()),
                        Condition::has_id(ids),
                    ]))
                    .wait(true),
            ),
        )
        .await
        .map_err(|error| unavailable("set_payload", &error))?;
        Ok(count)
    }

    /// Writes a copy of each point under the new keys. The vector is the stored
    /// one; nothing is embedded.
    async fn copy_points(
        &self,
        plan: &Plan,
        collection: &str,
        points: Vec<RetrievedPoint>,
    ) -> Result<u64, Status> {
        let bm25 = plan.group.family.layout().bm25;
        let mut copies = Vec::with_capacity(points.len());
        for point in points {
            let (Some(dense), Some(id)) = (dense_of(&point), plan.copied_id(&point.payload)) else {
                // A point with no dense vector is damaged. It is not copied, and
                // the comparison after the copy reports the difference.
                tracing::warn!(
                    point = point_id_text(point.id),
                    "a point without its dense vector is not copied"
                );
                continue;
            };
            let mut vectors =
                NamedVectors::default().add_vector(DENSE_VECTOR, Vector::new_dense(dense));
            let text = guid_keys::text_of(&point.payload, key::TEXT);
            if bm25 && !text.trim().is_empty() {
                vectors = vectors.add_vector(BM25_VECTOR, Document::new(text, BM25_MODEL));
            }
            copies.push(PointStruct::new(
                id.to_string(),
                vectors,
                plan.copied_payload(&point.payload),
            ));
        }
        if copies.is_empty() {
            return Ok(0);
        }
        self.upsert_points(collection, copies).await
    }
}

/// The stored dense vector of a point read with its vectors.
fn dense_of(point: &RetrievedPoint) -> Option<Vec<f32>> {
    match point.vectors.as_ref()?.get_vector_by_name(DENSE_VECTOR)? {
        vector_output::Vector::Dense(dense) => Some(dense.data),
        vector_output::Vector::Sparse(_) | vector_output::Vector::MultiDense(_) => None,
    }
}

/// The point a call starts after: empty is the start, anything else is the
/// `next_cursor` of the call before and must be a point id of this service (a
/// UUID).
fn cursor_of(text: &str) -> Result<Option<PointId>, Status> {
    if text.is_empty() {
        return Ok(None);
    }
    Uuid::parse_str(text)
        .ok()
        .filter(|uuid| uuid.hyphenated().to_string() == text)
        .map(|_| Some(PointId::from(text.to_owned())))
        .ok_or_else(|| {
            Status::invalid_argument("cursor must be the next_cursor of an earlier call")
        })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_cursor_is_empty_or_a_point_id() {
        assert!(cursor_of("").expect("start").is_none());
        let id = "3e3f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5e";
        let cursor = cursor_of(id).expect("a point id").expect("some");
        assert_eq!(point_id_text(Some(cursor)), id);
        for bad in [
            "x",
            "12",
            "3e3f8c1e-6c1a-4d8e-9b1a",
            "3E3F8C1E-6C1A-4D8E-9B1A-2F6D1C3E4A5E",
        ] {
            assert_eq!(
                cursor_of(bad).expect_err("not an id").code(),
                tonic::Code::InvalidArgument,
                "{bad}"
            );
        }
    }

    #[test]
    fn a_numeric_point_id_has_decimal_text() {
        assert_eq!(point_id_text(Some(PointId::from(42_u64))), "42");
        assert_eq!(point_id_text(None), "");
    }
}
