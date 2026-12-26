//! The Qdrant side: create, load and drop the test collection, and the reads
//! the search needs. Nothing here takes a collection name as text: every
//! call takes a [`TestCollection`], and the client is made from an explicit
//! [`Address`].

use std::time::{Duration, Instant};

use qdrant_client::qdrant::point_id::PointIdOptions;
use qdrant_client::qdrant::{
    CollectionStatus, CreateCollectionBuilder, CreateFieldIndexCollectionBuilder, Datatype,
    DeleteCollectionBuilder, Distance, Document, FieldType, Filter, HnswConfigDiffBuilder,
    KeywordIndexParamsBuilder, Modifier, PointId, PointStruct, PrefetchQueryBuilder,
    QuantizationType, Query, QueryPointsBuilder, Rrf, ScalarQuantizationBuilder,
    ScrollPointsBuilder, SparseVectorParamsBuilder, SparseVectorsConfigBuilder,
    UpsertPointsBuilder, VectorParamsBuilder, VectorsConfigBuilder,
};
use qdrant_client::{Payload, Qdrant};
use serde_json::Value;

use crate::error::Error;
use crate::layout::{Address, BM25, BM25_MODEL, DENSE, KEYWORD_INDEXES, TestCollection, key};
use crate::model::{Graph, Scope};
use crate::points::graph_points;

/// The k of reciprocal rank fusion (the product's).
const RRF_K: u32 = 60;
/// The most points one read returns.
const MAX_READ: u64 = 1000;
/// Seconds before a call gives up.
const TIMEOUT_SECONDS: u64 = 120;
/// Time between two looks at the state of the index.
const INDEX_POLL: Duration = Duration::from_secs(2);
/// Looks in a row that must find the index ready: between two passes of the
/// optimizer the collection is green for a moment.
const INDEX_READY_LOOKS: u32 = 5;

/// How far Qdrant has indexed a collection.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct IndexState {
    /// No optimization runs or waits.
    pub ready: bool,
    /// Points in the collection.
    pub points: u64,
    /// Vectors that have an index.
    pub indexed_vectors: u64,
}

/// A point read back: its id, its score, and its payload as JSON.
#[derive(Clone, Debug, PartialEq)]
pub struct Hit {
    /// The point id.
    pub id: String,
    /// The score of the read that found it (cosine for a dense read, the
    /// fused score for a hybrid one, 0 for a scroll).
    pub score: f32,
    /// The payload.
    pub payload: Value,
}

impl Hit {
    /// A text field of the payload, empty when absent.
    #[must_use]
    pub fn text(&self, name: &str) -> String {
        self.payload
            .get(name)
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned()
    }

    /// A list of texts of the payload, empty when absent.
    #[must_use]
    pub fn list(&self, name: &str) -> Vec<String> {
        self.payload
            .get(name)
            .and_then(Value::as_array)
            .map(|items| {
                items
                    .iter()
                    .filter_map(|item| item.as_str().map(str::to_owned))
                    .collect()
            })
            .unwrap_or_default()
    }
}

/// The client.
pub struct Store {
    client: Qdrant,
}

impl Store {
    /// A client for the Qdrant at `address`.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the client cannot be built.
    pub fn connect(address: &Address) -> Result<Self, Error> {
        let client = Qdrant::from_url(address.as_str())
            .skip_compatibility_check()
            .timeout(Duration::from_secs(TIMEOUT_SECONDS))
            .build()
            .map_err(|error| Error::qdrant("connect", &error))?;
        Ok(Self { client })
    }

    /// Whether the collection exists.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the call fails.
    pub async fn exists(&self, collection: &TestCollection) -> Result<bool, Error> {
        let name = collection.as_str().to_owned();
        self.client
            .collection_exists(&name)
            .await
            .map_err(|error| Error::qdrant("collection_exists", &error))
    }

