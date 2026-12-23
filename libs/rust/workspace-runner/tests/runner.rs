//! The runner end to end on a temporary workspace: unpack (with the git
//! baseline), tool calls over the line protocol, pack.
#![allow(clippy::unwrap_used, clippy::expect_used)]

use std::fs;

use elitea_agent_runtime::workspace_archive::{self, ArchiveLimits};
use elitea_workspace_runner::{RunnerConfig, RunnerPolicy, open_session, pack, serve, unpack};
use serde_json::{Value, json};
use tokio::io::{AsyncBufReadExt, AsyncWriteExt};

const LIMITS: ArchiveLimits = ArchiveLimits {
    max_files: 100,
    max_file_bytes: 1 << 20,
    max_total_bytes: 4 << 20,
};

fn git_available() -> bool {
    std::process::Command::new("git")
        .arg("--version")
        .output()
        .is_ok()
}

/// The worker's side of `serve`: one request line, then wait for its answer.
async fn serve_one_by_one(config: &RunnerConfig, requests: &[Value]) -> Vec<Value> {
    let session = open_session(config).unwrap();
    let (mut to_runner, runner_in) = tokio::io::duplex(1 << 16);
    let (runner_out, from_runner) = tokio::io::duplex(1 << 16);
    let runner = tokio::spawn(serve(
        session,
        tokio::io::BufReader::new(runner_in),
        runner_out,
    ));
    let mut answers = tokio::io::BufReader::new(from_runner).lines();
    let mut out = Vec::new();
    for request in requests {
        to_runner
            .write_all(format!("{request}\n").as_bytes())
            .await
            .unwrap();
        let line = answers.next_line().await.unwrap().expect("an answer");
        out.push(serde_json::from_str(&line).unwrap());
    }
    drop(to_runner);
    runner.await.unwrap().unwrap();
    out
}

#[tokio::test(flavor = "multi_thread")]
async fn unpack_serve_and_pack_a_workspace() {
    if !git_available() {
        eprintln!("git is not installed; the runner test is skipped");
        return;
    }
    // The worker side: a checked-out tree, archived.
    let checkout = tempfile::tempdir().unwrap();
    fs::write(checkout.path().join("README.md"), "hello\n").unwrap();
    let mut archive = Vec::new();
    workspace_archive::write_tree(checkout.path(), &mut archive, LIMITS).unwrap();

    // Inside the container.
    let workspace = tempfile::tempdir().unwrap();
    let data = tempfile::tempdir().unwrap();
    unpack(&mut archive.as_slice(), workspace.path(), LIMITS).unwrap();
    assert!(workspace.path().join(".git").is_dir());
    let config = RunnerConfig {
        root: workspace.path().to_path_buf(),
        data_dir: data.path().to_path_buf(),
        policy: RunnerPolicy {
            shell: true,
            network: false,
            ..RunnerPolicy::default()
        },
        env: Vec::new(),
    };
    let requests = [
        json!({"tool": "read_file", "call_id": "1", "args": {"path": "README.md"}}),
        json!({"tool": "edit_file", "call_id": "2", "args": {"path": "README.md", "old_string": "hello", "new_string": "hello cloud"}}),
        json!({"tool": "write_file", "call_id": "3", "args": {"path": "src/new.txt", "content": "new\n"}}),
        json!({"tool": "run_command", "call_id": "4", "args": {"command": "ls src", "sandbox": "workspace-write"}}),
        json!({"tool": "git_status", "call_id": "5", "args": {}}),
        json!({"tool": "git_commit", "call_id": "6", "args": {"message": "no"}}),
        json!("not a request"),
    ];
    let answers = serve_one_by_one(&config, &requests).await;
    assert_eq!(answers.len(), requests.len());
    for answer in &answers[..5] {
        assert_eq!(answer["status"], "ok", "{answer}");
    }
    assert!(answers[3].to_string().contains("new.txt"), "{}", answers[3]);
    assert!(
        answers[4].to_string().contains("README.md"),
        "{}",
        answers[4]
    );
    assert_eq!(answers[5]["code"], "denied", "git_commit is the worker's");
    assert_eq!(answers[6]["status"], "error");

    // Back out: the changes, and never .git.
    let mut packed = Vec::new();
    pack(workspace.path(), &mut packed, LIMITS).unwrap();
    let out = tempfile::tempdir().unwrap();
    workspace_archive::read_tree(&mut packed.as_slice(), out.path(), LIMITS).unwrap();
    assert_eq!(
        fs::read_to_string(out.path().join("README.md")).unwrap(),
        "hello cloud\n"
    );
    assert_eq!(
        fs::read_to_string(out.path().join("src/new.txt")).unwrap(),
        "new\n"
    );
    assert!(!out.path().join(".git").exists());
}

