#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    clippy::needless_raw_string_hashes,
    reason = "integration tests"
)]

use std::collections::BTreeMap;
use std::fmt::Write as _;
use std::time::Instant;

use elitea_code_parsers::model::{ParseResult, Relationship, RelationshipType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::Value;

const FORBIDDEN_CHARS: &[char] = &['<', '>', '(', ')', '[', ']', ' '];

fn parse_rust_repo(
    entries: &[(&str, &str)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for("rust").expect("rust parser exists");
    let files: Vec<String> = entries.iter().map(|(p, _)| (*p).to_owned()).collect();
    let bytes: BTreeMap<String, &[u8]> = entries
        .iter()
        .map(|(p, src)| ((*p).to_owned(), src.as_bytes()))
        .collect();
    parser.parse_with(&files, Sources::MemoryOnly(&bytes), options)
}

fn find_rel<'a>(
    res: &'a ParseResult,
    source_symbol: &str,
    target_symbol: &str,
    rel_type: RelationshipType,
) -> &'a Relationship {
    res.relationships
        .iter()
        .find(|r| {
            r.source_symbol == source_symbol
                && r.target_symbol == target_symbol
                && r.relationship_type == rel_type
        })
        .unwrap_or_else(|| {
            let available: Vec<String> = res
                .relationships
                .iter()
                .map(|r| {
                    format!(
                        "{:?}:{}->{}@{:?}",
                        r.relationship_type, r.source_symbol, r.target_symbol, r.target_file
                    )
                })
                .collect();
            panic!(
                "missing {rel_type:?} {source_symbol} -> {target_symbol} in {}; available: {available:?}",
                res.file_path
            )
        })
}

fn assert_clean_names(res: &ParseResult) {
    for sym in &res.symbols {
        assert!(
            !sym.name.chars().any(|c| FORBIDDEN_CHARS.contains(&c)),
            "dirty symbol.name {:?} in {}",
            sym.name,
            res.file_path
        );
        if let Some(full) = sym.full_name.as_deref() {
            assert!(
                !full.chars().any(|c| FORBIDDEN_CHARS.contains(&c)),
                "dirty symbol.full_name {full:?} in {}",
                res.file_path
            );
        }
    }
    for rel in &res.relationships {
        assert!(
            !rel.target_symbol
                .chars()
                .any(|c| FORBIDDEN_CHARS.contains(&c)),
            "dirty target_symbol {:?} in {}",
            rel.target_symbol,
            res.file_path
        );
        for key in [
            "receiver_type",
            "receiver_type_short",
            "module_path",
            "trait_name",
        ] {
            if let Some(val) = rel.annotations.get(key).and_then(Value::as_str) {
                assert!(
                    !val.chars().any(|c| FORBIDDEN_CHARS.contains(&c)),
                    "dirty annotation {key}={val:?} on {} in {}",
                    rel.target_symbol,
                    res.file_path
                );
            }
        }
    }
}

#[test]
fn module_qualified_type_associated_and_cross_file_impl() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"demo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod a;
pub mod b;

