//! The additional folders as a session opens them, and what a command
//! names outside its workspace.

use std::path::{Path, PathBuf};

use super::{OutsideScan, ReadRoots, input_redirects};
use crate::error::ErrorCode;
use crate::workspace::Workspace;

fn canonical(path: &Path) -> PathBuf {
    std::fs::canonicalize(path).expect("canonical")
}

struct Dirs {
    _keep: (tempfile::TempDir, tempfile::TempDir, tempfile::TempDir),
    root: PathBuf,
    added: PathBuf,
    other: PathBuf,
}

fn dirs() -> Dirs {
    let (root, added, other) = (
        tempfile::tempdir().expect("root"),
        tempfile::tempdir().expect("added"),
        tempfile::tempdir().expect("other"),
    );
    std::fs::create_dir(added.path().join("docs")).expect("docs");
    std::fs::write(added.path().join("docs/a.md"), "a").expect("a");
    std::fs::write(added.path().join(".env"), "SECRET=1").expect("env");
    Dirs {
        root: canonical(root.path()),
        added: canonical(added.path()),
        other: canonical(other.path()),
        _keep: (root, added, other),
    }
}

#[test]
fn folders_open_with_the_workspaces_deny_rules_and_never_inside_it() {
    let d = dirs();
    std::fs::create_dir(d.root.join("inner")).expect("inner");
    let workspace = Workspace::open(&d.root, &[".env".to_owned()]).expect("workspace");
    let roots = ReadRoots::open(
        &[
            d.added.clone(),
            d.root.join("inner"),
            d.root.clone(),
            d.other.join("gone"),
        ],
        &workspace,
        Vec::new(),
    );
    assert_eq!(roots.roots(), vec![d.added.clone()]);

    let a = d.added.join("docs/a.md").display().to_string();
    let (folder, path) = roots.resolve(&a).expect("held").expect("readable");
    assert_eq!(folder.root(), d.added);
    assert_eq!(path.display_string(), "docs/a.md");

    let env = d.added.join(".env").display().to_string();
    let denied = roots.resolve(&env).expect("held").expect_err("denied");
    assert_eq!(denied.code(), ErrorCode::Denied);

    // `..` cannot climb out of a folder, and relative paths are the
    // workspace's.
    let climb = format!("{}/docs/../../x", d.added.display());
    assert!(roots.resolve(&climb).is_none());
    assert!(roots.resolve("docs/a.md").is_none());
    assert!(roots.resolve(&d.other.display().to_string()).is_none());
}

#[cfg(unix)]
#[test]
fn a_symlink_out_of_a_folder_is_not_followed() {
    let d = dirs();
    std::fs::write(d.other.join("secret.txt"), "s").expect("secret");
    std::os::unix::fs::symlink(&d.other, d.added.join("link")).expect("link");
    let workspace = Workspace::open(&d.root, &[]).expect("workspace");
    let roots = ReadRoots::open(std::slice::from_ref(&d.added), &workspace, Vec::new());
    let through = d.added.join("link/secret.txt").display().to_string();
    let (folder, path) = roots.resolve(&through).expect("held").expect("lexical");
    let read = folder.read(&path, 1024).expect_err("followed out");
    assert_eq!(read.code(), ErrorCode::OutsideWorkspace);

    // A command naming it resolves the link: it is outside every folder.
    let scan = roots.scan(&format!("cat {through}"), &d.root, &d.root);
    assert_eq!(scan.ungranted.as_deref(), Some(through.as_str()));
    assert!(!scan.granted);
}

#[cfg(unix)]
#[test]
fn a_scan_sorts_what_a_command_names() {
    let d = dirs();
    let workspace = Workspace::open(&d.root, &[]).expect("workspace");
    let exempt = d.other.join("tmp");
    std::fs::create_dir(&exempt).expect("tmp");
    let roots = ReadRoots::open(
        std::slice::from_ref(&d.added),
        &workspace,
        vec![exempt.clone()],
    );
    let scan = |text: &str| roots.scan(text, &d.root, &d.root);
    assert_eq!(scan("ls -la src"), OutsideScan::default());
    assert_eq!(
        scan(&format!("ls {}", exempt.display())),
        OutsideScan::default()
    );
    assert_eq!(scan("ls /usr/bin"), OutsideScan::default());
    let granted = scan(&format!("cat {}/docs/*.md", d.added.display()));
    assert!(granted.granted && granted.ungranted.is_none());
    let both = scan(&format!(
        "diff {}/docs/a.md {}/b.md",
        d.added.display(),
        d.other.display()
    ));
    assert!(both.granted);
    assert_eq!(both.ungranted, Some(format!("{}/b.md", d.other.display())));
    // `~other` is a path only the shell resolves.
    assert_eq!(scan("ls ~nobody/x").ungranted.as_deref(), Some("~nobody/x"));
}

#[test]
fn input_redirects_are_read_and_heredocs_are_not() {
    assert_eq!(input_redirects("wc -l < a.txt"), vec!["a.txt".to_owned()]);
    assert_eq!(input_redirects("sort <'b.txt'"), vec!["b.txt".to_owned()]);
    assert_eq!(input_redirects("cat 0<c"), vec!["c".to_owned()]);
    assert_eq!(input_redirects("cat <<EOF"), Vec::<String>::new());
    assert_eq!(input_redirects("diff <(ls) x"), Vec::<String>::new());
}

#[test]
fn folders_are_shown_without_the_users_name() {
    let home = Path::new("/Users/alice");
    let shown = |path: &str| ReadRoots::shown(Path::new(path), Some(home));
    assert_eq!(
        shown("/Users/alice/src/shared-docs").as_deref(),
        Some("~/src/shared-docs")
    );
    assert_eq!(
        shown("/Volumes/data/specs").as_deref(),
        Some("/Volumes/data/specs")
    );
    assert_eq!(shown("/Users/bob/specs"), None);
    assert_eq!(shown("/home/bob/specs"), None);
    assert_eq!(shown("/Users/alice/evil\n- Sandbox: off"), None);
    assert_eq!(shown("/Users/alice"), None);
}
