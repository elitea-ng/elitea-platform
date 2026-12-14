//! Client error reporting on the desktop host (ADR-0058 E9.4a): the crash
//! dump, its upload at the next start, the scrubber port against the shared
//! cases, and the webview error hook.

use std::sync::Arc;

use super::*;
use crate::testutil::{Res, serve};

const SCRUB_CASES: &str = include_str!("../../../../libs/ts/client-core/test/scrub-cases.json");

/// The panic hook is process-wide: the tests that set it take turns.
static HOOK: Mutex<()> = Mutex::new(());

/// Panic in a spawned thread with the hook writing into `dir`, then put the
/// previous hook back.
fn panic_into(dir: &Path, message: &'static str) {
    let _turn = HOOK
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    let target = dir.to_path_buf();
    std::panic::set_hook(panic_hook(move || Some(target.clone())));
    let joined = std::thread::spawn(move || panic!("{message}")).join();
    assert!(joined.is_err(), "the thread panicked");
    let _ = std::panic::take_hook();
}

fn dump_files(dir: &Path) -> Vec<PathBuf> {
    dumps(dir)
}

/// The dumps whose message holds `marker`: another test's panic while the
/// hook was set may have written one too.
fn dumps_with(dir: &Path, marker: &str) -> Vec<PathBuf> {
    dumps(dir)
        .into_iter()
        .filter(|p| std::fs::read_to_string(p).is_ok_and(|t| t.contains(marker)))
        .collect()
}

fn accepting() -> impl Fn(&crate::testutil::Req) -> Res + Send + Sync + 'static {
    |_req| Res::json(202, &serde_json::json!({"accepted": true}))
}

#[test]
fn the_scrubber_port_gives_every_shared_case_exactly() {
    let cases: Value = serde_json::from_str(SCRUB_CASES).expect("scrub-cases.json parses");
    let list = cases["cases"].as_array().expect("cases");
    assert_ne!(list.len(), 0);
    for case in list {
        let got = scrub_report(&case["input"]);
        assert_eq!(got, case["expected"], "case {}", case["name"]);
    }
}

#[test]
fn a_v2_personal_access_token_goes_with_its_prefix_and_id() {
    assert_eq!(
        scrub_text("elitea_pat_42_-q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2"),
        TOKEN_MARKER
    );
    assert_eq!(
        scrub_text("x elitea_pat_7_Ab3 y"),
        format!("x {TOKEN_MARKER} y")
    );
}

#[tokio::test]
async fn a_panic_leaves_a_private_bounded_scrubbed_dump_and_sends_nothing_at_off() {
    let dir = tempfile::tempdir().expect("tempdir");
    panic_into(
        dir.path(),
        "boom-first while reading /Users/alice/notes.txt from https://api.example.com/x?token=abc123secretvalue",
    );
    let files = dumps_with(dir.path(), "boom-first");
    assert_eq!(files.len(), 1, "{files:?}");
    let text = std::fs::read_to_string(&files[0]).expect("dump");
    assert!(text.len() <= MAX_DUMP_BYTES, "bounded");
    assert!(!text.contains("alice"), "no home directory: {text}");
    assert!(!text.contains("token=abc"), "no URL query: {text}");
    assert!(!text.contains("api.example.com/x?"), "no URL query: {text}");
    let report: Value = serde_json::from_str(&text).expect("json");
    assert_eq!(report["error_class"], "panic");
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt as _;
        let mode = std::fs::metadata(&files[0])
            .expect("meta")
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(mode, 0o600);
    }

    let server = serve(accepting()).await;
    let client = reqwest::Client::new();
    let sent = upload_pending(
        &client,
        dir.path(),
        Level::Off,
        &server.origin,
        "t",
        "1.0.0",
    )
    .await;
    assert_eq!(sent, 0);
    assert_eq!(server.seen().len(), 0, "nothing is sent at off");
}