pub fn go() {
    let _s = b::S::new();
    let _x = b::S::with_impl();
}
"#,
            ),
            (
                "src/b.rs",
                r#"
pub struct S;

impl S {
    pub fn new() -> Self {
        Self
    }
}
"#,
            ),
            (
                "src/a.rs",
                r#"
use crate::b::S;

impl S {
    pub fn with_impl() -> Self {
        Self
    }
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let r_new = find_rel(lib_res, "go", "S.new", RelationshipType::Calls);
    assert_eq!(r_new.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_new
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );
    assert_eq!(
        r_new.annotations.get("module_path").and_then(Value::as_str),
        Some("b")
    );
    assert!(r_new.annotations.get("receiver").is_none());

    let r_ext = find_rel(lib_res, "go", "S.with_impl", RelationshipType::Calls);
    assert_eq!(r_ext.target_file.as_deref(), Some("src/a.rs"));
    assert_eq!(
        r_ext
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );
    assert_eq!(
        r_ext.annotations.get("module_path").and_then(Value::as_str),
        Some("b")
    );
    assert!(r_ext.annotations.get("receiver").is_none());
}

#[test]
fn crate_self_super_prefixes_and_inline_cfg_test_mod() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"prefixes\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod a;
pub mod b;
pub mod root_b;

pub fn root_calls() {
    let _c = crate::b::S::new();
    let _s = self::b::S::new();
}
"#,
            ),
            (
                "src/b.rs",
                r#"
pub struct S;

impl S {
    pub fn new() -> Self {
        Self
    }
}

pub fn helper() {}

#[cfg(test)]
mod tests {
    #[test]
    fn calls_parent() {
        let _s = super::S::new();
        super::helper();
    }
}
"#,
            ),
            (
                "src/root_b.rs",
                r#"
pub struct S;

impl S {
    pub fn new() -> Self {
        Self
    }
}
"#,
            ),
            (
                "src/a/mod.rs",
                r#"
pub mod deep;
pub mod sub;

pub fn from_a() {
    let _b = super::b::S::new();
}
"#,
            ),
            (
                "src/a/sub.rs",
                r#"
pub struct LocalS;

impl LocalS {
    pub fn new() -> Self {
        Self
    }
}

pub fn call_self() {
    let _l = self::LocalS::new();
    let _rb = super::super::root_b::S::new();
}
"#,
            ),
            ("src/a/deep/mod.rs", "pub mod leaf;\n"),
            (
                "src/a/deep/leaf.rs",
                r#"
pub fn call_super_super() {
    let _r = super::super::super::root_b::S::new();
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let r_crate = lib_res
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "root_calls"
                && r.target_symbol == "S.new"
                && r.annotations.get("module_path").and_then(Value::as_str) == Some("crate.b")
        })
        .expect("crate::b::S::new() call");
    assert_eq!(r_crate.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_crate
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let r_self = lib_res
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "root_calls"
                && r.target_symbol == "S.new"
                && r.annotations.get("module_path").and_then(Value::as_str) == Some("self.b")
        })
        .expect("self::b::S::new() call");
    assert_eq!(r_self.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_self
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let sub_res = &out["src/a/sub.rs"];
    assert_clean_names(sub_res);
    let r_local = find_rel(sub_res, "call_self", "LocalS.new", RelationshipType::Calls);
    assert_eq!(r_local.target_file.as_deref(), Some("src/a/sub.rs"));
    assert_eq!(
        r_local
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("LocalS")
    );
    let r_sub_sup2 = find_rel(sub_res, "call_self", "S.new", RelationshipType::Calls);
    assert_eq!(r_sub_sup2.target_file.as_deref(), Some("src/root_b.rs"));
    assert_eq!(
        r_sub_sup2
            .annotations
            .get("module_path")
            .and_then(Value::as_str),
        Some("super.super.root_b")
    );

    let a_res = &out["src/a/mod.rs"];
    assert_clean_names(a_res);
    let r_sup = find_rel(a_res, "from_a", "S.new", RelationshipType::Calls);
    assert_eq!(r_sup.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_sup.annotations.get("module_path").and_then(Value::as_str),
        Some("super.b")
    );
    assert_eq!(
        r_sup
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let leaf_res = &out["src/a/deep/leaf.rs"];
    assert_clean_names(leaf_res);
    let r_sup2 = find_rel(
        leaf_res,
        "call_super_super",
        "S.new",
        RelationshipType::Calls,
    );
    assert_eq!(r_sup2.target_file.as_deref(), Some("src/root_b.rs"));
    assert_eq!(
        r_sup2
            .annotations
            .get("module_path")
            .and_then(Value::as_str),
        Some("super.super.super.root_b")
    );
    assert_eq!(
        r_sup2
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let b_res = &out["src/b.rs"];
    assert_clean_names(b_res);
    let r_test_s = find_rel(b_res, "calls_parent", "S.new", RelationshipType::Calls);
    assert_eq!(r_test_s.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_test_s
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );
    let r_test_helper = find_rel(b_res, "calls_parent", "helper", RelationshipType::Calls);
    assert_eq!(r_test_helper.target_file.as_deref(), Some("src/b.rs"));
    assert!(r_test_helper.annotations.get("receiver_type").is_none());
}

#[test]
fn nested_directory_and_inline_modules() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"nested\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod a;

pub mod outer {
    pub mod inner {
        pub struct InlineS;

        impl InlineS {
            pub fn mk() -> Self {
                Self
            }
        }

        pub fn call_sub() {
            let _x = super::super::a::b::c::S::new();
        }
    }
}

pub fn from_root() {
    let _x = a::b::c::S::new();
    let _i = outer::inner::InlineS::mk();
}
"#,
            ),
            ("src/a/mod.rs", "pub mod b;\n"),
            ("src/a/b/mod.rs", "pub mod c;\n"),
            (
                "src/a/b/c.rs",
                r#"
pub struct S;

impl S {
    pub fn new() -> Self {
        Self
    }
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let r_dir = find_rel(lib_res, "from_root", "S.new", RelationshipType::Calls);
    assert_eq!(r_dir.target_file.as_deref(), Some("src/a/b/c.rs"));
    assert_eq!(
        r_dir.annotations.get("module_path").and_then(Value::as_str),
        Some("a.b.c")
    );
    assert_eq!(
        r_dir
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let r_inline = find_rel(lib_res, "from_root", "InlineS.mk", RelationshipType::Calls);
    assert_eq!(r_inline.target_file.as_deref(), Some("src/lib.rs"));
    assert_eq!(
        r_inline
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("InlineS")
    );

    let r_up = find_rel(lib_res, "call_sub", "S.new", RelationshipType::Calls);
    assert_eq!(r_up.target_file.as_deref(), Some("src/a/b/c.rs"));
    assert_eq!(
        r_up.annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );
}

#[test]
fn use_aliased_modules_items_and_pub_use_reexports() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"aliases\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod a;
pub mod facade;
pub mod other;

use a::b as c;
use a::b::{self as c_brace};
use a as alpha;
use a::b::S as MyS;

pub fn via_aliases() {
    let _1 = c::S::new();
    let _2 = c_brace::S::new();
    let _3 = alpha::b::S::new();
    let _4 = MyS::new();
    let _5 = facade::re_b::S::new();
    let _6 = facade::ReS::new();
}
"#,
            ),
            ("src/a/mod.rs", "pub mod b;\n"),
            (
                "src/a/b.rs",
                r#"
pub struct S;

impl S {
    pub fn new() -> Self {
        Self
    }
}

pub fn free_fn() {}
"#,
            ),
            (
                "src/facade.rs",
                r#"
pub use crate::a::b as re_b;
pub use crate::a::b::S as ReS;
"#,
            ),
            (
                "src/other.rs",
                r#"
use crate::a::b as c_crate;
use super::a::b as c_sup;

pub fn other_calls() {
    let _1 = c_crate::S::new();
    let _2 = c_sup::S::new();
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let calls: Vec<&Relationship> = lib_res
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "via_aliases"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "S.new"
        })
        .collect();
    assert_eq!(
        calls.len(),
        6,
        "all 6 alias/re-export shapes resolve to S.new: {calls:#?}"
    );
    for call in &calls {
        assert_eq!(call.target_file.as_deref(), Some("src/a/b.rs"));
        assert_eq!(
            call.annotations
                .get("receiver_type")
                .and_then(Value::as_str),
            Some("S")
        );
    }

    let other_res = &out["src/other.rs"];
    assert_clean_names(other_res);
    let other_calls: Vec<&Relationship> = other_res
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "other_calls"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "S.new"
        })
        .collect();
    assert_eq!(other_calls.len(), 2);
    for call in &other_calls {
        assert_eq!(call.target_file.as_deref(), Some("src/a/b.rs"));
        assert_eq!(
            call.annotations
                .get("receiver_type")
                .and_then(Value::as_str),
            Some("S")
        );
    }
}

