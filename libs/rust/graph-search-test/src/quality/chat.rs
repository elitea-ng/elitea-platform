//! The chat model: one HTTP call with a cache, at most N at a time, and a
//! brake.
//!
//! The model is shared with other people. The calls of a run hold a number
//! of permits (the settings' `chat_parallel`, never above 8); when the time a
//! call takes for each token written has doubled since the first calls of the
//! run, half the permits are held back until it is under one and a half
//! times that again. A failed call (network, 429, 5xx) is tried again after
//! a wait that grows; a refused request (4xx) is not.

use std::fmt::Write as _;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::sync::{OwnedSemaphorePermit, Semaphore};

use super::Res;
use super::cache::{Cache, digest_hex};
use super::settings::Settings;

/// Tries of one request before it is given up as transient.
const HTTP_TRIES: u32 = 6;
/// Seconds before a request is cut off.
const TIMEOUT_SECONDS: u64 = 900;
/// Calls that set the baseline of the brake.
const BASELINE_SAMPLES: u32 = 40;
/// A call with fewer tokens says little of the speed.
const MIN_TOKENS_FOR_SPEED: u64 = 200;

/// What one call asks for besides the prompt.
#[derive(Clone, Debug, PartialEq)]
pub struct Params {
    /// The reasoning effort (`low`, `medium`, `high`), empty for the model's own.
    pub effort: String,
    /// The most tokens written, reasoning included.
    pub max_tokens: u32,
    /// The temperature.
    pub temperature: f64,
    /// The sampling seed sent with the request; none for the model's own.
    /// Part of the cache key only when there is one.
    pub seed: Option<u64>,
}

/// An answer of the model, with what it cost. This is what the cache holds.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Reply {
    /// The text (empty when the model ran out of tokens while it reasoned).
    pub text: String,
    /// Why it stopped (`stop`, `length`).
    pub finish: String,
    /// Tokens of the prompt.
    pub prompt_tokens: u64,
    /// Tokens written, reasoning included.
    pub completion_tokens: u64,
    /// Of those, the tokens of reasoning.
    pub reasoning_tokens: u64,
    /// Seconds the successful request took.
    pub seconds: f64,
    /// Requests it took, failed ones included.
    pub http_attempts: u32,
}

/// Why a call gave no reply.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CallError {
    /// Another try may work.
    Transient(String),
    /// The request itself is refused.
    Persistent(String),
}

/// What the model has been asked in this process.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Totals {
    /// Requests sent (retries included).
    pub requests: u64,
    /// Answers read from the cache.
    pub cache_hits: u64,
    /// Requests that failed.
    pub failures: u64,
    /// Times the brake took permits.
    pub brakes: u64,
}

struct BrakeState {
    ewma: f64,
    baseline: f64,
    samples: u32,
    held: Option<OwnedSemaphorePermit>,
}

struct Inner {
    http: reqwest::Client,
    url: String,
    model: String,
    cache: Cache,
    permits: Arc<Semaphore>,
    size: u32,
    brake: Mutex<BrakeState>,
    requests: AtomicU64,
    cache_hits: AtomicU64,
    failures: AtomicU64,
    brakes: AtomicU64,
}

/// The chat client.
#[derive(Clone)]
pub struct Chat {
    inner: Arc<Inner>,
}

impl Chat {
    /// A client for the settings' chat endpoint.
    ///
    /// # Errors
    /// A message when the HTTP client cannot be built.
    pub fn new(settings: &Settings, cache: Cache) -> Res<Self> {
        let http = reqwest::Client::builder()
            .timeout(Duration::from_secs(TIMEOUT_SECONDS))
            .build()
            .map_err(|e| e.to_string())?;
        let size = u32::try_from(settings.chat_parallel).map_err(|e| e.to_string())?;
        Ok(Self {
            inner: Arc::new(Inner {
                http,
                url: settings.chat_url.trim_end_matches('/').to_owned(),
                model: settings.chat_model.clone(),
                cache,
                permits: Arc::new(Semaphore::new(settings.chat_parallel)),
                size,
                brake: Mutex::new(BrakeState {
                    ewma: 0.0,
                    baseline: 0.0,
                    samples: 0,
                    held: None,
                }),
                requests: AtomicU64::new(0),
                cache_hits: AtomicU64::new(0),
                failures: AtomicU64::new(0),
                brakes: AtomicU64::new(0),
            }),
        })
    }

