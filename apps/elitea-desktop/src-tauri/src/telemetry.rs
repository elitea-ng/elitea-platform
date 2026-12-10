//! Client error reporting on the desktop host (ADR-0058 section 12, E9.4a).
//!
//! - A Rust panic writes a local crash dump: a scrubbed report, at most
//!   64 KiB, mode `0600`, in `<app data>/crash-dumps/`, the newest five kept.
//!   The hook calls the previous hook and never panics itself.
//! - At the next start, when the effective level is not `off`, each dump not
//!   yet sent is posted once to `POST /api/v2/telemetry/client` with the
//!   device session's token and `X-Client-Version`, then marked sent.
//! - The webview's errors are reported by the web reporter (one sender per
//!   error); the host keeps only the latest scrubbed one
//!   (`telemetry_webview_error`) and sends nothing on its own.
//! - "Send report" (E9.4b): `telemetry_dump_preview` builds the report once
//!   (the newest unsent crash dump) and returns its exact text, held under an
//!   id; `telemetry_send_dump` posts those same bytes once, at any level
//!   unless the policy is `forbidden` (or none is stored yet), and marks the
//!   dump sent. A send that fails keeps the report held for another try.
//! - The level: `forbidden` (or no policy) is `off`, `required` is the
//!   policy's level, otherwise the person's choice capped at the policy's
//!   level, else `default_on` gives the policy's level and `default_off`
//!   gives `off`.
//!
//! The scrubber is a port of `libs/ts/client-core/src/telemetry` and is
//! tested against that package's `test/scrub-cases.json`.

use std::fmt::Write as _;
use std::fs;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::sync::{LazyLock, Mutex, OnceLock};

use regex::{Captures, Regex};
use serde_json::{Map, Value};

/// The largest crash dump written, in bytes.
pub const MAX_DUMP_BYTES: usize = 64 * 1024;
/// How many dumps are kept; the oldest go first.
pub const KEPT_DUMPS: usize = 5;
/// The dump folder's name under the app data folder.
pub const DUMP_DIR_NAME: &str = "crash-dumps";

const BODY_BOUND: usize = 16 * 1024;
const MESSAGE_BOUND: usize = 1024;
const STACK_BOUND: usize = 8 * 1024;
const BREADCRUMBS_BOUND: usize = 20;
const ERROR_CLASS_BOUND: usize = 128;
const VERSION_BOUND: usize = 64;
const ROUTE_BOUND: usize = 256;

const REDACTED: &str = "[redacted]";
const JWT_MARKER: &str = "[jwt]";
const TOKEN_MARKER: &str = "[token]";
const HOME_MARKER: &str = "~";

fn re(pattern: &str) -> Regex {
    Regex::new(pattern).expect("a constant pattern compiles")
}