#[test]
fn generic_turbofish_paths_drop_type_args_and_keep_type_segment() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"generics\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod b;

pub struct LocalBox<T>(T);

impl<T> LocalBox<T> {
    pub fn new(v: T) -> Self {
        Self(v)
    }
}

pub fn go() {
    let _1 = b::S::<u32>::new();
    let _2 = crate::b::S::<u32, String>::new();
    let _3 = b::S::<u32>::build::<bool>();
    let _4 = LocalBox::<u32>::new(1);
}
"#,
            ),
            (
                "src/b.rs",
                r#"
pub struct S<T, U = ()>(std::marker::PhantomData<(T, U)>);

impl<T, U> S<T, U> {
    pub fn new() -> Self {
        Self(std::marker::PhantomData)
    }

    pub fn build<V>() -> V {
        todo!()
    }
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let s_news: Vec<&Relationship> = lib_res
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "go"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "S.new"
        })
        .collect();
    assert_eq!(s_news.len(), 2);
    for r in &s_news {
        assert_eq!(r.target_file.as_deref(), Some("src/b.rs"));
        assert_eq!(
            r.annotations.get("receiver_type").and_then(Value::as_str),
            Some("S")
        );
        assert_eq!(
            r.annotations.get("is_turbofish").and_then(Value::as_bool),
            Some(true)
        );
    }

    let r_build = find_rel(lib_res, "go", "S.build", RelationshipType::Calls);
    assert_eq!(r_build.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_build
            .annotations
            .get("module_path")
            .and_then(Value::as_str),
        Some("b")
    );
    assert_eq!(
        r_build
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );
    assert_eq!(
        r_build
            .annotations
            .get("is_turbofish")
            .and_then(Value::as_bool),
        Some(true)
    );

    let r_local = find_rel(lib_res, "go", "LocalBox.new", RelationshipType::Calls);
    assert_eq!(r_local.target_file.as_deref(), Some("src/lib.rs"));
    assert_eq!(
        r_local
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("LocalBox")
    );
    assert_eq!(
        r_local
            .annotations
            .get("is_turbofish")
            .and_then(Value::as_bool),
        Some(true)
    );
}

