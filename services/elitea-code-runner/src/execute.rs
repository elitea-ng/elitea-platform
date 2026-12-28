//! Fixed image adapter entrypoint, launched under the bounded PID-1 runner.
#![forbid(unsafe_code)]
use std::process::Command;
mod code_platform_bridge;
mod code_platform_helper;
mod code_platform_launch;
mod code_platform_mailbox;
mod code_platform_signature;
mod code_prepared_extensions;
mod skill_script_exec;
mod workspace_content;
// PID-1 owns hydration; this binary only verifies the retained workspace entry.
#[allow(dead_code)]
mod workspace_lifecycle;

const REQUEST: &str = "/workspace/.elitea-code.json";
const LIMIT: u64 = 1024 * 1024;
const PYTHON_NATIVE_POLICY: &str = "python-native-v1";
const NATIVE_PYTHON_BIN: &str = "/usr/local/bin/python3";
const NATIVE_PYTHON_ADAPTER: &str = "/opt/elitea-code/python_native.py";
const NODE_NATIVE_POLICY: &str = "node-native-v1";
const NATIVE_NODE_BIN: &str = "/usr/local/bin/node";
const NATIVE_NODE_ADAPTER: &str = "/opt/elitea-code/node_native.mjs";
const NATIVE_NODE_ADAPTER_DIR: &str = "/opt/elitea-code";
const NATIVE_BUNDLE_DIR: &str = "/workspace/native-bundle";
const RESULT_PATH: &str = "/workspace/.elitea-code-result";
const WORKSPACE_WHEELS_DIR: &str = "/workspace/wheels";
const WORKSPACE_TMP_DIR: &str = "/workspace/tmp";

fn is_native_python_policy(policy_revision: &str) -> bool {
    policy_revision == PYTHON_NATIVE_POLICY
}

fn is_native_node_policy(policy_revision: &str) -> bool {
    policy_revision == NODE_NATIVE_POLICY
}

/// Private descriptors the native Node.js adapter reads and writes the
/// platform frames and the direct result on. Descriptor 0 is /dev/null and
/// descriptor 1 is the log stream (stderr) for user code.
const NODE_PROTOCOL_IN_FD: i32 = 3;
const NODE_PROTOCOL_OUT_FD: i32 = 4;
const NODE_LAUNCH_ARG: &str = "--node-launch";
const EXECUTE_BIN: &str = "/usr/local/bin/elitea-code-execute";

/// The command the runner (or the platform bridge) starts: this binary in its
/// Node.js launch mode, which moves the protocol pipes to private descriptors
/// and then replaces itself with Node.js (`node_runtime_command`).
fn native_node_command() -> Command {
    let mut command = Command::new(EXECUTE_BIN);
    command
        .env_clear()
        .env("HOME", WORKSPACE_TMP_DIR)
        .env("TMPDIR", WORKSPACE_TMP_DIR)
        .env("NODE_NO_WARNINGS", "1")
        .arg(NODE_LAUNCH_ARG);
    command
}

/// Node.js under its permission model: read access to the adapter files, the
/// request and the prepared bundle, write access to the scratch directory and
/// the result file only. Child processes, workers, native addons, WASI, FFI,
/// the inspector and the network stay denied (the Deno profile denies the
/// network too; egress is the pod's policy).
fn node_runtime_command() -> Command {
    let mut command = Command::new(NATIVE_NODE_BIN);
    command.args([
        "--permission".to_owned(),
        "--no-addons".to_owned(),
        "--disable-proto=throw".to_owned(),
        format!("--allow-fs-read={NATIVE_NODE_ADAPTER_DIR}"),
        format!("--allow-fs-read={REQUEST}"),
        format!("--allow-fs-read={NATIVE_BUNDLE_DIR}"),
        format!("--allow-fs-read={WORKSPACE_TMP_DIR}"),
        format!("--allow-fs-write={WORKSPACE_TMP_DIR}"),
        format!("--allow-fs-write={RESULT_PATH}"),
        NATIVE_NODE_ADAPTER.to_owned(),
        REQUEST.to_owned(),
        WORKSPACE_TMP_DIR.to_owned(),
    ]);
    command
}

