//! The code peek's short-lived checkouts (#3994 L1): one checkout per
//! (project, repository, commit), kept for [`TTL`] so a reader opening
//! several citations of one wiki fetches the commit once.
//!
//! * **One fetch per commit.** Concurrent reads of the same commit share one
//!   fetch: the first starts it, the others wait for it. A fetch that fails
//!   (or is stopped) is not kept; the next read fetches again.
//! * **Bounded.** A checkout lives [`TTL`] after it was fetched; the cache
//!   holds at most [`MAX_BYTES`] of checked-out files, and the oldest
//!   checkouts go first when a new one passes it. An entry leaves the cache
//!   at once; its files are removed when the last read using them ends.
//! * **Scratch only.** Every checkout is a folder under one scratch
//!   directory, emptied when the cache is created (the engine's start) and
//!   folder by folder on expiry. Nothing of it is a store: the next start
//!   finds nothing.
//!
//! Only a pinned commit is cached: a branch head moves, so it is fetched for
//! each read.

use crate::errors::EngineError;
use std::collections::HashMap;
use std::future::Future;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};
use tokio::sync::OnceCell;

/// How long a checkout is kept after its fetch.
pub const TTL: Duration = Duration::from_mins(10);
/// The most bytes of checked-out files the cache keeps.
pub const MAX_BYTES: u64 = 2 * 1024 * 1024 * 1024;

/// One kept checkout. Its folder is removed when the last holder drops it.
#[derive(Debug)]
pub struct Checkout {
    /// The working tree.
    pub path: PathBuf,
    /// The commit checked out.
    pub commit: String,
    /// The folder the fetch wrote (removed on drop).
    folder: PathBuf,
    bytes: u64,
    fetched: Instant,
}

impl Checkout {
    /// A checkout of `commit` at `path`, fetched into `folder` (`bytes` of
    /// files).
    #[must_use]
    pub fn new(path: PathBuf, commit: String, folder: PathBuf, bytes: u64) -> Self {
        Self {
            path,
            commit,
            folder,
            bytes,
            fetched: Instant::now(),
        }
    }
}

impl Drop for Checkout {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.folder);
    }
}

type Slot = Arc<OnceCell<Arc<Checkout>>>;

/// The cache.
#[derive(Debug)]
pub struct CheckoutCache {
    root: PathBuf,
    ttl: Duration,
    max_bytes: u64,
    slots: Mutex<HashMap<String, Slot>>,
    next: AtomicU64,
}

impl CheckoutCache {
    /// A cache under `root`, emptied now: a checkout a previous process left
    /// there is removed.
    #[must_use]
    pub fn new(root: PathBuf, ttl: Duration, max_bytes: u64) -> Self {
        let _ = std::fs::remove_dir_all(&root);
        Self {
            root,
            ttl,
            max_bytes,
            slots: Mutex::new(HashMap::new()),
            next: AtomicU64::new(0),
        }
    }

    /// A folder for a new fetch, under the cache's root.
    #[must_use]
    pub fn folder(&self) -> PathBuf {
        self.root
            .join(format!("c-{}", self.next.fetch_add(1, Ordering::Relaxed)))
    }

