use super::*;

fn allowlist(entries: &[&str]) -> CodePackagePolicy {
    CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
        mode: WorkerCodePackagesModeV1::Allowlist.into(),
        allow: entries.iter().map(|e| (*e).to_owned()).collect(),
        ..Default::default()
    }))
    .unwrap()
}

fn crate_named(name: &str, spec: &str) -> Declared {
    Declared {
        ecosystem: Ecosystem::Crates,
        name: name.into(),
        spec: Some(spec.into()),
    }
}

#[test]
fn absent_and_open_admit_everything() {
    for policy in [
        CodePackagePolicy::from_proto(None).unwrap(),
        CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Open.into(),
            allow: vec![],
            ..Default::default()
        }))
        .unwrap(),
    ] {
        assert!(!policy.restricts());
        assert_eq!(policy.canonical_entries(), None);
        assert!(policy.admit(&[crate_named("anything", "1")]).is_ok());
    }
}

#[test]
fn malformed_policies_fail_closed() {
    for allow in [
        vec!["lodash".to_owned()],
        vec!["maven:junit".to_owned()],
        vec!["npm:".to_owned()],
        vec!["npm:lodash@".to_owned()],
        vec![" npm:lodash".to_owned()],
        vec!["jsr:std/path".to_owned()],
        vec!["npm:../x".to_owned()],
        vec![format!("npm:{}", "a".repeat(MAX_ENTRY_BYTES))],
        vec!["npm:a".to_owned(); MAX_ENTRIES + 1],
    ] {
        let policy = WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            allow: allow.clone(),
            ..Default::default()
        };
        assert_eq!(
            CodePackagePolicy::from_proto(Some(&policy)),
            Err(InvalidPolicy),
            "{allow:?}"
        );
    }
    // An unknown mode, and entries under `open`, are malformed too.
    for policy in [
        WorkerCodePackagesV1 {
            mode: 9,
            allow: vec![],
            ..Default::default()
        },
        WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Open.into(),
            allow: vec!["npm:lodash".into()],
            ..Default::default()
        },
    ] {
        assert_eq!(
            CodePackagePolicy::from_proto(Some(&policy)),
            Err(InvalidPolicy)
        );
    }
}

#[test]
fn an_entry_without_a_spec_admits_any_version_and_one_with_a_spec_only_that_text() {
    let policy = allowlist(&["crates:serde", "crates:itoa@=1.0.18"]);
    assert!(policy.admit(&[crate_named("serde", "1")]).is_ok());
    assert!(policy.admit(&[crate_named("serde", ">=0.1")]).is_ok());
    assert!(policy.admit(&[crate_named("itoa", "=1.0.18")]).is_ok());
    // No range is evaluated: "1.0.18" is a different spec from "=1.0.18".
    let refused = policy.admit(&[crate_named("itoa", "1.0.18")]).unwrap_err();
    assert_eq!(refused.package, "crates:itoa@1.0.18");
    assert!(policy.admit(&[crate_named("ryu", "1")]).is_err());
}

#[test]
fn names_compare_as_their_registry_does() {
    let policy = allowlist(&[
        "crates:serde_json_fork",
        "pypi:Scikit_Learn",
        "npm:@types/node",
    ]);
    assert!(policy.admit(&[crate_named("Serde-Json-Fork", "1")]).is_ok());
    assert!(policy.admit(&[declared_python("scikit-learn")]).is_ok());
    assert!(
        policy
            .admit(&[declared_python("scikit.learn==1.5")])
            .is_ok()
    );
    let npm = |name: &str| Declared {
        ecosystem: Ecosystem::Npm,
        name: name.into(),
        spec: None,
    };
    assert!(policy.admit(&[npm("@types/node")]).is_ok());
    // npm names are case-sensitive and the ecosystem must match.
    assert!(policy.admit(&[npm("@Types/node")]).is_err());
    assert!(
        policy
            .admit(&[Declared {
                ecosystem: Ecosystem::Jsr,
                name: "@types/node".into(),
                spec: None
            }])
            .is_err()
    );
}

#[test]
fn canonical_entries_are_sorted_and_normalised() {
    let policy = allowlist(&["pypi:NumPy", "crates:Serde-Derive@1", "npm:lodash"]);
    assert_eq!(
        policy.canonical_entries().unwrap(),
        ["npm:lodash", "pypi:numpy", "crates:serde_derive@1"]
    );
}

#[test]
fn cargo_declarations_name_the_package_a_rename_selects() {
    let declared = declared_crates(
        "[dependencies]\nitoa = \"=1.0.18\"\njson = { package = \"serde-json-fork\", version = \"1\" }\n",
    )
    .unwrap();
    assert_eq!(
        declared,
        [
            crate_named("itoa", "=1.0.18"),
            crate_named("serde-json-fork", "1"),
        ]
    );
    assert_eq!(declared_crates("not toml ["), None);
}