#[test]
fn trait_qualified_ufcs_calls() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"ufcs\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod b;
pub mod c;

pub struct LocalS;

pub trait LocalTr {
    fn lf();
}

impl LocalTr for LocalS {
    fn lf() {}
}

pub fn go<T: c::Tr>() {
    <LocalS as LocalTr>::lf();
    <b::S as c::Tr>::f();
    <b::S as c::Tr>::default_only();
    <T as c::Tr>::f();
}
"#,
            ),
            (
                "src/c.rs",
                r#"
pub trait Tr {
    fn f();
    fn default_only() {}
}
"#,
            ),
            (
                "src/b.rs",
                r#"
use crate::c::Tr;

pub struct S;

impl Tr for S {
    fn f() {}
}

impl S {
    pub fn self_ufcs() {
        <Self as Tr>::f();
    }
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let r_local = find_rel(lib_res, "go", "LocalS.lf", RelationshipType::Calls);
    assert_eq!(r_local.target_file.as_deref(), Some("src/lib.rs"));
    assert_eq!(
        r_local
            .annotations
            .get("trait_name")
            .and_then(Value::as_str),
        Some("LocalTr")
    );

    let r_mod = find_rel(lib_res, "go", "S.f", RelationshipType::Calls);
    assert_eq!(r_mod.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_mod.annotations.get("trait_name").and_then(Value::as_str),
        Some("Tr")
    );
    assert_eq!(
        r_mod
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let r_def = find_rel(lib_res, "go", "Tr.default_only", RelationshipType::Calls);
    assert_eq!(r_def.target_file.as_deref(), Some("src/c.rs"));
    assert_eq!(
        r_def.annotations.get("trait_name").and_then(Value::as_str),
        Some("Tr")
    );

    let r_generic = find_rel(lib_res, "go", "Tr.f", RelationshipType::Calls);
    assert_eq!(r_generic.target_file.as_deref(), Some("src/c.rs"));
    assert_eq!(
        r_generic
            .annotations
            .get("trait_name")
            .and_then(Value::as_str),
        Some("Tr")
    );

    let b_res = &out["src/b.rs"];
    assert_clean_names(b_res);
    let r_self = find_rel(b_res, "S.self_ufcs", "S.f", RelationshipType::Calls);
    assert_eq!(r_self.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_self.annotations.get("via_self").and_then(Value::as_bool),
        Some(true)
    );
}

#[test]
fn enum_variant_tuple_and_struct_constructors() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"enums\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod b;

use b as alias_b;
use b::E::V;

pub enum LocalE {
    W(i32),
}

pub fn go() {
    let _1 = b::E::V(1);
    let _2 = crate::b::E::V(2);
    let _3 = b::GenE::<u32>::Val(3);
    let _4 = alias_b::E::V(4);
    let _5 = V(5);
    let _6 = LocalE::W(6);
    let _7 = b::E::StructV { x: 7 };
}
"#,
            ),
            (
                "src/b.rs",
                r#"
pub enum E {
    V(i32),
    StructV { x: i32 },
}

pub enum GenE<T> {
    Val(T),
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_res = &out["src/lib.rs"];
    assert_clean_names(lib_res);

    let b_variant_calls: Vec<&Relationship> = lib_res
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "go"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "E.V"
        })
        .collect();
    assert_eq!(
        b_variant_calls.len(),
        4,
        "4 E.V calls expected: {b_variant_calls:#?}"
    );
    for call in &b_variant_calls {
        assert_eq!(call.target_file.as_deref(), Some("src/b.rs"));
        assert_eq!(
            call.annotations
                .get("is_constructor")
                .and_then(Value::as_bool),
            Some(true)
        );
        assert_eq!(
            call.annotations.get("variant_of").and_then(Value::as_str),
            Some("E")
        );
        assert_eq!(
            call.annotations
                .get("receiver_type")
                .and_then(Value::as_str),
            Some("E")
        );
    }

    let r_gen = find_rel(lib_res, "go", "GenE.Val", RelationshipType::Calls);
    assert_eq!(r_gen.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        r_gen
            .annotations
            .get("is_constructor")
            .and_then(Value::as_bool),
        Some(true)
    );
    assert_eq!(
        r_gen.annotations.get("variant_of").and_then(Value::as_str),
        Some("GenE")
    );

    let r_local = find_rel(lib_res, "go", "LocalE.W", RelationshipType::Calls);
    assert_eq!(r_local.target_file.as_deref(), Some("src/lib.rs"));
    assert_eq!(
        r_local
            .annotations
            .get("is_constructor")
            .and_then(Value::as_bool),
        Some(true)
    );
    assert_eq!(
        r_local
            .annotations
            .get("variant_of")
            .and_then(Value::as_str),
        Some("LocalE")
    );

    let r_struct_var = find_rel(lib_res, "go", "E.StructV", RelationshipType::Creates);
    assert_eq!(r_struct_var.target_file.as_deref(), Some("src/b.rs"));
    assert!(
        !lib_res.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "E.StructV"
        }),
        "struct variant literal must emit Creates, not Calls"
    );
}

