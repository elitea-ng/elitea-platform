//! The additional folders as a session opens them, and what a command
//! names outside its workspace.

use std::path::{Path, PathBuf};

use super::words::words;
use super::{Named, OutsideScan, ReadRoots, candidate};
use crate::error::ErrorCode;
use crate::workspace::Workspace;

fn canonical(path: &Path) -> PathBuf {
    crate::sys::canonicalize(path).expect("canonical")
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

fn strings(list: &[&str]) -> Vec<String> {
    list.iter().map(|word| (*word).to_owned()).collect()
}

#[test]
fn words_keep_variables_braces_and_redirect_targets() {
    assert_eq!(
        words(r#"cat $HOME/a "$HOME"/b ${HOME}/c "${HOME}/d""#),
        strings(&["$HOME/a", "$HOME/b", "${HOME}/c", "${HOME}/d"])
    );
    // Programs are not words; every command's operands are.
    assert_eq!(
        words("{ cat /a; } && (ls /b) | wc -l"),
        strings(&["/a", "/b", "-l"])
    );
    assert_eq!(words("echo $(cat /a) `cat /b`"), strings(&["/a", "/b"]));
    assert_eq!(words("FOO=/a make all"), strings(&["FOO=/a", "all"]));
    // Input redirects are read; outputs, descriptors and here-documents
    // are not.
    assert_eq!(words("wc -l < a.txt"), strings(&["-l", "a.txt"]));
    assert_eq!(words("sort <'b.txt'"), strings(&["b.txt"]));
    assert_eq!(words("cat 0<c"), strings(&["c"]));
    assert_eq!(words("cat <<EOF"), Vec::<String>::new());
    assert_eq!(words("cat <<< /a"), Vec::<String>::new());
    assert_eq!(words("make > /a 2>&1 2>>/b"), Vec::<String>::new());
    assert_eq!(words("diff <(ls /a) x"), strings(&["/a", "x"]));
    assert_eq!(words("cat $(true) /b `true` /c"), strings(&["/b", "/c"]));
    // A quoted command line is read too.
    assert_eq!(words("sh -c 'cat /a'"), strings(&["-c", "/a", "cat /a"]));
    assert_eq!(
        words(r#"bash -lc "cat ${HOME}/x""#),
        strings(&["-lc", "${HOME}/x", "cat ${HOME}/x"])
    );
}

#[test]
fn home_is_expanded_in_every_spelling() {
    let d = dirs();
    std::fs::write(d.other.join("x.txt"), "x").expect("x");
    let expected = d.other.join("x.txt");
    for word in ["~/x.txt", "$HOME/x.txt", "${HOME}/x.txt"] {
        match candidate(word, &d.root, Some(&d.other)) {
            Named::Path(path) => assert_eq!(path, expected, "{word}"),
            _ => panic!("{word}: not a path"),
        }
    }
    // Another variable is unknown.
    assert!(matches!(
        candidate("$TMPDIR/x.txt", &d.root, Some(&d.other)),
        Named::Nothing
    ));
}

#[cfg(unix)]
#[test]
fn option_values_and_assignments_are_read() {
    let d = dirs();
    std::fs::write(d.other.join("x.txt"), "x").expect("x");
    let workspace = Workspace::open(&d.root, &[]).expect("workspace");
    let roots = ReadRoots::open(std::slice::from_ref(&d.added), &workspace, Vec::new());
    let other = d.other.display();
    for text in [
        format!("dd if={other}/x.txt of=out.bin"),
        format!("grep -f{other}/x.txt src"),
        format!("git -C{other} status"),
        format!("tar -xf{other}/x.txt"),
        format!("cc -I{other} main.c"),
        format!("SRC={other}/x.txt make"),
    ] {
        let scan = roots.scan(&text, &d.root, &d.root);
        assert!(scan.ungranted.is_some(), "{text}");
    }
    let granted = roots.scan(
        &format!("rg --ignore-file={}/docs/a.md x", d.added.display()),
        &d.root,
        &d.root,
    );
    assert!(granted.granted && granted.ungranted.is_none());
    // A flag alone names nothing.
    assert_eq!(
        roots.scan("ls -la", &d.root, &d.root),
        OutsideScan::default()
    );
}

#[cfg(unix)]
#[test]
fn parent_steps_after_a_link_are_resolved_where_the_link_points() {
    let d = dirs();
    std::fs::create_dir(d.other.join("sub")).expect("sub");
    std::fs::write(d.other.join("private.txt"), "p").expect("private");
    std::os::unix::fs::symlink(d.other.join("sub"), d.root.join("docs")).expect("link");
    let workspace = Workspace::open(&d.root, &[]).expect("workspace");
    let roots = ReadRoots::open(std::slice::from_ref(&d.added), &workspace, Vec::new());
    // Lexically `private.txt` in the workspace; the kernel opens the one
    // beside `sub`.
    let scan = roots.scan("cat docs/../private.txt", &d.root, &d.root);
    assert_eq!(scan.ungranted.as_deref(), Some("docs/../private.txt"));
    // A missing tail is still taken as written.
    let scan = roots.scan("cat docs/../new/../x", &d.root, &d.root);
    assert_eq!(scan.ungranted.as_deref(), Some("docs/../new/../x"));
}

#[test]
fn a_folder_around_the_workspace_or_another_folder_is_left_out() {
    let d = dirs();
    let inner = d.root.join("ws");
    std::fs::create_dir(&inner).expect("ws");
    let workspace = Workspace::open(&inner, &[]).expect("workspace");
    let nested = d.added.join("docs");
    let roots = ReadRoots::open(
        &[
            d.root.clone(),
            d.added.clone(),
            nested.clone(),
            d.other.clone(),
        ],
        &workspace,
        Vec::new(),
    );
    assert_eq!(roots.roots(), vec![d.added.clone(), d.other.clone()]);
    // The nested one alone is a folder of its own.
    let roots = ReadRoots::open(std::slice::from_ref(&nested), &workspace, Vec::new());
    assert_eq!(roots.roots(), vec![nested]);
}

#[test]
fn without_the_question_a_scan_names_nothing() {
    let d = dirs();
    let text = format!("cat {}/x.txt", d.other.display());
    std::fs::write(d.other.join("x.txt"), "x").expect("x");
    assert_eq!(
        ReadRoots::default().scan(&text, &d.root, &d.root),
        OutsideScan::default()
    );
    assert_eq!(
        ReadRoots::ungated(Vec::new()).scan(&text, &d.root, &d.root),
        OutsideScan::default()
    );
}

#[cfg(target_os = "macos")]
#[test]
fn the_data_volume_spelling_is_the_same_path() {
    let d = dirs();
    std::fs::write(d.other.join("x.txt"), "x").expect("x");
    let workspace = Workspace::open(&d.root, &[]).expect("workspace");
    let roots = ReadRoots::open(std::slice::from_ref(&d.added), &workspace, Vec::new());
    let data = |path: &Path| format!("/System/Volumes/Data{}", path.display());
    let other = roots.scan(
        &format!("cat {}", data(&d.other.join("x.txt"))),
        &d.root,
        &d.root,
    );
    assert!(other.ungranted.is_some(), "exempt as /System");
    let added = roots.scan(
        &format!("cat {}", data(&d.added.join("docs/a.md"))),
        &d.root,
        &d.root,
    );
    assert!(added.granted && added.ungranted.is_none(), "{added:?}");
    let inside = roots.scan(&format!("ls {}", data(&d.root)), &d.root, &d.root);
    assert_eq!(inside, OutsideScan::default());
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
