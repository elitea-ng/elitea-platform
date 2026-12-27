//! Every answer of a model, on disk, by a hash of what was asked.
//!
//! The key is the SHA-256 of the step, the model, the settings of the call
//! and the prompt, so a run that stops and starts again never pays twice and
//! a changed prompt or setting asks again. The cache lives outside the
//! repository, in a folder the caller names. A file is written whole and
//! renamed into place, so a stop never leaves half an answer.

use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};

use serde::Serialize;
use serde::de::DeserializeOwned;
use sha2::{Digest, Sha256};

use super::Res;

static TEMP: AtomicU64 = AtomicU64::new(0);

/// The SHA-256 of the parts, each followed by a zero byte, as lower-case hex.
#[must_use]
pub fn digest_hex(parts: &[&str]) -> String {
    let mut hasher = Sha256::new();
    for part in parts {
        hasher.update(part.as_bytes());
        hasher.update([0_u8]);
    }
    let mut out = String::with_capacity(64);
    for byte in hasher.finalize() {
        let _ = write!(out, "{byte:02x}");
    }
    out
}

/// The folder of the cache.
#[derive(Clone, Debug)]
pub struct Cache {
    root: PathBuf,
}

impl Cache {
    /// A cache in `root` (made when the first answer is written).
    #[must_use]
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Self { root: root.into() }
    }

    fn path(&self, step: &str, key: &str, extension: &str) -> PathBuf {
        let shard = key.get(..2).unwrap_or("00");
        self.root
            .join(step)
            .join(shard)
            .join(format!("{key}.{extension}"))
    }

    /// The answer of `step` under `key`, when there is one that reads.
    #[must_use]
    pub fn get_json<T: DeserializeOwned>(&self, step: &str, key: &str) -> Option<T> {
        let bytes = std::fs::read(self.path(step, key, "json")).ok()?;
        serde_json::from_slice(&bytes).ok()
    }

    /// Stores an answer.
    ///
    /// # Errors
    /// A message when the file cannot be written.
    pub fn put_json<T: Serialize>(&self, step: &str, key: &str, value: &T) -> Res<()> {
        let bytes = serde_json::to_vec(value).map_err(|e| e.to_string())?;
        write_whole(&self.path(step, key, "json"), &bytes)
    }

    /// A vector stored as little-endian `f32`.
    #[must_use]
    pub fn get_vector(&self, step: &str, key: &str) -> Option<Vec<f32>> {
        let bytes = std::fs::read(self.path(step, key, "f32")).ok()?;
        if bytes.is_empty() || !bytes.len().is_multiple_of(4) {
            return None;
        }
        Some(
            bytes
                .as_chunks::<4>()
                .0
                .iter()
                .map(|b| f32::from_le_bytes(*b))
                .collect(),
        )
    }

    /// Stores a vector.
    ///
    /// # Errors
    /// A message when the file cannot be written.
    pub fn put_vector(&self, step: &str, key: &str, vector: &[f32]) -> Res<()> {
        let mut bytes = Vec::with_capacity(vector.len() * 4);
        for x in vector {
            bytes.extend_from_slice(&x.to_le_bytes());
        }
        write_whole(&self.path(step, key, "f32"), &bytes)
    }
}

fn write_whole(path: &Path, bytes: &[u8]) -> Res<()> {
    let parent = path.parent().ok_or("a cache path has a folder")?;
    std::fs::create_dir_all(parent).map_err(|e| format!("{}: {e}", parent.display()))?;
    let unique = TEMP.fetch_add(1, Ordering::Relaxed);
    let temp = parent.join(format!(".tmp-{}-{unique}", std::process::id()));
    std::fs::write(&temp, bytes).map_err(|e| format!("{}: {e}", temp.display()))?;
    std::fs::rename(&temp, path).map_err(|e| format!("{}: {e}", path.display()))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn folder(name: &str) -> PathBuf {
        let dir =
            std::env::temp_dir().join(format!("graphtest-cache-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        dir
    }

    #[test]
    fn the_key_depends_on_every_part() {
        let a = digest_hex(&["step", "model", "input", "prompt"]);
        assert_eq!(a.len(), 64);
        assert_eq!(a, digest_hex(&["step", "model", "input", "prompt"]));
        for changed in [
            ["other", "model", "input", "prompt"],
            ["step", "other", "input", "prompt"],
            ["step", "model", "other", "prompt"],
            ["step", "model", "input", "other"],
        ] {
            assert_ne!(a, digest_hex(&changed));
        }
        // the zero byte keeps ("ab", "c") apart from ("a", "bc")
        assert_ne!(digest_hex(&["ab", "c"]), digest_hex(&["a", "bc"]));
    }

    #[test]
    fn an_answer_comes_back_and_a_missing_one_does_not() {
        let dir = folder("json");
        let cache = Cache::new(&dir);
        let key = digest_hex(&["k"]);
        assert!(cache.get_json::<Vec<u32>>("step", &key).is_none());
        cache
            .put_json("step", &key, &vec![1_u32, 2, 3])
            .expect("put");
        assert_eq!(
            cache.get_json::<Vec<u32>>("step", &key),
            Some(vec![1, 2, 3])
        );
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn a_vector_comes_back_exactly() {
        let dir = folder("vec");
        let cache = Cache::new(&dir);
        let key = digest_hex(&["v"]);
        cache
            .put_vector("embed", &key, &[0.5, -1.25, 3.0])
            .expect("put");
        assert_eq!(cache.get_vector("embed", &key), Some(vec![0.5, -1.25, 3.0]));
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn a_broken_file_reads_as_a_miss() {
        let dir = folder("broken");
        let cache = Cache::new(&dir);
        let key = digest_hex(&["b"]);
        let path = cache.path("step", &key, "json");
        std::fs::create_dir_all(path.parent().expect("parent")).expect("dir");
        std::fs::write(&path, b"{not json").expect("write");
        assert!(cache.get_json::<Vec<u32>>("step", &key).is_none());
        let _ = std::fs::remove_dir_all(&dir);
    }
}
