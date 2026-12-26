//! The embedding model: texts to unit vectors, each cached by its text.
//!
//! The model is asymmetric (Qwen3-Embedding): a question is sent as
//! `Instruct: <task>\nQuery:<question>` and a passage as it is, the way the
//! product's own query text is made (`inventory-core`'s `query_text`). Whether
//! the instruction is used is a setting, tried on the tuning split.

use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;

use serde_json::{Value, json};
use tokio::sync::Semaphore;
use tokio::task::JoinSet;

use super::Res;
use super::cache::{Cache, digest_hex};
use super::settings::Settings;

/// Characters of a text sent to the model; a longer one is cut.
const MAX_CHARS: usize = 6000;
/// Tries of one request.
const TRIES: u32 = 6;

/// What a text is for.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Role {
    /// A passage, entity or fact that is searched.
    Document,
    /// A question that searches.
    Query,
}

impl Role {
    const fn name(self) -> &'static str {
        match self {
            Self::Document => "document",
            Self::Query => "query",
        }
    }
}

struct Inner {
    http: reqwest::Client,
    url: String,
    model: String,
    dimension: usize,
    batch: usize,
    cache: Cache,
    permits: Arc<Semaphore>,
    requests: AtomicU64,
    texts: AtomicU64,
}

/// The embedding client.
#[derive(Clone)]
pub struct Embedder {
    inner: Arc<Inner>,
}

/// The text a question is embedded from.
#[must_use]
pub fn query_text(settings: &Settings, question: &str) -> String {
    if settings.query_instruction {
        format!("Instruct: {}\nQuery:{question}", settings.query_task)
    } else {
        question.to_owned()
    }
}

impl Embedder {
    /// A client for the settings' embedding endpoint.
    ///
    /// # Errors
    /// A message when the HTTP client cannot be built.
    pub fn new(settings: &Settings, cache: Cache) -> Res<Self> {
        let http = reqwest::Client::builder()
            .timeout(Duration::from_secs(300))
            .build()
            .map_err(|e| e.to_string())?;
        Ok(Self {
            inner: Arc::new(Inner {
                http,
                url: settings.embed_url.trim_end_matches('/').to_owned(),
                model: settings.embed_model.clone(),
                dimension: usize::try_from(settings.dimension).map_err(|e| e.to_string())?,
                batch: settings.embed_batch,
                cache,
                permits: Arc::new(Semaphore::new(settings.embed_parallel)),
                requests: AtomicU64::new(0),
                texts: AtomicU64::new(0),
            }),
        })
    }

    /// Requests sent and texts embedded by the model (not by the cache).
    #[must_use]
    pub fn totals(&self) -> (u64, u64) {
        (
            self.inner.requests.load(Ordering::Relaxed),
            self.inner.texts.load(Ordering::Relaxed),
        )
    }

    fn key(&self, role: Role, text: &str) -> String {
        digest_hex(&["embed", &self.inner.model, role.name(), &cut(text)])
    }

    /// One unit vector for each text, in order.
    ///
    /// # Errors
    /// A message when the model fails after every try or answers with a
    /// vector of the wrong length.
    pub async fn embed(&self, role: Role, texts: &[String]) -> Res<Vec<Vec<f32>>> {
        let mut out: Vec<Option<Vec<f32>>> = vec![None; texts.len()];
        let mut missing: Vec<(String, String)> = Vec::new();
        let mut seen = std::collections::BTreeSet::new();
        for (i, text) in texts.iter().enumerate() {
            let key = self.key(role, text);
            if let Some(vector) = self.inner.cache.get_vector("embed", &key) {
                out[i] = Some(vector);
            } else if seen.insert(key.clone()) {
                missing.push((key, cut(text)));
            }
        }
        let mut jobs: JoinSet<Res<()>> = JoinSet::new();
        for group in missing.chunks(self.inner.batch.max(1)) {
            let group: Vec<(String, String)> = group.to_vec();
            let this = self.clone();
            jobs.spawn(async move { this.fetch(&group).await });
        }
        while let Some(done) = jobs.join_next().await {
            done.map_err(|e| e.to_string())??;
        }
        for (i, text) in texts.iter().enumerate() {
            if out[i].is_none() {
                let key = self.key(role, text);
                out[i] = self.inner.cache.get_vector("embed", &key);
            }
        }
        out.into_iter()
            .enumerate()
            .map(|(i, v)| v.ok_or_else(|| format!("no vector for text {i}")))
            .collect()
    }