#[test]
fn negative_controls_and_default_options_parity() {
    let files: &[(&str, &str)] = &[
        (
            "Cargo.toml",
            "[package]\nname = \"neg\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        (
            "src/lib.rs",
            r#"
pub mod b;

use b as c;

pub fn local_fn() {}

pub fn go() {
    b::free_fn();
    c::free_fn();
    local_fn();
    let _ext = ext_unknown::sub::S::new();
    let _typed = b::S::new();
}
"#,
        ),
        (
            "src/b.rs",
            r#"
pub struct S;

impl S {
    pub fn new() -> Self {
        Self
    }
}

pub fn free_fn() {}
"#,
        ),
    ];

    let ekg = parse_rust_repo(files, ParseOptions::ekg_v2());
    let lib_ekg = &ekg["src/lib.rs"];
    assert_clean_names(lib_ekg);

    let free_calls: Vec<&Relationship> = lib_ekg
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "go"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "free_fn"
        })
        .collect();
    assert_eq!(free_calls.len(), 2, "b::free_fn and c::free_fn stay bare");
    for call in &free_calls {
        assert_eq!(call.target_file.as_deref(), Some("src/b.rs"));
        assert!(call.annotations.get("receiver_type").is_none());
        assert!(call.annotations.get("receiver").is_none());
        assert_eq!(
            call.annotations.get("module_path").and_then(Value::as_str),
            Some("b")
        );
    }

    let r_local = find_rel(lib_ekg, "go", "local_fn", RelationshipType::Calls);
    assert!(r_local.annotations.get("receiver_type").is_none());

    let r_ext = find_rel(
        lib_ekg,
        "go",
        "ext_unknown.sub.S.new",
        RelationshipType::Calls,
    );
    assert_eq!(r_ext.target_file, None);

    let r_s_new = find_rel(lib_ekg, "go", "S.new", RelationshipType::Calls);
    assert_eq!(
        r_s_new
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("S")
    );

    let legacy = parse_rust_repo(files, ParseOptions::default());
    let lib_legacy = &legacy["src/lib.rs"];
    assert!(
        lib_legacy
            .relationships
            .iter()
            .any(|r| r.target_symbol == "b::S::new"),
        "ParseOptions::default() must preserve :: target naming: {:#?}",
        lib_legacy.relationships
    );
    assert!(
        lib_legacy
            .relationships
            .iter()
            .any(|r| r.target_symbol == "b::free_fn"),
        "ParseOptions::default() must preserve b::free_fn"
    );
}