    /// The model's name.
    #[must_use]
    pub fn model(&self) -> &str {
        &self.inner.model
    }

    /// What has been asked so far.
    #[must_use]
    pub fn totals(&self) -> Totals {
        Totals {
            requests: self.inner.requests.load(Ordering::Relaxed),
            cache_hits: self.inner.cache_hits.load(Ordering::Relaxed),
            failures: self.inner.failures.load(Ordering::Relaxed),
            brakes: self.inner.brakes.load(Ordering::Relaxed),
        }
    }

    /// Whether the cache already holds the reply to `prompt` for `step`.
    #[must_use]
    pub fn cached(&self, step: &str, prompt: &str, params: &Params) -> bool {
        let key = cache_key(&self.inner.model, step, prompt, params);
        self.inner.cache.get_json::<Reply>(step, &key).is_some()
    }

    /// The reply to `prompt` for `step`, from the cache or from the model.
    ///
    /// # Errors
    /// [`CallError`] when every try failed.
    pub async fn complete(
        &self,
        step: &str,
        prompt: &str,
        params: &Params,
    ) -> Result<Reply, CallError> {
        let key = cache_key(&self.inner.model, step, prompt, params);
        if let Some(reply) = self.inner.cache.get_json::<Reply>(step, &key) {
            self.inner.cache_hits.fetch_add(1, Ordering::Relaxed);
            return Ok(reply);
        }
        let reply = self.ask(prompt, params).await?;
        if let Err(message) = self.inner.cache.put_json(step, &key, &reply) {
            eprintln!("warning: the cache could not keep an answer: {message}");
        }
        Ok(reply)
    }

    async fn ask(&self, prompt: &str, params: &Params) -> Result<Reply, CallError> {
        let mut body = json!({
            "model": self.inner.model,
            "messages": [{"role": "user", "content": prompt}],
            "max_tokens": params.max_tokens,
            "temperature": params.temperature,
        });
        if !params.effort.is_empty() {
            body["reasoning_effort"] = json!(params.effort);
        }
        if let Some(seed) = params.seed {
            body["seed"] = json!(seed);
        }
        let mut last = CallError::Transient("no try was made".to_owned());
        for attempt in 1..=HTTP_TRIES {
            match self.once(&body).await {
                Ok(mut reply) => {
                    reply.http_attempts = attempt;
                    self.watch(&reply);
                    return Ok(reply);
                }
                Err(CallError::Persistent(message)) => {
                    self.inner.failures.fetch_add(1, Ordering::Relaxed);
                    return Err(CallError::Persistent(message));
                }
                Err(error) => {
                    self.inner.failures.fetch_add(1, Ordering::Relaxed);
                    last = error;
                    let wait = (5_u64 << attempt.min(5)).min(120);
                    tokio::time::sleep(Duration::from_secs(wait)).await;
                }
            }
        }
        Err(last)
    }

    async fn once(&self, body: &Value) -> Result<Reply, CallError> {
        let permit = Arc::clone(&self.inner.permits)
            .acquire_owned()
            .await
            .map_err(|e| CallError::Persistent(e.to_string()))?;
        self.inner.requests.fetch_add(1, Ordering::Relaxed);
        let started = Instant::now();
        let sent = self
            .inner
            .http
            .post(format!("{}/chat/completions", self.inner.url))
            .json(body)
            .send()
            .await;
        let response = match sent {
            Ok(response) => response,
            Err(error) => return Err(CallError::Transient(error.to_string())),
        };
        let status = response.status();
        let text = response
            .text()
            .await
            .map_err(|e| CallError::Transient(e.to_string()))?;
        drop(permit);
        let seconds = started.elapsed().as_secs_f64();
        if !status.is_success() {
            let message = format!(
                "http {status}: {}",
                text.chars().take(300).collect::<String>()
            );
            return if status.as_u16() == 429 || status.as_u16() == 408 || status.is_server_error() {
                Err(CallError::Transient(message))
            } else {
                Err(CallError::Persistent(message))
            };
        }
        let value: Value = serde_json::from_str(&text)
            .map_err(|e| CallError::Transient(format!("the reply is not JSON: {e}")))?;
        Ok(read_reply(&value, seconds))
    }