#[test]
fn javascript_specifiers_after_any_quote_are_read() {
    let declared = declared_javascript(
        r#"
        import a from "npm:is-number@^7.0.0";
        import { concat } from 'jsr:@std/bytes@1.0.4/concat';
        export * from `npm:@types/node/fs`;
        import 'node:crypto';
        const text = "not an import: npm:quoted-away";
    "#,
    );
    let names: Vec<(Ecosystem, &str, Option<&str>)> = declared
        .iter()
        .map(|d| (d.ecosystem, d.name.as_str(), d.spec.as_deref()))
        .collect();
    assert_eq!(
        names,
        [
            (Ecosystem::Npm, "is-number", Some("^7.0.0")),
            (Ecosystem::Jsr, "@std/bytes", Some("1.0.4")),
            (Ecosystem::Npm, "@types/node", None),
        ]
    );
}

fn mirror(npm: &str, jsr: &str, crates: &str, entries: &[&str]) -> WorkerCodePackagesV1 {
    WorkerCodePackagesV1 {
        mode: WorkerCodePackagesModeV1::Mirror.into(),
        allow: entries.iter().map(|e| (*e).to_owned()).collect(),
        npm_registry: npm.into(),
        jsr_registry: jsr.into(),
        crates_registry: crates.into(),
        ..Default::default()
    }
}

fn python_mirror(pyodide: &str, pypi: &str) -> WorkerCodePackagesV1 {
    WorkerCodePackagesV1 {
        mode: WorkerCodePackagesModeV1::Mirror.into(),
        pyodide_registry: pyodide.into(),
        pypi_registry: pypi.into(),
        ..Default::default()
    }
}

/// #3666: the Pyodide and `PyPI` mirrors together admit Python packages in
/// mirror mode; their hosts are the Python preparation's only hosts.
#[test]
fn python_mirrors_admit_python_packages_and_name_their_hosts() {
    let policy = CodePackagePolicy::from_proto(Some(&python_mirror(
        "https://pyodide.mirror.example/pyodide/v0.29.0/full/",
        "https://pypi.mirror.example/simple/",
    )))
    .unwrap();
    assert!(
        policy
            .admit(&[declared(Ecosystem::Pypi, "humanize")])
            .is_ok()
    );
    assert!(policy.admit(&[declared(Ecosystem::Npm, "lodash")]).is_err());
    let mirrors = policy.mirrors().unwrap();
    assert!(mirrors.has_python());
    assert_eq!(
        mirrors.python_hosts(),
        ["pyodide.mirror.example", "pypi.mirror.example"]
    );
    assert_eq!(mirrors.javascript_hosts(), Vec::<String>::new());
    // A Python request carries only the Python mirrors.
    assert_eq!(mirrors.for_python(), mirrors.clone());
    assert!(mirrors.for_javascript().is_empty());
    assert!(mirrors.for_rust().is_empty());
    // One host for both: named once.
    let shared = CodePackagePolicy::from_proto(Some(&python_mirror(
        "https://mirror.example/pyodide/",
        "https://mirror.example/pypi/simple/",
    )))
    .unwrap();
    assert_eq!(shared.mirrors().unwrap().python_hosts(), ["mirror.example"]);
    // Without the Python mirrors a Python package is refused.
    let npm_only =
        CodePackagePolicy::from_proto(Some(&mirror("https://npm.mirror.example/", "", "", &[])))
            .unwrap();
    assert!(!npm_only.mirrors().unwrap().has_python());
    assert!(npm_only.mirrors().unwrap().for_python().is_empty());
    assert!(
        npm_only
            .admit(&[declared(Ecosystem::Pypi, "humanize")])
            .is_err()
    );
    // Native CPython accepts pypi_registry without pyodide_registry;
    // Pyodide still sees has_python() == false.
    let pypi_only = CodePackagePolicy::from_proto(Some(&python_mirror(
        "",
        "https://pypi.mirror.example/simple/",
    )))
    .unwrap();
    let pypi_mirrors = pypi_only.mirrors().unwrap();
    assert!(!pypi_mirrors.has_python());
    assert!(pypi_mirrors.has_native_python());
    assert_eq!(pypi_mirrors.python_hosts(), ["pypi.mirror.example"]);
    assert_eq!(pypi_mirrors.for_native_python(), pypi_mirrors.clone());
    assert!(
        pypi_only
            .admit(&[declared(Ecosystem::Pypi, "humanize")])
            .is_ok()
    );
}

