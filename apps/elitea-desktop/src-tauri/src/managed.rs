//! Managed configuration of the desktop app (ADR-0052 decision 7, W6.2).
//!
//! macOS: a configuration profile (Jamf, Intune, Kandji, ...) with a
//! `com.apple.ManagedClient.preferences` payload for the app's bundle
//! identifier puts its keys in the app's defaults domain as FORCED values. Only
//! a forced value counts here: a key someone wrote with `defaults write` is not
//! the organization's. Windows and Linux read nothing yet (the Windows host
//! comes with #1828).
//!
//! Keys:
//!
//! - `support_contact`: the IT support line shown in the About panel, the
//!   account menu and Settings › Troubleshoot. It beats the workspace's
//!   `client_policy.support_contact`.
//! - `local_work_full_auto` (boolean): `false` forbids Full auto on this
//!   device whatever the server's policy says (ADR-0061 amendment of
//!   2026-11-26). It cannot allow what the server forbids.
//! - `telemetry_level` (string: `off`, `errors` or `errors_and_performance`):
//!   the client telemetry level of this device (ADR-0058 E9.4a). It beats the
//!   person's choice and locks the Settings control; the server's `forbidden`
//!   still wins over it, and `required` keeps the policy's level. Another
//!   value reads as unset.

use serde_json::Value;

/// The server's bound (`platformconfig.MaxSupportContactRunes`), in characters.
pub const MAX_SUPPORT_CONTACT_CHARS: usize = 200;

/// One line as the apps show it: trimmed, at most 200 characters, no control
/// or bidirectional-override characters; anything else is none. The same
/// rule as `normalizeSupportContact` in `@elitea/client-core/support`.
#[must_use]
pub fn normalize_support_contact(raw: &str) -> Option<String> {
    let text = raw.trim();
    let unsafe_char =
        |c: char| c.is_control() || matches!(c, '\u{202A}'..='\u{202E}' | '\u{2066}'..='\u{2069}');
    if text.is_empty()
        || text.chars().count() > MAX_SUPPORT_CONTACT_CHARS
        || text.chars().any(unsafe_char)
    {
        return None;
    }
    Some(text.to_owned())
}

/// Managed beats workspace; an invalid managed value does not hide the workspace's.
#[must_use]
pub fn effective_support_contact(managed: Option<&str>, policy: Option<&Value>) -> Option<String> {
    managed.and_then(normalize_support_contact).or_else(|| {
        policy?
            .get("support_contact")?
            .as_str()
            .and_then(normalize_support_contact)
    })
}

/// The managed `support_contact`, if the device management set one.
#[must_use]
pub fn support_contact() -> Option<String> {
    forced_string("support_contact")
        .as_deref()
        .and_then(normalize_support_contact)
}

/// The device management forbids Full auto (ADR-0061 amendment of
/// 2026-11-26): a forced `local_work_full_auto` that is false. A managed
/// value only forbids; it never allows what the server's policy forbids.
#[must_use]
pub fn full_auto_forbidden() -> bool {
    forced_bool("local_work_full_auto") == Some(false)
}

/// The managed client telemetry level, when the organization set a valid one.
pub fn telemetry_level() -> Option<String> {
    normalize_telemetry_level(forced_string("telemetry_level")?.as_str())
}

/// A managed telemetry level as the resolver reads it: one of the three
/// level names, trimmed; anything else is unset.
pub fn normalize_telemetry_level(raw: &str) -> Option<String> {
    let level = raw.trim();
    ["off", "errors", "errors_and_performance"]
        .contains(&level)
        .then(|| level.to_owned())
}

#[cfg(target_os = "macos")]
fn forced_bool(key: &str) -> Option<bool> {
    use objc2_foundation::{NSNumber, NSString, NSUserDefaults};
    let key = NSString::from_str(key);
    let defaults = NSUserDefaults::standardUserDefaults();
    if !defaults.objectIsForcedForKey(&key) {
        return None;
    }
    // Only a forced number (a plist `<true/>`, `<false/>` or integer) is a
    // switch; a forced value of another type (a string "true") reads as
    // false, which forbids: the organisation meant to manage it.
    let value = defaults.objectForKey(&key);
    Some(
        value
            .as_deref()
            .and_then(|value| value.downcast_ref::<NSNumber>())
            .is_some_and(NSNumber::as_bool),
    )
}