/// Runs in the launch mode: keeps the inherited stdin and stdout as
/// descriptors 3 and 4, points descriptor 0 at /dev/null and descriptor 1 at
/// stderr, then replaces the process with Node.js. Returns only on failure.
fn node_launch() -> std::io::Error {
    use std::os::{fd::AsRawFd as _, fd::IntoRawFd as _, unix::process::CommandExt as _};
    let setup = || -> std::io::Result<()> {
        let protocol_in = rustix::io::dup(rustix::stdio::stdin())?;
        let protocol_out = rustix::io::dup(rustix::stdio::stdout())?;
        if protocol_in.as_raw_fd() != NODE_PROTOCOL_IN_FD
            || protocol_out.as_raw_fd() != NODE_PROTOCOL_OUT_FD
        {
            return Err(std::io::Error::other(
                "Node.js launch found unexpected open descriptors",
            ));
        }
        // Both stay open across the exec below.
        let _ = protocol_in.into_raw_fd();
        let _ = protocol_out.into_raw_fd();
        let null = std::fs::File::open("/dev/null")?;
        rustix::stdio::dup2_stdin(&null)?;
        rustix::stdio::dup2_stdout(rustix::stdio::stderr())?;
        Ok(())
    };
    if let Err(error) = setup() {
        return error;
    }
    node_runtime_command().exec()
}

fn native_python_command(wheels_dir: Option<&std::path::Path>) -> Command {
    let mut command = Command::new(NATIVE_PYTHON_BIN);
    command
        .env_clear()
        .env("PYTHONDONTWRITEBYTECODE", "1")
        .env("PYTHONNOUSERSITE", "1")
        .env("PYTHONUNBUFFERED", "1")
        .env("HOME", WORKSPACE_TMP_DIR)
        .env("TMPDIR", WORKSPACE_TMP_DIR)
        .args([NATIVE_PYTHON_ADAPTER, REQUEST]);
    if let Some(wheels) = wheels_dir {
        command.env("PYTHONPATH", wheels);
    }
    command
}

fn verify_native_python_wheels(
    wheels_dir: &std::path::Path,
    prepared_dependencies: bool,
) -> Result<Option<&std::path::Path>, Box<dyn std::error::Error>> {
    if prepared_dependencies {
        // The supervisor already verified `request["dependency_bundle_sha256"]`
        // (the outer transport bundle over `elitea-python-lock.json` and
        // `skill-wheels.tar`) and cross-checked `skill-wheels.tar` against
        // `elitea-python-lock.json` before mounting `/workspace/wheels`
        // read-only. Inside the container, `/workspace/wheels/bundle.json`
        // carries the inner unpacked-wheels manifest self-digest (distinct
        // from the outer transport bundle digest), so verify the unpacked
        // tree's self-digest, bounds, and per-file SHA-256s here (matching
        // `skill_script_exec::execute_in_dirs`).
        skill_script_exec::verify_wheels_bundle_dir(wheels_dir, None)?;
        Ok(Some(wheels_dir))
    } else {
        match std::fs::symlink_metadata(wheels_dir) {
            Ok(_) => Err("unexpected wheels directory without dependency_bundle_sha256".into()),
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(None),
            Err(err) => Err(err.into()),
        }
    }
}

fn adapter(language: &str) -> Result<&'static str, &'static str> {
    match language {
        "python" => Ok("/opt/elitea-code/python.mjs"),
        "javascript" | "typescript" => Ok("/opt/elitea-code/javascript.mjs"),
        _ => Err("This runtime image does not support the requested Code language"),
    }
}

fn command(language: &str) -> Result<Command, &'static str> {
    if language == "rust" {
        let mut command = Command::new("/usr/local/bin/elitea-code-rust");
        command.env_clear();
        return Ok(command);
    }
    let mut command = Command::new("/usr/local/bin/deno");
    command
        .env_clear()
        .env("DENO_DIR", "/opt/deno-cache")
        .env("HOME", "/workspace");
    command.args([
        "run",
        "--no-prompt",
        "--cached-only",
        "--no-config",
        "--node-modules-dir=none",
        "--frozen",
        "--lock=/opt/elitea-code/deno.lock",
        "--allow-read=/opt/elitea-code,/opt/deno-cache,/workspace",
        "--allow-write=/workspace",
        "--allow-env=NODE_DEBUG",
        "--deny-net",
        "--deny-run",
        "--deny-ffi",
        adapter(language)?,
        REQUEST,
        if language == "python" {
            "/workspace/wheels"
        } else {
            "/workspace"
        },
    ]);
    Ok(command)
}

fn base_revision(request: &serde_json::Value) -> Result<Option<u64>, &'static str> {
    code_prepared_extensions::base_revision(request).map(Some)
}

