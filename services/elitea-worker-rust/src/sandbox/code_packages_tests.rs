use super::*;

fn allowlist(entries: &[&str]) -> CodePackagePolicy {
    CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
        mode: WorkerCodePackagesModeV1::Allowlist.into(),
        allow: entries.iter().map(|e| (*e).to_owned()).collect(),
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
        },
        WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Open.into(),
            allow: vec!["npm:lodash".into()],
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