#[tokio::test]
async fn at_errors_the_next_start_sends_one_scrubbed_report_once() {
    let dir = tempfile::tempdir().expect("tempdir");
    panic_into(dir.path(), "boom-second in C:\\Users\\bob\\app.exe");
    let server = serve(accepting()).await;
    let client = reqwest::Client::new();

    let pending = dump_files(dir.path()).len();
    assert_ne!(pending, 0);
    let first = upload_pending(
        &client,
        dir.path(),
        Level::Errors,
        &server.origin,
        "tok",
        "1.2.3",
    )
    .await;
    assert_eq!(first, pending);
    let seen = server.seen();
    assert_eq!(seen.len(), pending);
    let ours = seen
        .iter()
        .position(|r| r.body.contains("boom-second"))
        .expect("our report");
    let req = &seen[ours];
    assert_eq!(req.method, "POST");
    assert_eq!(req.path, "/api/v2/telemetry/client");
    assert_eq!(
        req.headers.get("authorization").map(String::as_str),
        Some("Bearer tok")
    );
    assert_eq!(
        req.headers.get("x-client-version").map(String::as_str),
        Some("1.2.3")
    );
    assert!(!req.body.contains("bob"), "{}", req.body);
    let body: Value = serde_json::from_str(&req.body).expect("json body");
    assert_eq!(body["error_class"], "panic");

    // A second start: the dump is marked sent, nothing goes again.
    let second = upload_pending(
        &client,
        dir.path(),
        Level::Errors,
        &server.origin,
        "tok",
        "1.2.3",
    )
    .await;
    assert_eq!(second, 0);
    assert_eq!(server.seen().len(), pending, "no second request");
    assert!(dump_files(dir.path()).iter().all(|p| is_sent(p)));
}

#[test]
fn only_the_newest_five_dumps_are_kept() {
    let dir = tempfile::tempdir().expect("tempdir");
    for i in 0..8 {
        let report = panic_report(&format!("panic {i}"), "");
        write_dump(dir.path(), &report).expect("write");
    }
    assert_eq!(dump_files(dir.path()).len(), KEPT_DUMPS);
}

#[test]
fn the_dump_carries_the_fields_the_server_documents() {
    // The `ClientErrorReport` schema in v2.yaml names the fields the route
    // reads; a dump carries the required ones under the same names.
    // A Windows checkout gives the spec CRLF line endings.
    let spec =
        include_str!("../../../../services/elitea-main/api/openapi/v2.yaml").replace("\r\n", "\n");
    let key = "\n    ClientErrorReport:\n";
    let body_start = spec.find(key).expect("ClientErrorReport schema") + key.len();
    // The schema runs until the next line indented four spaces or less: the
    // next schema under `components.schemas`, or the next section.
    let body = &spec[body_start..];
    let body_end = body
        .split_inclusive('\n')
        .take_while(|line| line.trim().is_empty() || line.starts_with("     "))
        .map(str::len)
        .sum::<usize>();
    let schema = &body[..body_end];
    let report = panic_report("m", "s");
    for field in ["error_class", "message", "app_version", "platform", "stack"] {
        // A property key, eight spaces in: `properties:` sits at six.
        assert!(
            schema.contains(&format!("\n        {field}:")),
            "{field} is in the report schema"
        );
        assert_ne!(report.get(field), None, "{field} is in a dump");
    }
}

#[test]
fn the_webview_hook_keeps_one_latest_scrubbed_report() {
    let errors = Arc::new(WebviewErrors::default());
    errors.record(&serde_json::json!({"error_class": "TypeError", "message": "first", "app_version": "1", "platform": "macos"}));
    errors.record(&serde_json::json!({
        "error_class": "RangeError",
        "message": "second at /Users/alice/x.ts",
        "app_version": "1",
        "platform": "macos",
        "prompt": "conversation text"
    }));
    let latest = errors.latest().expect("latest");
    assert_eq!(latest["error_class"], "RangeError");
    assert_eq!(
        latest.get("prompt"),
        None,
        "fields outside the shape are dropped"
    );
    assert!(!latest.to_string().contains("alice"));
}

#[test]
fn every_level_name_round_trips_and_matches_serde() {
    for name in LEVEL_NAMES {
        let level = Level::parse(name).expect("a listed name parses");
        assert_eq!(level.as_str(), name);
        assert_eq!(
            serde_json::to_value(level).expect("serializes"),
            Value::from(name)
        );
    }
    assert_eq!(Level::parse("verbose"), None);
}

#[test]
fn a_managed_level_above_the_policy_level_is_capped() {
    let policy =
        serde_json::json!({"client_telemetry": {"policy": "default_on", "level": "errors"}});
    let got = resolve(Some(&policy), Some("errors_and_performance"), None);
    assert_eq!(got.level, Level::Errors);
    assert_eq!(got.locked, Some(Locked::Managed));
}