/// Decision 9: with the project's network on, a networked command is not an
/// escaping action; a destructive one still waits for a person; with the
/// network off a networked command is refused by policy.
#[tokio::test(flavor = "multi_thread")]
async fn cloud_approvals_follow_the_project_policy() {
    if !git_available() {
        return;
    }
    let ask = |network: bool, command: &str| {
        let command = command.to_owned();
        async move {
            let workspace = tempfile::tempdir().unwrap();
            let data = tempfile::tempdir().unwrap();
            let mut archive = Vec::new();
            let source = tempfile::tempdir().unwrap();
            fs::write(source.path().join("a.txt"), "a\n").unwrap();
            workspace_archive::write_tree(source.path(), &mut archive, LIMITS).unwrap();
            unpack(&mut archive.as_slice(), workspace.path(), LIMITS).unwrap();
            let session = open_session(&RunnerConfig {
                root: workspace.path().to_path_buf(),
                data_dir: data.path().to_path_buf(),
                policy: RunnerPolicy {
                    shell: true,
                    network,
                    ..RunnerPolicy::default()
                },
                env: Vec::new(),
            })
            .unwrap();
            let line = json!({"tool": "run_command", "call_id": "1",
                "args": {"command": command, "sandbox": "workspace-write", "network": true}})
            .to_string();
            elitea_workspace_runner::handle_line(&session, &line).await
        }
    };
    assert_eq!(ask(true, "echo fetched").await["status"], "ok");
    let destructive = ask(true, "rm -rf a.txt").await;
    assert_eq!(destructive["status"], "error", "{destructive}");
    let off = ask(false, "echo fetched").await;
    assert_eq!(off["status"], "error", "{off}");
}