    /// Feeds the brake with the time of a call for each token it wrote.
    fn watch(&self, reply: &Reply) {
        if reply.completion_tokens < MIN_TOKENS_FOR_SPEED {
            return;
        }
        let tokens = f64::from(u32::try_from(reply.completion_tokens).unwrap_or(u32::MAX));
        let per_thousand = reply.seconds / tokens * 1000.0;
        let Ok(mut state) = self.inner.brake.lock() else {
            return;
        };
        state.samples = state.samples.saturating_add(1);
        state.ewma = if state.samples == 1 {
            per_thousand
        } else {
            state.ewma * 0.9 + per_thousand * 0.1
        };
        if state.samples == BASELINE_SAMPLES {
            state.baseline = state.ewma;
        }
        if state.baseline <= 0.0 {
            return;
        }
        if state.held.is_none() && state.ewma > 2.0 * state.baseline {
            let half = (self.inner.size / 2).max(1);
            if let Ok(permit) = Arc::clone(&self.inner.permits).try_acquire_many_owned(half) {
                state.held = Some(permit);
                self.inner.brakes.fetch_add(1, Ordering::Relaxed);
                eprintln!(
                    "brake: the model takes twice as long for a token; {half} permits held back"
                );
            }
        } else if state.held.is_some() && state.ewma < 1.5 * state.baseline {
            state.held = None;
            eprintln!("brake released");
        }
    }
}

/// The cache key of a call: the step, the model, the settings of the call and
/// the prompt.
fn cache_key(model: &str, step: &str, prompt: &str, params: &Params) -> String {
    let mut input = format!(
        "{}|{}|{}",
        params.effort, params.max_tokens, params.temperature
    );
    if let Some(seed) = params.seed {
        let _ = write!(input, "|seed={seed}");
    }
    digest_hex(&[step, model, &input, prompt])
}

/// Reads an OpenAI-style reply: the text, why it stopped and the tokens.
#[must_use]
pub fn read_reply(value: &Value, seconds: f64) -> Reply {
    let number = |path: &str| value.pointer(path).and_then(Value::as_u64).unwrap_or(0);
    let reasoning = number("/usage/reasoning_tokens")
        .max(number("/usage/completion_tokens_details/reasoning_tokens"));
    Reply {
        text: value
            .pointer("/choices/0/message/content")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_owned(),
        finish: value
            .pointer("/choices/0/finish_reason")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_owned(),
        prompt_tokens: number("/usage/prompt_tokens"),
        completion_tokens: number("/usage/completion_tokens"),
        reasoning_tokens: reasoning,
        seconds,
        http_attempts: 1,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_reply_is_read_with_its_tokens() {
        let value = json!({
            "choices": [{"message": {"content": "391", "reasoning_content": "x"}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 28, "completion_tokens": 49, "reasoning_tokens": 44,
                      "completion_tokens_details": {"reasoning_tokens": 44}}
        });
        let reply = read_reply(&value, 1.5);
        assert_eq!(reply.text, "391");
        assert_eq!(reply.finish, "stop");
        assert_eq!(
            (
                reply.prompt_tokens,
                reply.completion_tokens,
                reply.reasoning_tokens
            ),
            (28, 49, 44)
        );
    }

    #[test]
    fn a_reply_without_a_text_is_empty() {
        let value = json!({"choices": [{"message": {"content": null}, "finish_reason": "length"}], "usage": {}});
        let reply = read_reply(&value, 0.1);
        assert_eq!(reply.text, "");
        assert_eq!(reply.finish, "length");
    }

    #[test]
    fn the_reasoning_tokens_may_sit_in_the_details() {
        let value =
            json!({"choices": [], "usage": {"completion_tokens_details": {"reasoning_tokens": 7}}});
        assert_eq!(read_reply(&value, 0.0).reasoning_tokens, 7);
    }
}