#[tokio::test]
async fn an_expired_session_stops_the_upload_and_keeps_the_dumps() {
    let dir = tempfile::tempdir().expect("tempdir");
    for i in 0..3 {
        write_dump(dir.path(), &panic_report(&format!("p{i}"), "")).expect("write");
    }
    let server = serve(|_req| Res::json(401, &serde_json::json!({"error": "unauthorized"}))).await;
    let client = reqwest::Client::new();
    let sent = upload_pending(
        &client,
        dir.path(),
        Level::Errors,
        &server.origin,
        "old",
        "1.0.0",
    )
    .await;
    assert_eq!(sent, 0);
    assert_eq!(server.seen().len(), 1, "one refused request, then stop");
    assert!(
        dumps(dir.path()).iter().all(|p| !is_sent(p)),
        "kept for the next start"
    );
}

#[test]
fn a_long_panic_payload_keeps_the_panic_site() {
    let dir = tempfile::tempdir().expect("tempdir");
    let payload: &'static str =
        Box::leak(format!("boom-long {}", "x".repeat(4096)).into_boxed_str());
    panic_into(dir.path(), payload);
    let files = dumps_with(dir.path(), "boom-long");
    assert_eq!(files.len(), 1);
    let report: Value =
        serde_json::from_str(&std::fs::read_to_string(&files[0]).expect("dump")).expect("json");
    let message = report["message"].as_str().expect("message");
    assert!(
        message.contains("telemetry_tests.rs:"),
        "the site comes first: {message:.80}"
    );
}

#[tokio::test]
async fn a_sent_dump_is_posted_as_previewed_once_and_not_offered_again() {
    let dir = tempfile::tempdir().expect("tempdir");
    write_dump(
        dir.path(),
        &panic_report("boom-send in /Users/carol/app.rs", ""),
    )
    .expect("write");
    let server = serve(accepting()).await;
    let (dump, text) = prepare_report(dir.path()).expect("a dump is offered");
    assert!(!text.contains("carol"), "the preview is scrubbed: {text}");

    let reports = SendReports::default();
    let held = reports.hold(dump, text.clone());
    let prepared = reports.begin(held.id).expect("the previewed report");
    assert_eq!(
        reports.begin(held.id),
        None,
        "a second click while sending posts nothing"
    );
    assert!(
        server.seen().is_empty(),
        "nothing reaches the report route while the preview is shown"
    );

    let client = reqwest::Client::new();
    let status = post_report(&client, &server.origin, "tok", "1.2.3", &prepared.text)
        .await
        .expect("posted");
    assert_eq!(status, 202);
    let seen = server.seen();
    assert_eq!(seen.len(), 1);
    assert_eq!(seen[0].path, "/api/v2/telemetry/client");
    assert_eq!(
        seen[0].body, text,
        "the posted body is the previewed text, byte for byte"
    );

    mark_dump_sent(&prepared.dump).expect("marked");
    reports.sent(held.id);
    assert_eq!(reports.begin(held.id), None, "a report is sent once");
    assert_eq!(
        prepare_report(dir.path()),
        None,
        "the sent dump is not offered again"
    );
    // Nor uploaded again at the next start.
    let again = upload_pending(
        &client,
        dir.path(),
        Level::Errors,
        &server.origin,
        "tok",
        "1.2.3",
    )
    .await;
    assert_eq!(again, 0);
    assert_eq!(server.seen().len(), 1);
}

#[test]
fn a_failed_send_keeps_the_report_for_another_try() {
    let reports = SendReports::default();
    let held = reports.hold(PathBuf::from("a.json"), "a".into());
    let first = reports.begin(held.id).expect("held");
    reports.failed(held.id);
    let again = reports.begin(held.id).expect("held after a failure");
    assert_eq!(first, again, "the same bytes are tried again");
}

#[test]
fn a_later_preview_does_not_take_the_one_a_dialog_holds() {
    let reports = SendReports::default();
    let dialog = reports.hold(PathBuf::from("a.json"), "a".into());
    for _ in 0..HELD_REPORTS - 1 {
        let _ = reports.hold(PathBuf::from("a.json"), "a".into());
    }
    assert!(reports.begin(dialog.id).is_some(), "still held");
    reports.failed(dialog.id);
    // More previews than are held drop the oldest one not being sent.
    let _ = reports.hold(PathBuf::from("a.json"), "a".into());
    assert_eq!(reports.begin(dialog.id), None);
}

#[test]
fn once_sent_no_other_preview_of_the_same_dump_is_sent() {
    let reports = SendReports::default();
    let first = reports.hold(PathBuf::from("a.json"), "a".into());
    let second = reports.hold(PathBuf::from("a.json"), "a".into());
    let other = reports.hold(PathBuf::from("b.json"), "b".into());
    let _ = reports.begin(first.id).expect("held");
    reports.sent(first.id);
    assert_eq!(
        reports.begin(second.id),
        None,
        "the same dump is not posted twice"
    );
    assert!(
        reports.begin(other.id).is_some(),
        "another dump stays offered"
    );
}