/// Contract 6.4: the harvested env is in `run_command`'s environment, only
/// there, and only when the worker sent it.
#[tokio::test(flavor = "multi_thread")]
async fn the_harvested_env_reaches_run_command_only_when_sent() {
    if !git_available() {
        return;
    }
    let run = |env: Vec<(String, String)>| async move {
        let source = tempfile::tempdir().unwrap();
        fs::write(source.path().join("a.txt"), "a\n").unwrap();
        let mut archive = Vec::new();
        workspace_archive::write_tree(source.path(), &mut archive, LIMITS).unwrap();
        let workspace = tempfile::tempdir().unwrap();
        let data = tempfile::tempdir().unwrap();
        unpack(&mut archive.as_slice(), workspace.path(), LIMITS).unwrap();
        let session = open_session(&RunnerConfig {
            root: workspace.path().to_path_buf(),
            data_dir: data.path().to_path_buf(),
            policy: RunnerPolicy {
                shell: true,
                ..RunnerPolicy::default()
            },
            env,
        })
        .unwrap();
        let line = json!({"tool": "run_command", "call_id": "1",
            "args": {"command": "printenv HANDOFF_SECRET_VALUE", "sandbox": "workspace-write"}})
        .to_string();
        elitea_workspace_runner::handle_line(&session, &line).await
    };
    let with = run(elitea_workspace_runner::parse_env_line(
        r#"{"env":{"HANDOFF_SECRET_VALUE":"s3cr3t-value"}}"#,
    )
    .unwrap())
    .await;
    assert!(with.to_string().contains("s3cr3t-value"), "{with}");
    let without = run(Vec::new()).await;
    assert!(!without.to_string().contains("s3cr3t-value"), "{without}");
    assert!(elitea_workspace_runner::parse_env_line(r#"{"env":{},"x":1}"#).is_err());
}

/// Item 2: the worker's pre-dispatch question, and a HITL-approved call.
/// Destructive and escaping commands (ADR-0029 addendum item 3) are asked;
/// network use is not; an approved call runs, the same call unapproved is
/// still deferred.
#[tokio::test(flavor = "multi_thread")]
async fn destructive_commands_are_classified_and_run_only_when_approved() {
    if !git_available() {
        return;
    }
    let source = tempfile::tempdir().unwrap();
    fs::create_dir_all(source.path().join("dir")).unwrap();
    fs::write(source.path().join("dir/a.txt"), "a\n").unwrap();
    let mut archive = Vec::new();
    workspace_archive::write_tree(source.path(), &mut archive, LIMITS).unwrap();
    let workspace = tempfile::tempdir().unwrap();
    let data = tempfile::tempdir().unwrap();
    unpack(&mut archive.as_slice(), workspace.path(), LIMITS).unwrap();
    let session = open_session(&RunnerConfig {
        root: workspace.path().to_path_buf(),
        data_dir: data.path().to_path_buf(),
        policy: RunnerPolicy {
            shell: true,
            network: true,
            ..RunnerPolicy::default()
        },
        env: Vec::new(),
    })
    .unwrap();
    let classify = |command: &str| {
        let line = json!({"classify": {"command": command}}).to_string();
        let session = std::sync::Arc::clone(&session);
        async move { elitea_workspace_runner::handle_line(&session, &line).await }
    };
    for asked in [
        "rm -rf dir",
        "git push origin main",
        "git push --force",
        "git reset --hard HEAD~1",
        "npm publish",
        "sudo apt install x",
        "echo hi > /etc/hosts",
    ] {
        assert_eq!(classify(asked).await["ask"], true, "{asked}");
    }
    for routine in [
        "ls -la",
        "cargo test",
        "curl https://example.com",
        "rm dir/a.txt",
    ] {
        assert_eq!(classify(routine).await["ask"], false, "{routine}");
    }
    let run = |approved: bool, call_id: &str| {
        let line = json!({"tool": "run_command", "call_id": call_id, "approved": approved,
            "args": {"command": "rm -rf dir", "sandbox": "workspace-write"}})
        .to_string();
        let session = std::sync::Arc::clone(&session);
        async move { elitea_workspace_runner::handle_line(&session, &line).await }
    };
    let deferred = run(false, "c-1").await;
    assert_eq!(deferred["status"], "error", "{deferred}");
    assert!(workspace.path().join("dir/a.txt").exists());
    let ran = run(true, "c-2").await;
    assert_eq!(ran["status"], "ok", "{ran}");
    assert!(!workspace.path().join("dir").exists());
}

/// A take back's wrap-up: the worker stops waiting for a long command and
/// closes stdin. The command is killed with its whole process group, so it
/// never writes to the workspace the worker then packs.
#[tokio::test(flavor = "multi_thread")]
async fn closing_stdin_mid_command_kills_the_command() {
    if !git_available() {
        return;
    }
    let workspace = tempfile::tempdir().unwrap();
    let data = tempfile::tempdir().unwrap();
    let session = open_session(&RunnerConfig {
        root: workspace.path().to_path_buf(),
        data_dir: data.path().to_path_buf(),
        policy: RunnerPolicy {
            shell: true,
            network: false,
            ..RunnerPolicy::default()
        },
        env: Vec::new(),
    })
    .unwrap();
    let (mut to_runner, runner_in) = tokio::io::duplex(1 << 16);
    let (runner_out, _from_runner) = tokio::io::duplex(1 << 16);
    let runner = tokio::spawn(serve(
        session,
        tokio::io::BufReader::new(runner_in),
        runner_out,
    ));
    let request = json!({"tool": "run_command", "call_id": "1", "args": {
        "command": "sh -c 'sleep 2; echo late > late.txt' & sleep 2; echo late > leader.txt",
        "sandbox": "workspace-write"}});
    to_runner
        .write_all(format!("{request}\n").as_bytes())
        .await
        .unwrap();
    tokio::time::sleep(std::time::Duration::from_millis(500)).await;
    drop(to_runner);
    tokio::time::timeout(std::time::Duration::from_secs(5), runner)
        .await
        .expect("serve ends when stdin closes")
        .unwrap()
        .unwrap();
    tokio::time::sleep(std::time::Duration::from_secs(3)).await;
    assert!(
        !workspace.path().join("leader.txt").exists(),
        "the command was not stopped"
    );
    assert!(
        !workspace.path().join("late.txt").exists(),
        "a child of the command survived"
    );
}

/// The runner's tool set has no `git_push` (the worker pushes): the session
/// does not offer it, and `git push` in `run_command` is not pointed at it.
#[tokio::test(flavor = "multi_thread")]
async fn the_runner_neither_offers_nor_points_at_git_push() {
    if !git_available() {
        eprintln!("git is not installed; the runner test is skipped");
        return;
    }
    assert!(
        !elitea_agent_runtime::workspace_tools::WORKSPACE_TOOLS
            .iter()
            .any(|spec| spec.name == "git_push")
    );
    let checkout = tempfile::tempdir().unwrap();
    fs::write(checkout.path().join("README.md"), "hello\n").unwrap();
    let mut archive = Vec::new();
    workspace_archive::write_tree(checkout.path(), &mut archive, LIMITS).unwrap();
    let workspace = tempfile::tempdir().unwrap();
    let data = tempfile::tempdir().unwrap();
    unpack(&mut archive.as_slice(), workspace.path(), LIMITS).unwrap();
    let config = RunnerConfig {
        root: workspace.path().to_path_buf(),
        data_dir: data.path().to_path_buf(),
        policy: RunnerPolicy {
            shell: true,
            network: true,
            ..RunnerPolicy::default()
        },
        env: Vec::new(),
    };
    let session = open_session(&config).unwrap();
    assert!(
        !session
            .available_tools()
            .iter()
            .any(|tool| tool.name == "git_push")
    );
    let answers = serve_one_by_one(
        &config,
        &[
            json!({"tool": "git_push", "call_id": "1", "args": {}}),
            json!({"tool": "run_command", "call_id": "2", "args": {"command": "git push"}, "approved": true}),
        ],
    )
    .await;
    assert_eq!(answers[0]["code"], "denied", "{}", answers[0]);
    assert!(
        !answers[1].to_string().contains("git_push"),
        "{}",
        answers[1]
    );
}

/// #4022: serve and unpack start on separate tasks, in either order. The
/// session decides git or copy checkpoints when it opens, so it opens at the
/// first request, after the unpack has made the repository: both orders give
/// git checkpoints. The order is forced by the test, not by timing.
#[tokio::test(flavor = "multi_thread")]
async fn the_checkpoint_kind_is_git_whichever_of_serve_and_unpack_starts_first() {
    if !git_available() {
        return;
    }
    for serve_first in [true, false] {
        let checkout = tempfile::tempdir().unwrap();
        fs::write(checkout.path().join("README.md"), "hello\n").unwrap();
        let mut archive = Vec::new();
        workspace_archive::write_tree(checkout.path(), &mut archive, LIMITS).unwrap();
        let workspace = tempfile::tempdir().unwrap();
        let data = tempfile::tempdir().unwrap();
        let config = RunnerConfig {
            root: workspace.path().to_path_buf(),
            data_dir: data.path().to_path_buf(),
            policy: RunnerPolicy::default(),
            env: Vec::new(),
        };
        let opened = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
        let (mut to_runner, runner_in) = tokio::io::duplex(1 << 16);
        let (runner_out, from_runner) = tokio::io::duplex(1 << 16);
        let start_serve = |config: RunnerConfig| {
            let opened = std::sync::Arc::clone(&opened);
            tokio::spawn(elitea_workspace_runner::serve_lazy(
                move || {
                    let session = open_session(&config)?;
                    opened.lock().unwrap().push(std::sync::Arc::clone(&session));
                    Ok(session)
                },
                None,
                tokio::io::BufReader::new(runner_in),
                runner_out,
            ))
        };
        let unpack_now = || {
            unpack(&mut archive.as_slice(), workspace.path(), LIMITS).unwrap();
        };
        let runner = if serve_first {
            let runner = start_serve(config);
            unpack_now();
            runner
        } else {
            unpack_now();
            start_serve(config)
        };
        // Nothing has asked yet, so nothing has decided.
        assert!(opened.lock().unwrap().is_empty());
        let request = json!({"tool": "read_file", "call_id": "1", "args": {"path": "README.md"}});
        to_runner
            .write_all(format!("{request}\n").as_bytes())
            .await
            .unwrap();
        let mut answers = tokio::io::BufReader::new(from_runner).lines();
        let line = answers.next_line().await.unwrap().expect("an answer");
        assert_eq!(
            serde_json::from_str::<Value>(&line).unwrap()["status"],
            "ok"
        );
        let kinds: Vec<_> = opened
            .lock()
            .unwrap()
            .iter()
            .map(|session| session.checkpoints().kind())
            .collect();
        assert_eq!(kinds, ["git"], "serve_first = {serve_first}");
        drop(to_runner);
        runner.await.unwrap().unwrap();
    }
}

fn runner_config(workspace: &std::path::Path, data: &std::path::Path) -> RunnerConfig {
    RunnerConfig {
        root: workspace.to_path_buf(),
        data_dir: data.to_path_buf(),
        policy: RunnerPolicy::default(),
        env: Vec::new(),
    }
}

/// A session that cannot open ends the runner with its code and answers no
/// made-up tool result: the worker reads the exit.
#[tokio::test(flavor = "multi_thread")]
async fn a_session_that_cannot_open_ends_serve_with_its_code_and_no_answer() {
    let (mut to_runner, runner_in) = tokio::io::duplex(1 << 16);
    let (runner_out, from_runner) = tokio::io::duplex(1 << 16);
    let runner = tokio::spawn(elitea_workspace_runner::serve_lazy(
        || Err(elitea_workspace_runner::WORKSPACE_UNAVAILABLE.to_owned()),
        None,
        tokio::io::BufReader::new(runner_in),
        runner_out,
    ));
    to_runner
        .write_all(b"{\"tool\":\"read_file\",\"call_id\":\"1\",\"args\":{}}\n")
        .await
        .unwrap();
    let ended = runner.await.unwrap();
    let Err(elitea_workspace_runner::ServeError::Open(code)) = ended else {
        panic!("serve must end with the open failure");
    };
    assert_eq!(code, "runner.workspace_unavailable");
    let mut answers = tokio::io::BufReader::new(from_runner).lines();
    assert!(
        answers.next_line().await.unwrap().is_none(),
        "no answer line"
    );
}

/// Two first requests arriving together open one session: the loop reads one
/// line at a time and the open is a one-shot. The second line, arriving
/// before the first is answered, ends the serve exactly as it always did (the
/// worker never pipelines), without opening anything again.
#[tokio::test(flavor = "multi_thread")]
async fn two_first_requests_at_once_open_one_session() {
    if !git_available() {
        return;
    }
    let workspace = tempfile::tempdir().unwrap();
    fs::write(workspace.path().join("a.txt"), "a").unwrap();
    let data = tempfile::tempdir().unwrap();
    let config = runner_config(workspace.path(), data.path());
    let opens = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
    let (mut to_runner, runner_in) = tokio::io::duplex(1 << 16);
    let (runner_out, from_runner) = tokio::io::duplex(1 << 16);
    let counter = std::sync::Arc::clone(&opens);
    let runner = tokio::spawn(elitea_workspace_runner::serve_lazy(
        move || {
            counter.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            open_session(&config)
        },
        None,
        tokio::io::BufReader::new(runner_in),
        runner_out,
    ));
    let one = json!({"tool": "read_file", "call_id": "1", "args": {"path": "a.txt"}});
    let two = json!({"tool": "read_file", "call_id": "2", "args": {"path": "a.txt"}});
    to_runner
        .write_all(format!("{one}\n{two}\n").as_bytes())
        .await
        .unwrap();
    // End of input also ends a serve that answered the first line in time.
    drop(to_runner);
    runner.await.unwrap().unwrap();
    assert_eq!(opens.load(std::sync::atomic::Ordering::SeqCst), 1);
    drop(from_runner);
}

/// A workspace an earlier runner served with copy checkpoints (no repository
/// at the time) packs to the same archive as any other, and a new run of it
/// opens git checkpoints and serves it: nothing of the checkpoint kind is
/// stored with the workspace (the data directory is outside it).
#[tokio::test(flavor = "multi_thread")]
async fn a_workspace_served_with_copy_checkpoints_resumes_with_git_ones() {
    if !git_available() {
        return;
    }
    let first = tempfile::tempdir().unwrap();
    let first_data = tempfile::tempdir().unwrap();
    let old = open_session(&runner_config(first.path(), first_data.path())).unwrap();
    assert_eq!(old.checkpoints().kind(), "copy");
    let answers = serve_one_by_one(
        &runner_config(first.path(), first_data.path()),
        &[json!({"tool": "write_file", "call_id": "1", "args": {"path": "NEW.md", "content": "hi\n"}})],
    )
    .await;
    assert_eq!(answers[0]["status"], "ok", "{}", answers[0]);
    let mut archive = Vec::new();
    elitea_workspace_runner::pack(first.path(), &mut archive, LIMITS).unwrap();

    let resumed = tempfile::tempdir().unwrap();
    let resumed_data = tempfile::tempdir().unwrap();
    unpack(&mut archive.as_slice(), resumed.path(), LIMITS).unwrap();
    let new = open_session(&runner_config(resumed.path(), resumed_data.path())).unwrap();
    assert_eq!(new.checkpoints().kind(), "git");
    let answers = serve_one_by_one(
        &runner_config(resumed.path(), resumed_data.path()),
        &[json!({"tool": "read_file", "call_id": "1", "args": {"path": "NEW.md"}})],
    )
    .await;
    assert_eq!(answers[0]["status"], "ok", "{}", answers[0]);
    assert!(answers[0].to_string().contains("hi"), "{}", answers[0]);
}
