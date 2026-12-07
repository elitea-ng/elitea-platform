//! Non-secret app state kept in the app config directory: which deployment is
//! connected, and the server-driven client policy last received.
//!
//! Nothing secret is written here (see `store.rs`). The files are plain JSON so
//! a person can read what the app remembers.

use std::fs;
use std::path::PathBuf;

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::error::HostError;

const SETTINGS_FILE: &str = "settings.json";
const POLICY_FILE: &str = "client-policy.json";

/// The default OAuth client id the deployment must register for this app
/// (ADR-0025 decision 3). Override with `ELITEA_DESKTOP_CLIENT_ID` at build
/// time or at run time, or `client_id` in `settings.json`.
pub const DEFAULT_CLIENT_ID: &str = "desktop";

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct Settings {
    pub origin: Option<String>,
    pub display_name: Option<String>,
    /// Overrides the default client id; the deployment registers whichever it expects.
    pub client_id: Option<String>,
    /// How many days the thread history keeps a thread before the
    /// `threads.prune` repair may forget it: the last finished turn of an
    /// idle thread is older than the cutoff. The server keeps the messages;
    /// the repair deletes what only this device recorded (tool rows,
    /// approvals, file changes), and only on the person's confirm. `None`:
    /// the default (90 days). `0`: keep forever (retention off).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub history_retention_days: Option<u32>,
    /// The person's device switch for computer use (ADR-0047 decision 3):
    /// the agent may see and operate other applications. Off unless set to
    /// `true` here, and only where the client policy's
    /// `local_work_computer_use` is on too.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub computer_use: Option<bool>,
    /// The person's client telemetry choice (ADR-0058 E9.4a): `off`,
    /// `errors` or `errors_and_performance`. `None`: not chosen, the policy's
    /// default applies. Capped at the policy's level when read
    /// (`telemetry::resolve_level`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub telemetry_level: Option<String>,
}

/// The default thread-history retention, in days (the Doctor's
/// `threads.prune` repair forgets a thread idle past it).
pub const DEFAULT_HISTORY_RETENTION_DAYS: u32 = 90;

/// What [`Settings::history_retention_days`] means: the setting when it is
/// present (0 keeps forever), else the default.
pub fn history_retention_days(settings: &Settings) -> u32 {
    settings
        .history_retention_days
        .unwrap_or(DEFAULT_HISTORY_RETENTION_DAYS)
}

pub struct SettingsFiles {
    dir: PathBuf,
}

fn io(error: std::io::Error) -> HostError {
    HostError::Storage(error.to_string())
}

impl SettingsFiles {
    pub fn new(dir: PathBuf) -> Self {
        Self { dir }
    }

    fn read<T: serde::de::DeserializeOwned>(&self, name: &str) -> Result<Option<T>, HostError> {
        match fs::read_to_string(self.dir.join(name)) {
            // A file that no longer parses is treated as absent: settings are
            // re-entered from the connect screen, never worth a hard failure.
            Ok(text) => Ok(serde_json::from_str(&text).ok()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
            Err(e) => Err(io(e)),
        }
    }

    fn write<T: Serialize>(&self, name: &str, value: &T) -> Result<(), HostError> {
        fs::create_dir_all(&self.dir).map_err(io)?;
        let text =
            serde_json::to_string_pretty(value).map_err(|e| HostError::Internal(e.to_string()))?;
        let target = self.dir.join(name);
        // Write then rename, so a crash never leaves a half-written file.
        let staging = self.dir.join(format!("{name}.tmp"));
        fs::write(&staging, text).map_err(io)?;
        fs::rename(&staging, target).map_err(io)
    }

    fn remove(&self, name: &str) -> Result<(), HostError> {
        match fs::remove_file(self.dir.join(name)) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(io(e)),
        }
    }

    pub fn settings(&self) -> Result<Settings, HostError> {
        Ok(self.read(SETTINGS_FILE)?.unwrap_or_default())
    }

    pub fn save_settings(&self, settings: &Settings) -> Result<(), HostError> {
        self.write(SETTINGS_FILE, settings)
    }

    /// The last `native_client_policy` the server sent (ADR-0025 decision 5),
    /// stored verbatim. Enforcing `local_work` comes with the local runtime.
    pub fn policy(&self) -> Result<Option<Value>, HostError> {
        self.read(POLICY_FILE)
    }

    pub fn save_policy(&self, policy: &Value) -> Result<(), HostError> {
        self.write(POLICY_FILE, policy)
    }

    pub fn clear_policy(&self) -> Result<(), HostError> {
        self.remove(POLICY_FILE)
    }
}