    /// The root every checkout is under.
    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, HashMap<String, Slot>> {
        self.slots
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Drop the expired checkouts, then the oldest while the cache holds
    /// more than its bound (never `keep`).
    fn sweep(&self, keep: Option<&str>) {
        let mut slots = self.lock();
        let now = Instant::now();
        slots.retain(|_, slot| {
            slot.get()
                .is_none_or(|kept| now.duration_since(kept.fetched) < self.ttl)
        });
        loop {
            let held: u64 = slots
                .values()
                .filter_map(|s| s.get())
                .map(|c| c.bytes)
                .sum();
            if held <= self.max_bytes {
                break;
            }
            let oldest = slots
                .iter()
                .filter(|(key, slot)| Some(key.as_str()) != keep && slot.get().is_some())
                .min_by_key(|(_, slot)| slot.get().map(|c| c.fetched))
                .map(|(key, _)| key.clone());
            let Some(oldest) = oldest else {
                break;
            };
            slots.remove(&oldest);
        }
    }

    /// The checkout kept under `key`, else the one `fetch` makes (shared
    /// with every concurrent caller of the same key).
    ///
    /// # Errors
    ///
    /// The fetch's failure; nothing is kept then.
    pub async fn get_or_fetch<F, Fut>(
        &self,
        key: &str,
        fetch: F,
    ) -> Result<Arc<Checkout>, EngineError>
    where
        F: FnOnce() -> Fut,
        Fut: Future<Output = Result<Checkout, EngineError>>,
    {
        self.sweep(None);
        let slot = Arc::clone(self.lock().entry(key.to_owned()).or_default());
        let fetched = slot
            .get_or_try_init(|| async { fetch().await.map(Arc::new) })
            .await
            .cloned();
        match fetched {
            Ok(checkout) => {
                self.sweep(Some(key));
                Ok(checkout)
            }
            Err(error) => {
                let mut slots = self.lock();
                if slots
                    .get(key)
                    .is_some_and(|kept| Arc::ptr_eq(kept, &slot) && kept.get().is_none())
                {
                    slots.remove(key);
                }
                Err(error)
            }
        }
    }

    /// The keys kept now (tests).
    #[must_use]
    pub fn keys(&self) -> Vec<String> {
        let mut keys: Vec<String> = self
            .lock()
            .iter()
            .filter(|(_, slot)| slot.get().is_some())
            .map(|(key, _)| key.clone())
            .collect();
        keys.sort();
        keys
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::errors::ErrorType;
    use std::sync::atomic::AtomicUsize;

    fn root(name: &str) -> PathBuf {
        std::env::temp_dir().join(format!("dw-source-cache-{name}-{}", std::process::id()))
    }

    fn checkout(cache: &CheckoutCache, bytes: u64) -> Checkout {
        let folder = cache.folder();
        std::fs::create_dir_all(&folder).unwrap();
        Checkout::new(folder.clone(), "c".into(), folder, bytes)
    }

    #[tokio::test]
    async fn concurrent_reads_of_one_commit_share_one_fetch() {
        let cache = Arc::new(CheckoutCache::new(root("share"), TTL, MAX_BYTES));
        let fetches = Arc::new(AtomicUsize::new(0));
        let mut readers = Vec::new();
        for _ in 0..4 {
            let (cache, fetches) = (Arc::clone(&cache), Arc::clone(&fetches));
            readers.push(tokio::spawn(async move {
                cache
                    .get_or_fetch("p/repo/c", || async {
                        fetches.fetch_add(1, Ordering::SeqCst);
                        tokio::time::sleep(Duration::from_millis(50)).await;
                        Ok(checkout(&cache, 10))
                    })
                    .await
                    .map(|c| c.path.clone())
            }));
        }
        let mut paths = Vec::new();
        for reader in readers {
            paths.push(reader.await.unwrap().unwrap());
        }
        assert_eq!(fetches.load(Ordering::SeqCst), 1);
        assert!(paths.windows(2).all(|p| p[0] == p[1]));
        assert_eq!(cache.keys(), ["p/repo/c"]);
        let _ = std::fs::remove_dir_all(cache.root());
    }

    #[tokio::test]
    async fn a_failed_fetch_is_not_kept_and_an_expired_one_is_removed() {
        let cache = CheckoutCache::new(root("expire"), Duration::from_millis(30), MAX_BYTES);
        let failed = cache
            .get_or_fetch("k", || async {
                Err(EngineError::new(ErrorType::Runtime, "no"))
            })
            .await;
        assert!(failed.is_err());
        assert_eq!(cache.keys(), [] as [String; 0]);
        let kept = cache
            .get_or_fetch("k", || async { Ok(checkout(&cache, 1)) })
            .await
            .unwrap();
        let folder = kept.folder.clone();
        drop(kept);
        assert!(folder.exists());
        tokio::time::sleep(Duration::from_millis(60)).await;
        let _ = cache
            .get_or_fetch("other", || async { Ok(checkout(&cache, 1)) })
            .await;
        assert_eq!(cache.keys(), ["other"]);
        assert!(!folder.exists(), "an expired checkout's files are removed");
        let _ = std::fs::remove_dir_all(cache.root());
    }

    #[tokio::test]
    async fn the_oldest_goes_when_the_cache_passes_its_bound() {
        let cache = CheckoutCache::new(root("bound"), TTL, 100);
        let _ = cache
            .get_or_fetch("a", || async { Ok(checkout(&cache, 60)) })
            .await;
        let _ = cache
            .get_or_fetch("b", || async { Ok(checkout(&cache, 60)) })
            .await;
        assert_eq!(cache.keys(), ["b"]);
        // A checkout larger than the bound is still served, alone.
        let big = cache
            .get_or_fetch("c", || async { Ok(checkout(&cache, 500)) })
            .await;
        assert!(big.is_ok());
        assert_eq!(cache.keys(), ["c"]);
        let _ = std::fs::remove_dir_all(cache.root());
    }

    #[test]
    fn a_new_cache_empties_its_root() {
        let dir = root("start");
        std::fs::create_dir_all(dir.join("c-left-over")).unwrap();
        let cache = CheckoutCache::new(dir.clone(), TTL, MAX_BYTES);
        assert!(!dir.join("c-left-over").exists());
        assert_eq!(cache.root(), dir);
    }
}