#[test]
fn malformed_python_mirrors_fail_closed() {
    for policy in [
        // `pyodide` without `pypi` cannot serve either Python runtime.
        python_mirror("https://pyodide.mirror.example/", ""),
        python_mirror(
            "http://pyodide.mirror.example/",
            "https://pypi.mirror.example/simple/",
        ),
        python_mirror(
            "https://pyodide.mirror.example/",
            "https://pypi.mirror.example/simple",
        ),
        python_mirror(
            "https://pyodide.mirror.example:8443/",
            "https://pypi.mirror.example/simple/",
        ),
        python_mirror(
            "https://pyodide.mirror.example/",
            "https://10.0.0.1/simple/",
        ),
        python_mirror(
            "https://pyodide.mirror.example/",
            "sparse+https://pypi.mirror.example/simple/",
        ),
        // Registries only in mirror mode.
        WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            pypi_registry: "https://pypi.mirror.example/simple/".into(),
            ..Default::default()
        },
    ] {
        assert_eq!(
            CodePackagePolicy::from_proto(Some(&policy)),
            Err(InvalidPolicy),
            "{policy:?}"
        );
    }
}

fn declared(ecosystem: Ecosystem, name: &str) -> Declared {
    Declared {
        ecosystem,
        name: name.into(),
        spec: None,
    }
}

/// #3490, #3491: in mirror mode an ecosystem without a mirror admits no
/// package, and an empty list does not narrow the mirror.
#[test]
fn mirror_mode_admits_only_ecosystems_with_a_mirror() {
    let policy = CodePackagePolicy::from_proto(Some(&mirror(
        "https://npm.mirror.example/",
        "",
        "sparse+https://crates.mirror.example/index/",
        &[],
    )))
    .unwrap();
    assert!(policy.restricts());
    assert_eq!(policy.canonical_entries(), None);
    assert!(policy.admit(&[declared(Ecosystem::Npm, "lodash")]).is_ok());
    assert!(policy.admit(&[crate_named("serde", "1")]).is_ok());
    for refused in [Ecosystem::Jsr, Ecosystem::Pypi] {
        assert!(policy.admit(&[declared(refused, "@std/path")]).is_err());
    }
    // A non-empty list narrows the mirror, as in allowlist mode.
    let narrowed = CodePackagePolicy::from_proto(Some(&mirror(
        "https://npm.mirror.example/",
        "",
        "",
        &["npm:lodash"],
    )))
    .unwrap();
    assert_eq!(
        narrowed.canonical_entries(),
        Some(vec!["npm:lodash".into()])
    );
    assert!(
        narrowed
            .admit(&[declared(Ecosystem::Npm, "lodash")])
            .is_ok()
    );
    assert!(
        narrowed
            .admit(&[declared(Ecosystem::Npm, "left-pad")])
            .is_err()
    );
}

#[test]
fn malformed_mirror_policies_fail_closed() {
    for policy in [
        // Mirror mode names at least one registry.
        mirror("", "", "", &[]),
        // Registries only in mirror mode.
        WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            npm_registry: "https://npm.mirror.example/".into(),
            ..Default::default()
        },
        WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Open.into(),
            crates_registry: "sparse+https://crates.mirror.example/".into(),
            ..Default::default()
        },
        mirror("http://npm.mirror.example/", "", "", &[]),
        mirror("https://npm.mirror.example", "", "", &[]),
        mirror("https://npm.mirror.example:8443/", "", "", &[]),
        mirror("https://user:secret@npm.mirror.example/", "", "", &[]),
        mirror("https://10.0.0.1/", "", "", &[]),
        mirror("https://NPM.mirror.example/", "", "", &[]),
        mirror("https://npm.mirror.example/a/../", "", "", &[]),
        mirror("https://npm.mirror.example/a?b/", "", "", &[]),
        mirror("", "", "https://crates.mirror.example/", &[]),
        mirror("", "sparse+https://jsr.mirror.example/", "", &[]),
        mirror("", "", "sparse+https://crates.mirror.example/", &["lodash"]),
    ] {
        assert_eq!(
            CodePackagePolicy::from_proto(Some(&policy)),
            Err(InvalidPolicy),
            "{policy:?}"
        );
    }
    let long = format!("https://mirror.example/{}/", "a".repeat(MAX_REGISTRY_BYTES));
    assert!(registry_host(&long, false).is_none());
    assert_eq!(
        registry_host("https://registry.internal/api/npm/npm-remote/", false),
        Some("registry.internal")
    );
    assert_eq!(
        registry_host("sparse+https://crates.mirror.example/", true),
        Some("crates.mirror.example")
    );
}