/// Which client id to present: a run-time environment variable wins, then the
/// settings file, then the value baked in at build time, then the default.
pub fn resolve_client_id(
    runtime_env: Option<&str>,
    file: Option<&str>,
    build_time: Option<&str>,
) -> String {
    [runtime_env, file, build_time]
        .into_iter()
        .flatten()
        .map(str::trim)
        .find(|v| !v.is_empty())
        .unwrap_or(DEFAULT_CLIENT_ID)
        .to_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_dir(tag: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!(
            "elitea-desktop-test-{tag}-{}",
            crate::pkce::create_state()
        ));
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn settings_round_trip_and_default_when_absent() {
        let dir = temp_dir("settings");
        let files = SettingsFiles::new(dir.clone());
        assert_eq!(files.settings().unwrap(), Settings::default());
        let settings = Settings {
            origin: Some("https://elitea.example.com".into()),
            display_name: Some("Acme".into()),
            client_id: None,
            history_retention_days: None,
            computer_use: Some(true),
            telemetry_level: Some("errors".into()),
        };
        files.save_settings(&settings).unwrap();
        assert_eq!(files.settings().unwrap(), settings);
        assert!(!dir.join("settings.json.tmp").exists());
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn a_corrupt_settings_file_reads_as_default() {
        let dir = temp_dir("corrupt");
        fs::write(dir.join("settings.json"), "{ not json").unwrap();
        assert_eq!(
            SettingsFiles::new(dir.clone()).settings().unwrap(),
            Settings::default()
        );
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn policy_is_stored_verbatim_and_clearable() {
        let dir = temp_dir("policy");
        let files = SettingsFiles::new(dir.clone());
        assert_eq!(files.policy().unwrap(), None);
        let policy =
            serde_json::json!({"idle_lock_seconds": 300, "local_work": {"allowed": false}});
        files.save_policy(&policy).unwrap();
        assert_eq!(files.policy().unwrap(), Some(policy));
        files.clear_policy().unwrap();
        files.clear_policy().unwrap();
        assert_eq!(files.policy().unwrap(), None);
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn client_id_precedence_is_runtime_then_file_then_build_then_default() {
        assert_eq!(
            resolve_client_id(Some("rt"), Some("file"), Some("build")),
            "rt"
        );
        assert_eq!(resolve_client_id(None, Some("file"), Some("build")), "file");
        assert_eq!(resolve_client_id(None, None, Some("build")), "build");
        assert_eq!(resolve_client_id(None, None, None), "desktop");
        assert_eq!(resolve_client_id(Some("  "), Some(""), None), "desktop");
    }

    #[test]
    fn retention_is_the_setting_or_the_default_when_absent() {
        assert_eq!(
            history_retention_days(&Settings::default()),
            DEFAULT_HISTORY_RETENTION_DAYS,
            "no setting: the default"
        );
        let off = Settings {
            history_retention_days: Some(0),
            ..Settings::default()
        };
        assert_eq!(history_retention_days(&off), 0, "zero: keep forever");
        let ninety = Settings {
            history_retention_days: Some(90),
            ..Settings::default()
        };
        assert_eq!(history_retention_days(&ninety), 90, "the setting wins");
    }

    /// The client telemetry level (ADR-0058 E9.4a): `default_off` is `off`,
    /// `default_on` is the policy's level, the person's choice wins within the
    /// policy's level, and `forbidden` (or no policy) forces `off`.
    #[test]
    fn telemetry_level_follows_the_policy_and_the_choice() {
        use crate::telemetry::{Level, resolve_level};
        let policy = |policy: &str, level: &str| serde_json::json!({"client_telemetry": {"policy": policy, "level": level}});
        let off = policy("default_off", "errors");
        assert_eq!(resolve_level(Some(&off), None, None), Level::Off);
        assert_eq!(
            resolve_level(Some(&off), None, Some("errors")),
            Level::Errors
        );
        let on = policy("default_on", "errors");
        assert_eq!(resolve_level(Some(&on), None, None), Level::Errors);
        assert_eq!(resolve_level(Some(&on), None, Some("off")), Level::Off);
        assert_eq!(
            resolve_level(Some(&on), None, Some("errors_and_performance")),
            Level::Errors,
            "a choice above the policy's level is capped"
        );
        let forbidden = policy("forbidden", "errors");
        assert_eq!(
            resolve_level(Some(&forbidden), None, Some("errors")),
            Level::Off
        );
        assert_eq!(
            resolve_level(None, None, Some("errors")),
            Level::Off,
            "no policy: off"
        );
        let required = policy("required", "errors");
        assert_eq!(
            resolve_level(Some(&required), None, Some("off")),
            Level::Errors
        );
        let unknown = policy("sometimes", "errors");
        assert_eq!(
            resolve_level(Some(&unknown), None, Some("errors")),
            Level::Off
        );
    }
}