    /// Creates the collection with the product's settings (a float16 dense
    /// vector on disk with an int8 copy in RAM, a BM25 sparse vector with
    /// IDF, per-tenant HNSW) and every payload index the filters need. It
    /// does nothing when the collection exists.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a call fails.
    pub async fn create(&self, collection: &TestCollection, dimension: u32) -> Result<(), Error> {
        if self.exists(collection).await? {
            return Ok(());
        }
        let mut vectors = VectorsConfigBuilder::default();
        vectors.add_named_vector_params(
            DENSE,
            VectorParamsBuilder::new(u64::from(dimension), Distance::Cosine)
                .datatype(Datatype::Float16)
                .on_disk(true),
        );
        let mut sparse = SparseVectorsConfigBuilder::default();
        sparse.add_named_vector_params(
            BM25,
            SparseVectorParamsBuilder::default().modifier(Modifier::Idf),
        );
        let definition = CreateCollectionBuilder::new(collection.as_str())
            .vectors_config(vectors)
            .sparse_vectors_config(sparse)
            .hnsw_config(HnswConfigDiffBuilder::default().m(0).payload_m(16))
            .quantization_config(
                ScalarQuantizationBuilder::default()
                    .r#type(QuantizationType::Int8.into())
                    .always_ram(true),
            );
        self.client
            .create_collection(definition)
            .await
            .map_err(|error| Error::qdrant("create_collection", &error))?;
        self.create_indexes(collection).await
    }

    async fn create_indexes(&self, collection: &TestCollection) -> Result<(), Error> {
        let tenant = CreateFieldIndexCollectionBuilder::new(
            collection.as_str(),
            key::PROJECT,
            FieldType::Keyword,
        )
        .field_index_params(KeywordIndexParamsBuilder::default().is_tenant(true));
        self.client
            .create_field_index(tenant.wait(true))
            .await
            .map_err(|error| Error::qdrant("create_field_index", &error))?;
        for field in KEYWORD_INDEXES {
            let index = CreateFieldIndexCollectionBuilder::new(
                collection.as_str(),
                field,
                FieldType::Keyword,
            );
            self.client
                .create_field_index(index.wait(true))
                .await
                .map_err(|error| Error::qdrant("create_field_index", &error))?;
        }
        Ok(())
    }

    /// Deletes the collection, if it exists.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a call fails.
    pub async fn drop_collection(&self, collection: &TestCollection) -> Result<(), Error> {
        if !self.exists(collection).await? {
            return Ok(());
        }
        self.client
            .delete_collection(DeleteCollectionBuilder::new(collection.as_str()))
            .await
            .map_err(|error| Error::qdrant("delete_collection", &error))?;
        Ok(())
    }

    /// Writes points and waits until they are searchable.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the call fails.
    pub async fn upsert(
        &self,
        collection: &TestCollection,
        points: Vec<PointStruct>,
    ) -> Result<(), Error> {
        self.client
            .upsert_points(UpsertPointsBuilder::new(collection.as_str(), points).wait(true))
            .await
            .map_err(|error| Error::qdrant("upsert_points", &error))?;
        Ok(())
    }

    /// Writes a graph: its points are the deterministic ones of
    /// [`graph_points`], so loading it twice changes nothing.
    ///
    /// # Errors
    /// [`Error::Invalid`] for a bad record, [`Error::Qdrant`] when a call
    /// fails.
    pub async fn load(
        &self,
        collection: &TestCollection,
        scope: &Scope,
        graph: &Graph,
    ) -> Result<usize, Error> {
        let points = graph_points(scope, graph)?;
        let count = points.len();
        if points.is_empty() {
            return Ok(0);
        }
        self.upsert(collection, points).await?;
        Ok(count)
    }

    /// The state of the collection's index.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the call fails.
    pub async fn index_state(&self, collection: &TestCollection) -> Result<IndexState, Error> {
        let info = self
            .client
            .collection_info(collection.as_str())
            .await
            .map_err(|error| Error::qdrant("collection_info", &error))?
            .result
            .ok_or_else(|| Error::qdrant("collection_info", &"no result"))?;
        Ok(IndexState {
            ready: info.status() == CollectionStatus::Green,
            points: info.points_count.unwrap_or(0),
            indexed_vectors: info.indexed_vectors_count.unwrap_or(0),
        })
    }

