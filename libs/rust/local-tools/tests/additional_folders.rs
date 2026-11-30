//! Additional folders (read only): the file tools read there and never
//! write; `path_deny` still applies inside; a command naming a path in no
//! folder is asked; any read there counts as outside content for the turn;
//! the sandbox keeps writes out and hides denied files (macOS).

use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use async_trait::async_trait;
use elitea_agent_runtime::host::{ApprovalChannel, ApprovalOutcome, ApprovalRequest, HostError};
use elitea_local_tools::approvals::{
    MemoryChoices, ToolKind, Verdict, WorkspaceRule, WorkspaceSettings,
};
use elitea_local_tools::policy::{LocalWorkPolicy, SandboxMode};
use elitea_local_tools::session::{LocalSession, SessionConfig};
use elitea_local_tools::shell::ShellConfig;
use serde_json::{Value, json};

/// Approves every question it is asked, and keeps them.
#[derive(Default)]
struct ApprovingPrompt {
    seen: Mutex<Vec<ApprovalRequest>>,
}

#[async_trait]
impl ApprovalChannel for ApprovingPrompt {
    async fn request(&self, request: ApprovalRequest) -> Result<ApprovalOutcome, HostError> {
        self.seen.lock().expect("lock").push(request);
        Ok(ApprovalOutcome::Decided {
            action: "approve".to_owned(),
            value: json!({}),
        })
    }
}

struct Fixture {
    _dirs: (tempfile::TempDir, tempfile::TempDir, tempfile::TempDir),
    session: Arc<LocalSession>,
    prompt: Arc<ApprovingPrompt>,
    added: PathBuf,
    other: PathBuf,
}

fn fixture() -> Fixture {
    fixture_with(WorkspaceSettings::default())
}

fn fixture_with(settings: WorkspaceSettings) -> Fixture {
    let (dir, added, other) = (
        tempfile::tempdir().expect("dir"),
        tempfile::tempdir().expect("added"),
        tempfile::tempdir().expect("other"),
    );
    let root = dir.path().join("ws");
    std::fs::create_dir_all(&root).expect("ws");
    std::fs::write(root.join("main.txt"), "main").expect("main");
    let added_path = elitea_local_tools::sys::canonicalize(added.path()).expect("canonical");
    let other_path = elitea_local_tools::sys::canonicalize(other.path()).expect("canonical");
    std::fs::create_dir(added_path.join("docs")).expect("docs");
    std::fs::write(added_path.join("docs/notes.md"), "shared notes\n").expect("notes");
    std::fs::write(added_path.join("key.pem"), "PRIVATE\n").expect("key");
    std::fs::write(other_path.join("x.txt"), "elsewhere\n").expect("x");
    let prompt = Arc::new(ApprovingPrompt::default());
    let shell = ShellConfig::new(dir.path().join("tmp"));
    let session = LocalSession::open(SessionConfig {
        spill_dir: None,
        root,
        session_id: "s".to_owned(),
        policy: LocalWorkPolicy {
            allowed: true,
            shell: true,
            max_sandbox_mode: SandboxMode::WorkspaceWrite,
            path_deny: vec!["*.pem".to_owned()],
            ..LocalWorkPolicy::default()
        },
        settings,
        choices: Arc::new(MemoryChoices::default()),
        prompt: prompt.clone(),
        data_dir: dir.path().join("data"),
        shell: Some(shell),
        deny_read: Vec::new(),
        app_id: None,
        budgets: elitea_local_tools::budget::Budgets::default(),
        documents: elitea_local_tools::document::Documents::default(),
    })
    .expect("session");
    session.set_read_roots(std::slice::from_ref(&added_path));
    session.rules().reset_untrusted_reads(false);
    Fixture {
        _dirs: (dir, added, other),
        session,
        prompt,
        added: added_path,
        other: other_path,
    }
}

fn asked(fixture: &Fixture) -> usize {
    fixture.prompt.seen.lock().expect("lock").len()
}

#[tokio::test]
async fn file_tools_read_an_added_folder_and_record_an_untrusted_read() {
    let f = fixture();
    assert_eq!(f.session.read_roots(), vec![f.added.clone()]);
    let notes = f.added.join("docs/notes.md").display().to_string();
    let read = f
        .session
        .call("read_file", "r1", json!({ "path": notes }))
        .await;
    assert!(read.to_string().contains("shared notes"), "{read}");
    assert_eq!(
        read["additional_folder"],
        Value::String(f.added.display().to_string()),
        "{read}"
    );
    assert!(f.session.rules().read_untrusted());

    let tree = f
        .session
        .call(
            "list_tree",
            "t1",
            json!({ "path": f.added.display().to_string() }),
        )
        .await;
    assert!(tree.to_string().contains("docs/notes.md"), "{tree}");
    assert!(!tree.to_string().contains("key.pem"), "{tree}");

    let search = f
        .session
        .call(
            "search_files",
            "s1",
            json!({ "pattern": "shared", "path": f.added.display().to_string() }),
        )
        .await;
    assert!(search.to_string().contains("notes.md"), "{search}");
    assert_eq!(asked(&f), 0, "reads in an added folder are not asked");
}

