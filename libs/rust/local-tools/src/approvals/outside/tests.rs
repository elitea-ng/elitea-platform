//! Reads outside the workspace: an additional folder admits file reads,
//! never writes; a command naming a path in no folder is asked, under
//! every allow, and is never remembered; a trusted folder's taint gate
//! stays closed after such a read.

use std::path::PathBuf;
use std::sync::Arc;

use super::super::{
    MemoryChoices, RulesEngine, Source, ToolCall, ToolKind, Verdict, WorkspaceSettings,
};
use crate::policy::{LocalWorkPolicy, SandboxMode};
use crate::read_roots::ReadRoots;
use crate::workspace::Workspace;

struct Fixture {
    _dirs: (tempfile::TempDir, tempfile::TempDir, tempfile::TempDir),
    engine: RulesEngine,
    /// The additional folder (canonical).
    added: PathBuf,
    /// A folder outside both.
    other: PathBuf,
}

fn policy() -> LocalWorkPolicy {
    LocalWorkPolicy {
        allowed: true,
        shell: true,
        network: true,
        max_sandbox_mode: SandboxMode::FullAccess,
        folder_trust: true,
        path_deny: vec!["*.pem".to_owned()],
        ..LocalWorkPolicy::default()
    }
}

fn fixture() -> Fixture {
    let (root, added, other) = (
        tempfile::tempdir().expect("root"),
        tempfile::tempdir().expect("added"),
        tempfile::tempdir().expect("other"),
    );
    std::fs::write(added.path().join("notes.md"), "hello").expect("notes");
    std::fs::write(added.path().join("key.pem"), "secret").expect("key");
    std::fs::write(other.path().join("x.txt"), "x").expect("x");
    let policy = policy();
    let workspace = Workspace::open(root.path(), &policy.path_deny).expect("workspace");
    let engine = RulesEngine::new(
        policy,
        &workspace,
        WorkspaceSettings::default(),
        Arc::new(MemoryChoices::default()),
    )
    .expect("engine");
    let added_path = crate::sys::canonicalize(added.path()).expect("canonical");
    engine.set_read_roots(Arc::new(ReadRoots::open(
        std::slice::from_ref(&added_path),
        &workspace,
        Vec::new(),
    )));
    let other_path = crate::sys::canonicalize(other.path()).expect("canonical");
    Fixture {
        _dirs: (root, added, other),
        engine,
        added: added_path,
        other: other_path,
    }
}

fn read(path: &str) -> ToolCall {
    ToolCall {
        paths: vec![path.to_owned()],
        ..ToolCall::new(ToolKind::ReadFile)
    }
}

fn command(text: &str) -> ToolCall {
    ToolCall {
        command: Some(text.to_owned()),
        sandbox: Some(SandboxMode::WorkspaceWrite),
        ..ToolCall::new(ToolKind::RunCommand)
    }
}

#[test]
fn an_additional_folder_admits_reads_but_not_writes_or_denied_files() {
    let f = fixture();
    let notes = f.added.join("notes.md").display().to_string();
    let read_notes = f.engine.decide(&read(&notes));
    assert_eq!(read_notes.verdict, Verdict::Allow, "{}", read_notes.reason);
    assert!(f.engine.reads_outside(&read(&notes)));

    let write = ToolCall {
        paths: vec![notes],
        ..ToolCall::new(ToolKind::WriteFile)
    };
    let refused = f.engine.decide(&write);
    assert_eq!(refused.verdict, Verdict::Deny);
    assert_eq!(refused.source, Source::Policy);

    // `path_deny` holds inside the folder, relative to it.
    let key = f.added.join("key.pem").display().to_string();
    assert_eq!(f.engine.decide(&read(&key)).verdict, Verdict::Deny);

    // A folder no one added stays refused.
    let other = f.other.join("x.txt").display().to_string();
    assert_eq!(f.engine.decide(&read(&other)).verdict, Verdict::Deny);

    // Removing the folders closes it at once.
    f.engine.set_read_roots(Arc::default());
    let notes = f.added.join("notes.md").display().to_string();
    assert_eq!(f.engine.decide(&read(&notes)).verdict, Verdict::Deny);
}

// Commands are split POSIX-style: a Windows path's backslashes do not survive.
#[cfg(unix)]
#[test]
fn a_command_naming_an_ungranted_outside_path_is_asked_and_never_remembered() {
    let f = fixture();
    let other = f.other.join("x.txt").display().to_string();
    for text in [
        format!("cat {other}"),
        format!("grep -r todo {}", f.other.display()),
        format!("wc -l < {other}"),
        format!("ls src && cat {other}"),
        format!(
            "cargo metadata --manifest-path={}/Cargo.toml",
            f.other.display()
        ),
        format!("make SRC={other}"),
        format!("java -Dconfig={other} -jar app.jar"),
        format!("grep -f{other} src"),
        format!("git -C{} log", f.other.display()),
        format!("{{ cat {other}; }}"),
    ] {
        let call = command(&text);
        let decision = f.engine.decide(&call);
        assert_eq!(
            decision.verdict,
            Verdict::Ask,
            "{text}: {}",
            decision.reason
        );
        assert!(decision.reason.contains("additional folders"), "{text}");
        assert!(!f.engine.can_remember(&call), "{text}");
        assert!(f.engine.reads_outside(&call), "{text}");
    }
}

