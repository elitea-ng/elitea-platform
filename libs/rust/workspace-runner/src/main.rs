//! `elitea-workspace-runner unpack|serve|pack|env` (see the library docs).
//! `env` writes the environment a workspace command runs with, as
//! NUL-separated `NAME=value` entries (the image's smoke test runs its builds
//! with exactly it).
//!
//! Flags: `--root <dir>` (default `/workspace`), `--data-dir <dir>` (default
//! `/tmp/elitea-runner`), `--policy <json>` (serve: `RunnerPolicy`),
//! `--max-files <n>`, `--max-file-bytes <n>`, `--max-total-bytes <n>`
//! (unpack and pack), `--env-stdin` (serve: the first stdin line is the
//! `{"env":{...}}` handshake), `--max-workspace-bytes <n>` (serve and pack:
//! the workspace cap, checked after each tool that can grow the tree and
//! before pack). Exit status 0 on success, 2 on bad arguments, 1 on a
//! refused or failed operation (its code on stderr).

use std::path::PathBuf;
use std::process::ExitCode;

use elitea_agent_runtime::workspace_archive::ArchiveLimits;
use elitea_workspace_runner::{
    RunnerConfig, RunnerPolicy, ServeError, WorkspaceCap, command_environment, open_session,
    pack_capped, parse_env_line, serve_lazy, unpack,
};

struct Args {
    command: String,
    root: PathBuf,
    data_dir: PathBuf,
    policy: RunnerPolicy,
    limits: ArchiveLimits,
    env_stdin: bool,
    max_workspace_bytes: Option<u64>,
}

fn parse() -> Option<Args> {
    let mut words = std::env::args().skip(1);
    let command = words.next()?;
    let mut args = Args {
        command,
        root: PathBuf::from("/workspace"),
        data_dir: PathBuf::from("/tmp/elitea-runner"),
        policy: RunnerPolicy::default(),
        limits: ArchiveLimits {
            max_files: 20_000,
            max_file_bytes: 25 << 20,
            max_total_bytes: 8 << 30,
        },
        env_stdin: false,
        max_workspace_bytes: None,
    };
    while let Some(flag) = words.next() {
        if flag == "--env-stdin" {
            args.env_stdin = true;
            continue;
        }
        let value = words.next()?;
        match flag.as_str() {
            "--root" => args.root = PathBuf::from(value),
            "--data-dir" => args.data_dir = PathBuf::from(value),
            "--policy" => args.policy = serde_json::from_str(&value).ok()?,
            "--max-files" => args.limits.max_files = value.parse().ok()?,
            "--max-file-bytes" => args.limits.max_file_bytes = value.parse().ok()?,
            "--max-total-bytes" => args.limits.max_total_bytes = value.parse().ok()?,
            "--max-workspace-bytes" => args.max_workspace_bytes = Some(value.parse().ok()?),
            _ => return None,
        }
    }
    Some(args)
}

fn fail(code: &str) -> ExitCode {
    eprintln!("elitea-workspace-runner: {code}");
    ExitCode::from(1)
}

#[tokio::main(flavor = "current_thread")]
async fn main() -> ExitCode {
    let Some(args) = parse() else {
        eprintln!(
            "usage: elitea-workspace-runner unpack|serve|pack|env [--root <dir>] [--data-dir <dir>] [--policy <json>] [--max-files <n>] [--max-file-bytes <n>] [--max-total-bytes <n>]"
        );
        return ExitCode::from(2);
    };
    let cap = args.max_workspace_bytes.map(|max_bytes| WorkspaceCap {
        root: args.root.clone(),
        max_bytes,
    });
    match args.command.as_str() {
        "unpack" => match unpack(&mut std::io::stdin().lock(), &args.root, args.limits) {
            Ok(_) => ExitCode::SUCCESS,
            Err(code) => fail(&code),
        },
        "pack" => match pack_capped(
            &args.root,
            &mut std::io::stdout().lock(),
            args.limits,
            cap.as_ref(),
        ) {
            Ok(_) => ExitCode::SUCCESS,
            Err(code) => fail(&code),
        },
        "env" => {
            use std::io::Write as _;
            let config = RunnerConfig {
                root: args.root,
                data_dir: args.data_dir,
                policy: args.policy,
                env: Vec::new(),
            };
            match command_environment(&config) {
                Ok(vars) => {
                    let mut out = std::io::stdout().lock();
                    let written = vars.iter().try_for_each(|(name, value)| {
                        out.write_all(format!("{name}={value}\0").as_bytes())
                    });
                    match written.and_then(|()| out.flush()) {
                        Ok(()) => ExitCode::SUCCESS,
                        Err(_) => fail("runner.stream_failed"),
                    }
                }
                Err(code) => fail(&code),
            }
        }
        "serve" => {
            use tokio::io::AsyncBufReadExt as _;
            let mut input = tokio::io::BufReader::new(tokio::io::stdin());
            let mut env = Vec::new();
            if args.env_stdin {
                let mut line = String::new();
                if input.read_line(&mut line).await.is_err() {
                    return fail("runner.bad_env_handshake");
                }
                env = match parse_env_line(line.trim_end()) {
                    Ok(env) => env,
                    Err(code) => return fail(&code),
                };
            }
            // The session opens at the first request, after the worker's
            // unpack has made the workspace a git repository (#4022).
            let config = RunnerConfig {
                root: args.root,
                data_dir: args.data_dir,
                policy: args.policy,
                env,
            };
            match serve_lazy(
                move || open_session(&config),
                cap,
                input,
                tokio::io::stdout(),
            )
            .await
            {
                Ok(()) => ExitCode::SUCCESS,
                Err(ServeError::Open(code)) => fail(&code),
                Err(ServeError::Io(_)) => fail("runner.stream_failed"),
            }
        }
        _ => ExitCode::from(2),
    }
}