fn uses_dependency_bundle(request: &serde_json::Value) -> Result<bool, &'static str> {
    match (
        base_revision(request)?,
        request.get("dependency_bundle_sha256"),
    ) {
        (Some(1), None) if request.get("native_dependencies").is_none() => Ok(false),
        (Some(3), Some(serde_json::Value::String(digest)))
            if digest.len() == 64
                && digest
                    .bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
                && request.get("native_dependencies").is_some_and(|n| {
                    matches!(
                        (request["language"].as_str(), n["kind"].as_str()),
                        (Some("javascript" | "typescript"), Some("deno" | "node"))
                            | (Some("rust"), Some("cargo"))
                    )
                }) =>
        {
            Ok(true)
        }
        (Some(2), Some(serde_json::Value::String(digest)))
            if request.get("language").and_then(serde_json::Value::as_str) == Some("python")
                && request.get("native_dependencies").is_none()
                && digest.len() == 64
                && digest
                    .bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)) =>
        {
            Ok(true)
        }
        _ => Err("Code request has an invalid revision or Python dependency identity"),
    }
}

/// The mirror registries a JavaScript bundle was prepared from (#3490):
/// the hydrated bundle's `elitea-javascript-registries.json`, which the
/// adapter's preparation wrote in mirror mode and hydration verified
/// against the digest-bound record. Absent: the public registries.
#[derive(serde::Deserialize, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
struct BundleRegistries {
    npm: Option<String>,
    jsr: Option<String>,
}