// Commands are split POSIX-style: a Windows path's backslashes do not survive.
#[cfg(unix)]
#[test]
fn a_command_inside_the_workspace_or_a_granted_folder_is_not_asked_for_it() {
    let f = fixture();
    for text in [
        "ls -la".to_owned(),
        "grep -rn '/api/v1' src".to_owned(),
        "cat /dev/null".to_owned(),
        "echo hi > /dev/null".to_owned(),
        "curl -s https://example.com/a/../b".to_owned(),
        format!("cat {}", f.added.join("notes.md").display()),
    ] {
        let decision = f.engine.decide(&command(&text));
        assert_eq!(
            decision.verdict,
            Verdict::Allow,
            "{text}: {}",
            decision.reason
        );
    }
    // A granted read still counts as outside content for the turn.
    let granted = command(&format!("cat {}", f.added.join("notes.md").display()));
    assert!(f.engine.reads_outside(&granted));
    assert!(!f.engine.reads_outside(&command("ls -la")));
}

// Commands are split POSIX-style: a Windows path's backslashes do not survive.
#[cfg(unix)]
#[test]
fn a_parent_directory_and_the_home_folder_are_outside() {
    let f = fixture();
    let decision = f.engine.decide(&command("ls .."));
    assert_eq!(decision.verdict, Verdict::Ask, "{}", decision.reason);
    if crate::sys::home_dir().is_some() {
        for text in [
            "cat ~/.profile",
            "cat $HOME/.profile",
            "cat \"$HOME\"/.profile",
            "cat \"$HOME/.profile\"",
            "cat ${HOME}/.profile",
            "cat \"${HOME}/.profile\"",
        ] {
            let decision = f.engine.decide(&command(text));
            assert_eq!(
                decision.verdict,
                Verdict::Ask,
                "{text}: {}",
                decision.reason
            );
            assert!(f.engine.reads_outside(&command(text)), "{text}");
        }
    }
}

// Commands are split POSIX-style: a Windows path's backslashes do not survive.
#[cfg(unix)]
#[test]
fn a_host_that_never_gives_folders_asks_nothing_about_paths_outside() {
    // The cloud runner: no `set_read_roots`, so no question to defer.
    let root = tempfile::tempdir().expect("root");
    let other = tempfile::tempdir().expect("other");
    let workspace = Workspace::open(root.path(), &[]).expect("workspace");
    let engine = RulesEngine::new(
        policy(),
        &workspace,
        WorkspaceSettings::default(),
        Arc::new(MemoryChoices::default()),
    )
    .expect("engine");
    let call = command(&format!("ls {}", other.path().display()));
    assert_eq!(engine.decide(&call).verdict, Verdict::Allow);
    assert!(!engine.reads_outside(&call));
    assert!(engine.can_remember(&call));
}

#[test]
fn a_deny_stays_a_deny() {
    let mut policy = policy();
    policy.command_deny = vec!["cat".to_owned()];
    let root = tempfile::tempdir().expect("root");
    let workspace = Workspace::open(root.path(), &[]).expect("workspace");
    let engine = RulesEngine::new(
        policy,
        &workspace,
        WorkspaceSettings::default(),
        Arc::new(MemoryChoices::default()),
    )
    .expect("engine");
    assert_eq!(engine.decide(&command("cat ../x")).verdict, Verdict::Deny);
}

// Commands are split POSIX-style: a Windows path's backslashes do not survive.
#[cfg(unix)]
#[test]
fn bypass_answers_the_question_but_a_trusted_folder_stays_tainted() {
    let f = fixture();
    f.engine
        .set_profile(super::super::PermissionProfile::Bypass);
    let other = f.other.join("x.txt").display().to_string();
    let decision = f.engine.decide(&command(&format!("cat {other}")));
    assert_eq!(decision.verdict, Verdict::Allow);
    assert_eq!(decision.source, Source::Bypass);

    // In a trusted folder, once a read outside is recorded, the next host
    // command is asked behind the taint gate, which bypass does not answer.
    f.engine
        .set_folder_trust(Some(crate::approvals::FolderTrust::default()));
    f.engine.reset_untrusted_reads(false);
    let host = ToolCall {
        command: Some("ls".to_owned()),
        sandbox: Some(SandboxMode::WorkspaceWrite),
        unconfined: true,
        host: true,
        ..ToolCall::new(ToolKind::RunCommand)
    };
    assert_eq!(f.engine.decide(&host).verdict, Verdict::Allow);
    f.engine.record_untrusted_read();
    let tainted = f.engine.decide(&host);
    assert_eq!(tainted.verdict, Verdict::Ask);
    assert_eq!(tainted.source, Source::Taint);
}

// Commands are split POSIX-style: a Windows path's backslashes do not survive.
#[cfg(unix)]
#[test]
fn a_host_command_naming_an_ungranted_path_is_asked_in_a_trusted_folder() {
    let f = fixture();
    f.engine
        .set_folder_trust(Some(crate::approvals::FolderTrust::default()));
    let call = ToolCall {
        command: Some(format!("cat {}", f.other.join("x.txt").display())),
        sandbox: Some(SandboxMode::WorkspaceWrite),
        unconfined: true,
        host: true,
        ..ToolCall::new(ToolKind::RunCommand)
    };
    let decision = f.engine.decide(&call);
    assert_eq!(decision.verdict, Verdict::Ask, "{}", decision.reason);
    assert!(!f.engine.can_remember(&call));
}