#[cfg(not(target_os = "macos"))]
fn forced_bool(_key: &str) -> Option<bool> {
    None
}

#[cfg(target_os = "macos")]
fn forced_string(key: &str) -> Option<String> {
    use objc2_foundation::{NSString, NSUserDefaults};
    let key = NSString::from_str(key);
    let defaults = NSUserDefaults::standardUserDefaults();
    if !defaults.objectIsForcedForKey(&key) {
        return None;
    }
    defaults.stringForKey(&key).map(|value| value.to_string())
}

#[cfg(not(target_os = "macos"))]
fn forced_string(_key: &str) -> Option<String> {
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn a_support_line_is_one_bounded_line() {
        assert_eq!(
            normalize_support_contact("  IT desk ").as_deref(),
            Some("IT desk")
        );
        assert_eq!(normalize_support_contact("   "), None);
        assert_eq!(normalize_support_contact("IT\ndesk"), None);
        assert_eq!(normalize_support_contact("IT\u{202E}ksed"), None);
        let max = "é".repeat(MAX_SUPPORT_CONTACT_CHARS);
        assert_eq!(
            normalize_support_contact(&max).as_deref(),
            Some(max.as_str())
        );
        assert_eq!(normalize_support_contact(&format!("{max}é")), None);
    }

    #[test]
    fn managed_beats_the_workspace() {
        let policy = json!({"support_contact": "Workspace desk"});
        assert_eq!(
            effective_support_contact(Some("Managed desk"), Some(&policy)).as_deref(),
            Some("Managed desk")
        );
        assert_eq!(
            effective_support_contact(None, Some(&policy)).as_deref(),
            Some("Workspace desk")
        );
        assert_eq!(
            effective_support_contact(Some("two\nlines"), Some(&policy)).as_deref(),
            Some("Workspace desk")
        );
        assert_eq!(
            effective_support_contact(None, Some(&json!({"support_contact": 5}))),
            None
        );
        assert_eq!(effective_support_contact(None, None), None);
    }

    #[test]
    fn a_managed_telemetry_level_is_one_of_the_level_names() {
        assert_eq!(normalize_telemetry_level(" errors "), Some("errors".into()));
        assert_eq!(normalize_telemetry_level("off"), Some("off".into()));
        assert_eq!(normalize_telemetry_level("verbose"), None);
        assert_eq!(normalize_telemetry_level(""), None);
        // A test run is never under a configuration profile.
        assert_eq!(telemetry_level(), None);
    }

    #[test]
    fn a_managed_telemetry_level_beats_the_choice_and_locks_it() {
        use crate::telemetry::{Level, Locked, resolve};
        let policy = |p: &str| json!({"client_telemetry": {"policy": p, "level": "errors"}});
        let off = policy("default_off");
        let got = resolve(Some(&off), Some("errors"), Some("off"));
        assert_eq!(
            got.level,
            Level::Errors,
            "managed beats the person's choice"
        );
        assert_eq!(got.locked, Some(Locked::Managed));
        let on = policy("default_on");
        let got = resolve(Some(&on), Some("off"), Some("errors"));
        assert_eq!(got.level, Level::Off);
        assert_eq!(got.locked, Some(Locked::Managed));
        let forbidden = policy("forbidden");
        let got = resolve(Some(&forbidden), Some("errors"), None);
        assert_eq!(got.level, Level::Off, "forbidden beats a managed level");
        assert_eq!(got.locked, Some(Locked::Forbidden));
        let required = policy("required");
        assert_eq!(
            resolve(Some(&required), Some("off"), None).level,
            Level::Errors
        );
        let unmanaged = resolve(Some(&off), None, Some("errors"));
        assert_eq!(
            unmanaged.locked, None,
            "no managed level: the person chooses"
        );
    }

    #[test]
    fn an_unmanaged_mac_has_no_managed_line() {
        // A test run is never under a configuration profile for the test binary's domain.
        assert_eq!(support_contact(), None);
    }
}