#[tokio::test]
async fn a_workspace_read_does_not_taint_the_turn() {
    let f = fixture();
    let read = f
        .session
        .call("read_file", "r1", json!({ "path": "main.txt" }))
        .await;
    assert!(read.to_string().contains("main"), "{read}");
    assert!(!f.session.rules().read_untrusted());
}

#[tokio::test]
async fn deny_rules_apply_inside_and_writes_stay_in_the_workspace() {
    let f = fixture();
    let key = f.added.join("key.pem").display().to_string();
    let denied = f
        .session
        .call("read_file", "r1", json!({ "path": key }))
        .await;
    assert_eq!(denied["code"], "local_tools.denied", "{denied}");

    let target = f.added.join("docs/notes.md");
    for (tool, args) in [
        (
            "write_file",
            json!({ "path": target.display().to_string(), "content": "changed" }),
        ),
        (
            "edit_file",
            json!({ "path": target.display().to_string(), "old_string": "shared", "new_string": "x" }),
        ),
    ] {
        let result = f.session.call(tool, "w1", args).await;
        assert_eq!(
            result["code"], "local_tools.outside_workspace",
            "{tool}: {result}"
        );
    }
    assert_eq!(
        std::fs::read_to_string(&target).expect("notes"),
        "shared notes\n"
    );

    let other = f.other.join("x.txt").display().to_string();
    let refused = f
        .session
        .call("read_file", "r2", json!({ "path": other }))
        .await;
    assert_eq!(
        refused["code"], "local_tools.outside_workspace",
        "{refused}"
    );
    assert!(refused.to_string().contains("Thread settings"), "{refused}");
}

/// The rules see a read in a folder by its resolved path: `..` or `//`
/// does not slip past a glob.
#[tokio::test]
async fn rules_match_the_resolved_path_of_a_read_in_a_folder() {
    let f = fixture_with(WorkspaceSettings {
        rules: vec![WorkspaceRule {
            tools: vec![ToolKind::ReadFile],
            command: None,
            path: Some("**/docs/notes.md".to_owned()),
            verdict: Verdict::Deny,
        }],
    });
    for spelling in ["docs/notes.md", "docs/../docs/notes.md", "docs//notes.md"] {
        let path = format!("{}/{spelling}", f.added.display());
        let read = f
            .session
            .call("read_file", "r1", json!({ "path": path }))
            .await;
        assert_eq!(read["code"], "local_tools.rejected", "{spelling}: {read}");
    }
}

#[tokio::test]
async fn removing_the_folders_closes_them() {
    let f = fixture();
    f.session.set_read_roots(&[]);
    let notes = f.added.join("docs/notes.md").display().to_string();
    let refused = f
        .session
        .call("read_file", "r1", json!({ "path": notes }))
        .await;
    assert_eq!(
        refused["code"], "local_tools.outside_workspace",
        "{refused}"
    );
}

/// Commands, under the real sandbox: a granted read runs without a
/// question; an ungranted one is asked; both taint the turn; the sandbox
/// hides `path_deny` inside the folder and refuses writes there.
#[cfg(target_os = "macos")]
#[tokio::test]
async fn commands_read_an_added_folder_in_the_sandbox_but_never_write_it() {
    let f = fixture();
    let run = |command: String| {
        let session = f.session.clone();
        async move {
            session
                .call("run_command", "c1", json!({ "command": command }))
                .await
        }
    };
    let granted = run(format!("cat {}/docs/notes.md", f.added.display())).await;
    assert_eq!(granted["exit_code"], 0, "{granted}");
    assert!(
        granted["stdout"]
            .as_str()
            .unwrap_or_default()
            .contains("shared notes")
    );
    assert_eq!(asked(&f), 0, "{granted}");
    assert!(f.session.rules().read_untrusted());

    let hidden = run(format!("cat {}/key.pem", f.added.display())).await;
    assert_ne!(hidden["exit_code"], 0, "{hidden}");
    assert!(!hidden.to_string().contains("PRIVATE"), "{hidden}");

    let write = run(format!("touch {}/docs/new.txt", f.added.display())).await;
    assert_ne!(write["exit_code"], 0, "{write}");
    assert!(!f.added.join("docs/new.txt").exists());

    let before = asked(&f);
    let ungranted = run(format!("cat {}/x.txt", f.other.display())).await;
    assert_eq!(asked(&f), before + 1, "{ungranted}");
    assert_eq!(ungranted["exit_code"], 0, "{ungranted}");
}