static WINDOWS_HOME: LazyLock<Regex> =
    LazyLock::new(|| re(r#"(?i)\b[A-Za-z]:[\\/]+Users[\\/]+[^\\/\s:'"()<>]+"#));
static MAC_HOME: LazyLock<Regex> =
    LazyLock::new(|| re(r#"(^|[\s('"@=:]|file://)/Users/[^/\s:'"()<>]+"#));
static LINUX_HOME: LazyLock<Regex> =
    LazyLock::new(|| re(r#"(^|[\s('"@=:]|file://)/home/[^/\s:'"()<>]+"#));
static URL_USERINFO: LazyLock<Regex> =
    LazyLock::new(|| re(r#"(?i)\b([a-z][a-z0-9+.-]*://)[^\s/?#@"'<>()]+@"#));
static AUTHORIZATION: LazyLock<Regex> = LazyLock::new(|| {
    re(
        r#"(?i)\b(proxy-authorization|authorization)(\s*[=:]\s*)(?:(?:bearer|basic|token|digest)\s+)?[^\s,;"'<>()]+"#,
    )
});
static BEARER: LazyLock<Regex> = LazyLock::new(|| re(r"(?i)\bbearer\s+[A-Za-z0-9._~+/-]+=*"));
/// A personal access token in the v2 format (issue 2960), its prefix and id
/// included: the whole token goes, not only its long tail.
static PAT: LazyLock<Regex> = LazyLock::new(|| re(r"\belitea_pat_[0-9]+_[A-Za-z0-9_-]+"));
static JWT: LazyLock<Regex> =
    LazyLock::new(|| re(r"\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*"));
static URL_QUERY: LazyLock<Regex> =
    LazyLock::new(|| re(r#"(?i)\b([a-z][a-z0-9+.-]*://[^\s?#"'<>()]*)([?#][^\s"'<>()]*)"#));
static FRAME_POSITION: LazyLock<Regex> = LazyLock::new(|| re(r"(?::\d+){1,2}$"));
static CREDENTIAL_PARAM: LazyLock<Regex> = LazyLock::new(|| {
    re(
        r#"(?i)\b(access_token|refresh_token|id_token|client_secret|api[_-]?key|apikey|password|passwd|secret|token|session_?id|cookie|set-cookie|signature|x-api-key)\b(\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s&,;"'<>()]+)"#,
    )
});
static OPAQUE: LazyLock<Regex> = LazyLock::new(|| re(r"[A-Za-z0-9_+=-]{32,}"));
static ORIGIN: LazyLock<Regex> = LazyLock::new(|| re(r"(?i)^[a-z][a-z0-9+.-]*://[^/?#]*"));
static QUERY_AND_FRAGMENT: LazyLock<Regex> = LazyLock::new(|| re(r"(?s)[?#].*$"));
static PLATFORM: LazyLock<Regex> = LazyLock::new(|| re(r"^[a-z0-9_-]{1,32}$"));
static SUPPORT_REFERENCE: LazyLock<Regex> = LazyLock::new(|| re(r"^[0-9a-f]{32}$"));
static ISO_TIME: LazyLock<Regex> = LazyLock::new(|| {
    re(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?(?:Z|[+-]\d{2}:\d{2})$")
});
static CODE: LazyLock<Regex> = LazyLock::new(|| re(r"^[a-z0-9_.]{1,64}$"));

const BREADCRUMB_TYPES: [&str; 4] = ["navigation", "request", "lifecycle", "error"];
const METHODS: [&str; 7] = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"];

/// Every rule but the home directory's.
fn scrub_credentials(text: &str) -> String {
    let text = PAT.replace_all(text, TOKEN_MARKER);
    let text = URL_USERINFO.replace_all(&text, |c: &Captures| format!("{}{REDACTED}@", &c[1]));
    let text = AUTHORIZATION.replace_all(&text, |c: &Captures| {
        format!("{}{}{REDACTED}", &c[1], &c[2])
    });
    let text = BEARER.replace_all(&text, format!("Bearer {REDACTED}").as_str());
    let text = JWT.replace_all(&text, JWT_MARKER);
    let text = URL_QUERY.replace_all(&text, |c: &Captures| {
        let position = FRAME_POSITION.find(&c[2]).map_or("", |m| m.as_str());
        format!("{}{position}", &c[1])
    });
    let text = CREDENTIAL_PARAM.replace_all(&text, |c: &Captures| {
        format!("{}{}{REDACTED}", &c[1], &c[2])
    });
    OPAQUE
        .replace_all(&text, |c: &Captures| {
            let run = &c[0];
            let letter = run.bytes().any(|b| b.is_ascii_alphabetic());
            let digit = run.bytes().any(|b| b.is_ascii_digit());
            if letter && digit {
                TOKEN_MARKER.to_owned()
            } else {
                run.to_owned()
            }
        })
        .into_owned()
}

/// One string of a report with every text rule applied (`scrubText`).
#[must_use]
pub fn scrub_text(text: &str) -> String {
    let text = WINDOWS_HOME.replace_all(text, HOME_MARKER);
    let text = MAC_HOME.replace_all(&text, |c: &Captures| format!("{}{HOME_MARKER}", &c[1]));
    let text = LINUX_HOME.replace_all(&text, |c: &Captures| format!("{}{HOME_MARKER}", &c[1]));
    scrub_credentials(&text)
}

/// A route as a report may carry it: no origin, no query, no fragment (`scrubRoute`).
#[must_use]
pub fn scrub_route(route: &str) -> String {
    let route = ORIGIN.replace(route, "");
    let route = QUERY_AND_FRAGMENT.replace(&route, "");
    scrub_credentials(&route)
}

/// `text` cut to at most `max` bytes of UTF-8, never inside a character.
#[must_use]
pub fn cut_to_bytes(text: &str, max: usize) -> String {
    if text.len() <= max {
        return text.to_owned();
    }
    let mut end = 0;
    for (index, ch) in text.char_indices() {
        if index + ch.len_utf8() > max {
            break;
        }
        end = index + ch.len_utf8();
    }
    text[..end].to_owned()
}

fn bounded(value: Option<&Value>, max: usize) -> Option<String> {
    value
        .and_then(Value::as_str)
        .map(|raw| cut_to_bytes(&scrub_text(raw), max))
}

fn scrub_breadcrumb(input: &Value) -> Option<Value> {
    let crumb = input.as_object()?;
    let kind = crumb.get("type").and_then(Value::as_str)?;
    if !BREADCRUMB_TYPES.contains(&kind) {
        return None;
    }
    let mut out = Map::new();
    out.insert("type".into(), kind.into());
    if let Some(at) = crumb
        .get("at")
        .and_then(Value::as_str)
        .filter(|at| ISO_TIME.is_match(at))
    {
        out.insert("at".into(), at.into());
    }
    if let Some(route) = crumb.get("route").and_then(Value::as_str) {
        out.insert(
            "route".into(),
            cut_to_bytes(&scrub_route(route), ROUTE_BOUND).into(),
        );
    }
    if let Some(method) = crumb
        .get("method")
        .and_then(Value::as_str)
        .filter(|m| METHODS.contains(m))
    {
        out.insert("method".into(), method.into());
    }
    if let Some(status) = crumb
        .get("status")
        .and_then(Value::as_u64)
        .filter(|s| (100..=599).contains(s))
    {
        out.insert("status".into(), status.into());
    }
    if let Some(code) = crumb
        .get("code")
        .and_then(Value::as_str)
        .filter(|c| CODE.is_match(c))
    {
        out.insert("code".into(), code.into());
    }
    Some(Value::Object(out))
}

fn body_bytes(report: &Map<String, Value>) -> usize {
    serde_json::to_string(report).map_or(usize::MAX, |text| text.len())
}

/// The report with every rule applied (`scrubReport`): fields outside the
/// shape dropped, every string scrubbed and cut, breadcrumbs filtered to the
/// allowlist and the newest 20, the body under 16 KiB.
#[must_use]
pub fn scrub_report(input: &Value) -> Value {
    let get = |key: &str| input.get(key);
    let mut out = Map::new();
    out.insert(
        "error_class".into(),
        bounded(get("error_class"), ERROR_CLASS_BOUND)
            .unwrap_or_else(|| "Error".into())
            .into(),
    );
    out.insert(
        "message".into(),
        bounded(get("message"), MESSAGE_BOUND)
            .unwrap_or_default()
            .into(),
    );
    out.insert(
        "app_version".into(),
        bounded(get("app_version"), VERSION_BOUND)
            .unwrap_or_default()
            .into(),
    );
    let platform = get("platform")
        .and_then(Value::as_str)
        .filter(|p| PLATFORM.is_match(p));
    out.insert("platform".into(), platform.unwrap_or("unknown").into());
    if let Some(stack) = bounded(get("stack"), STACK_BOUND) {
        out.insert("stack".into(), stack.into());
    }
    if let Some(os) = bounded(get("os_version"), VERSION_BOUND) {
        out.insert("os_version".into(), os.into());
    }
    if let Some(route) = get("route").and_then(Value::as_str) {
        out.insert(
            "route".into(),
            cut_to_bytes(&scrub_route(route), ROUTE_BOUND).into(),
        );
    }
    if let Some(reference) = get("support_reference")
        .and_then(Value::as_str)
        .filter(|r| SUPPORT_REFERENCE.is_match(r))
    {
        out.insert("support_reference".into(), reference.into());
    }
    if let Some(crumbs) = get("breadcrumbs").and_then(Value::as_array) {
        let kept: Vec<Value> = crumbs.iter().filter_map(scrub_breadcrumb).collect();
        let start = kept.len().saturating_sub(BREADCRUMBS_BOUND);
        out.insert("breadcrumbs".into(), Value::Array(kept[start..].to_vec()));
    }
    while body_bytes(&out) > BODY_BOUND {
        match out.get_mut("breadcrumbs").and_then(Value::as_array_mut) {
            Some(crumbs) if !crumbs.is_empty() => {
                crumbs.remove(0);
            }
            _ => break,
        }
    }
    if body_bytes(&out) > BODY_BOUND {
        out.remove("stack");
    }
    Value::Object(out)
}

// ---- level -------------------------------------------------------------

/// The level names, in [`Level`] order: the wire values of the client
/// telemetry contract (`ClientTelemetry.level`, the stored choice, the
/// managed key). One list, read by [`Level::parse`], [`Level::as_str`] and
/// `managed::normalize_telemetry_level`; serde's `snake_case` names agree.
pub const LEVEL_NAMES: [&str; 3] = ["off", "errors", "errors_and_performance"];

/// The effective level: what a report may be sent at.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, serde::Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Level {
    Off,
    Errors,
    ErrorsAndPerformance,
}

impl Level {
    const ALL: [Self; 3] = [Self::Off, Self::Errors, Self::ErrorsAndPerformance];

    /// The level a stored or sent string names; `None` for another string.
    #[must_use]
    pub fn parse(text: &str) -> Option<Self> {
        LEVEL_NAMES
            .iter()
            .position(|name| *name == text)
            .map(|at| Self::ALL[at])
    }

    /// The level's wire name ([`LEVEL_NAMES`]).
    #[must_use]
    pub fn as_str(self) -> &'static str {
        LEVEL_NAMES[self as usize]
    }
}

/// Why the Settings control is locked: the policy forbids or requires
/// reporting, or the device management set the level.
#[derive(Debug, Clone, Copy, PartialEq, Eq, serde::Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Locked {
    Forbidden,
    Required,
    Managed,
}

/// The effective level and whether the person may change it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, serde::Serialize)]
pub struct Resolved {
    pub level: Level,
    /// `None`: the person's choice applies; otherwise why it does not.
    pub locked: Option<Locked>,
    /// The highest level the policy allows (`off` under `forbidden`): the
    /// Settings control offers the levels up to it (E9.6).
    pub ceiling: Level,
}

/// The level from the stored `client_policy` (its `client_telemetry`, the
/// desktop kind's entry), the device management's `telemetry_level`
/// (`managed::telemetry_level`) and the person's saved choice, in the order
/// of the client-core resolver: `forbidden` first (nothing turns it on, a
/// managed level included), then `required`, then the managed level (it
/// beats the person's choice, capped at the policy's level), then the choice capped at the policy's level,
/// then the policy's default. An unknown policy reads as `forbidden`, an
/// unknown level as `errors`, an unknown managed value as unset.
#[must_use]
pub fn resolve(
    client_policy: Option<&Value>,
    managed: Option<&str>,
    choice: Option<&str>,
) -> Resolved {
    let entry = client_policy.and_then(|p| p.get("client_telemetry"));
    let policy = entry
        .and_then(|e| e.get("policy"))
        .and_then(Value::as_str)
        .unwrap_or("forbidden");
    let level = entry
        .and_then(|e| e.get("level"))
        .and_then(Value::as_str)
        .and_then(Level::parse)
        .filter(|l| *l != Level::Off)
        .unwrap_or(Level::Errors);
    let ceiling = level;
    let locked = |level, why| Resolved {
        level,
        locked: Some(why),
        ceiling,
    };
    match policy {
        "required" => locked(level, Locked::Required),
        "default_on" | "default_off" => {
            if let Some(managed) = managed.and_then(Level::parse) {
                // Capped at the policy's level, like the person's choice.
                return locked(managed.min(level), Locked::Managed);
            }
            let level = match choice.and_then(Level::parse) {
                Some(chosen) => chosen.min(level),
                None if policy == "default_on" => level,
                None => Level::Off,
            };
            Resolved {
                level,
                locked: None,
                ceiling,
            }
        }
        _ => Resolved {
            level: Level::Off,
            locked: Some(Locked::Forbidden),
            ceiling: Level::Off,
        },
    }
}

/// [`resolve`]'s level alone.
#[cfg(test)]
#[must_use]
pub fn resolve_level(
    client_policy: Option<&Value>,
    managed: Option<&str>,
    choice: Option<&str>,
) -> Level {
    resolve(client_policy, managed, choice).level
}

// ---- crash dumps -------------------------------------------------------

static DUMP_DIR: OnceLock<PathBuf> = OnceLock::new();
/// Orders two dumps written in the same millisecond.
static DUMP_SEQ: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(0);

/// Where the panic hook writes: `<data_dir>/crash-dumps`. Set once, in the
/// app's setup and in `--acp`; until then a panic writes no dump.
pub fn set_dump_dir(data_dir: &Path) {
    let _ = DUMP_DIR.set(data_dir.join(DUMP_DIR_NAME));
}

fn platform() -> &'static str {
    match std::env::consts::OS {
        "macos" => "macos",
        "windows" => "windows",
        _ => "linux",
    }
}

fn panic_message(info: &std::panic::PanicHookInfo<'_>) -> String {
    let payload = info
        .payload()
        .downcast_ref::<&str>()
        .map(|s| (*s).to_owned())
        .or_else(|| info.payload().downcast_ref::<String>().cloned())
        .unwrap_or_default();
    // The location first: the message is cut to 1 KiB, and a long payload
    // must not push the panic site off its end.
    let mut message = String::new();
    if let Some(location) = info.location() {
        let _ = write!(message, "{}:{}: ", location.file(), location.line());
    }
    message.push_str(&payload);
    message
}

/// The scrubbed report a panic becomes.
#[must_use]
pub fn panic_report(message: &str, backtrace: &str) -> Value {
    scrub_report(&serde_json::json!({
        "error_class": "panic",
        "message": message,
        "stack": backtrace,
        "app_version": env!("CARGO_PKG_VERSION"),
        "platform": platform(),
    }))
}

#[cfg(unix)]
fn create_private(path: &Path) -> std::io::Result<fs::File> {
    use std::os::unix::fs::OpenOptionsExt as _;
    fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(0o600)
        .open(path)
}

#[cfg(not(unix))]
fn create_private(path: &Path) -> std::io::Result<fs::File> {
    fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .open(path)
}

#[cfg(unix)]
fn create_private_dir(dir: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::{DirBuilderExt as _, PermissionsExt as _};
    fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(dir)?;
    fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
}

#[cfg(not(unix))]
fn create_private_dir(dir: &Path) -> std::io::Result<()> {
    fs::create_dir_all(dir)
}

fn is_dump(path: &Path) -> bool {
    path.file_name()
        .and_then(|n| n.to_str())
        .is_some_and(|n| n.starts_with("crash-") && n.ends_with(".json"))
}

fn is_sent(path: &Path) -> bool {
    path.file_name()
        .and_then(|n| n.to_str())
        .is_some_and(|n| n.ends_with(".sent.json"))
}

/// The dumps in `dir`, oldest first (the names start with the time).
fn dumps(dir: &Path) -> Vec<PathBuf> {
    let mut found: Vec<PathBuf> = fs::read_dir(dir)
        .map(|entries| {
            entries
                .filter_map(Result::ok)
                .map(|e| e.path())
                .filter(|p| is_dump(p))
                .collect()
        })
        .unwrap_or_default();
    found.sort();
    found
}

/// Write one dump of `report` into `dir` and keep the newest [`KEPT_DUMPS`].
///
/// # Errors
///
/// The folder or the file could not be written.
pub fn write_dump(dir: &Path, report: &Value) -> std::io::Result<PathBuf> {
    create_private_dir(dir)?;
    let mut text = serde_json::to_string(report).unwrap_or_default();
    if text.len() > MAX_DUMP_BYTES {
        text = serde_json::to_string(&scrub_report(&serde_json::json!({
            "error_class": report.get("error_class"),
            "message": report.get("message"),
            "app_version": report.get("app_version"),
            "platform": report.get("platform"),
        })))
        .unwrap_or_default();
    }
    let millis = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_millis());
    let seq = DUMP_SEQ.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    let path = dir.join(format!(
        "crash-{millis:015}-{seq:06}-{}.json",
        std::process::id()
    ));
    let mut file = create_private(&path)?;
    file.write_all(text.as_bytes())?;
    let all = dumps(dir);
    for old in all.iter().take(all.len().saturating_sub(KEPT_DUMPS)) {
        let _ = fs::remove_file(old);
    }
    Ok(path)
}

/// The panic hook: a dump into the folder `dir` names, then the previous
/// hook. Nothing in it may panic: every step is fallible and ignored.
pub fn panic_hook<D>(dir: D) -> Box<dyn Fn(&std::panic::PanicHookInfo<'_>) + Send + Sync>
where
    D: Fn() -> Option<PathBuf> + Send + Sync + 'static,
{
    let previous = std::panic::take_hook();
    Box::new(move |info| {
        let _ = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
            if let Some(dir) = dir() {
                let backtrace = std::backtrace::Backtrace::force_capture().to_string();
                let _ = write_dump(&dir, &panic_report(&panic_message(info), &backtrace));
            }
        }));
        previous(info);
    })
}

/// Install the panic hook first thing at start (`run`, `run_acp`).
pub fn install_panic_hook() {
    std::panic::set_hook(panic_hook(|| DUMP_DIR.get().cloned()));
}

/// Send each unsent dump in `dir` once, at `level` (nothing at `off`), and
/// mark each one the server answered sent. Returns how many were sent.
/// Any other refusal (401, 403, 429, 5xx) stops the run and keeps the
/// remaining dumps for the next start.
pub async fn upload_pending(
    client: &reqwest::Client,
    dir: &Path,
    level: Level,
    origin: &str,
    token: &str,
    client_version: &str,
) -> usize {
    if level == Level::Off {
        return 0;
    }
    let url = format!("{}/api/v2/telemetry/client", origin.trim_end_matches('/'));
    let mut sent = 0;
    for path in dumps(dir).into_iter().filter(|p| !is_sent(p)) {
        let Ok(text) = fs::read_to_string(&path) else {
            continue;
        };
        let Ok(report) = serde_json::from_str::<Value>(&text) else {
            let _ = fs::remove_file(&path);
            continue;
        };
        // Scrubbed again: a dump written by an older build gets today's rules.
        let body = scrub_report(&report);
        let answer = client
            .post(&url)
            .bearer_auth(token)
            .header(crate::tokens::CLIENT_VERSION_HEADER, client_version)
            .json(&body)
            .send()
            .await;
        let Ok(answer) = answer else { break };
        let status = answer.status().as_u16();
        if (200..300).contains(&status) || status == 400 || status == 413 {
            // Sent, or refused for its content (it would be refused again):
            // never posted a second time.
            if mark_dump_sent(&path).is_err() {
                // Neither marked nor removed: stop, or the next one may meet the same.
                break;
            }
            if (200..300).contains(&status) {
                sent += 1;
            }
        } else {
            // A refusal of the session or the device (401, 403), a rate
            // limit (429) or a server failure: the next dump would meet the
            // same answer. Stop; the dumps stay for the next start.
            break;
        }
    }
    sent
}

// ---- the webview's latest error -----------------------------------------

/// The webview's latest scrubbed error report, kept beside the crash dumps;
/// never sent from here (the web reporter sends it, and "Send report" offers
/// crash dumps only, so it is never sent twice).
#[derive(Default)]
pub struct WebviewErrors {
    latest: Mutex<Option<Value>>,
}

impl WebviewErrors {
    /// Keep `report`, scrubbed, as the latest; the previous one is dropped.
    pub fn record(&self, report: &Value) {
        if let Ok(mut latest) = self.latest.lock() {
            *latest = Some(scrub_report(report));
        }
    }

    /// The latest report.
    #[cfg(test)]
    #[must_use]
    pub fn latest(&self) -> Option<Value> {
        self.latest.lock().ok().and_then(|l| l.clone())
    }
}

// ---- "Send report" (E9.4b) ----------------------------------------------

/// Mark the dump at `path` sent: renamed to `<name>.sent.json`, never offered
/// or uploaded again. When the rename fails (a lock on Windows, a permission)
/// the dump is removed instead, so the server never receives it twice.
///
/// # Errors
///
/// Neither the rename nor the removal succeeded; the dump stays unsent.
pub fn mark_dump_sent(path: &Path) -> std::io::Result<()> {
    match fs::rename(path, path.with_extension("sent.json")) {
        Ok(()) => Ok(()),
        Err(renamed) => fs::remove_file(path).map_err(|removed| {
            log::warn!(
                "a sent crash dump could not be marked sent ({renamed}) nor removed ({removed})"
            );
            removed
        }),
    }
}

/// A report built once for "Send report": the preview shows `text`, and a
/// send posts exactly these bytes, never a report built again.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PreparedReport {
    pub id: u64,
    /// The crash dump file of an earlier run it was built from.
    pub dump: PathBuf,
    pub text: String,
}

/// The newest dump in `dir` not sent yet.
#[must_use]
pub fn latest_unsent_dump(dir: &Path) -> Option<PathBuf> {
    dumps(dir).into_iter().rev().find(|p| !is_sent(p))
}

/// The report "Send report" offers: the newest crash dump not sent yet, as
/// the scrubbed report in indented JSON (the body a send posts); `None` when
/// there is none. The webview's own errors are not offered: the web reporter
/// sends those at the level the person chose, and offering one again would
/// send it twice.
#[must_use]
pub fn prepare_report(dir: &Path) -> Option<(PathBuf, String)> {
    let path = latest_unsent_dump(dir)?;
    let report = fs::read_to_string(&path)
        .ok()
        .and_then(|text| serde_json::from_str::<Value>(&text).ok())?;
    let text = serde_json::to_string_pretty(&scrub_report(&report)).ok()?;
    Some((path, text))
}

/// How many previews are held at once; the oldest one not being sent goes first.
const HELD_REPORTS: usize = 4;

#[derive(Debug)]
struct Held {
    prepared: PreparedReport,
    sending: bool,
}

/// The reports "Send report" prepared, held between the preview and the send
/// so a send posts the previewed bytes. A few are held, so a later preview
/// (another screen asking) does not take the one an open dialog shows; a
/// report is held until the server accepts it, so a failed send can be tried
/// again with the same id.
#[derive(Default)]
pub struct SendReports {
    held: Mutex<Vec<Held>>,
    next: std::sync::atomic::AtomicU64,
}

impl SendReports {
    /// Hold a newly prepared report and return it.
    #[must_use]
    pub fn hold(&self, dump: PathBuf, text: String) -> PreparedReport {
        let id = self.next.fetch_add(1, std::sync::atomic::Ordering::Relaxed) + 1;
        let prepared = PreparedReport { id, dump, text };
        if let Ok(mut held) = self.held.lock() {
            held.push(Held {
                prepared: prepared.clone(),
                sending: false,
            });
            while held.len() > HELD_REPORTS {
                let Some(oldest) = held.iter().position(|h| !h.sending) else {
                    break;
                };
                held.remove(oldest);
            }
        }
        prepared
    }

    /// Start sending the held report `id`: `None` when it is not held (an
    /// unknown id, or sent already) or a send of it is under way, so two
    /// clicks post it once.
    #[must_use]
    pub fn begin(&self, id: u64) -> Option<PreparedReport> {
        let mut held = self.held.lock().ok()?;
        let entry = held
            .iter_mut()
            .find(|h| h.prepared.id == id && !h.sending)?;
        entry.sending = true;
        Some(entry.prepared.clone())
    }

    /// The send of `id` did not go through: it may be tried again.
    pub fn failed(&self, id: u64) {
        if let Ok(mut held) = self.held.lock()
            && let Some(entry) = held.iter_mut().find(|h| h.prepared.id == id)
        {
            entry.sending = false;
        }
    }

    /// The server accepted `id`: it and every other preview of the same dump
    /// are dropped, so the dump is never posted again.
    pub fn sent(&self, id: u64) {
        if let Ok(mut held) = self.held.lock() {
            let dump = held
                .iter()
                .find(|h| h.prepared.id == id)
                .map(|h| h.prepared.dump.clone());
            held.retain(|h| h.prepared.id != id && Some(&h.prepared.dump) != dump.as_ref());
        }
    }
}

/// Post `text` once to `POST /api/v2/telemetry/client`, as is. Returns the
/// answer's status.
///
/// # Errors
///
/// The request did not reach the server.
pub async fn post_report(
    client: &reqwest::Client,
    origin: &str,
    token: &str,
    client_version: &str,
    text: &str,
) -> Result<u16, reqwest::Error> {
    let url = format!("{}/api/v2/telemetry/client", origin.trim_end_matches('/'));
    let answer = client
        .post(&url)
        .bearer_auth(token)
        .header(crate::tokens::CLIENT_VERSION_HEADER, client_version)
        .header(reqwest::header::CONTENT_TYPE, "application/json")
        .body(text.to_owned())
        .send()
        .await?;
    Ok(answer.status().as_u16())
}

/// Whether `client_policy` names a reporting policy at all. Without one (no
/// policy stored yet: before the first sign-in, or the stored copy lost) the
/// level reads as `off` like `forbidden`, but "Send report" says the app is
/// waiting for the organization's policy rather than that it forbids reports.
#[must_use]
pub fn policy_known(client_policy: Option<&Value>) -> bool {
    client_policy
        .and_then(|p| p.get("client_telemetry"))
        .and_then(|e| e.get("policy"))
        .and_then(Value::as_str)
        .is_some()
}

// ---- commands ------------------------------------------------------------

/// The effective level for this device (the stored policy, the managed
/// level and the saved choice); `off` while the policy cannot be read.
fn current(auth: &crate::auth::AuthService) -> Resolved {
    let choice = auth
        .settings_files()
        .settings()
        .ok()
        .and_then(|s| s.telemetry_level);
    resolve(
        auth.stored_policy().as_ref(),
        crate::managed::telemetry_level().as_deref(),
        choice.as_deref(),
    )
}

/// `telemetry_level`: the effective level and whether the Settings control
/// is locked (`{level, locked}`, `locked` one of `forbidden`, `required`,
/// `managed`, or `null`), as the web reporter and the Settings control read it.
#[tauri::command]
pub fn telemetry_level(state: tauri::State<'_, crate::commands::AppState>) -> Resolved {
    current(&state.auth)
}

/// `telemetry_set_level`: save the person's choice (`off`, `errors`,
/// `errors_and_performance`) and answer the effective level, which the
/// policy may cap.
///
/// # Errors
///
/// Another level string, a locked level (the policy forbids or requires
/// reporting, or the device management set it), or the settings file could
/// not be written.
#[tauri::command]
pub fn telemetry_set_level(
    state: tauri::State<'_, crate::commands::AppState>,
    level: String,
) -> Result<Resolved, crate::error::HostError> {
    let chosen = Level::parse(&level).ok_or_else(|| {
        crate::error::HostError::Internal(format!("unknown telemetry level {level:?}"))
    })?;
    if let Some(why) = current(&state.auth).locked {
        return Err(crate::error::HostError::Internal(format!(
            "the telemetry level is locked ({why:?})"
        )));
    }
    let files = state.auth.settings_files();
    let mut settings = files.settings()?;
    settings.telemetry_level = Some(chosen.as_str().to_owned());
    files.save_settings(&settings)?;
    Ok(current(&state.auth))
}

/// `telemetry_webview_error`: keep the webview's latest scrubbed report.
/// Sends nothing: the web reporter already sent it under the same policy.
#[tauri::command]
pub fn telemetry_webview_error(errors: tauri::State<'_, WebviewErrors>, report: Value) {
    errors.record(&report);
}

/// One report "Send report" offers, as the dialog shows it.
#[derive(Debug, Clone, serde::Serialize)]
pub struct ReportPreview {
    /// The id `telemetry_send_dump` sends; `0` for a preview not held.
    pub id: u64,
    /// `crash`: a dump of an earlier run.
    pub source: &'static str,
    /// Exactly the bytes a send posts.
    pub text: String,
}

/// `telemetry_dump_preview`'s answer.
#[derive(Debug, Clone, serde::Serialize)]
pub struct DumpPreview {
    /// The policy forbids reporting: nothing is offered, and the button shows why.
    pub forbidden: bool,
    /// No policy is stored yet: nothing is offered until the app has it.
    pub no_policy: bool,
    /// The report to offer, or `None` when there is none (or it may not be sent).
    pub report: Option<ReportPreview>,
    /// Where a send goes: the deployment's origin.
    pub destination: Option<String>,
}

/// `telemetry_dump_preview`: build the report "Send report" offers (the
/// newest unsent crash dump) and return its exact text. With `hold` (the
/// default; the dialog's preview) the report is held under the returned id
/// for `telemetry_send_dump`; without it (a button asking whether there is
/// anything to offer) nothing is held and the id is `0`. Nothing under
/// `forbidden` or before a policy is stored.
#[tauri::command]
pub fn telemetry_dump_preview(
    state: tauri::State<'_, crate::commands::AppState>,
    reports: tauri::State<'_, SendReports>,
    hold: Option<bool>,
) -> DumpPreview {
    let destination = state.auth.state().ok().and_then(|s| s.origin);
    let no_policy = !policy_known(state.auth.stored_policy().as_ref());
    let forbidden = !no_policy && current(&state.auth).locked == Some(Locked::Forbidden);
    if forbidden || no_policy {
        return DumpPreview {
            forbidden,
            no_policy,
            report: None,
            destination,
        };
    }
    let report = DUMP_DIR
        .get()
        .map(PathBuf::as_path)
        .and_then(prepare_report)
        .map(|(dump, text)| {
            if hold == Some(false) {
                return ReportPreview {
                    id: 0,
                    source: "crash",
                    text,
                };
            }
            let held = reports.hold(dump, text);
            ReportPreview {
                id: held.id,
                source: "crash",
                text: held.text,
            }
        });
    DumpPreview {
        forbidden: false,
        no_policy: false,
        report,
        destination,
    }
}

/// Post a held report once, as previewed, and mark its dump sent.
async fn send_held(
    state: &crate::commands::AppState,
    fetches: &crate::net::WebFetch,
    prepared: &PreparedReport,
) -> Result<(), crate::error::HostError> {
    use crate::error::HostError;
    let origin = state
        .auth
        .state()
        .ok()
        .and_then(|s| s.origin)
        .ok_or(HostError::NotConnected)?;
    let token = state
        .auth
        .access_token()
        .await?
        .ok_or(HostError::NotConnected)?;
    let client = fetches.http.client().await;
    let status = post_report(
        client,
        &origin,
        &token.token,
        fetches.http.client_version(),
        &prepared.text,
    )
    .await
    .map_err(|_| HostError::Unreachable)?;
    if !(200..300).contains(&status) {
        return Err(HostError::Internal(format!(
            "the server did not accept the report ({status})"
        )));
    }
    // Accepted: a failure to mark it is logged by mark_dump_sent; the send happened.
    let _ = mark_dump_sent(&prepared.dump);
    Ok(())
}

/// `telemetry_send_dump`: post the previewed report `id` once, as previewed,
/// at any level (the person's explicit act) unless the policy forbids
/// reporting or none is stored yet, then mark its dump sent. A send that did
/// not go through keeps the report held, so it can be tried again.
///
/// # Errors
///
/// The policy forbids reporting or none is stored, `id` is not a held report
/// (or it was sent already, or is being sent), there is no session, the
/// request failed, or the server refused it.
#[tauri::command]
pub async fn telemetry_send_dump(
    state: tauri::State<'_, crate::commands::AppState>,
    reports: tauri::State<'_, SendReports>,
    fetches: tauri::State<'_, crate::net::WebFetch>,
    id: u64,
) -> Result<(), crate::error::HostError> {
    use crate::error::HostError;
    if !policy_known(state.auth.stored_policy().as_ref()) {
        return Err(HostError::NotConnected);
    }
    if current(&state.auth).locked == Some(Locked::Forbidden) {
        return Err(HostError::Unsupported(
            "your organization does not allow error reports".into(),
        ));
    }
    let prepared = reports
        .begin(id)
        .ok_or_else(|| HostError::Internal("this report is no longer offered".into()))?;
    if !prepared.dump.exists() {
        // Sent meanwhile (the upload at start, or another preview of it).
        reports.sent(id);
        return Err(HostError::Internal("this report was sent already".into()));
    }
    let result = send_held(&state, &fetches, &prepared).await;
    if result.is_ok() {
        reports.sent(id);
    } else {
        reports.failed(id);
    }
    result
}

/// At start: send the dumps left by an earlier run, when the level allows.
pub async fn upload_at_start(
    auth: std::sync::Arc<crate::auth::AuthService>,
    http: crate::net::SharedHttp,
    data_dir: PathBuf,
) {
    let level = current(&auth).level;
    if level == Level::Off {
        return;
    }
    let Some(origin) = auth.state().ok().and_then(|s| s.origin) else {
        return;
    };
    let Ok(Some(token)) = auth.access_token().await else {
        return;
    };
    let client = http.client().await;
    let sent = upload_pending(
        client,
        &data_dir.join(DUMP_DIR_NAME),
        level,
        &origin,
        &token.token,
        http.client_version(),
    )
    .await;
    if sent > 0 {
        log::info!("sent {sent} crash report(s) from an earlier run");
    }
}

#[cfg(test)]
#[path = "telemetry_tests.rs"]
mod tests;