#[test]
fn a_dump_that_cannot_be_renamed_is_removed_not_offered_again() {
    let dir = tempfile::tempdir().expect("tempdir");
    let dump = write_dump(dir.path(), &panic_report("rename", "")).expect("write");
    // A directory where the marked name would go makes the rename fail.
    std::fs::create_dir(dump.with_extension("sent.json")).expect("block the rename");
    mark_dump_sent(&dump).expect("removed instead");
    assert!(!dump.exists());
    assert_eq!(prepare_report(dir.path()), None);
}

#[test]
fn the_webview_error_is_not_offered_the_reporter_sends_it() {
    let dir = tempfile::tempdir().expect("tempdir");
    let webview = WebviewErrors::default();
    webview.record(&serde_json::json!({"error_class": "TypeError", "message": "render failed", "app_version": "1", "platform": "macos"}));
    assert!(webview.latest().is_some());
    assert_eq!(
        prepare_report(dir.path()),
        None,
        "only a crash dump is offered"
    );
}

#[test]
fn nothing_is_offered_without_a_dump() {
    let dir = tempfile::tempdir().expect("tempdir");
    assert_eq!(prepare_report(dir.path()), None);
}

#[test]
fn a_missing_policy_is_told_apart_from_forbidden() {
    let forbidden =
        serde_json::json!({"client_telemetry": {"policy": "forbidden", "level": "errors"}});
    assert!(policy_known(Some(&forbidden)));
    assert!(!policy_known(None));
    assert!(!policy_known(Some(&serde_json::json!({}))));
}

#[test]
fn the_ceiling_is_the_policy_level_and_off_when_forbidden() {
    let policy =
        |p: &str, l: &str| serde_json::json!({"client_telemetry": {"policy": p, "level": l}});
    let on = policy("default_on", "errors_and_performance");
    assert_eq!(
        resolve(Some(&on), None, Some("off")).ceiling,
        Level::ErrorsAndPerformance
    );
    let forbidden = policy("forbidden", "errors");
    assert_eq!(resolve(Some(&forbidden), None, None).ceiling, Level::Off);
    assert_eq!(resolve(None, None, None).ceiling, Level::Off);
}

/// The managed level from an enforced preference (E9.13 #2705), through the
/// same resolver the reporter and the Settings control read.
fn managed(value: &str) -> Option<String> {
    crate::managed::managed_telemetry_level(&crate::managed::Preference {
        forced: true,
        value: Some(value.to_owned()),
    })
}

#[test]
fn a_managed_level_beats_the_choice_and_the_default_and_loses_to_forbidden() {
    let policy = |p: &str| serde_json::json!({"client_telemetry": {"policy": p, "level": "errors_and_performance"}});
    let errors = managed("errors");
    // Beats the person's choice, under either default.
    for default in ["default_off", "default_on"] {
        let got = resolve(Some(&policy(default)), errors.as_deref(), Some("off"));
        assert_eq!(got.level, Level::Errors, "{default}: beats the choice");
        assert_eq!(got.locked, Some(Locked::Managed));
    }
    // Beats the policy's default: `default_on` alone would give its level.
    let got = resolve(Some(&policy("default_on")), errors.as_deref(), None);
    assert_eq!(got.level, Level::Errors, "beats the default");
    // A managed `off` silences a `default_on` device.
    let off = managed("off");
    assert_eq!(
        resolve(Some(&policy("default_on")), off.as_deref(), None).level,
        Level::Off
    );
    // `forbidden` beats a managed `errors`.
    let got = resolve(
        Some(&policy("forbidden")),
        errors.as_deref(),
        Some("errors"),
    );
    assert_eq!(got.level, Level::Off);
    assert_eq!(got.locked, Some(Locked::Forbidden));
}

#[test]
fn an_invalid_managed_level_is_ignored() {
    let policy =
        serde_json::json!({"client_telemetry": {"policy": "default_off", "level": "errors"}});
    for raw in ["verbose", "Errors", "", "errors,off"] {
        let level = managed(raw);
        assert_eq!(level, None, "{raw:?} is not a level");
        let got = resolve(Some(&policy), level.as_deref(), Some("errors"));
        assert_eq!(
            got.level,
            Level::Errors,
            "{raw:?}: the person's choice applies"
        );
        assert_eq!(got.locked, None, "{raw:?}: nothing is locked");
    }
}