    async fn fetch(&self, group: &[(String, String)]) -> Res<()> {
        let inputs: Vec<&str> = group.iter().map(|(_, text)| text.as_str()).collect();
        let body = json!({"model": self.inner.model, "input": inputs});
        let mut last = String::new();
        for attempt in 1..=TRIES {
            match self.once(&body, group.len()).await {
                Ok(vectors) => {
                    for ((key, _), vector) in group.iter().zip(vectors) {
                        self.inner.cache.put_vector("embed", key, &vector)?;
                    }
                    self.inner
                        .texts
                        .fetch_add(u64::try_from(group.len()).unwrap_or(0), Ordering::Relaxed);
                    return Ok(());
                }
                Err(message) => {
                    last = message;
                    let wait = (3_u64 << attempt.min(5)).min(90);
                    tokio::time::sleep(Duration::from_secs(wait)).await;
                }
            }
        }
        Err(format!("the embedding model failed: {last}"))
    }

    async fn once(&self, body: &Value, expected: usize) -> Res<Vec<Vec<f32>>> {
        let permit = Arc::clone(&self.inner.permits)
            .acquire_owned()
            .await
            .map_err(|e| e.to_string())?;
        self.inner.requests.fetch_add(1, Ordering::Relaxed);
        let response = self
            .inner
            .http
            .post(format!("{}/embeddings", self.inner.url))
            .json(body)
            .send()
            .await
            .map_err(|e| e.to_string())?;
        let status = response.status();
        let text = response.text().await.map_err(|e| e.to_string())?;
        drop(permit);
        if !status.is_success() {
            return Err(format!(
                "http {status}: {}",
                text.chars().take(300).collect::<String>()
            ));
        }
        let value: Value = serde_json::from_str(&text).map_err(|e| e.to_string())?;
        read_vectors(&value, expected, self.inner.dimension)
    }
}

/// A text as it is sent: cut to [`MAX_CHARS`] characters.
fn cut(text: &str) -> String {
    text.chars().take(MAX_CHARS).collect()
}

/// The vectors of an embeddings reply, in the order of the inputs, scaled to
/// length 1.
///
/// # Errors
/// A message when the reply does not hold `expected` vectors of `dimension`.
pub fn read_vectors(value: &Value, expected: usize, dimension: usize) -> Res<Vec<Vec<f32>>> {
    let data = value
        .get("data")
        .and_then(Value::as_array)
        .ok_or("the reply has no data")?;
    if data.len() != expected {
        return Err(format!("{} vectors for {expected} texts", data.len()));
    }
    let mut slots: Vec<Option<Vec<f32>>> = vec![None; expected];
    for (position, item) in data.iter().enumerate() {
        let index = item
            .get("index")
            .and_then(Value::as_u64)
            .and_then(|n| usize::try_from(n).ok())
            .unwrap_or(position);
        let raw = item.get("embedding").ok_or("an item has no embedding")?;
        let vector: Vec<f32> = serde_json::from_value(raw.clone())
            .map_err(|e| format!("an embedding is not a list of numbers: {e}"))?;
        if vector.len() != dimension {
            return Err(format!(
                "a vector of {} numbers, {dimension} expected",
                vector.len()
            ));
        }
        let slot = slots.get_mut(index).ok_or("an index is out of range")?;
        *slot = Some(unit(vector));
    }
    slots
        .into_iter()
        .map(|v| v.ok_or_else(|| "an index is missing".to_owned()))
        .collect()
}

/// The vector scaled to length 1 (a zero vector stays zero).
#[must_use]
pub fn unit(mut vector: Vec<f32>) -> Vec<f32> {
    let norm = vector.iter().map(|x| x * x).sum::<f32>().sqrt();
    if norm > 0.0 {
        for x in &mut vector {
            *x /= norm;
        }
    }
    vector
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_question_gets_the_instruction_when_the_setting_says_so() {
        let on = Settings {
            query_instruction: true,
            query_task: "find it".to_owned(),
            ..Settings::default()
        };
        assert_eq!(query_text(&on, "why?"), "Instruct: find it\nQuery:why?");
        let off = Settings {
            query_instruction: false,
            ..Settings::default()
        };
        assert_eq!(query_text(&off, "why?"), "why?");
    }

    #[test]
    fn vectors_come_back_in_the_order_of_their_index_and_with_length_one() {
        let value = json!({"data": [
            {"index": 1, "embedding": [0.0, 2.0]},
            {"index": 0, "embedding": [3.0, 4.0]},
        ]});
        let vectors = read_vectors(&value, 2, 2).expect("vectors");
        assert!((vectors[0][0] - 0.6).abs() < 1e-6);
        assert!((vectors[0][1] - 0.8).abs() < 1e-6);
        assert!((vectors[1][1] - 1.0).abs() < 1e-6);
    }

    #[test]
    fn a_wrong_count_or_length_is_refused() {
        let value = json!({"data": [{"index": 0, "embedding": [1.0, 2.0]}]});
        assert!(read_vectors(&value, 2, 2).is_err());
        assert!(read_vectors(&value, 1, 3).is_err());
        assert!(read_vectors(&json!({}), 1, 2).is_err());
    }

    #[test]
    fn a_long_text_is_cut() {
        assert_eq!(cut(&"a".repeat(MAX_CHARS + 50)).chars().count(), MAX_CHARS);
    }
}