fn bundle_registries(
    path: &std::path::Path,
) -> Result<Option<BundleRegistries>, Box<dyn std::error::Error>> {
    let bytes = match std::fs::symlink_metadata(path) {
        Ok(stat) if stat.is_file() && stat.len() <= 2048 => std::fs::read(path)?,
        Ok(_) => return Err("Native registries record is invalid".into()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(error.into()),
    };
    let registries: BundleRegistries = serde_json::from_slice(&bytes)?;
    if [&registries.npm, &registries.jsr]
        .into_iter()
        .flatten()
        .any(|url| registry_host(url).is_none())
    {
        return Err("Native registries record is invalid".into());
    }
    Ok(Some(registries))
}

/// The host of `https://<host>/<path>/`, as the worker's `registry_host`.
fn registry_host(url: &str) -> Option<&str> {
    if url.len() > 256 || !url.ends_with('/') {
        return None;
    }
    let (host, path) = url.strip_prefix("https://")?.split_once('/')?;
    let labels: Vec<&str> = host.split('.').collect();
    let dns = !host.is_empty()
        && host.len() <= 253
        && labels.iter().all(|label| {
            !label.is_empty()
                && label.len() <= 63
                && label
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
                && !label.starts_with('-')
                && !label.ends_with('-')
        })
        && labels
            .last()
            .is_some_and(|last| !last.bytes().all(|b| b.is_ascii_digit()));
    let path_ok = path.is_empty()
        || path.strip_suffix('/').is_some_and(|segments| {
            segments.split('/').all(|segment| {
                !segment.is_empty()
                    && segment != "."
                    && segment != ".."
                    && segment
                        .bytes()
                        .all(|b| b.is_ascii_alphanumeric() || b"-._~".contains(&b))
            })
        });
    (dns && path_ok).then_some(host)
}

/// The execution import grant: the public registry hosts, or the mirror
/// hosts the bundle was prepared from (#3490), or no remote module at all.
fn import_grant(registries: Option<&BundleRegistries>) -> String {
    let Some(registries) = registries else {
        return "--allow-import=jsr.io,registry.npmjs.org".to_owned();
    };
    let hosts: std::collections::BTreeSet<&str> = [&registries.npm, &registries.jsr]
        .into_iter()
        .flatten()
        .filter_map(|url| registry_host(url))
        .collect();
    if hosts.is_empty() {
        "--no-remote".to_owned()
    } else {
        format!(
            "--allow-import={}",
            hosts.into_iter().collect::<Vec<_>>().join(",")
        )
    }
}

fn prepare()
-> Result<(Command, Option<code_platform_bridge::LaunchBinding>), Box<dyn std::error::Error>> {
    if std::env::args().skip(1).collect::<Vec<_>>() != [REQUEST] {
        return Err("Code launcher accepts only the fixed prepared request path".into());
    }
    let bytes = code_platform_launch::read_fixed(REQUEST, LIMIT as usize)?;
    let request: serde_json::Value = serde_json::from_slice(&bytes)?;
    let prepared_dependencies = uses_dependency_bundle(&request)?;
    if let Some(binding) = request.get("workspace") {
        workspace_lifecycle::verify_workspace_entry(binding)?;
    }
    let language = request
        .get("language")
        .and_then(serde_json::Value::as_str)
        .ok_or("Code request has no language")?;
    let native_python = language == "python"
        && request
            .get("policy_revision")
            .and_then(serde_json::Value::as_str)
            .is_some_and(is_native_python_policy);
    if native_python {
        std::fs::create_dir_all(WORKSPACE_TMP_DIR)?;
        let wheels_path = std::path::Path::new(WORKSPACE_WHEELS_DIR);
        if prepared_dependencies {
            skill_script_exec::assert_wheels_dir_readonly(wheels_path)?;
        }
        let wheels_dir = verify_native_python_wheels(wheels_path, prepared_dependencies)?;
        let command = native_python_command(wheels_dir);
        let binding = if request["revision"] == 5 {
            Some(code_platform_launch::capture(
                &bytes,
                &request,
                std::time::Duration::from_secs(
                    request["timeout_seconds"]
                        .as_u64()
                        .ok_or("Code timeout is invalid")?,
                ),
                None,
            )?)
        } else {
            None
        };
        return Ok((command, binding));
    }
    let native_node = matches!(language, "javascript" | "typescript")
        && request
            .get("policy_revision")
            .and_then(serde_json::Value::as_str)
            .is_some_and(is_native_node_policy);
    if native_node {
        std::fs::create_dir_all(WORKSPACE_TMP_DIR)?;
        if prepared_dependencies {
            if request
                .get("native_dependencies")
                .and_then(|n| n.get("kind"))
                .and_then(serde_json::Value::as_str)
                != Some("node")
            {
                return Err("Native Node.js policy requires kind node dependencies".into());
            }
            let ready =
                std::path::Path::new("/workspace/native-bundle/elitea-native-ready-v2.json");
            let stat = std::fs::symlink_metadata(ready)?;
            if !stat.is_file() || stat.len() > 128 * 1024 {
                return Err("Native ready proof is missing".into());
            }
        }
        let command = native_node_command();
        let binding = if request["revision"] == 5 {
            Some(code_platform_launch::capture(
                &bytes,
                &request,
                std::time::Duration::from_secs(
                    request["timeout_seconds"]
                        .as_u64()
                        .ok_or("Code timeout is invalid")?,
                ),
                None,
            )?)
        } else {
            None
        };
        return Ok((command, binding));
    }
    let mut command = command(language)?;
    if request.get("native_dependencies").is_some()
        && matches!(language, "javascript" | "typescript")
    {
        if request
            .get("native_dependencies")
            .and_then(|n| n.get("kind"))
            .and_then(serde_json::Value::as_str)
            != Some("deno")
        {
            return Err("Deno runtime requires kind deno dependencies".into());
        }
        let base = std::path::Path::new("/workspace/native-bundle");
        let ready = base.join("elitea-native-ready-v2.json");
        let stat = std::fs::symlink_metadata(&ready)?;
        if !stat.is_file() || stat.len() > 128 * 1024 {
            return Err("Native ready proof is missing".into());
        }
        // The adapter verifies the exact ready record and all file hashes before source execution.
        let registries = bundle_registries(&base.join("cache/elitea-javascript-registries.json"))?;
        command = Command::new("/usr/local/bin/deno");
        command
            .env_clear()
            .env("DENO_DIR", "/workspace/native-bundle/cache/deno-cache")
            .env("HOME", "/workspace");
        if let Some(registries) = &registries {
            // #3490: resolve the cache against the mirrors it was prepared
            // from. --deny-net below still forbids any network access.
            if let Some(npm) = &registries.npm {
                command.env("NPM_CONFIG_REGISTRY", npm);
            }
            if let Some(jsr) = &registries.jsr {
                command.env("JSR_URL", jsr);
            }
        }
        let import = import_grant(registries.as_ref());
        command.args([
            "run",
            "--no-prompt",
            "--cached-only",
            "--no-config",
            "--node-modules-dir=none",
            "--frozen",
            "--lock=/workspace/native-bundle/cache/elitea-javascript-lock.json",
            import.as_str(),
            "--allow-read=/opt/elitea-code,/workspace",
            "--allow-write=/workspace",
            "--allow-env=NODE_DEBUG",
            "--deny-net",
            "--deny-run",
            "--deny-ffi",
            adapter(language)?,
            REQUEST,
            "/workspace",
        ]);
    }
    if language == "python" && !prepared_dependencies {
        std::fs::create_dir_all("/workspace/wheels")?;
        // Image-owned assets only; never reuse another job's writable cache.
        for entry in std::fs::read_dir("/opt/elitea-wheels")? {
            let entry = entry?;
            if !entry.file_type()?.is_file() {
                return Err("Unexpected entry in immutable Python wheel cache".into());
            }
            std::fs::copy(
                entry.path(),
                std::path::Path::new("/workspace/wheels").join(entry.file_name()),
            )?;
        }
    }
    let binding = if request["revision"] == 5 && language != "rust" {
        Some(code_platform_launch::capture(
            &bytes,
            &request,
            std::time::Duration::from_secs(
                request["timeout_seconds"]
                    .as_u64()
                    .ok_or("Code timeout is invalid")?,
            ),
            None,
        )?)
    } else {
        None
    };
    Ok((command, binding))
}

fn main() {
    if std::env::args().skip(1).collect::<Vec<_>>() == [NODE_LAUNCH_ARG] {
        eprintln!("Code runtime could not start: {}", node_launch());
        std::process::exit(2);
    }
    if let Some(command) = std::env::args().nth(1)
        && matches!(
            command.as_str(),
            "--platform-bind" | "--platform-read" | "--platform-reply"
        )
    {
        if std::env::args().count() != 2 || code_platform_helper::run(&command).is_err() {
            eprintln!("Code platform helper requires reconciliation");
            std::process::exit(2);
        }
        return;
    }
    if std::env::args().skip(1).collect::<Vec<_>>() == [REQUEST]
        && let Ok(bytes) = code_platform_launch::read_fixed(REQUEST, LIMIT as usize)
        && let Ok(request) = serde_json::from_slice::<serde_json::Value>(&bytes)
        && request.get("revision").and_then(serde_json::Value::as_u64) == Some(6)
        && request.get("skill_script").is_some()
    {
        if code_prepared_extensions::base_revision(&request).is_err() {
            eprintln!("Code skill script revision validation failed");
            std::process::exit(2);
        }
        match skill_script_exec::run_from_request(&request) {
            Ok(receipt) => {
                let encoded =
                    serde_json::to_vec(&receipt).unwrap_or_else(|_| std::process::exit(2));
                use std::io::Write as _;
                let mut out = std::io::stdout().lock();
                if out.write_all(&encoded).is_err()
                    || out.write_all(b"\n").is_err()
                    || out.flush().is_err()
                {
                    std::process::exit(2);
                }
                return;
            }
            Err(err) => {
                eprintln!("Code skill script execution failed: {err}");
                std::process::exit(2);
            }
        }
    }
    let (mut command, binding) = match prepare() {
        Ok(value) => value,
        Err(error) => {
            eprintln!("Code runtime launch failed: {error}");
            std::process::exit(2);
        }
    };
    if let Some(binding) = binding {
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .unwrap_or_else(|_| std::process::exit(2));
        if runtime
            .block_on(code_platform_bridge::run(
                tokio::process::Command::from(command),
                binding,
            ))
            .is_err()
        {
            eprintln!("Code platform retained process requires reconciliation");
            std::process::exit(2);
        }
        return;
    }
    // Replacement preserves the runner's child process identity and deadline.
    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        let error = command.exec();
        eprintln!("Code runtime could not start: {error}");
        std::process::exit(2);
    }
    #[cfg(not(unix))]
    {
        let _ = &mut command;
        eprintln!("Code runtime images require a Unix container");
        std::process::exit(2);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn language_selects_only_fixed_adapters() {
        assert_eq!(adapter("python").unwrap(), "/opt/elitea-code/python.mjs");
        assert_eq!(
            adapter("typescript").unwrap(),
            adapter("javascript").unwrap()
        );
        assert!(adapter("../../bin/sh").is_err());
        assert!(adapter("rust").is_err());
        assert_eq!(
            command("rust").unwrap().get_program(),
            "/usr/local/bin/elitea-code-rust"
        );
    }
    #[test]
    fn launch_disables_network_and_subprocesses_and_uses_fixed_request() {
        let command = command("python").unwrap();
        let args: Vec<_> = command.get_args().map(|a| a.to_str().unwrap()).collect();
        for required in [
            "--deny-net",
            "--deny-run",
            "--deny-ffi",
            "--cached-only",
            "--no-config",
            "--node-modules-dir=none",
            "--frozen",
            REQUEST,
        ] {
            assert!(args.contains(&required));
        }
        assert_eq!(command.get_envs().count(), 2);
    }

    #[test]
    fn execution_imports_from_the_registries_the_bundle_was_prepared_from() {
        assert_eq!(
            import_grant(None),
            "--allow-import=jsr.io,registry.npmjs.org"
        );
        let mirrors = BundleRegistries {
            npm: Some("https://npm.mirror.example/api/npm/".into()),
            jsr: Some("https://jsr.mirror.example/".into()),
        };
        assert_eq!(
            import_grant(Some(&mirrors)),
            "--allow-import=jsr.mirror.example,npm.mirror.example"
        );
        let none = BundleRegistries {
            npm: None,
            jsr: None,
        };
        assert_eq!(import_grant(Some(&none)), "--no-remote");
        let directory = tempfile::tempdir().unwrap();
        let path = directory.path().join("elitea-javascript-registries.json");
        assert_eq!(bundle_registries(&path).unwrap(), None);
        std::fs::write(&path, br#"{"npm":"https://npm.mirror.example/"}"#).unwrap();
        assert_eq!(
            bundle_registries(&path).unwrap(),
            Some(BundleRegistries {
                npm: Some("https://npm.mirror.example/".into()),
                jsr: None
            })
        );
        for invalid in [
            r#"{"npm":"http://npm.mirror.example/"}"#,
            r#"{"npm":"https://npm.mirror.example:8443/"}"#,
            r#"{"crates":"sparse+https://crates.mirror.example/"}"#,
        ] {
            std::fs::write(&path, invalid).unwrap();
            assert!(bundle_registries(&path).is_err(), "{invalid}");
        }
    }

    #[test]
    fn dependency_identity_cannot_downgrade_or_select_another_language() {
        let root = "a".repeat(64);
        assert!(
            !uses_dependency_bundle(&serde_json::json!({"revision":1,"language":"python"}))
                .unwrap()
        );
        assert!(uses_dependency_bundle(&serde_json::json!({"revision":2,"language":"python","dependency_bundle_sha256":root})).unwrap());
        for request in [
            serde_json::json!({"revision":1,"language":"python","dependency_bundle_sha256":root}),
            serde_json::json!({"revision":2,"language":"rust","dependency_bundle_sha256":root}),
            serde_json::json!({"revision":2,"language":"python"}),
            serde_json::json!({"revision":2,"language":"python","dependency_bundle_sha256":root.to_uppercase()}),
            serde_json::json!({"revision":2,"language":"python","dependency_bundle_sha256":format!("sha256:{root}")}),
            serde_json::json!({"revision":1,"language":"python","dependency_bundle_sha256":null}),
        ] {
            assert!(uses_dependency_bundle(&request).is_err());
        }
    }

    #[test]
    fn native_python_policy_clears_env_and_wires_verified_wheels() {
        assert!(is_native_python_policy("python-native-v1"));
        assert!(!is_native_python_policy("python-js-v1"));
        assert!(!is_native_python_policy("python-native-v2"));
        assert!(!is_native_python_policy(""));

        let base = native_python_command(None);
        assert_eq!(base.get_program(), NATIVE_PYTHON_BIN);
        let args: Vec<_> = base.get_args().map(|a| a.to_str().unwrap()).collect();
        assert_eq!(args, [NATIVE_PYTHON_ADAPTER, REQUEST]);
        let envs: std::collections::BTreeMap<_, _> = base
            .get_envs()
            .map(|(k, v)| {
                (
                    k.to_str().unwrap().to_owned(),
                    v.and_then(|s| s.to_str()).unwrap_or("").to_owned(),
                )
            })
            .collect();
        assert_eq!(envs.len(), 5);
        assert_eq!(
            envs.get("PYTHONDONTWRITEBYTECODE").map(String::as_str),
            Some("1")
        );
        assert_eq!(envs.get("PYTHONNOUSERSITE").map(String::as_str), Some("1"));
        assert_eq!(envs.get("PYTHONUNBUFFERED").map(String::as_str), Some("1"));
        assert_eq!(
            envs.get("HOME").map(String::as_str),
            Some(WORKSPACE_TMP_DIR)
        );
        assert_eq!(
            envs.get("TMPDIR").map(String::as_str),
            Some(WORKSPACE_TMP_DIR)
        );
        assert!(!envs.contains_key("PYTHONPATH"));

        let bundled = native_python_command(Some(std::path::Path::new(WORKSPACE_WHEELS_DIR)));
        let envs2: std::collections::BTreeMap<_, _> = bundled
            .get_envs()
            .map(|(k, v)| {
                (
                    k.to_str().unwrap().to_owned(),
                    v.and_then(|s| s.to_str()).unwrap_or("").to_owned(),
                )
            })
            .collect();
        assert_eq!(
            envs2.get("PYTHONPATH").map(String::as_str),
            Some(WORKSPACE_WHEELS_DIR)
        );
    }

    #[test]
    fn native_node_policy_clears_env_uses_hardened_flags_and_accepts_node_kind() {
        assert!(is_native_node_policy("node-native-v1"));
        assert!(!is_native_node_policy("deno-native-v2"));
        assert!(!is_native_node_policy("node-native-v2"));
        assert!(!is_native_node_policy(""));

        let cmd = native_node_command();
        assert_eq!(cmd.get_program(), EXECUTE_BIN);
        let args: Vec<_> = cmd.get_args().map(|a| a.to_str().unwrap()).collect();
        assert_eq!(args, [NODE_LAUNCH_ARG]);

        let node = node_runtime_command();
        assert_eq!(node.get_program(), NATIVE_NODE_BIN);
        let args: Vec<_> = node.get_args().map(|a| a.to_str().unwrap()).collect();
        assert_eq!(
            args,
            [
                "--permission",
                "--no-addons",
                "--disable-proto=throw",
                "--allow-fs-read=/opt/elitea-code",
                "--allow-fs-read=/workspace/.elitea-code.json",
                "--allow-fs-read=/workspace/native-bundle",
                "--allow-fs-read=/workspace/tmp",
                "--allow-fs-write=/workspace/tmp",
                "--allow-fs-write=/workspace/.elitea-code-result",
                NATIVE_NODE_ADAPTER,
                REQUEST,
                WORKSPACE_TMP_DIR,
            ]
        );
        for denied in [
            "--allow-child-process",
            "--allow-worker",
            "--allow-addons",
            "--allow-wasi",
            "--allow-net",
            "--allow-inspector",
        ] {
            assert!(!args.contains(&denied));
        }
        let envs: std::collections::BTreeMap<_, _> = cmd
            .get_envs()
            .map(|(k, v)| {
                (
                    k.to_str().unwrap().to_owned(),
                    v.and_then(|s| s.to_str()).unwrap_or("").to_owned(),
                )
            })
            .collect();
        assert_eq!(envs.len(), 3);
        assert_eq!(
            envs.get("HOME").map(String::as_str),
            Some(WORKSPACE_TMP_DIR)
        );
        assert_eq!(
            envs.get("TMPDIR").map(String::as_str),
            Some(WORKSPACE_TMP_DIR)
        );
        assert_eq!(envs.get("NODE_NO_WARNINGS").map(String::as_str), Some("1"));

        let root = "a".repeat(64);
        for lang in ["javascript", "typescript"] {
            assert!(
                uses_dependency_bundle(&serde_json::json!({
                    "revision": 3,
                    "language": lang,
                    "dependency_bundle_sha256": root,
                    "native_dependencies": {"kind": "node"}
                }))
                .unwrap()
            );
            assert!(
                uses_dependency_bundle(&serde_json::json!({
                    "revision": 3,
                    "language": lang,
                    "dependency_bundle_sha256": root,
                    "native_dependencies": {"kind": "deno"}
                }))
                .unwrap()
            );
        }
        assert!(
            uses_dependency_bundle(&serde_json::json!({
                "revision": 3,
                "language": "python",
                "dependency_bundle_sha256": root,
                "native_dependencies": {"kind": "node"}
            }))
            .is_err()
        );
        assert!(
            uses_dependency_bundle(&serde_json::json!({
                "revision": 3,
                "language": "rust",
                "dependency_bundle_sha256": root,
                "native_dependencies": {"kind": "node"}
            }))
            .is_err()
        );
    }

    fn sha256_lower_hex(bytes: &[u8]) -> String {
        use sha2::{Digest as _, Sha256};
        Sha256::digest(bytes)
            .iter()
            .map(|byte| format!("{byte:02x}"))
            .collect()
    }

    #[test]
    fn native_python_wheels_verify_inner_self_digest_and_fail_closed() {
        let dir = tempfile::tempdir().unwrap();
        let wheels_dir = dir.path().join("wheels");
        std::fs::create_dir_all(wheels_dir.join("yaml")).unwrap();

        let pkg_bytes = b"SAFE = True\n";
        std::fs::write(wheels_dir.join("yaml/__init__.py"), pkg_bytes).unwrap();
        let pkg_sha = sha256_lower_hex(pkg_bytes);
        let files = serde_json::json!([{
            "bytes": pkg_bytes.len(),
            "path": "yaml/__init__.py",
            "sha256": pkg_sha,
        }]);
        let requirements = serde_json::json!(["PyYAML"]);
        let canonical = serde_json::to_vec(&serde_json::json!({
            "files": files,
            "requirements": requirements,
            "revision": 1,
            "runtime": "cpython-3.12-skill-wheels",
        }))
        .unwrap();
        let inner_digest = sha256_lower_hex(&canonical);
        // Outer transport bundle digest (`request["dependency_bundle_sha256"]`)
        // differs from inner `bundle.json` self-digest.
        let outer_digest = "d".repeat(64);
        assert_ne!(inner_digest, outer_digest);

        let manifest = serde_json::json!({
            "dependency_bundle_sha256": inner_digest,
            "files": files,
            "platform": {"os": "linux", "arch": "arm64", "abi": "gnu"},
            "resolved_packages": [{
                "name": "pyyaml",
                "version": "6.0.2",
                "wheel_sha256": "e".repeat(64),
            }],
            "requirements": requirements,
            "revision": 1,
            "runtime": "cpython-3.12-skill-wheels",
        });
        let manifest_bytes = serde_json::to_vec(&manifest).unwrap();
        std::fs::write(wheels_dir.join("bundle.json"), &manifest_bytes).unwrap();

        // 1. Valid prepared bundle passes even though inner digest != outer digest.
        assert_eq!(
            verify_native_python_wheels(&wheels_dir, true).unwrap(),
            Some(wheels_dir.as_path())
        );

        // 2. Tampered wheel file content fails closed.
        std::fs::write(wheels_dir.join("yaml/__init__.py"), b"SAFE = False\n").unwrap();
        assert!(verify_native_python_wheels(&wheels_dir, true).is_err());
        std::fs::write(wheels_dir.join("yaml/__init__.py"), pkg_bytes).unwrap();

        // 3. Tampered bundle.json self-digest fails closed.
        let mut bad_manifest = manifest.clone();
        bad_manifest["dependency_bundle_sha256"] = serde_json::json!(outer_digest);
        std::fs::write(
            wheels_dir.join("bundle.json"),
            serde_json::to_vec(&bad_manifest).unwrap(),
        )
        .unwrap();
        assert!(verify_native_python_wheels(&wheels_dir, true).is_err());
        std::fs::write(wheels_dir.join("bundle.json"), &manifest_bytes).unwrap();

        // 4. Unexpected extra file fails closed.
        std::fs::write(wheels_dir.join("extra.py"), b"x = 1\n").unwrap();
        assert!(verify_native_python_wheels(&wheels_dir, true).is_err());
        std::fs::remove_file(wheels_dir.join("extra.py")).unwrap();

        // 5. Missing wheels dir when prepared_dependencies == true fails closed.
        let missing = dir.path().join("missing-wheels");
        assert!(verify_native_python_wheels(&missing, true).is_err());

        // 6. Absent wheels dir when prepared_dependencies == false returns Ok(None).
        assert_eq!(verify_native_python_wheels(&missing, false).unwrap(), None);

        // 7. Unexpected wheels dir (and symlink) when prepared_dependencies == false fails closed.
        assert!(verify_native_python_wheels(&wheels_dir, false).is_err());
        #[cfg(unix)]
        {
            let link = dir.path().join("symlink-wheels");
            std::os::unix::fs::symlink(&wheels_dir, &link).unwrap();
            assert!(verify_native_python_wheels(&link, false).is_err());

            // 8. Symlinked wheels_dir, wheel file, and bundle.json when prepared_dependencies == true fail closed.
            assert!(verify_native_python_wheels(&link, true).is_err());

            let outside_wheel = dir.path().join("outside.py");
            std::fs::write(&outside_wheel, pkg_bytes).unwrap();
            std::fs::remove_file(wheels_dir.join("yaml/__init__.py")).unwrap();
            std::os::unix::fs::symlink(&outside_wheel, wheels_dir.join("yaml/__init__.py"))
                .unwrap();
            assert!(verify_native_python_wheels(&wheels_dir, true).is_err());
            std::fs::remove_file(wheels_dir.join("yaml/__init__.py")).unwrap();
            std::fs::write(wheels_dir.join("yaml/__init__.py"), pkg_bytes).unwrap();

            let outside_bundle = dir.path().join("outside-bundle.json");
            std::fs::write(&outside_bundle, &manifest_bytes).unwrap();
            std::fs::remove_file(wheels_dir.join("bundle.json")).unwrap();
            std::os::unix::fs::symlink(&outside_bundle, wheels_dir.join("bundle.json")).unwrap();
            assert!(verify_native_python_wheels(&wheels_dir, true).is_err());
            std::fs::remove_file(wheels_dir.join("bundle.json")).unwrap();
            std::fs::write(wheels_dir.join("bundle.json"), &manifest_bytes).unwrap();
            assert_eq!(
                verify_native_python_wheels(&wheels_dir, true).unwrap(),
                Some(wheels_dir.as_path())
            );
        }
    }
}