fn measure_multi_module_parse_us(module_count: usize, fns_per_module: usize) -> u128 {
    let mut owned: Vec<(String, String)> = Vec::with_capacity(module_count + 3);
    owned.push((
        "Cargo.toml".to_owned(),
        "[package]\nname = \"scale\"\nversion = \"0.1.0\"\nedition = \"2021\"\n".to_owned(),
    ));

    let mut lib_src = String::from("pub mod b;\n");
    for m in 0..module_count {
        let _ = writeln!(lib_src, "pub mod m_{m};");
    }
    owned.push(("src/lib.rs".to_owned(), lib_src));

    owned.push((
        "src/b.rs".to_owned(),
        "pub struct S;\nimpl S {\n    pub fn new() -> Self { Self }\n}\n".to_owned(),
    ));

    for m in 0..module_count {
        let mut src = String::from("use crate::b as alias_b;\n");
        for f in 0..fns_per_module {
            let _ = writeln!(
                src,
                "pub fn f_{m}_{f}() {{ let _a = crate::b::S::new(); let _b = alias_b::S::new(); }}"
            );
        }
        owned.push((format!("src/m_{m}.rs"), src));
    }

    let refs: Vec<(&str, &str)> = owned
        .iter()
        .map(|(p, s)| (p.as_str(), s.as_str()))
        .collect();
    let start = Instant::now();
    let out = parse_rust_repo(&refs, ParseOptions::ekg_v2());
    let elapsed_us = start.elapsed().as_micros();
    assert!(out.contains_key("src/b.rs"));
    assert_eq!(out.len(), module_count + 3);
    elapsed_us
}

fn measure_single_body_calls_us(call_count: usize) -> u128 {
    let mut body = String::from("pub fn mega() {\n");
    for i in 0..call_count {
        match i % 4 {
            0 => body.push_str("    let _ = b::S::new();\n"),
            1 => body.push_str("    let _ = crate::b::S::<u32>::new();\n"),
            2 => body.push_str("    let _ = c::S::new();\n"),
            _ => body.push_str("    let _ = b::E::V(1);\n"),
        }
    }
    body.push_str("}\n");
    let lib_src = format!("pub mod b;\nuse b as c;\n{body}");
    let entries: &[(&str, &str)] = &[
        (
            "Cargo.toml",
            "[package]\nname = \"body_scale\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        ("src/lib.rs", &lib_src),
        (
            "src/b.rs",
            "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\npub enum E { V(i32) }\n",
        ),
    ];
    let start = Instant::now();
    let out = parse_rust_repo(entries, ParseOptions::ekg_v2());
    let elapsed_us = start.elapsed().as_micros();
    assert_ne!(out["src/lib.rs"].relationships.len(), 0);
    elapsed_us
}

#[test]
fn rust_large_file_path_calls_scale_linearly() {
    // Warm up allocator / tree-sitter grammar state once before timing.
    let _ = measure_multi_module_parse_us(2, 20);
    let _ = measure_single_body_calls_us(100);

    let t_mod_5k = measure_multi_module_parse_us(25, 200).max(1);
    let t_mod_20k = measure_multi_module_parse_us(100, 200);
    let mod_ratio_x100 = (t_mod_20k.saturating_mul(100)) / t_mod_5k;

    let t_body_10k = measure_single_body_calls_us(10_000).max(1);
    let t_body_40k = measure_single_body_calls_us(40_000);
    let body_ratio_x100 = (t_body_40k.saturating_mul(100)) / t_body_10k;

    let (max_ratio_x100, max_20k_us): (u128, u128) = if cfg!(debug_assertions) {
        (600, 15_000_000)
    } else {
        (500, 4_000_000)
    };

    eprintln!(
        "rust_path_call_types scaling: modules 5k={t_mod_5k}us 20k={t_mod_20k}us ratio={mod_ratio_x100}x100; body 10k={t_body_10k}us 40k={t_body_40k}us ratio={body_ratio_x100}x100"
    );

    assert!(
        mod_ratio_x100 <= max_ratio_x100,
        "multi-module path resolution superlinear: 5k={t_mod_5k}us, 20k={t_mod_20k}us, ratio_x100={mod_ratio_x100} > {max_ratio_x100}"
    );
    assert!(
        t_mod_20k <= max_20k_us,
        "20k multi-module parse exceeded time budget: {t_mod_20k}us > {max_20k_us}us"
    );
    assert!(
        body_ratio_x100 <= max_ratio_x100,
        "single-body path resolution superlinear: 10k={t_body_10k}us, 40k={t_body_40k}us, ratio_x100={body_ratio_x100} > {max_ratio_x100}"
    );
    assert!(
        t_body_40k <= max_20k_us,
        "40k single-body parse exceeded time budget: {t_body_40k}us > {max_20k_us}us"
    );
}