    /// Waits until Qdrant has finished indexing. A write returns when its
    /// points are searchable, long before they are indexed; until then a
    /// search reads them one by one, and its latency says nothing.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a call fails or `patience` is over.
    pub async fn wait_indexed(
        &self,
        collection: &TestCollection,
        patience: Duration,
    ) -> Result<IndexState, Error> {
        let started = Instant::now();
        let mut looks = 0;
        loop {
            let state = self.index_state(collection).await?;
            looks = if state.ready { looks + 1 } else { 0 };
            if looks >= INDEX_READY_LOOKS {
                return Ok(state);
            }
            if started.elapsed() > patience {
                return Err(Error::qdrant(
                    "indexing",
                    &format!("not ready in time: {state:?}"),
                ));
            }
            tokio::time::sleep(INDEX_POLL).await;
        }
    }

    /// Hybrid search: the dense vector and the BM25 text, each over
    /// `prefetch` candidates of `filter`, fused by reciprocal rank. One call.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the call fails.
    pub async fn hybrid(
        &self,
        collection: &TestCollection,
        vector: &[f32],
        text: &str,
        filter: &Filter,
        limit: u64,
    ) -> Result<Vec<Hit>, Error> {
        let prefetch = limit.saturating_mul(4).min(MAX_READ);
        let dense = PrefetchQueryBuilder::default()
            .query(Query::new_nearest(vector.to_vec()))
            .using(DENSE)
            .filter(filter.clone())
            .limit(prefetch);
        let lexical = PrefetchQueryBuilder::default()
            .query(Query::new_nearest(Document::new(text, BM25_MODEL)))
            .using(BM25)
            .filter(filter.clone())
            .limit(prefetch);
        let query = QueryPointsBuilder::new(collection.as_str())
            .add_prefetch(dense)
            .add_prefetch(lexical)
            .query(Query::new_rrf(Rrf {
                k: Some(RRF_K),
                weights: vec![1.0, 1.0],
            }))
            .filter(filter.clone())
            .limit(limit.min(MAX_READ))
            .with_payload(true);
        self.run_query(query).await
    }

    /// Dense search over the points of `filter`: one filtered read, ranked by
    /// cosine.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the call fails.
    pub async fn nearest(
        &self,
        collection: &TestCollection,
        vector: &[f32],
        filter: &Filter,
        limit: u64,
    ) -> Result<Vec<Hit>, Error> {
        let query = QueryPointsBuilder::new(collection.as_str())
            .query(Query::new_nearest(vector.to_vec()))
            .using(DENSE)
            .filter(filter.clone())
            .limit(limit.min(MAX_READ))
            .with_payload(true);
        self.run_query(query).await
    }

    async fn run_query(&self, query: QueryPointsBuilder) -> Result<Vec<Hit>, Error> {
        let response = self
            .client
            .query(query)
            .await
            .map_err(|error| Error::qdrant("query", &error))?;
        Ok(response
            .result
            .into_iter()
            .map(|point| hit(point.id, point.score, point.payload))
            .collect())
    }

    /// The points of `filter`, by scroll (no ranking), at most 1000.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the call fails.
    pub async fn scroll(
        &self,
        collection: &TestCollection,
        filter: &Filter,
    ) -> Result<Vec<Hit>, Error> {
        let response = self
            .client
            .scroll(
                ScrollPointsBuilder::new(collection.as_str())
                    .filter(filter.clone())
                    .limit(1000_u32)
                    .with_payload(true),
            )
            .await
            .map_err(|error| Error::qdrant("scroll", &error))?;
        Ok(response
            .result
            .into_iter()
            .map(|point| hit(point.id, 0.0, point.payload))
            .collect())
    }
}

fn hit(
    id: Option<PointId>,
    score: f32,
    payload: std::collections::HashMap<String, qdrant_client::qdrant::Value>,
) -> Hit {
    let id = match id.and_then(|id| id.point_id_options) {
        Some(PointIdOptions::Uuid(text)) => text,
        Some(PointIdOptions::Num(number)) => number.to_string(),
        None => String::new(),
    };
    Hit {
        id,
        score,
        payload: Value::from(Payload::from(payload)),
    }
}
