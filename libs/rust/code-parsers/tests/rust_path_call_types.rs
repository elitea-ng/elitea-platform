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
        let cleaned_tgt = rel
            .target_symbol
            .strip_prefix("<unresolved>.")
            .unwrap_or(rel.target_symbol.as_str());
        assert!(
            !cleaned_tgt.chars().any(|c| FORBIDDEN_CHARS.contains(&c)),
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

    let r_ext = lib_ekg
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "go"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.new"
                && r.target_file.is_none()
        })
        .expect("missing unresolved ext_unknown::sub::S::new call");
    assert_eq!(
        r_ext.annotations.get("resolution").and_then(Value::as_str),
        Some("unresolved")
    );
    assert_eq!(
        r_ext.annotations.get("unresolved_receiver"),
        Some(&Value::Bool(true))
    );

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

fn measure_multi_module_parse(module_count: usize, fns_per_module: usize) -> (u128, usize) {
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
    let mut best_us = u128::MAX;
    let mut steps = 0usize;
    for _ in 0..3 {
        let start = Instant::now();
        let out = parse_rust_repo(&refs, ParseOptions::ekg_v2());
        let elapsed_us = start.elapsed().as_micros();
        best_us = best_us.min(elapsed_us);
        steps = elitea_code_parsers::rust_lang::last_link_work_steps();
        assert!(out.contains_key("src/b.rs"));
        assert_eq!(out.len(), module_count + 3);
    }
    (best_us, steps)
}

fn measure_single_body_calls(call_count: usize) -> (u128, usize) {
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
    let mut best_us = u128::MAX;
    let mut steps = 0usize;
    for _ in 0..3 {
        let start = Instant::now();
        let out = parse_rust_repo(entries, ParseOptions::ekg_v2());
        let elapsed_us = start.elapsed().as_micros();
        best_us = best_us.min(elapsed_us);
        steps = elitea_code_parsers::rust_lang::last_link_work_steps();
        assert_ne!(out["src/lib.rs"].relationships.len(), 0);
    }
    (best_us, steps)
}

fn measure_glob_facade_reexports(mod_count: usize) -> (u128, usize) {
    let mut owned: Vec<(String, String)> = Vec::with_capacity(mod_count + 4);
    owned.push((
        "Cargo.toml".to_owned(),
        "[package]\nname = \"glob_scale\"\nversion = \"0.1.0\"\nedition = \"2021\"\n".to_owned(),
    ));
    let mut lib_src = String::from("pub mod facade;\npub mod caller;\n");
    let mut facade_src = String::new();
    let mut caller_src = String::from("pub fn run_all() {\n");
    for i in 0..mod_count {
        let _ = writeln!(lib_src, "pub mod m_{i};");
        let _ = writeln!(facade_src, "pub use crate::m_{i}::*;");
        let _ = writeln!(caller_src, "    let _ = crate::facade::S_{i}::new();");
        owned.push((
            format!("src/m_{i}.rs"),
            format!("pub struct S_{i};\nimpl S_{i} {{ pub fn new() -> Self {{ Self }} }}\n"),
        ));
    }
    caller_src.push_str("}\n");
    owned.push(("src/lib.rs".to_owned(), lib_src));
    owned.push(("src/facade.rs".to_owned(), facade_src));
    owned.push(("src/caller.rs".to_owned(), caller_src));

    let refs: Vec<(&str, &str)> = owned
        .iter()
        .map(|(p, s)| (p.as_str(), s.as_str()))
        .collect();
    let mut best_us = u128::MAX;
    let mut steps = 0usize;
    for _ in 0..3 {
        let start = Instant::now();
        let out = parse_rust_repo(&refs, ParseOptions::ekg_v2());
        let elapsed_us = start.elapsed().as_micros();
        best_us = best_us.min(elapsed_us);
        steps = elitea_code_parsers::rust_lang::last_link_work_steps();
        let caller = &out["src/caller.rs"];
        assert_eq!(caller.relationships.len(), mod_count);
        assert_eq!(
            caller.relationships[mod_count - 1].target_file.as_deref(),
            Some(format!("src/m_{}.rs", mod_count - 1).as_str())
        );
    }
    (best_us, steps)
}

#[test]
fn rust_large_file_path_calls_scale_linearly() {
    // Warm up allocator / tree-sitter grammar state once before timing.
    let _ = measure_multi_module_parse(2, 20);
    let _ = measure_single_body_calls(100);

    let (t_mod_1k, s_mod_1k) = measure_multi_module_parse(1_000, 2);
    let (t_mod_4k, s_mod_4k) = measure_multi_module_parse(4_000, 2);
    let mod_step_ratio_x100 = (s_mod_4k.saturating_mul(100)) / s_mod_1k.max(1);
    let mod_time_ratio_x100 = (t_mod_4k.saturating_mul(100)) / t_mod_1k.max(1);

    let (t_body_10k, s_body_10k) = measure_single_body_calls(10_000);
    let (t_body_40k, s_body_40k) = measure_single_body_calls(40_000);
    let body_step_ratio_x100 = (s_body_40k.saturating_mul(100)) / s_body_10k.max(1);
    let body_time_ratio_x100 = (t_body_40k.saturating_mul(100)) / t_body_10k.max(1);

    let max_total_us: u128 = if cfg!(debug_assertions) {
        60_000_000
    } else {
        30_000_000
    };

    eprintln!(
        "rust_path_call_types scaling: modules 1k=({t_mod_1k}us,{s_mod_1k} steps) 4k=({t_mod_4k}us,{s_mod_4k} steps) step_ratio={mod_step_ratio_x100}x100 time_ratio={mod_time_ratio_x100}x100; body 10k=({t_body_10k}us,{s_body_10k} steps) 40k=({t_body_40k}us,{s_body_40k} steps) step_ratio={body_step_ratio_x100}x100 time_ratio={body_time_ratio_x100}x100"
    );

    assert!(
        mod_step_ratio_x100 <= 550,
        "multi-module path resolution step count superlinear: 1k={s_mod_1k}, 4k={s_mod_4k}, ratio_x100={mod_step_ratio_x100} > 550"
    );
    assert!(
        t_mod_4k <= max_total_us,
        "4k multi-module parse exceeded loose sanity budget: {t_mod_4k}us > {max_total_us}us"
    );
    assert!(
        body_step_ratio_x100 <= 550,
        "single-body path resolution step count superlinear: 10k={s_body_10k}, 40k={s_body_40k}, ratio_x100={body_step_ratio_x100} > 550"
    );
    assert!(
        t_body_40k <= max_total_us,
        "40k single-body parse exceeded loose sanity budget: {t_body_40k}us > {max_total_us}us"
    );
}

#[test]
fn rust_glob_facade_reexports_scale_linearly() {
    let _ = measure_glob_facade_reexports(50);

    let (t_1k, s_1k) = measure_glob_facade_reexports(1_000);
    let (t_4k, s_4k) = measure_glob_facade_reexports(4_000);
    let step_ratio_x100 = (s_4k.saturating_mul(100)) / s_1k.max(1);
    let time_ratio_x100 = (t_4k.saturating_mul(100)) / t_1k.max(1);

    let max_total_us: u128 = if cfg!(debug_assertions) {
        45_000_000
    } else {
        30_000_000
    };

    eprintln!(
        "rust_glob_facade_reexports scaling: 1k=({t_1k}us,{s_1k} steps) 4k=({t_4k}us,{s_4k} steps) step_ratio={step_ratio_x100}x100 time_ratio={time_ratio_x100}x100"
    );

    assert!(
        step_ratio_x100 <= 550,
        "glob-facade resolution step count superlinear: 1k={s_1k}, 4k={s_4k}, ratio_x100={step_ratio_x100} > 550"
    );
    assert!(
        t_4k <= max_total_us,
        "4k glob-facade parse exceeded loose sanity budget: {t_4k}us > {max_total_us}us"
    );
}

fn find_call<'a>(
    res: &'a ParseResult,
    source_symbol: &str,
    target_symbol: &str,
) -> &'a Relationship {
    find_rel(res, source_symbol, target_symbol, RelationshipType::Calls)
}

#[test]
fn neg_01_derive_default_does_not_steal_other_mod_default() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg01\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod b;\npub fn go() { let _ = b::S::default(); }\n",
            ),
            (
                "src/a.rs",
                "pub struct S;\nimpl Default for S { fn default() -> Self { Self } }\n",
            ),
            ("src/b.rs", "#[derive(Default)]\npub struct S;\n"),
        ],
        ParseOptions::ekg_v2(),
    );
    let r = find_call(&out["src/lib.rs"], "go", "<unresolved>.default");
    assert_eq!(
        r.target_file, None,
        "derive(Default) must not bind to a.rs: {r:?}"
    );
    assert!(
        r.annotations.get("receiver_type").is_none(),
        "derive(Default) must not set receiver_type from another mod: {r:?}"
    );
    assert_eq!(
        r.annotations.get("resolution").and_then(Value::as_str),
        Some("unresolved")
    );
    assert_eq!(
        r.annotations.get("unresolved_receiver"),
        Some(&Value::Bool(true))
    );
}

#[test]
fn neg_02_unoverridden_trait_default_does_not_steal_other_mod_inherent() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg02\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub mod a;
pub mod b;
pub trait Make { fn make() {} }
impl Make for b::S {}
pub fn go() { b::S::make(); }
",
            ),
            ("src/a.rs", "pub struct S;\nimpl S { pub fn make() {} }\n"),
            ("src/b.rs", "pub struct S;\n"),
        ],
        ParseOptions::ekg_v2(),
    );
    let r = find_call(&out["src/lib.rs"], "go", "Make.make");
    assert_eq!(
        r.target_file.as_deref(),
        Some("src/lib.rs"),
        "trait default call on b::S must resolve to trait default Make.make in src/lib.rs: {r:?}"
    );
    assert_ne!(
        r.target_file.as_deref(),
        Some("src/a.rs"),
        "trait default call on b::S must not bind to a::S::make: {r:?}"
    );
    assert_eq!(
        r.annotations.get("receiver_type").and_then(Value::as_str),
        Some("S"),
        "{r:?}"
    );
}

#[test]
fn neg_03_macro_defined_type_does_not_steal_other_mod_type() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg03\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod b;\npub fn go() { let _ = crate::b::S::new(); }\n",
            ),
            (
                "src/a.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\n",
            ),
            (
                "src/b.rs",
                "macro_rules! mk_s { () => { pub struct S; impl S { pub fn new() -> Self { Self } } }; }\nmk_s!();\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );
    let r = find_call(&out["src/lib.rs"], "go", "<unresolved>.new");
    assert_eq!(
        r.target_file, None,
        "macro-generated type in b must not steal a::S: {r:?}"
    );
    assert!(r.annotations.get("receiver_type").is_none(), "{r:?}");
}

#[test]
fn neg_04_type_alias_does_not_steal_unrelated_trait_method() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg04\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod b;\npub mod t;\npub fn go() { let _ = crate::b::S::new(); }\n",
            ),
            ("src/a.rs", "pub struct Other;\n"),
            ("src/b.rs", "pub type S = crate::a::Other;\n"),
            ("src/t.rs", "pub trait S { fn new(); }\n"),
        ],
        ParseOptions::ekg_v2(),
    );
    let r = find_call(&out["src/lib.rs"], "go", "<unresolved>.new");
    assert_eq!(
        r.target_file, None,
        "alias S must not bind to unrelated trait t::S: {r:?}"
    );
    assert!(r.annotations.get("receiver_type").is_none(), "{r:?}");
}

#[test]
fn neg_05_external_reexport_does_not_steal_other_mod_type() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg05\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod b;\npub fn go() { let _ = crate::b::S::new(); }\n",
            ),
            (
                "src/a.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\n",
            ),
            ("src/b.rs", "pub use extcrate::S;\n"),
        ],
        ParseOptions::ekg_v2(),
    );
    let r = find_call(&out["src/lib.rs"], "go", "<unresolved>.new");
    assert_eq!(
        r.target_file, None,
        "pub use extcrate::S must not steal a::S: {r:?}"
    );
    assert!(r.annotations.get("receiver_type").is_none(), "{r:?}");
}

#[test]
fn neg_06_cross_file_qualified_impl_and_overloads_and_self_new() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg06\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub mod a;
pub mod b;
pub mod b_impl;
pub mod carrier;
pub mod desktop;
pub mod sqlx_types;
pub fn go() { let _ = crate::b::S::new(); }
",
            ),
            (
                "src/a.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\n",
            ),
            ("src/b.rs", "pub struct S;\n"),
            (
                "src/b_impl.rs",
                "impl crate::b::S { pub fn new() -> Self { Self } }\n",
            ),
            (
                "src/desktop/mod.rs",
                r#"
pub mod linux;
pub mod windows;
pub mod engine {
    #[cfg(target_os = "linux")]
    pub use super::linux::NativeDriver;
    #[cfg(target_os = "windows")]
    pub use super::windows::NativeDriver;
}
"#,
            ),
            (
                "src/desktop/linux.rs",
                r"
use super::engine::NativeDriver;
pub struct NativeDriver;
impl NativeDriver { pub fn new() -> Self { Self } }
impl Default for NativeDriver { fn default() -> Self { Self::new() } }
",
            ),
            (
                "src/desktop/windows.rs",
                "pub struct NativeDriver;\nimpl NativeDriver { pub fn new() -> Self { Self } }\n",
            ),
            (
                "src/carrier/mod.rs",
                "pub mod tools;\npub mod reports;\npub struct ToolFailure;\n",
            ),
            (
                "src/carrier/tools.rs",
                "use super::ToolFailure;\npub struct CarrierErr;\nimpl From<CarrierErr> for ToolFailure { fn from(_: CarrierErr) -> Self { Self } }\n",
            ),
            (
                "src/carrier/reports.rs",
                r"
use super::ToolFailure;
pub struct PerfError;
impl From<PerfError> for ToolFailure { fn from(_: PerfError) -> Self { Self } }
pub fn fail(e: PerfError) -> ToolFailure { ToolFailure::from(e) }
",
            ),
            (
                "src/sqlx_types/mod.rs",
                "pub mod void;\npub mod array;\npub trait Decode { fn decode(); }\n",
            ),
            (
                "src/sqlx_types/void.rs",
                "use super::Decode;\nimpl Decode for () { fn decode() {} }\n",
            ),
            (
                "src/sqlx_types/array.rs",
                "use super::Decode;\npub fn dec() { Decode::<Postgres>::decode(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let r_b = find_call(&out["src/lib.rs"], "go", "S.new");
    assert_eq!(r_b.target_file.as_deref(), Some("src/b_impl.rs"), "{r_b:?}");
    assert!(
        out["src/b_impl.rs"]
            .symbols
            .iter()
            .any(|s| s.full_name.as_deref() == Some("S.new")),
        "impl crate::b::S must normalize full_name to S.new"
    );

    let r_self = find_call(
        &out["src/desktop/linux.rs"],
        "NativeDriver.default",
        "NativeDriver.new",
    );
    assert_eq!(
        r_self.target_file.as_deref(),
        Some("src/desktop/linux.rs"),
        "{r_self:?}"
    );

    let r_from = find_call(&out["src/carrier/reports.rs"], "fail", "ToolFailure.from");
    assert_eq!(
        r_from.target_file.as_deref(),
        Some("src/carrier/reports.rs"),
        "ToolFailure::from(PerfError) must resolve to From<PerfError> impl in reports.rs: {r_from:?}"
    );
    assert_ne!(
        r_from.target_file.as_deref(),
        Some("src/carrier/tools.rs"),
        "ToolFailure::from must never resolve to wrong From overload in tools.rs: {r_from:?}"
    );

    let r_dec = find_call(&out["src/sqlx_types/array.rs"], "dec", "Decode.decode");
    assert_ne!(
        r_dec.target_file.as_deref(),
        Some("src/sqlx_types/void.rs"),
        "Decode::<Postgres>::decode must never bind to impl Decode for (): {r_dec:?}"
    );
}

#[test]
fn neg_07_pub_use_cycle_does_not_fall_back_crate_wide() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg07\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod x;\npub mod y;\npub mod other;\npub fn go() { let _ = crate::x::S::new(); }\n",
            ),
            ("src/x.rs", "pub use crate::y::S;\n"),
            ("src/y.rs", "pub use crate::x::S;\n"),
            (
                "src/other.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );
    let r = find_call(&out["src/lib.rs"], "go", "<unresolved>.new");
    assert_eq!(
        r.target_file, None,
        "pub use cycle must stay unresolved: {r:?}"
    );
    assert!(r.annotations.get("receiver_type").is_none(), "{r:?}");
}

#[test]
fn neg_08_inline_mod_type_alias_does_not_steal_other_mod_type() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg08\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub mod b;
pub mod other { pub struct T; impl T { pub fn new() -> Self { Self } } }
pub mod b2 { pub type S = crate::other::T; }
pub fn go() { let _ = b2::S::new(); }
",
            ),
            (
                "src/b.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );
    let lib = &out["src/lib.rs"];
    let r = find_call(lib, "go", "T.new");
    assert_eq!(
        r.target_file.as_deref(),
        Some("src/lib.rs"),
        "inline mod type alias must resolve to aliased local type: {r:?}"
    );
    assert!(
        !lib.relationships
            .iter()
            .any(|rel| rel.source_symbol == "go" && rel.target_file.as_deref() == Some("src/b.rs")),
        "inline mod type alias must never steal b::S: {:?}",
        lib.relationships
    );
}

#[test]
fn neg_09_10_non_root_external_crate_does_not_hit_crate_root_mod() {
    for toml in [
        "[package]\nname = \"neg09\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\nconfig = \"0.14\"\n",
        "[package]\nname = \"neg10\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
    ] {
        let out = parse_rust_repo(
            &[
                ("Cargo.toml", toml),
                ("src/lib.rs", "pub mod app;\npub mod config;\n"),
                (
                    "src/config.rs",
                    "pub struct Config;\nimpl Config { pub fn builder() -> Self { Self } }\n",
                ),
                ("src/app/mod.rs", "pub mod run;\n"),
                (
                    "src/app/run.rs",
                    "pub fn go() { let _ = config::Config::builder(); }\n",
                ),
            ],
            ParseOptions::ekg_v2(),
        );
        let run_res = &out["src/app/run.rs"];
        let r = run_res
            .relationships
            .iter()
            .find(|rel| {
                rel.source_symbol == "go" && rel.relationship_type == RelationshipType::Calls
            })
            .expect("call present");
        assert_eq!(
            r.target_file, None,
            "non-root external config:: must not hit src/config.rs: {r:?}"
        );
        assert!(r.annotations.get("receiver_type").is_none(), "{r:?}");
        assert!(r.annotations.get("module_path").is_none(), "{r:?}");
    }
}

#[test]
fn neg_11_12_13_external_crate_and_std_never_guess_unique_leaf_mod() {
    for toml in [
        "[package]\nname = \"neg11\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\nredis = \"0.25\"\nserde = \"1.0\"\n",
        "[package]\nname = \"neg12\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
    ] {
        let out = parse_rust_repo(
            &[
                ("Cargo.toml", toml),
                (
                    "src/lib.rs",
                    "pub mod storage;\npub mod util;\npub mod sys;\npub mod worker;\n",
                ),
                ("src/storage/mod.rs", "pub mod redis;\n"),
                (
                    "src/storage/redis.rs",
                    "pub struct Client;\nimpl Client { pub fn open() -> Self { Self } }\n",
                ),
                ("src/util/mod.rs", "pub mod serde;\n"),
                (
                    "src/util/serde.rs",
                    "pub trait Deserialize { fn deserialize(); }\n",
                ),
                ("src/sys/mod.rs", "pub mod windows;\n"),
                (
                    "src/sys/windows.rs",
                    "pub mod fs { pub struct File; impl File { pub fn from(_fd: i32) -> Self { Self } } }\n",
                ),
                (
                    "src/worker.rs",
                    r"
use std::fs;
pub fn go(fd: i32) {
    let _ = redis::Client::open();
    serde::Deserialize::deserialize();
    let _ = fs::File::from(fd);
}
",
                ),
            ],
            ParseOptions::ekg_v2(),
        );
        let w = &out["src/worker.rs"];
        for rel in w
            .relationships
            .iter()
            .filter(|r| r.source_symbol == "go" && r.relationship_type == RelationshipType::Calls)
        {
            assert_eq!(
                rel.target_file, None,
                "external/std must stay unresolved: {rel:?}"
            );
            assert!(rel.annotations.get("receiver_type").is_none(), "{rel:?}");
            assert!(rel.annotations.get("module_path").is_none(), "{rel:?}");
        }
    }
}

#[test]
fn neg_14_15_22_block_scoped_mod_and_use_shadow_outer_bindings() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg14\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub mod b;
pub mod other;
use crate::b::S;

pub fn fn_local_mod() {
    mod b {
        pub struct S;
        impl S { pub fn new() -> Self { Self } }
    }
    let _ = b::S::new();
}

pub fn block_use_mod_alias() {
    use crate::other as b;
    let _ = b::T::new();
}

pub fn block_use_item_shadow() {
    {
        use crate::other::S;
        let _ = S::new();
    }
}
",
            ),
            (
                "src/b.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\npub struct T;\nimpl T { pub fn new() -> Self { Self } }\n",
            ),
            (
                "src/other.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\npub struct T;\nimpl T { pub fn new() -> Self { Self } }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib = &out["src/lib.rs"];
    let r14 = lib
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "fn_local_mod" && r.relationship_type == RelationshipType::Calls
        })
        .expect("fn_local_mod call");
    assert_ne!(
        r14.target_file.as_deref(),
        Some("src/b.rs"),
        "fn-local `mod b` must shadow `crate::b`: {r14:?}"
    );
    assert!(r14.annotations.get("module_path").is_none(), "{r14:?}");

    let r15 = find_call(lib, "block_use_mod_alias", "T.new");
    assert_eq!(
        r15.target_file.as_deref(),
        Some("src/other.rs"),
        "block `use crate::other as b;` must bind T.new to other.rs: {r15:?}"
    );

    let r22 = find_call(lib, "block_use_item_shadow", "S.new");
    assert_eq!(
        r22.target_file.as_deref(),
        Some("src/other.rs"),
        "block `use crate::other::S;` must shadow top-level `use crate::b::S`: {r22:?}"
    );
}

#[test]
fn neg_16_17_18_19_20_21_globs_aliases_type_params_and_enum_globs() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"neg16\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub mod a;
pub mod b;
pub mod c;
pub mod parent;
pub mod q;
pub mod user;
",
            ),
            (
                "src/q.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\n",
            ),
            (
                "src/parent/mod.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\npub mod child;\n",
            ),
            (
                "src/parent/child.rs",
                "use super::*;\npub fn go16() { let _ = S::new(); }\n",
            ),
            ("src/other.rs", "pub struct T;\n"),
            (
                "src/b.rs",
                r"
pub struct S;
impl S { pub fn new() -> Self { Self } pub fn default() -> Self { Self } }
pub enum E { V(i32) }
pub enum Node { Leaf(u32) }
",
            ),
            (
                "src/c.rs",
                "pub struct V(pub i32);\npub struct UnimportedTuple(pub i32);\n",
            ),
            ("src/a.rs", "pub struct Leaf(pub u32);\n"),
            (
                "src/user.rs",
                r"
pub type S = crate::other::T;
pub fn go17() { let _ = S::new(); }
pub trait Mk { fn new() -> Self; }
pub fn go18<TParam: Default>() { let _ = TParam::default(); }
pub fn go18_same_name<S: Default>() { let _ = S::default(); }
pub fn go19<S: Mk>() { let _ = S::new(); }
pub fn go20() {
    use crate::b::E::*;
    let _ = V(1);
}
pub fn go21() {
    use crate::b::Node::*;
    let _ = Leaf(1);
}
pub fn go_unimported_tuple() {
    let _ = UnimportedTuple(1);
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let r16 = find_call(&out["src/parent/child.rs"], "go16", "S.new");
    assert_eq!(
        r16.target_file.as_deref(),
        Some("src/parent/mod.rs"),
        "use super::* S::new must resolve to parent/mod.rs, not q.rs: {r16:?}"
    );

    let u = &out["src/user.rs"];
    let r17 = find_call(u, "go17", "<unresolved>.new");
    assert_eq!(
        r17.target_file, None,
        "type alias S::new must stay unresolved: {r17:?}"
    );
    assert!(r17.annotations.get("receiver_type").is_none(), "{r17:?}");

    let r18 = find_call(u, "go18_same_name", "<unresolved>.default");
    assert_eq!(
        r18.target_file, None,
        "type parameter S::default must not bind to struct S: {r18:?}"
    );
    assert!(r18.annotations.get("receiver_type").is_none(), "{r18:?}");

    let r19 = find_call(u, "go19", "<unresolved>.new");
    assert_eq!(
        r19.target_file, None,
        "type parameter S::new must not bind to struct S: {r19:?}"
    );
    assert!(r19.annotations.get("receiver_type").is_none(), "{r19:?}");

    let r20 = find_call(u, "go20", "E.V");
    assert_eq!(r20.target_file.as_deref(), Some("src/b.rs"), "{r20:?}");
    assert_eq!(
        r20.annotations.get("variant_of").and_then(Value::as_str),
        Some("E")
    );

    let r21 = find_call(u, "go21", "Node.Leaf");
    assert_eq!(r21.target_file.as_deref(), Some("src/b.rs"), "{r21:?}");
    assert_eq!(
        r21.annotations.get("variant_of").and_then(Value::as_str),
        Some("Node")
    );

    let r_unimp = find_call(u, "go_unimported_tuple", "UnimportedTuple");
    assert_eq!(r_unimp.target_file, None, "{r_unimp:?}");
    assert!(
        r_unimp.annotations.get("is_constructor").is_none(),
        "{r_unimp:?}"
    );
}

#[test]
fn p1_1_path_attr_modules_bin_roots_and_integration_tests_isolation() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"demo_pkg\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod handoff;
#[path = "type.rs"]
pub mod r#type;
pub fn lib_fn() {}
pub fn raw_call() { let _ = crate::r#type::RawS::new(); }
"#,
            ),
            (
                "src/type.rs",
                "pub struct RawS;\nimpl RawS { pub fn new() -> Self { Self } }\n",
            ),
            (
                "src/handoff.rs",
                r#"
pub struct HandoffHost;
impl HandoffHost { pub fn run() {} }
#[cfg(test)]
#[path = "handoff_tests.rs"]
mod tests;
"#,
            ),
            (
                "src/handoff_tests.rs",
                r"
use super::HandoffHost;
#[test]
fn t() { HandoffHost::run(); }
",
            ),
            (
                "src/main.rs",
                r"
mod main_only;
fn main() {
    demo_pkg::lib_fn();
    crate::main_only::run_bin();
    delete::check_listing_fresh();
}
",
            ),
            ("src/main_only.rs", "pub fn run_bin() {}\n"),
            ("tests/delete.rs", "pub fn check_listing_fresh() {}\n"),
        ],
        ParseOptions::ekg_v2(),
    );

    let r_raw = find_call(&out["src/lib.rs"], "raw_call", "RawS.new");
    assert_eq!(
        r_raw.target_file.as_deref(),
        Some("src/type.rs"),
        "{r_raw:?}"
    );
    assert_eq!(
        r_raw.annotations.get("module_path").and_then(Value::as_str),
        Some("crate.type")
    );

    let r_path = find_call(&out["src/handoff_tests.rs"], "t", "HandoffHost.run");
    assert_eq!(
        r_path.target_file.as_deref(),
        Some("src/handoff.rs"),
        "#[path] sibling test mod super:: must target src/handoff.rs: {r_path:?}"
    );

    let main_res = &out["src/main.rs"];
    let r_lib = find_call(main_res, "main", "lib_fn");
    assert_eq!(
        r_lib.target_file.as_deref(),
        Some("src/lib.rs"),
        "{r_lib:?}"
    );

    let r_bin_mod = find_call(main_res, "main", "run_bin");
    assert_eq!(
        r_bin_mod.target_file.as_deref(),
        Some("src/main_only.rs"),
        "{r_bin_mod:?}"
    );

    let r_it = main_res
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "main"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.contains("check_listing_fresh")
        })
        .expect("check_listing_fresh call");
    assert_eq!(
        r_it.target_file, None,
        "tests/delete.rs must never resolve as crate root module of main.rs: {r_it:?}"
    );
}

#[test]
fn recall_pub_crate_reexport_path_test_super_glob_and_dep_receiver_methods() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"demo_recall\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub mod caret_mark;
pub mod surface_host;
pub mod defs;
pub mod comp;
pub mod worksheet;
pub mod workbook;
pub use workbook::Workbook;
pub use worksheet::Worksheet;
",
            ),
            (
                "src/caret_mark.rs",
                r"
pub(crate) use imp::CaretMark;
mod imp {
    pub(crate) struct CaretMark;
    impl CaretMark { pub(crate) fn hide(&self) {} }
}
",
            ),
            (
                "src/surface_host.rs",
                r"
use crate::caret_mark::CaretMark;
pub struct SurfaceHost { caret: CaretMark }
impl SurfaceHost {
    pub fn clear(&self) { self.caret.hide(); }
}
",
            ),
            (
                "src/defs.rs",
                "pub struct PipelineDef;\nimpl PipelineDef { pub fn from_yaml() {} }\n",
            ),
            (
                "src/comp.rs",
                r#"
use crate::defs::PipelineDef;
#[cfg(test)]
#[path = "comp_tests.rs"]
mod tests;
"#,
            ),
            (
                "src/comp_tests.rs",
                "use super::*;\n#[test]\nfn t() { PipelineDef::from_yaml(); }\n",
            ),
            (
                "src/worksheet.rs",
                "pub struct Worksheet;\nimpl Worksheet { pub fn write(&self) {} }\n",
            ),
            (
                "src/workbook.rs",
                r"
use crate::worksheet::Worksheet;
pub struct Workbook;
impl Workbook {
    pub fn new() -> Self { Self }
    pub fn worksheet(&self) -> Option<Worksheet> { None }
}
",
            ),
            (
                "tests/it.rs",
                r"
use demo_recall::Workbook;
#[test]
fn check_it() {
    let wb = Workbook::new();
    let ws = wb.worksheet().unwrap();
    ws.write();
}
",
            ),
            (
                "other_undeclared/Cargo.toml",
                "[package]\nname = \"other_undeclared\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "other_undeclared/src/lib.rs",
                "pub struct Secret;\nimpl Secret { pub fn leak(&self) {} }\npub fn make() -> Secret { Secret }\n",
            ),
            (
                "tests/undeclared.rs",
                "fn run() { let s = other_undeclared::make(); s.leak(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let r_hide = find_call(
        &out["src/surface_host.rs"],
        "SurfaceHost.clear",
        "CaretMark.hide",
    );
    assert_eq!(
        r_hide.target_file.as_deref(),
        Some("src/caret_mark.rs"),
        "pub(crate) use imp::CaretMark must resolve CaretMark.hide: {r_hide:?}"
    );

    let r_comp = find_call(&out["src/comp_tests.rs"], "t", "PipelineDef.from_yaml");
    assert_eq!(
        r_comp.target_file.as_deref(),
        Some("src/defs.rs"),
        "out-of-file #[path] test use super::* must resolve PipelineDef: {r_comp:?}"
    );

    let r_ws = find_call(&out["tests/it.rs"], "check_it", "Worksheet.write");
    assert_eq!(
        r_ws.target_file.as_deref(),
        Some("src/worksheet.rs"),
        "integration test return-inferred Worksheet.write must resolve to [lib] worksheet.rs: {r_ws:?}"
    );

    for rel in &out["tests/undeclared.rs"].relationships {
        if rel.relationship_type == RelationshipType::Calls {
            assert_eq!(
                rel.target_file, None,
                "undeclared sibling crate call must stay unresolved: {rel:?}"
            );
        }
    }
}

#[test]
fn neg_round3_h05_external_receiver_types_do_not_guess_workspace_dep() {
    let out = parse_rust_repo(
        &[
            (
                "alpha/Cargo.toml",
                "[package]\nname = \"alpha\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "alpha/src/lib.rs",
                r"
pub struct Client;
impl Client { pub fn get(&self) {} }
pub struct Response;
impl Response { pub fn status(&self) {} }
pub struct TempDir;
impl TempDir { pub fn path(&self) {} }
pub struct InvocationContext;
impl InvocationContext { pub fn session_id(&self) {} }
pub struct Semaphore;
impl Semaphore { pub fn acquire(&self) {} }
",
            ),
            (
                "app/Cargo.toml",
                r#"
[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
alpha = { path = "../alpha" }
reqwest = "0.12"
tempfile = "3"
adk_rust = "0.1"
tokio = "1"
"#,
            ),
            (
                "app/src/lib.rs",
                r"
pub fn h05a_block_use() {
    use reqwest::Client;
    let c: Client = make_ext();
    c.get();
}

pub mod glob_scope {
    use reqwest::*;
    pub fn h05b_external_glob(c: &Client) {
        c.get();
    }
}

pub struct Holder {
    client: reqwest::Client,
    folder: tempfile::TempDir,
    gate: tokio::sync::Semaphore,
}

impl Holder {
    pub fn h05c_self_field(&self) {
        self.client.get();
        self.folder.path();
        self.gate.acquire();
    }
}

pub fn h05c_other_field(h: &Holder) {
    h.client.get();
    h.folder.path();
    h.gate.acquire();
}

pub fn h05d_qualified_param(
    c: &reqwest::Client,
    resp: reqwest::Response,
    ctx: std::sync::Arc<dyn adk_rust::InvocationContext>,
) {
    c.get();
    resp.status();
    ctx.session_id();
}

pub fn h05e_let_annotation() {
    let c: reqwest::Client = make_ext();
    c.get();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let app = &out["app/src/lib.rs"];
    for rel in &app.relationships {
        if rel.relationship_type == RelationshipType::Calls
            && [".get", ".path", ".acquire", ".status", ".session_id"]
                .iter()
                .any(|sfx| rel.target_symbol.ends_with(sfx))
        {
            assert_eq!(
                rel.target_file, None,
                "external receiver call must stay unresolved, not guess workspace dep: {rel:?}"
            );
        }
    }
}

#[test]
fn neg_round3_h16_h13_serde_json_cfg_io_and_h02_local_item_shadow() {
    let out = parse_rust_repo(
        &[
            (
                "alpha/Cargo.toml",
                "[package]\nname = \"alpha\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "alpha/src/lib.rs",
                "pub struct Conn;\nimpl Conn { pub fn exec(&self) {} }\npub fn connect() -> Conn { Conn }\n",
            ),
            (
                "app/Cargo.toml",
                "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nalpha = { path = \"../alpha\" }\npostgres = \"0.19\"\n",
            ),
            (
                "app/src/lib.rs",
                "pub mod a;\npub mod b;\npub mod h16;\npub mod io;\npub mod error;\npub mod value;\npub mod h02;\n",
            ),
            (
                "app/src/h16.rs",
                r"
use postgres::connect;
pub fn run_h16() {
    let c = connect();
    c.exec();
}
",
            ),
            (
                "app/src/a.rs",
                "pub struct W;\npub trait Mk { fn new() -> Self; }\n",
            ),
            (
                "app/src/b.rs",
                r"
use crate::a::Mk;
impl Mk for crate::a::W {
    fn new() -> Self { crate::a::W }
}
pub struct W;
impl W {
    pub fn g() {
        let _ = Self::new();
        let _ = <Self as Mk>::new();
    }
}
",
            ),
            (
                "app/src/io/mod.rs",
                r#"
#[cfg(feature = "std")]
use std::io as imp;
#[cfg(not(feature = "std"))]
#[path = "core.rs"]
mod imp;
pub use self::imp::{Error, Write};
"#,
            ),
            (
                "app/src/io/core.rs",
                r"
pub struct Error;
impl Error { pub fn new() {} }
pub trait Write { fn flush(&mut self); }
",
            ),
            (
                "app/src/error.rs",
                "use crate::io;\npub fn make_err() { io::Error::new(); }\n",
            ),
            (
                "app/src/value.rs",
                "use crate::io::Write;\npub fn flush_it<W: Write>(w: &mut W) { Write::flush(w); }\n",
            ),
            (
                "app/src/h02.rs",
                r"
use crate::h02_other::{S, helper};
pub fn run_h02() {
    struct S;
    impl S {
        fn new() -> Self { Self }
    }
    let _ = S::new();
    fn helper() {}
    helper();
}
",
            ),
            (
                "app/src/h02_other.rs",
                "pub struct S;\nimpl S { pub fn new() -> Self { Self } }\npub fn helper() {}\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let h16_calls: Vec<_> = out["app/src/h16.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "run_h16"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.rsplit('.').next() == Some("exec")
        })
        .collect();
    assert_eq!(h16_calls.len(), 1, "{h16_calls:?}");
    assert_eq!(
        h16_calls[0].target_file, None,
        "h16 use postgres::connect must block alpha::Conn.exec: {:?}",
        h16_calls[0]
    );
    assert_ne!(
        h16_calls[0].target_symbol, "Conn.exec",
        "{:?}",
        h16_calls[0]
    );

    let b_res = &out["app/src/b.rs"];
    let h13_self = b_res
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "W.g"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.new"
                && r.annotations.get("trait_name").is_none()
        })
        .expect("Self::new call in W.g");
    assert_eq!(
        h13_self.target_file, None,
        "h13 Self::new in b::W must not resolve to impl Mk for crate::a::W: {h13_self:?}"
    );
    let h13_ufcs = b_res
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "W.g"
                && r.relationship_type == RelationshipType::Calls
                && r.annotations.get("trait_name").and_then(Value::as_str) == Some("Mk")
        })
        .expect("<Self as Mk>::new call in W.g");
    assert_ne!(
        h13_ufcs.target_file.as_deref(),
        Some("app/src/b.rs"),
        "h13 <Self as Mk>::new on b::W must not link impl Mk for crate::a::W: {h13_ufcs:?}"
    );

    let err_call = out["app/src/error.rs"]
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "make_err"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("new")
        })
        .expect("io::Error::new call");
    assert_eq!(
        err_call.target_file, None,
        "serde_json cfg-alternative io::Error::new must stay unresolved, not io/core.rs: {err_call:?}"
    );

    let write_call = out["app/src/value.rs"]
        .relationships
        .iter()
        .find(|r| {
            r.source_symbol == "flush_it"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("flush")
        })
        .expect("Write::flush call");
    assert_eq!(
        write_call.target_file, None,
        "serde_json cfg-alternative Write::flush must stay unresolved, not io/core.rs: {write_call:?}"
    );

    let h02_calls: Vec<_> = out["app/src/h02.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "run_h02"
                && r.relationship_type == RelationshipType::Calls
                && (r.target_symbol.rsplit('.').next() == Some("new")
                    || r.target_symbol.rsplit('.').next() == Some("helper"))
        })
        .collect();
    assert_eq!(h02_calls.len(), 2, "{h02_calls:?}");
    for rel in h02_calls {
        assert_ne!(
            rel.target_file.as_deref(),
            Some("app/src/h02_other.rs"),
            "h02 fn-local item must shadow module use import: {rel:?}"
        );
    }
}

#[test]
fn recall_round3_g01_g02_g03_g04_g05_h09_h11() {
    let out = parse_rust_repo(
        &[
            (
                "zavora-slide-opc/Cargo.toml",
                "[package]\nname = \"zavora-slide-opc\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "zavora-slide-opc/src/lib.rs",
                "pub struct OpcPackage;\nimpl OpcPackage { pub fn open() -> Self { Self } }\n",
            ),
            (
                "test_dep/Cargo.toml",
                "[package]\nname = \"test_dep\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("test_dep/src/lib.rs", "pub fn boot() {}\n"),
            (
                "dcore/Cargo.toml",
                "[package]\nname = \"dcore\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "dcore/src/lib.rs",
                "pub struct AdapterError;\nimpl AdapterError { pub fn code() -> i32 { 0 } }\n",
            ),
            (
                "rt/Cargo.toml",
                "[package]\nname = \"rt\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("rt/src/lib.rs", "pub mod graph;\n"),
            ("rt/src/graph/mod.rs", "pub mod yaml;\n"),
            (
                "rt/src/graph/yaml.rs",
                "pub struct Pnd;\nimpl Pnd { pub fn parse() {} }\n",
            ),
            (
                "app/Cargo.toml",
                r#"
[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
dcore = { path = "../dcore" }
rt = { path = "../rt" }

[dependencies.opc]
path = "../zavora-slide-opc"
package = "zavora-slide-opc"

[dev-dependencies.test_dep]
path = "../test_dep"
"#,
            ),
            (
                "app/src/lib.rs",
                r"
pub mod util;
pub mod cmd;
pub mod host;
pub mod facade;
pub mod chain_defs;
pub mod caller;
",
            ),
            (
                "app/src/main.rs",
                "mod util;\nfn main() { util::ping(); }\n",
            ),
            ("app/src/util.rs", "pub fn ping() {}\n"),
            (
                "app/src/cmd.rs",
                r"
pub trait CmdTrait { fn command(&self); }
pub struct V;
impl V {
    pub fn command(&self) {}
}
impl CmdTrait for V {
    fn command(&self) {}
}
pub struct G<T>(pub T);
impl G<i32> { pub fn new() -> Self { G(0) } }
impl G<u32> {
    pub fn new() -> Self { G(0) }
    pub fn make() -> Self { Self::new() }
}
",
            ),
            (
                "app/src/host.rs",
                r#"
use dcore::AdapterError;
#[cfg(test)]
#[path = "host_tests.rs"]
mod tests;
"#,
            ),
            (
                "app/src/host_tests.rs",
                "use super::AdapterError;\n#[test]\nfn test_err() { let _ = AdapterError::code(); }\n",
            ),
            (
                "app/src/facade.rs",
                r"
pub(crate) use rt::graph::yaml;
pub use yaml::Pnd;
mod sub {
    use super::Pnd;
    pub fn run_g05() { Pnd::parse(); }
}
",
            ),
            (
                "app/src/chain_defs.rs",
                r"
pub struct ChainRung { pub x: i32 }
pub enum PgNumeric { Number { v: i32 } }
",
            ),
            (
                "app/src/caller.rs",
                r"
use crate::cmd::V;
use crate::chain_defs::{ChainRung, PgNumeric};
pub fn call_g01() { let _ = opc::OpcPackage::open(); }
pub fn call_g02(v: &V) { v.command(); }
mod inner_l7 {
    use super::{ChainRung, PgNumeric};
    pub fn build_l7() {
        let _ = ChainRung { x: 1 };
        let _ = PgNumeric::Number { v: 1 };
    }
}
",
            ),
            ("app/tests/common/mod.rs", "pub fn setup() {}\n"),
            (
                "app/tests/a.rs",
                "mod common;\n#[test]\nfn ta() { common::setup(); test_dep::boot(); }\n",
            ),
            (
                "app/tests/b.rs",
                "mod common;\n#[test]\nfn tb() { common::setup(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let g01 = find_call(&out["app/src/caller.rs"], "call_g01", "OpcPackage.open");
    assert_eq!(
        g01.target_file.as_deref(),
        Some("zavora-slide-opc/src/lib.rs"),
        "g01 [dependencies.opc] must resolve to zavora-slide-opc: {g01:?}"
    );
    let dev_boot = find_call(&out["app/tests/a.rs"], "ta", "boot");
    assert_eq!(
        dev_boot.target_file.as_deref(),
        Some("test_dep/src/lib.rs"),
        "g01 [dev-dependencies.test_dep] must resolve to test_dep: {dev_boot:?}"
    );

    let g02 = find_call(&out["app/src/caller.rs"], "call_g02", "V.command");
    assert_eq!(
        g02.target_file.as_deref(),
        Some("app/src/cmd.rs"),
        "g02 same-file inherent+trait impls must resolve uniquely to cmd.rs: {g02:?}"
    );
    let h11 = find_call(&out["app/src/cmd.rs"], "G.make", "G.new");
    assert_eq!(
        h11.target_file.as_deref(),
        Some("app/src/cmd.rs"),
        "h11 same-file multiple impls Self::new must resolve uniquely to cmd.rs: {h11:?}"
    );

    let g03_a = find_call(&out["app/tests/a.rs"], "ta", "setup");
    assert_eq!(
        g03_a.target_file.as_deref(),
        Some("app/tests/common/mod.rs"),
        "g03 first test crate mod common: {g03_a:?}"
    );
    let g03_b = find_call(&out["app/tests/b.rs"], "tb", "setup");
    assert_eq!(
        g03_b.target_file.as_deref(),
        Some("app/tests/common/mod.rs"),
        "g03 second test crate mod common must also resolve to tests/common/mod.rs: {g03_b:?}"
    );
    let h09 = find_call(&out["app/src/main.rs"], "main", "ping");
    assert_eq!(
        h09.target_file.as_deref(),
        Some("app/src/util.rs"),
        "h09 main.rs mod util shared with lib.rs must resolve to src/util.rs: {h09:?}"
    );

    let g04 = find_call(
        &out["app/src/host_tests.rs"],
        "test_err",
        "AdapterError.code",
    );
    assert_eq!(
        g04.target_file.as_deref(),
        Some("dcore/src/lib.rs"),
        "g04 use super::AdapterError through parent private use: {g04:?}"
    );
    let g05 = find_call(&out["app/src/facade.rs"], "run_g05", "Pnd.parse");
    assert_eq!(
        g05.target_file.as_deref(),
        Some("rt/src/graph/yaml.rs"),
        "g05 pub(crate) use alias + pub use + use super::Pnd: {g05:?}"
    );

    let l7_struct = find_rel(
        &out["app/src/caller.rs"],
        "build_l7",
        "ChainRung",
        RelationshipType::Creates,
    );
    assert_eq!(
        l7_struct.target_file.as_deref(),
        Some("app/src/chain_defs.rs"),
        "L7 use super::ChainRung struct literal: {l7_struct:?}"
    );
    let l7_variant = find_rel(
        &out["app/src/caller.rs"],
        "build_l7",
        "PgNumeric.Number",
        RelationshipType::Creates,
    );
    assert_eq!(
        l7_variant.target_file.as_deref(),
        Some("app/src/chain_defs.rs"),
        "L7 use super::PgNumeric enum struct variant literal: {l7_variant:?}"
    );
}

fn measure_many_files_local_globs(n_mods: usize) -> (u128, usize) {
    use std::fmt::Write as _;

    let mut files: Vec<(String, String)> = Vec::with_capacity(n_mods + 3);
    files.push((
        "Cargo.toml".to_owned(),
        "[package]\nname = \"glob_scale\"\nversion = \"0.1.0\"\nedition = \"2021\"\n".to_owned(),
    ));
    let mut lib_src = String::from("pub mod defs;\n");
    let mut defs_src = String::new();
    for i in 0..n_mods {
        let _ = writeln!(lib_src, "pub mod m_{i};");
        let _ = writeln!(defs_src, "pub fn def_fn_{i}() {{}}");
        files.push((
            format!("src/m_{i}.rs"),
            format!("use crate::defs::*;\npub fn call_{i}() {{ def_fn_{i}(); }}\n"),
        ));
    }
    files.push(("src/lib.rs".to_owned(), lib_src));
    files.push(("src/defs.rs".to_owned(), defs_src));

    let refs: Vec<(&str, &str)> = files
        .iter()
        .map(|(p, s)| (p.as_str(), s.as_str()))
        .collect();
    let t0 = Instant::now();
    let out = parse_rust_repo(&refs, ParseOptions::ekg_v2());
    let elapsed_us = t0.elapsed().as_micros();
    let steps = elitea_code_parsers::rust_lang::last_link_work_steps();
    let sample = find_call(
        &out[&format!("src/m_{}.rs", n_mods - 1)],
        &format!("call_{}", n_mods - 1),
        &format!("def_fn_{}", n_mods - 1),
    );
    assert_eq!(sample.target_file.as_deref(), Some("src/defs.rs"));
    (elapsed_us, steps)
}

#[test]
fn rust_many_files_and_local_globs_scale_linearly() {
    let _ = measure_many_files_local_globs(20);
    let (t_small, s_small) = measure_many_files_local_globs(200);
    let (t_large, s_large) = measure_many_files_local_globs(800);
    let step_ratio_x100 = (s_large.saturating_mul(100)) / s_small.max(1);
    let time_ratio_x100 = (t_large.saturating_mul(100)) / t_small.max(1);

    eprintln!(
        "rust_many_files_and_local_globs scaling: 200=({t_small}us,{s_small} steps) 800=({t_large}us,{s_large} steps) step_ratio={step_ratio_x100}x100 time_ratio={time_ratio_x100}x100"
    );

    assert!(
        step_ratio_x100 <= 550,
        "many-files local-glob resolution step count superlinear: 200={s_small}, 800={s_large}, ratio_x100={step_ratio_x100} > 550"
    );
    assert!(
        t_large <= 30_000_000,
        "800-file local-glob parse exceeded loose sanity budget: {t_large}us"
    );
}

#[test]
fn recall_round3_generic_receivers_trait_returns_and_unit_structs() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ndocx = { path = \"docx\" }\n",
            ),
            (
                "docx/Cargo.toml",
                "[package]\nname = \"docx\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "docx/src/lib.rs",
                concat!(
                    "pub struct InProcessExtractor;\n",
                    "impl InProcessExtractor {\n",
                    "    pub fn extract(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod driver;\n",
                    "pub mod budget;\n",
                    "pub mod caller;\n",
                ),
            ),
            (
                "src/driver.rs",
                concat!(
                    "pub trait Engine {}\n",
                    "pub struct Fake;\n",
                    "impl Engine for Fake {}\n",
                    "pub struct Snapshot;\n",
                    "impl Snapshot {\n",
                    "    pub fn render_tree(&self) {}\n",
                    "}\n",
                    "pub struct WebDriver<E: Engine> {\n",
                    "    engine: E,\n",
                    "}\n",
                    "impl<E: Engine> WebDriver<E> {\n",
                    "    pub fn new(engine: E) -> Self { Self { engine } }\n",
                    "    fn element(&self) {}\n",
                    "    pub fn snapshot(&self) -> Snapshot { self.element(); Snapshot }\n",
                    "}\n",
                    "pub fn make_driver() -> WebDriver<Fake> { WebDriver::new(Fake) }\n",
                ),
            ),
            (
                "src/budget.rs",
                concat!(
                    "pub struct Usage;\n",
                    "impl Usage {\n",
                    "    pub fn fits(&self) -> bool { true }\n",
                    "}\n",
                    "pub trait Budget {\n",
                    "    fn measure(&self) -> Result<Usage, ()>;\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use docx::InProcessExtractor;\n",
                    "use crate::budget::Budget;\n",
                    "use crate::driver::make_driver;\n",
                    "pub fn run(b: &dyn Budget, unknown_var: i32) {\n",
                    "    let drv = make_driver();\n",
                    "    let snap = drv.snapshot();\n",
                    "    snap.render_tree();\n",
                    "    let usage = b.measure().unwrap();\n",
                    "    usage.fits();\n",
                    "    InProcessExtractor.extract();\n",
                    "    unknown_var.extract();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let elem_call = find_call(
        &out["src/driver.rs"],
        "WebDriver.snapshot",
        "WebDriver.element",
    );
    assert_eq!(elem_call.target_file.as_deref(), Some("src/driver.rs"));
    assert_eq!(elem_call.target_symbol, "WebDriver.element");

    let snap_call = find_call(&out["src/caller.rs"], "run", "WebDriver.snapshot");
    assert_eq!(snap_call.target_file.as_deref(), Some("src/driver.rs"));
    assert_eq!(snap_call.target_symbol, "WebDriver.snapshot");

    let tree_call = find_call(&out["src/caller.rs"], "run", "Snapshot.render_tree");
    assert_eq!(tree_call.target_file.as_deref(), Some("src/driver.rs"));
    assert_eq!(tree_call.target_symbol, "Snapshot.render_tree");

    let fits_call = find_call(&out["src/caller.rs"], "run", "Usage.fits");
    assert_eq!(fits_call.target_file.as_deref(), Some("src/budget.rs"));
    assert_eq!(fits_call.target_symbol, "Usage.fits");

    let ext_calls: Vec<_> = out["src/caller.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "run"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.rsplit('.').next() == Some("extract")
        })
        .collect();
    assert_eq!(ext_calls.len(), 2, "{ext_calls:?}");
    let resolved_ext = ext_calls
        .iter()
        .find(|r| r.target_symbol == "InProcessExtractor.extract")
        .expect("unit struct extract call");
    assert_eq!(resolved_ext.target_file.as_deref(), Some("docx/src/lib.rs"));
    let unknown_ext = ext_calls
        .iter()
        .find(|r| r.target_symbol != "InProcessExtractor.extract")
        .expect("unknown_var call");
    assert_eq!(unknown_ext.target_file, None);
}

#[test]
fn neg_round4_p1_s1_block_and_pattern_scoping() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"p1s1\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod b;\npub mod o;\npub mod caller;\n"),
            (
                "src/b.rs",
                concat!(
                    "pub struct U;\n",
                    "impl U {\n",
                    "    pub fn m(&self) {}\n",
                    "    pub fn u_only(&self) -> Other { Other }\n",
                    "}\n",
                    "pub struct A;\n",
                    "impl A {\n",
                    "    pub fn m(&self) {}\n",
                    "    pub fn a_method(&self) -> i32 { 1 }\n",
                    "}\n",
                    "pub fn make_a() -> A { A }\n",
                    "pub fn make_b() -> crate::o::B { crate::o::B }\n",
                    "pub fn wrap_to_b(_v: i32) -> crate::o::B { crate::o::B }\n",
                ),
            ),
            (
                "src/o.rs",
                concat!(
                    "pub struct Other;\n",
                    "impl Other { pub fn m(&self) {} }\n",
                    "pub struct B;\n",
                    "impl B { pub fn m(&self) {} }\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::b::{A, U, make_a, make_b, wrap_to_b};\n",
                    "use crate::o::{B, Other};\n",
                    "pub fn v07_f5() {\n",
                    "    let s = U;\n",
                    "    { let s = Other; s.m(); }\n",
                    "    s.m();\n",
                    "}\n",
                    "pub fn v11_f1(cond: bool) {\n",
                    "    let s = U;\n",
                    "    if cond { let s = Other; s.m(); }\n",
                    "    s.m();\n",
                    "}\n",
                    "pub fn v11_f5_to_f7(cond: bool, o_u: Option<Other>) {\n",
                    "    let s: A = A;\n",
                    "    { let s: B = make_b(); s.m(); }\n",
                    "    s.m();\n",
                    "    let r = make_a();\n",
                    "    if cond { let r = make_b(); r.m(); }\n",
                    "    loop { let r = make_b(); r.m(); break; }\n",
                    "    r.m();\n",
                    "    let (s, _) = unknown_pair();\n",
                    "    s.m();\n",
                    "    let chain = A;\n",
                    "    let chain = wrap_to_b(chain.a_method());\n",
                    "    chain.m();\n",
                    "    let _ = o_u;\n",
                    "}\n",
                    "pub fn v11_f8(o_typed: Option<Other>, o_unknown: Mystery) {\n",
                    "    let s = U;\n",
                    "    if let Some(s) = o_typed { s.m(); }\n",
                    "    if let Some(s) = o_unknown { s.m(); }\n",
                    "    s.m();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    let calls_in = |fn_name: &str, m: &str| -> Vec<&Relationship> {
        caller
            .relationships
            .iter()
            .filter(|r| {
                r.source_symbol == fn_name
                    && r.relationship_type == RelationshipType::Calls
                    && r.target_symbol.rsplit('.').next() == Some(m)
            })
            .collect()
    };

    let f5 = calls_in("v07_f5", "m");
    assert_eq!(f5.len(), 2, "{f5:?}");
    assert_eq!(f5[0].target_file.as_deref(), Some("src/o.rs"));
    assert_eq!(f5[0].target_symbol, "Other.m");
    assert_eq!(f5[1].target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(f5[1].target_symbol, "U.m");

    let f1 = calls_in("v11_f1", "m");
    assert_eq!(f1.len(), 2, "{f1:?}");
    assert_eq!(f1[0].target_file.as_deref(), Some("src/o.rs"));
    assert_eq!(f1[0].target_symbol, "Other.m");
    assert_eq!(f1[1].target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(f1[1].target_symbol, "U.m");

    let f567 = calls_in("v11_f5_to_f7", "m");
    assert_eq!(f567.len(), 7, "{f567:?}");
    assert_eq!(f567[0].target_file.as_deref(), Some("src/o.rs")); // inner { B }
    assert_eq!(f567[1].target_file.as_deref(), Some("src/b.rs")); // outer A
    assert_eq!(f567[2].target_file.as_deref(), Some("src/o.rs")); // if { B }
    assert_eq!(f567[3].target_file.as_deref(), Some("src/o.rs")); // loop { B }
    assert_eq!(f567[4].target_file.as_deref(), Some("src/b.rs")); // outer r = A
    assert_eq!(f567[5].target_file, None); // cleared by let (s, _) = unknown_pair()
    assert_eq!(f567[6].target_file.as_deref(), Some("src/o.rs")); // wrap_to_b -> B
    let rhs_a = find_call(caller, "v11_f5_to_f7", "A.a_method");
    assert_eq!(rhs_a.target_file.as_deref(), Some("src/b.rs"));

    let f8 = calls_in("v11_f8", "m");
    assert_eq!(f8.len(), 3, "{f8:?}");
    assert_eq!(f8[0].target_file.as_deref(), Some("src/o.rs"));
    assert_eq!(f8[0].target_symbol, "Other.m");
    assert_eq!(f8[1].target_file, None);
    assert_ne!(
        f8[1]
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("U"),
        "if let Some(s) on unknown must never keep outer U: {:?}",
        f8[1]
    );
    assert_eq!(f8[2].target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(f8[2].target_symbol, "U.m");
}

#[test]
fn neg_round4_p1_s2_build_rs_and_declared_mod_precedence() {
    let out = parse_rust_repo(
        &[
            (
                "app/Cargo.toml",
                "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "app/build.rs",
                concat!(
                    "pub fn version() {}\n",
                    "pub struct Info;\n",
                    "impl Info { pub fn new() -> Self { Info } }\n",
                    "fn main() { version(); let _ = Info::new(); }\n",
                ),
            ),
            (
                "app/src/lib.rs",
                concat!(
                    "pub mod build;\n",
                    "pub fn run() {\n",
                    "    build::version();\n",
                    "    crate::build::version();\n",
                    "    let _ = build::Info::new();\n",
                    "}\n",
                ),
            ),
            (
                "app/src/build.rs",
                concat!(
                    "pub fn version() {}\n",
                    "pub struct Info;\n",
                    "impl Info { pub fn new() -> Self { Info } }\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib_calls: Vec<_> = out["app/src/lib.rs"]
        .relationships
        .iter()
        .filter(|r| r.source_symbol == "run" && r.relationship_type == RelationshipType::Calls)
        .collect();
    assert_eq!(lib_calls.len(), 3, "{lib_calls:?}");
    for call in &lib_calls {
        assert_eq!(
            call.target_file.as_deref(),
            Some("app/src/build.rs"),
            "declared src/build.rs must beat app/build.rs: {call:?}"
        );
    }
    let build_calls: Vec<_> = out["app/build.rs"]
        .relationships
        .iter()
        .filter(|r| r.source_symbol == "main" && r.relationship_type == RelationshipType::Calls)
        .collect();
    assert_eq!(build_calls.len(), 2, "{build_calls:?}");
    for call in &build_calls {
        assert_eq!(
            call.target_file.as_deref(),
            Some("app/build.rs"),
            "build.rs calls must stay in its own build-script unit: {call:?}"
        );
    }
}

#[test]
fn neg_round4_p2_s1_s3_workspaces_wrappers_ctor_and_toml() {
    let out = parse_rust_repo(
        &[
            // v01: two workspaces defining `common` + unrelated external `common` in ws3
            (
                "ws1/Cargo.toml",
                "[workspace]\nmembers = [\"app\", \"common\"]\n",
            ),
            (
                "ws1/app/Cargo.toml",
                "[package]\nname = \"app1\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncommon = { path = \"../common\" }\n",
            ),
            (
                "ws1/app/src/lib.rs",
                "pub fn run() { let x = common::X::new(); x.go(); }\n",
            ),
            (
                "ws1/common/Cargo.toml",
                "[package]\nname = \"common\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "ws1/common/src/lib.rs",
                "pub struct X;\nimpl X { pub fn new() -> Self { X } pub fn go(&self) {} }\n",
            ),
            ("ws2/Cargo.toml", "[workspace]\nmembers = [\"common\"]\n"),
            (
                "ws2/common/Cargo.toml",
                "[package]\nname = \"common\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "ws2/common/src/lib.rs",
                "pub struct X;\nimpl X { pub fn new() -> Self { X } pub fn go(&self) {} }\n",
            ),
            ("ws3/Cargo.toml", "[workspace]\nmembers = [\"caller\"]\n"),
            (
                "ws3/caller/Cargo.toml",
                "[package]\nname = \"caller3\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncommon = \"1.0\"\n",
            ),
            (
                "ws3/caller/src/lib.rs",
                "pub fn run() { let x = common::X::new(); x.go(); }\n",
            ),
            // v06 g7 + v09 f1 + v10
            (
                "solo/Cargo.toml",
                concat!(
                    "[package]\nname = \"solo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n",
                    "[dependencies]\n",
                    "beta = { git = \"https://example.invalid/repo.git#main\", package = 'alpha' }\n",
                    "gamma = { path = \"../delta\", features = [\"feat#main\"], package = 'delta' }\n",
                ),
            ),
            (
                "alpha/Cargo.toml",
                "[package]\nname = 'alpha'\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "alpha/src/lib.rs",
                "pub struct Item;\nimpl Item { pub fn run() {} }\n",
            ),
            (
                "delta/Cargo.toml",
                "[package]\nname = 'delta'\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "delta/src/lib.rs",
                "pub struct DeltaItem;\nimpl DeltaItem { pub fn run() {} }\n",
            ),
            (
                "solo/src/lib.rs",
                "pub mod a;\npub mod store;\npub mod check;\n",
            ),
            (
                "solo/src/a.rs",
                concat!(
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn take(&self) {}\n",
                    "    pub fn clone(&self) {}\n",
                    "    pub fn lock(&self) {}\n",
                    "    pub fn as_ref(&self) {}\n",
                    "    pub fn borrow(&self) {}\n",
                    "    pub fn work(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "solo/src/store.rs",
                concat!(
                    "pub struct Stream;\n",
                    "pub struct Store;\n",
                    "impl Store {\n",
                    "    pub fn open_stream(&self) -> (Stream, u8) { (Stream, 0) }\n",
                    "    pub fn close(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "solo/src/check.rs",
                concat!(
                    "use std::cell::RefCell;\n",
                    "use std::rc::Rc;\n",
                    "use std::sync::{Arc, Mutex};\n",
                    "use crate::a::S;\n",
                    "use crate::store::Store;\n",
                    "pub struct Holder {\n",
                    "    opt: Option<S>,\n",
                    "    arc: Arc<S>,\n",
                    "    mu: Mutex<S>,\n",
                    "    bx: Box<S>,\n",
                    "    rc: Rc<S>,\n",
                    "    cell: RefCell<S>,\n",
                    "}\n",
                    "impl Holder {\n",
                    "    pub fn wrappers(&mut self) {\n",
                    "        self.opt.take();\n",
                    "        self.arc.clone();\n",
                    "        self.mu.lock();\n",
                    "        self.bx.as_ref();\n",
                    "        self.rc.clone();\n",
                    "        self.cell.borrow();\n",
                    "        self.opt.as_ref().unwrap().work();\n",
                    "        self.mu.lock().unwrap().work();\n",
                    "        self.cell.borrow().work();\n",
                    "        self.arc.work();\n",
                    "    }\n",
                    "}\n",
                    "pub fn check_ctor(s: &Store) {\n",
                    "    let x = Store::open_stream(s);\n",
                    "    x.close();\n",
                    "}\n",
                    "pub fn check_toml() { beta::Item::run(); gamma::DeltaItem::run(); }\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    // v01 assertions
    let ws1_new = find_call(&out["ws1/app/src/lib.rs"], "run", "X.new");
    assert_eq!(
        ws1_new.target_file.as_deref(),
        Some("ws1/common/src/lib.rs")
    );
    let ws1_go = find_call(&out["ws1/app/src/lib.rs"], "run", "X.go");
    assert_eq!(ws1_go.target_file.as_deref(), Some("ws1/common/src/lib.rs"));

    for rel in out["ws3/caller/src/lib.rs"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
    {
        assert_eq!(
            rel.target_file, None,
            "ws3 external common must not guess ws1/ws2 common: {rel:?}"
        );
    }

    // v06 g7 assertions
    let wrap_calls: Vec<_> = out["solo/src/check.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "Holder.wrappers" && r.relationship_type == RelationshipType::Calls
        })
        .collect();
    for bad in ["take", "clone", "lock", "as_ref", "borrow"] {
        let hit = wrap_calls
            .iter()
            .find(|r| r.target_symbol.rsplit('.').next() == Some(bad))
            .unwrap_or_else(|| panic!("missing wrapper call {bad}: {wrap_calls:?}"));
        assert_eq!(
            hit.target_file, None,
            "wrapper call {bad} must stay unresolved: {hit:?}"
        );
        assert_ne!(
            hit.target_symbol,
            format!("S.{bad}"),
            "wrapper call {bad} must not become S.{bad}: {hit:?}"
        );
        assert_ne!(
            hit.annotations.get("receiver_type").and_then(Value::as_str),
            Some("S"),
            "wrapper call {bad} must not carry receiver_type S: {hit:?}"
        );
    }
    let work_calls: Vec<_> = wrap_calls
        .iter()
        .filter(|r| r.target_symbol.rsplit('.').next() == Some("work"))
        .collect();
    assert_eq!(work_calls.len(), 4, "{work_calls:?}");
    for w in work_calls {
        assert_eq!(w.target_file.as_deref(), Some("solo/src/a.rs"), "{w:?}");
        assert_eq!(w.target_symbol, "S.work", "{w:?}");
    }

    // v09 f1 assertions
    let ctor_calls: Vec<_> = out["solo/src/check.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "check_ctor"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.rsplit('.').next() == Some("close")
        })
        .collect();
    assert_eq!(ctor_calls.len(), 1, "{ctor_calls:?}");
    assert_eq!(ctor_calls[0].target_file, None, "{:?}", ctor_calls[0]);
    assert_ne!(
        ctor_calls[0].target_symbol, "Store.close",
        "{:?}",
        ctor_calls[0]
    );
    assert_ne!(
        ctor_calls[0]
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("Store"),
        "{:?}",
        ctor_calls[0]
    );

    // TOML string `#` and single-quote assertions plus unpatched git isolation
    let git_call = find_call(&out["solo/src/check.rs"], "check_toml", "<unresolved>.run");
    assert_eq!(git_call.target_file, None, "{git_call:?}");
    let toml_call = find_call(&out["solo/src/check.rs"], "check_toml", "DeltaItem.run");
    assert_eq!(toml_call.target_file.as_deref(), Some("delta/src/lib.rs"));
}

#[test]
fn neg_round5_err_bindings_nested_fn_macro_await_and_registry_dep() {
    let big_toml = format!(
        "[package]\nname = \"big\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n{}\n",
        "pad_dep = \"0.1.0\"\n".repeat(17_000)
    );
    assert!(big_toml.len() > 262_144);

    let big_toml_ref: &str = Box::leak(big_toml.into_boxed_str());
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[workspace]\nmembers = [\"app\", \"common\", \"big\"]\n",
            ),
            (
                "common/Cargo.toml",
                "[package]\nname = \"common\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "common/src/lib.rs",
                "pub struct X;\nimpl X { pub fn new() -> Self { X } }\n",
            ),
            (
                "app/Cargo.toml",
                "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncommon = \"0.3\"\n",
            ),
            ("big/Cargo.toml", big_toml_ref),
            (
                "big/src/lib.rs",
                "pub fn run_big() { let _ = common::X::new(); }\n",
            ),
            (
                "app/src/admission.rs",
                concat!(
                    "pub struct Permit;\n",
                    "pub struct InvocationAdmissionError;\n",
                    "impl InvocationAdmissionError {\n",
                    "    pub fn code(&self) -> u32 { 1 }\n",
                    "    pub fn retryable(&self) -> bool { false }\n",
                    "}\n",
                    "pub struct Admission;\n",
                    "impl Admission {\n",
                    "    pub async fn reserve(&self) -> Result<Permit, InvocationAdmissionError> { Ok(Permit) }\n",
                    "}\n",
                ),
            ),
            (
                "app/src/lib.rs",
                concat!(
                    "pub mod admission;\n",
                    "use admission::{Admission, InvocationAdmissionError};\n",
                    "\n",
                    "pub struct IoErr;\n",
                    "impl IoErr { pub fn code(&self) -> u32 { 2 } }\n",
                    "pub struct AppErr;\n",
                    "impl AppErr { pub fn code(&self) -> u32 { 3 } }\n",
                    "pub struct Other;\n",
                    "impl Other { pub fn m(&self) {} }\n",
                    "pub struct U;\n",
                    "impl U { pub fn m(&self) {} }\n",
                    "pub struct Fut;\n",
                    "impl Fut { pub fn m(&self) {} }\n",
                    "\n",
                    "pub fn io() -> Result<Other, IoErr> { Err(IoErr) }\n",
                    "pub fn unit_io() -> Result<(), IoErr> { Err(IoErr) }\n",
                    "pub fn mku() -> U { U }\n",
                    "pub fn start() -> Fut { Fut }\n",
                    "pub async fn astart() -> Other { Other }\n",
                    "\n",
                    "pub fn check_c6() -> Result<(), AppErr> {\n",
                    "    let e1 = io().unwrap_err();\n",
                    "    let _ = e1.code();\n",
                    "    let e2 = ext_unknown().unwrap_err();\n",
                    "    let _ = e2.code();\n",
                    "    let e3 = unit_io().unwrap_err();\n",
                    "    let _ = e3.code();\n",
                    "    Ok(())\n",
                    "}\n",
                    "\n",
                    "pub fn check_c7() -> Result<(), AppErr> {\n",
                    "    match io() {\n",
                    "        Ok(v) => v.m(),\n",
                    "        Err(e) => { let _ = e.code(); }\n",
                    "    }\n",
                    "    if let Err(e) = ext_unknown() {\n",
                    "        let _ = e.code();\n",
                    "    }\n",
                    "    let Err(e_let) = ext_unknown() else { return Ok(()); };\n",
                    "    let _ = e_let.code();\n",
                    "    Ok(())\n",
                    "}\n",
                    "\n",
                    "pub struct AgentDeliveryProcessError;\n",
                    "impl AgentDeliveryProcessError {\n",
                    "    pub fn code(&self) -> u32 { 9 }\n",
                    "    pub fn retryable(&self) -> bool { false }\n",
                    "}\n",
                    "pub struct Processor { pub admission: Admission }\n",
                    "impl Processor {\n",
                    "    pub async fn process(&self) -> Result<(), AgentDeliveryProcessError> {\n",
                    "        match self.admission.reserve().await {\n",
                    "            Ok(_p) => {}\n",
                    "            Err(e) => { let _ = (e.code(), e.retryable()); }\n",
                    "        }\n",
                    "        if let Err(e) = tonic_ext_call().await {\n",
                    "            let _ = e.code();\n",
                    "        }\n",
                    "        Ok(())\n",
                    "    }\n",
                    "}\n",
                    "\n",
                    "pub fn check_c8() -> Result<(), AppErr> {\n",
                    "    let _ = io().map_err(|e| e.code());\n",
                    "    let _ = ext_unknown().map_err(|e| e.code());\n",
                    "    let _ = unit_io().or_else(|e| { let _ = e.code(); Ok::<(), IoErr>(()) });\n",
                    "    let _ = ext_unknown().inspect_err(|e| { let _ = e.code(); });\n",
                    "    Ok(())\n",
                    "}\n",
                    "\n",
                    "pub async fn check_c9() {\n",
                    "    start().await.m();\n",
                    "    astart().await.m();\n",
                    "}\n",
                    "\n",
                    "pub fn check_nested_fn_shadow() {\n",
                    "    let s = mku();\n",
                    "    fn inner(s: Other) {\n",
                    "        s.m();\n",
                    "    }\n",
                    "    inner(Other);\n",
                    "    s.m();\n",
                    "}\n",
                    "\n",
                    "pub fn check_macro_bind_invalidation() {\n",
                    "    let s = mku();\n",
                    "    bind!(s);\n",
                    "    s.m();\n",
                    "}\n",
                    "\n",
                    "pub fn check_registry_dep() {\n",
                    "    let _ = common::X::new();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib = &out["app/src/lib.rs"];
    let calls_in =
        |fn_name: &str, method: &str| -> Vec<&elitea_code_parsers::model::Relationship> {
            lib.relationships
                .iter()
                .filter(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_symbol == fn_name
                        && r.target_symbol.rsplit('.').next() == Some(method)
                })
                .collect()
        };

    // c6: IoErr for io() and unit_io(), unresolved for ext_unknown() (never AppErr)
    let c6_codes = calls_in("check_c6", "code");
    assert_eq!(c6_codes.len(), 3, "{c6_codes:?}");
    assert_eq!(c6_codes[0].target_symbol, "IoErr.code");
    assert_eq!(c6_codes[1].target_file, None);
    assert_ne!(c6_codes[1].target_symbol, "AppErr.code");
    assert_eq!(c6_codes[2].target_symbol, "IoErr.code");

    // c7: match io() -> IoErr.code; if-let/let-else ext_unknown -> unresolved (never AppErr)
    let c7_codes = calls_in("check_c7", "code");
    assert_eq!(c7_codes.len(), 3, "{c7_codes:?}");
    assert_eq!(c7_codes[0].target_symbol, "IoErr.code");
    assert_ne!(c7_codes[1].target_symbol, "AppErr.code");
    assert_eq!(c7_codes[1].target_file, None);
    assert_ne!(c7_codes[2].target_symbol, "AppErr.code");
    assert_eq!(c7_codes[2].target_file, None);

    // AgentDeliveryProcessor async admission reserve -> InvocationAdmissionError, tonic_ext_call -> unresolved
    let proc_codes = calls_in("Processor.process", "code");
    assert_eq!(proc_codes.len(), 2, "{proc_codes:?}");
    assert_eq!(proc_codes[0].target_symbol, "InvocationAdmissionError.code");
    assert_eq!(
        proc_codes[0].target_file.as_deref(),
        Some("app/src/admission.rs")
    );
    assert_ne!(
        proc_codes[1].target_symbol,
        "AgentDeliveryProcessError.code"
    );
    assert_eq!(proc_codes[1].target_file, None);

    // c8: combinators use receiver Err type only
    let c8_codes = calls_in("check_c8", "code");
    assert_eq!(c8_codes.len(), 4, "{c8_codes:?}");
    assert_eq!(c8_codes[0].target_symbol, "IoErr.code");
    assert_ne!(c8_codes[1].target_symbol, "AppErr.code");
    assert_eq!(c8_codes[1].target_file, None);
    assert_eq!(c8_codes[2].target_symbol, "IoErr.code");
    assert_ne!(c8_codes[3].target_symbol, "AppErr.code");
    assert_eq!(c8_codes[3].target_file, None);

    // c9: non-async start().await stays unresolved; async astart().await resolves to Other.m
    let c9_ms = calls_in("check_c9", "m");
    assert_eq!(c9_ms.len(), 2, "{c9_ms:?}");
    assert_ne!(c9_ms[0].target_symbol, "Fut.m");
    assert_eq!(c9_ms[0].target_file, None);
    assert_eq!(c9_ms[1].target_symbol, "Other.m");

    // v12 a13: inner(s: Other) shadows outer let s = mku()
    let nested_ms = calls_in("check_nested_fn_shadow", "m");
    assert_eq!(nested_ms.len(), 2, "{nested_ms:?}");
    assert_eq!(nested_ms[0].target_symbol, "Other.m");
    assert_eq!(nested_ms[1].target_symbol, "U.m");

    // v12 a3: bind!(s) invalidates outer let s = mku()
    let macro_ms = calls_in("check_macro_bind_invalidation", "m");
    assert_eq!(macro_ms.len(), 1, "{macro_ms:?}");
    assert_ne!(macro_ms[0].target_symbol, "U.m");
    assert_eq!(macro_ms[0].target_file, None);

    // v16: registry dep common = "0.3" and >256KiB big/Cargo.toml must NOT link workspace common
    for rel in out["app/src/lib.rs"]
        .relationships
        .iter()
        .chain(out["big/src/lib.rs"].relationships.iter())
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && (r.source_symbol == "check_registry_dep" || r.source_symbol == "run_big")
        })
    {
        assert_eq!(
            rel.target_file, None,
            "registry/oversized dep must not link workspace common: {rel:?}"
        );
    }
}

#[test]
fn qualified_one_arg_result_ignores_local_result_alias() {
    let errs_src = r"
pub struct AliasErr;
impl AliasErr { pub fn kind(&self) {} }
pub struct LocalErr;
impl LocalErr { pub fn kind(&self) {} }
pub struct AppErr;
impl AppErr { pub fn kind(&self) {} }
pub struct IoErr;
impl IoErr { pub fn kind(&self) {} }
pub struct Other;
";
    let app_src = r"
use crate::errs::{AliasErr, AppErr, IoErr, LocalErr, Other};
use crate::ext_io as io;
use crate::ext_anyhow as anyhow;
use crate::ext_rusqlite as rusqlite;

pub fn before_alias() -> Result<Other> {
    Ok(Other)
}

pub type Result<T> = std::result::Result<T, AliasErr>;
pub type Res<T, E = AliasErr> = std::result::Result<T, E>;
pub struct E;

pub fn rd_std() -> std::io::Result<Other> { unreachable!() }
pub fn rd_io() -> io::Result<Other> { unreachable!() }
pub fn rd_anyhow() -> anyhow::Result<Other> { unreachable!() }
pub fn rd_rusqlite() -> rusqlite::Result<Other> { unreachable!() }

pub fn caller_qualified_results() -> std::result::Result<(), AppErr> {
    match rd_std() {
        Ok(_) => {}
        Err(e) => { e.kind(); }
    }
    if let Err(e) = rd_io() {
        e.kind();
    }
    rd_anyhow().unwrap_err().kind();
    rd_rusqlite().unwrap_err().kind();
    match before_alias() {
        Ok(_) => {}
        Err(e) => { e.kind(); }
    }
    Ok(())
}

pub mod sub {
    use crate::errs::Other;
    pub fn sub_fn() -> Result<Other> { unreachable!() }
    pub fn sub_caller() {
        if let Err(e) = sub_fn() {
            e.kind();
        }
    }
}

pub fn check_generic_alias() {
    fn mk_res1() -> Res<Other, IoErr> { unreachable!() }
    fn mk_res2() -> Res<Other> { unreachable!() }
    if let Err(e) = mk_res1() {
        e.kind();
    }
    if let Err(e) = mk_res2() {
        e.kind();
    }
}

pub fn check_local_and_field_qualified(h: Holder) {
    let r: io::Result<u8> = make_io_u8();
    match r {
        Ok(_) => {}
        Err(e) => { e.kind(); }
    }
    if let Err(e) = h.r {
        e.kind();
    }
}

pub struct Holder {
    pub r: io::Result<u8>,
}

fn make_io_u8() -> io::Result<u8> { unreachable!() }
";
    let local_alias_src = r"
use crate::errs::LocalErr;
use crate::ext_io as io;

type Result<T> = std::result::Result<T, LocalErr>;

pub struct H {
    pub r: io::Result<u8>,
}

pub fn check_p2_p3(h: H) {
    let r: io::Result<u8> = make_u8();
    match r {
        Ok(_) => {}
        Err(e) => { e.kind(); }
    }
    if let Err(e) = h.r {
        e.kind();
    }
}

fn make_u8() -> io::Result<u8> { unreachable!() }
";
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"alias_neg\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod errs;\npub mod ext_io;\npub mod ext_anyhow;\npub mod ext_rusqlite;\npub mod app;\npub mod local_alias;\n",
            ),
            ("src/errs.rs", errs_src),
            (
                "src/ext_io.rs",
                "pub type Result<T> = std::result::Result<T, u8>;\n",
            ),
            (
                "src/ext_anyhow.rs",
                "pub type Result<T> = std::result::Result<T, u8>;\n",
            ),
            (
                "src/ext_rusqlite.rs",
                "pub type Result<T> = std::result::Result<T, u8>;\n",
            ),
            ("src/app.rs", app_src),
            ("src/local_alias.rs", local_alias_src),
        ],
        ParseOptions::ekg_v2(),
    );

    let qual_kinds: Vec<&Relationship> = out["src/app.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "caller_qualified_results"
                && r.target_symbol.ends_with("kind")
        })
        .collect();
    assert_eq!(qual_kinds.len(), 5, "{qual_kinds:?}");
    for (idx, rel) in qual_kinds.iter().take(4).enumerate() {
        assert_eq!(
            rel.target_file, None,
            "qualified one-arg Result call #{idx} must stay unresolved: {rel:?}"
        );
        assert!(
            !rel.target_symbol.contains("AliasErr") && !rel.target_symbol.contains("AppErr"),
            "unexpected alias/app error leak #{idx}: {rel:?}"
        );
    }
    assert_eq!(
        qual_kinds[4].target_symbol, "AliasErr.kind",
        "same-module unqualified Result alias must still resolve: {:?}",
        qual_kinds[4]
    );
    assert_eq!(qual_kinds[4].target_file.as_deref(), Some("src/errs.rs"));

    for rel in out["src/app.rs"].relationships.iter().filter(|r| {
        r.relationship_type == RelationshipType::Calls
            && matches!(
                r.source_symbol.as_str(),
                "sub_caller" | "check_generic_alias" | "check_local_and_field_qualified"
            )
            && r.target_symbol.ends_with("kind")
    }) {
        assert_eq!(
            rel.target_file, None,
            "inline mod / generic default / local-and-field qualified Result must stay unresolved: {rel:?}"
        );
    }

    for rel in out["src/local_alias.rs"].relationships.iter().filter(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "check_p2_p3"
            && r.target_symbol.ends_with("kind")
    }) {
        assert_eq!(
            rel.target_file, None,
            "caller local Result alias must not type io::Result local or field: {rel:?}"
        );
        assert_ne!(rel.target_symbol, "LocalErr.kind");
    }
}

#[test]
fn cargo_patch_and_replace_resolve_vendored_crates_while_git_stays_external() {
    let out = parse_rust_repo(
        &[
            (
                "ws/Cargo.toml",
                r#"
[workspace]
members = ["crates/app", "crates/repl"]
exclude = ["vendor"]

[patch.crates-io]
vendored-dep = { path = "vendor/vendored-dep" }
inner-opc = { path = "vendor/inner-opc" }

[replace]
"legacy-dep:1.0.0" = { path = "vendor/legacy-dep" }
"#,
            ),
            (
                "ws/crates/app/Cargo.toml",
                r#"
[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
vendored-dep = "0.2.0"
"#,
            ),
            (
                "ws/crates/app/src/lib.rs",
                "pub fn run_app() { vendored_dep::serve(); }\n",
            ),
            (
                "ws/crates/repl/Cargo.toml",
                r#"
[package]
name = "repl"
version = "0.1.0"
edition = "2021"

[dependencies]
legacy-dep = "1.0.0"
"#,
            ),
            (
                "ws/crates/repl/src/lib.rs",
                "pub fn run_repl() { legacy_dep::go(); }\n",
            ),
            (
                "ws/vendor/vendored-dep/Cargo.toml",
                r#"
[package]
name = "vendored-dep"
version = "0.2.0"
edition = "2021"

[dependencies]
inner-opc = "0.1.0"
"#,
            ),
            (
                "ws/vendor/vendored-dep/src/lib.rs",
                "pub fn serve() { inner_opc::step(); }\n",
            ),
            (
                "ws/vendor/inner-opc/Cargo.toml",
                "[package]\nname = \"inner-opc\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("ws/vendor/inner-opc/src/lib.rs", "pub fn step() {}\n"),
            (
                "ws/vendor/legacy-dep/Cargo.toml",
                "[package]\nname = \"legacy-dep\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
            ),
            ("ws/vendor/legacy-dep/src/lib.rs", "pub fn go() {}\n"),
            // Separate non-workspace service patching both runner and sandbox
            (
                "svc/Cargo.toml",
                r#"
[package]
name = "svc"
version = "0.1.0"
edition = "2021"

[dependencies]
host-runner = "1.0.0"

[patch.crates-io]
host-runner = { path = "../ws/vendor/host-runner" }
host-sandbox = { path = "../ws/vendor/host-sandbox" }
"#,
            ),
            (
                "svc/src/lib.rs",
                "pub fn start() { host_runner::launch(); }\n",
            ),
            (
                "ws/vendor/host-runner/Cargo.toml",
                "[package]\nname = \"host-runner\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nhost-sandbox = \"1.0.0\"\n",
            ),
            (
                "ws/vendor/host-runner/src/lib.rs",
                "pub fn launch() { host_sandbox::enter(); }\n",
            ),
            (
                "ws/vendor/host-sandbox/Cargo.toml",
                "[package]\nname = \"host-sandbox\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
            ),
            ("ws/vendor/host-sandbox/src/lib.rs", "pub fn enter() {}\n"),
            // Standalone package outside any workspace with git dependency (must stay unresolved)
            (
                "solo_app/Cargo.toml",
                r#"
[package]
name = "solo_app"
version = "0.1.0"
edition = "2021"

[dependencies]
solo_lib = { git = "https://example.invalid/other-org/solo_lib.git" }
"#,
            ),
            (
                "solo_app/src/lib.rs",
                r"
use solo_lib::X;
pub fn run_solo() {
    let x = X::new();
    x.go();
}
",
            ),
            (
                "solo_lib/Cargo.toml",
                "[package]\nname = \"solo_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "solo_lib/src/lib.rs",
                "pub struct X;\nimpl X { pub fn new() -> Self { Self } pub fn go(&self) {} }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let check_call = |file: &str, src_fn: &str, tgt: &str, expected_file: Option<&str>| {
        let hit = out[file]
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == src_fn
                    && r.target_symbol == tgt
            })
            .unwrap_or_else(|| {
                panic!(
                    "missing call {src_fn} -> {tgt} in {file}: {:?}",
                    out[file].relationships
                )
            });
        assert_eq!(
            hit.target_file.as_deref(),
            expected_file,
            "wrong target_file for {src_fn} -> {tgt} in {file}: {hit:?}"
        );
    };

    check_call(
        "ws/crates/app/src/lib.rs",
        "run_app",
        "serve",
        Some("ws/vendor/vendored-dep/src/lib.rs"),
    );
    check_call(
        "ws/vendor/vendored-dep/src/lib.rs",
        "serve",
        "step",
        Some("ws/vendor/inner-opc/src/lib.rs"),
    );
    check_call(
        "ws/crates/repl/src/lib.rs",
        "run_repl",
        "go",
        Some("ws/vendor/legacy-dep/src/lib.rs"),
    );
    check_call(
        "svc/src/lib.rs",
        "start",
        "launch",
        Some("ws/vendor/host-runner/src/lib.rs"),
    );
    check_call(
        "ws/vendor/host-runner/src/lib.rs",
        "launch",
        "enter",
        Some("ws/vendor/host-sandbox/src/lib.rs"),
    );

    for rel in out["solo_app/src/lib.rs"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls && r.source_symbol == "run_solo")
    {
        assert_eq!(
            rel.target_file, None,
            "git dependency outside workspace must stay unresolved: {rel:?}"
        );
    }
}

#[test]
fn macro_tokens_keep_function_calls_and_respect_local_macro_rules_paste_and_select() {
    let helper_defs = r"
pub struct U;
impl U {
    pub fn m(&self) {}
    pub fn m2(&self) -> u8 { 1 }
}
pub struct Other;
impl Other { pub fn m(&self) {} }
pub struct Rx;
impl Rx { pub async fn recv(&self) -> Other { Other } }
pub fn mku() -> U { U }
pub fn mk_other() -> Other { Other }
pub fn helper_fn(_x: u8) -> u8 { 2 }
";
    let local_macros_src = r#"
use crate::{helper_fn, mk_other, mku, Rx};

macro_rules! noop { ($($t:tt)*) => {}; }
macro_rules! json { ($($t:tt)*) => { 0 }; }
macro_rules! debug { ($x:ident) => { let $x = mk_other(); }; }
macro_rules! write { ($x:ident) => { let $x = mk_other(); }; }

pub fn test_recall_and_clearing() {
    let x = 1;
    let _ = json!({ "k": helper_fn(x) });
    noop!(mku);
    mku();
    helper_fn(x);
}

pub fn test_local_macro_shadowing() {
    let s = mku();
    debug!(s);
    s.m();

    let s2 = mku();
    write!(s2);
    s2.m();
}

pub fn test_paste_invalidation() {
    let s_x = mku();
    paste::paste! { let [<s _x>] = mk_other(); }
    s_x.m();
}

pub async fn test_select_arm_binding(rx: Rx) {
    let s = mku();
    tokio::select! {
        s = rx.recv() => {
            s.m();
        }
    }
    let _ = s;
}
"#;
    let clean_debug_src = r#"
use crate::mku;

pub fn test_builtin_debug_preserved() {
    let s = mku();
    tracing::debug!(?s);
    debug!("{}", s.m2());
    s.m();
}
"#;
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"macro_checks\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                &format!(
                    "{helper_defs}\npub fn json_val() -> u8 {{ 0 }}\npub mod local_macros;\npub mod clean_debug;\n"
                ),
            ),
            ("src/local_macros.rs", local_macros_src),
            ("src/clean_debug.rs", clean_debug_src),
        ],
        ParseOptions::ekg_v2(),
    );

    let local_rels = &out["src/local_macros.rs"].relationships;
    let find_call = |fn_name: &str, tgt_end: &str| {
        local_rels
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == fn_name
                    && r.target_symbol.ends_with(tgt_end)
            })
            .unwrap_or_else(|| panic!("missing {tgt_end} in {fn_name}: {local_rels:?}"))
    };

    assert_eq!(
        find_call("test_recall_and_clearing", "mku")
            .target_file
            .as_deref(),
        Some("src/lib.rs")
    );
    assert_eq!(
        find_call("test_recall_and_clearing", "helper_fn")
            .target_file
            .as_deref(),
        Some("src/lib.rs")
    );

    for fn_name in [
        "test_local_macro_shadowing",
        "test_paste_invalidation",
        "test_select_arm_binding",
    ] {
        for rel in local_rels.iter().filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == fn_name
                && r.target_symbol.rsplit('.').next() == Some("m")
        }) {
            assert_eq!(
                rel.target_file, None,
                "shadowed macro / paste / select arm must invalidate outer U.m in {fn_name}: {rel:?}"
            );
            assert_ne!(rel.target_symbol, "U.m");
        }
    }
    assert_eq!(
        find_call("test_select_arm_binding", "Rx.recv")
            .target_file
            .as_deref(),
        Some("src/lib.rs")
    );

    let clean_m = out["src/clean_debug.rs"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "test_builtin_debug_preserved"
                && r.target_symbol == "U.m"
        })
        .expect("unshadowed debug! must keep U.m");
    assert_eq!(clean_m.target_file.as_deref(), Some("src/lib.rs"));
}

#[test]
fn unawaited_async_fn_call_does_not_dispatch_output_methods() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"async_w3\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r"
pub struct Other;
impl Other {
    pub fn boxed(&self) {}
    pub fn m(&self) {}
}

pub async fn make_other() -> Other {
    Other
}

pub async fn check_unawaited_and_awaited() {
    let _ = make_other().boxed();
    let g = make_other();
    g.boxed();

    make_other().await.m();
    let f = make_other();
    f.await.m();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let rels: Vec<&Relationship> = out["src/lib.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "check_unawaited_and_awaited"
        })
        .collect();
    let boxed_calls: Vec<&&Relationship> = rels
        .iter()
        .filter(|r| r.target_symbol.ends_with("boxed"))
        .collect();
    assert_eq!(boxed_calls.len(), 2, "{boxed_calls:?}");
    for rel in boxed_calls {
        assert_eq!(
            rel.target_file, None,
            "un-awaited async call must stay unresolved: {rel:?}"
        );
        assert_ne!(rel.target_symbol, "Other.boxed");
        assert!(rel.annotations.get("receiver_type").is_none(), "{rel:?}");
    }

    let m_calls: Vec<&&Relationship> = rels
        .iter()
        .filter(|r| r.target_symbol == "Other.m")
        .collect();
    assert_eq!(m_calls.len(), 2, "awaited calls must resolve: {rels:?}");
}

#[test]
fn associated_error_types_do_not_bind_to_local_error_or_err_structs() {
    let err_defs = r"
pub struct Error;
impl Error {
    pub fn code(&self) -> u8 { 1 }
}
pub struct Err;
impl Err {
    pub fn code(&self) -> u8 { 2 }
}
";
    let body_src = r"
use std::str::FromStr;
use crate::{Error, Err as LocalErr};

pub trait Svc {
    type Error;
    fn call(&self) -> Result<u8, Self::Error>;
}

pub struct S1;
impl Svc for S1 {
    type Error = LocalErr;
    fn call(&self) -> Result<u8, Self::Error> {
        Err(LocalErr)
    }
}

pub struct Xx;
impl TryFrom<u8> for Xx {
    type Error = Error;
    fn try_from(v: u8) -> Result<Self, Self::Error> {
        let _ = v;
        Err(Error)
    }
}

impl FromStr for Xx {
    type Err = LocalErr;
    fn from_str(_s: &str) -> Result<Self, <Self as FromStr>::Err> {
        Err(LocalErr)
    }
}

pub fn check_try_from_assoc() {
    if let Err(e) = Xx::try_from(1) {
        let _ = e.code();
    }
}

pub fn check_self_assoc_impl(s: &S1) {
    if let Err(e) = s.call() {
        let _ = e.code();
    }
}

pub fn check_trait_assoc<T: Svc>(t: &T) {
    if let Err(e) = t.call() {
        let _ = e.code();
    }
}

pub fn check_qualified_from_str(s: &str) {
    if let Err(e) = Xx::from_str(s) {
        let _ = e.code();
    }
}

pub fn check_annotated_qualified_result(res: Result<u8, <Xx as TryFrom<u8>>::Error>) {
    let r: Result<u8, <Xx as TryFrom<u8>>::Error> = res;
    if let Err(e) = r {
        let _ = e.code();
    }
}
";
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"assoc_err_checks\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", &format!("{err_defs}\npub mod body;\n")),
            ("src/body.rs", body_src),
        ],
        ParseOptions::ekg_v2(),
    );

    let rels = &out["src/body.rs"].relationships;
    for fn_name in [
        "check_try_from_assoc",
        "check_self_assoc_impl",
        "check_trait_assoc",
        "check_qualified_from_str",
        "check_annotated_qualified_result",
    ] {
        let code_call = rels
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == fn_name
                    && r.target_symbol.ends_with("code")
            })
            .unwrap_or_else(|| panic!("missing .code() call in {fn_name}: {rels:?}"));
        assert_eq!(
            code_call.target_file, None,
            "associated error type in {fn_name} must stay unresolved: {code_call:?}"
        );
        assert_ne!(code_call.target_symbol, "Error.code");
        assert_ne!(code_call.target_symbol, "Err.code");
    }
}

#[test]
fn block_scoped_use_and_type_aliases_shadow_module_result_alias() {
    let err_defs = r"
pub struct LocalErr;
impl LocalErr {
    pub fn kind(&self) -> u8 { 1 }
    pub fn code(&self) -> u8 { 2 }
}
pub struct FnErr;
impl FnErr {
    pub fn code(&self) -> u8 { 3 }
}
";
    let body_src = r#"
use crate::{FnErr, LocalErr};

pub type Result<T> = std::result::Result<T, LocalErr>;

pub fn shadow_use_in_block(path: &str) {
    use std::io::Result;
    let r: Result<Vec<u8>> = std::fs::read(path);
    if let Err(e) = r {
        let _ = e.kind();
    }
}

pub fn shadow_use_with_combinator_scrutinee(path: &str) {
    use std::io::Result;
    let r: Result<usize> = std::fs::read(path).map(|b| b.len());
    match r {
        Ok(_) => {}
        Err(e) => {
            let _ = e.kind();
        }
    }
}

pub fn shadow_type_alias_in_block(r: std::result::Result<u8, FnErr>) {
    type Result<T> = std::result::Result<T, FnErr>;
    let local_r: Result<u8> = r;
    if let Err(e) = local_r {
        let _ = e.code();
    }
}

pub fn nested_fn_inherits_shadowed_use(path: &str) {
    fn inner(r: Result<u8>) {
        if let Err(e) = r {
            let _ = e.kind();
        }
    }
    use std::io::Result;
    let _ = path;
}
"#;
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"block_alias_checks\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", &format!("{err_defs}\npub mod body;\n")),
            ("src/body.rs", body_src),
        ],
        ParseOptions::ekg_v2(),
    );

    let rels = &out["src/body.rs"].relationships;
    let find_call = |fn_name: &str, meth: &str| {
        rels.iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == fn_name
                    && r.target_symbol.ends_with(meth)
            })
            .unwrap_or_else(|| panic!("missing {meth} call in {fn_name}: {rels:?}"))
    };

    for fn_name in [
        "shadow_use_in_block",
        "shadow_use_with_combinator_scrutinee",
    ] {
        let rel = find_call(fn_name, "kind");
        assert_eq!(
            rel.target_file, None,
            "block `use std::io::Result` in {fn_name} must shadow module LocalErr alias: {rel:?}"
        );
        assert_ne!(rel.target_symbol, "LocalErr.kind");
    }

    let inner_rel = find_call("nested_fn_inherits_shadowed_use", "kind");
    assert_eq!(
        inner_rel.target_file, None,
        "nested fn under block `use std::io::Result` must not leak module alias: {inner_rel:?}"
    );
    assert_ne!(inner_rel.target_symbol, "LocalErr.kind");

    let fn_alias_rel = find_call("shadow_type_alias_in_block", "code");
    assert_eq!(fn_alias_rel.target_symbol, "FnErr.code");
    assert_eq!(fn_alias_rel.target_file.as_deref(), Some("src/lib.rs"));
}

#[test]
fn cargo_patch_respects_dep_source_workspace_root_and_repo_bounds() {
    let out = parse_rust_repo(
        &[
            // Root workspace with crates-io patch applied to a git dep (must NOT apply) + git patch that DOES apply
            (
                "app_git/Cargo.toml",
                r#"
[package]
name = "app_git"
version = "0.1.0"
edition = "2021"

[dependencies]
vfoo = { git = "https://example.invalid/org/vfoo.git" }
gfoo = { git = "https://example.invalid/org/gfoo.git" }

[patch.crates-io]
vfoo = { path = "vendor/vfoo" }

[patch."https://example.invalid/org/gfoo"]
gfoo = { path = "vendor/gfoo" }
"#,
            ),
            (
                "app_git/src/lib.rs",
                r"
use vfoo::X;
use gfoo::Y;
pub fn go() {
    let x = X::new();
    x.ping();
    let y = Y::new();
    y.pong();
}
",
            ),
            (
                "app_git/vendor/vfoo/Cargo.toml",
                "[package]\nname = \"vfoo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "app_git/vendor/vfoo/src/lib.rs",
                "pub struct X;\nimpl X { pub fn new() -> Self { Self } pub fn ping(&self) {} }\n",
            ),
            (
                "app_git/vendor/gfoo/Cargo.toml",
                "[package]\nname = \"gfoo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "app_git/vendor/gfoo/src/lib.rs",
                "pub struct Y;\nimpl Y { pub fn new() -> Self { Self } pub fn pong(&self) {} }\n",
            ),
            // Workspace member with non-root [patch.crates-io] (ignored) vs excluded standalone pkg (applied)
            (
                "ws_mem/Cargo.toml",
                "[workspace]\nmembers = [\"crates/mem\"]\nexclude = [\"solo\"]\n",
            ),
            (
                "ws_mem/crates/mem/Cargo.toml",
                r#"
[package]
name = "mem"
version = "0.1.0"
edition = "2021"

[dependencies]
cfoo = "0.1.0"

[patch.crates-io]
cfoo = { path = "../../vendor/cfoo" }
"#,
            ),
            (
                "ws_mem/crates/mem/src/lib.rs",
                "use cfoo::Z;\npub fn call_mem() { let z = Z::new(); z.hit(); }\n",
            ),
            (
                "ws_mem/solo/Cargo.toml",
                r#"
[package]
name = "solo"
version = "0.1.0"
edition = "2021"

[dependencies]
cfoo = "0.1.0"

[patch.crates-io]
cfoo = { path = "../vendor/cfoo" }
"#,
            ),
            (
                "ws_mem/solo/src/lib.rs",
                "use cfoo::Z;\npub fn call_solo() { let z = Z::new(); z.hit(); }\n",
            ),
            (
                "ws_mem/vendor/cfoo/Cargo.toml",
                "[package]\nname = \"cfoo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "ws_mem/vendor/cfoo/src/lib.rs",
                "pub struct Z;\nimpl Z { pub fn new() -> Self { Self } pub fn hit(&self) {} }\n",
            ),
            // Escaped relative paths (`../../..`) must not clamp onto same-named in-repo folders
            (
                "esc_app/Cargo.toml",
                r#"
[package]
name = "esc_app"
version = "0.1.0"
edition = "2021"

[dependencies]
escp = "0.1.0"
pdep = { path = "../../../ext/pdep" }

[patch.crates-io]
escp = { path = "../../../ext/esc" }
"#,
            ),
            (
                "esc_app/src/lib.rs",
                "use escp::esc_fn;\nuse pdep::helper;\npub fn check_esc() { esc_fn(); helper(); }\n",
            ),
            (
                "ext/esc/Cargo.toml",
                "[package]\nname = \"escp\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("ext/esc/src/lib.rs", "pub fn esc_fn() {}\n"),
            (
                "ext/pdep/Cargo.toml",
                "[package]\nname = \"pdep\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("ext/pdep/src/lib.rs", "pub fn helper() {}\n"),
        ],
        ParseOptions::ekg_v2(),
    );

    let find_call_short = |file: &str, src_fn: &str, short: &str| {
        out[file]
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == src_fn
                    && (r.target_symbol == short
                        || r.target_symbol.rsplit('.').next() == Some(short))
            })
            .unwrap_or_else(|| {
                panic!(
                    "missing {short} call in {file}:{src_fn}: {:?}",
                    out[file].relationships
                )
            })
    };

    let vfoo_rel = find_call_short("app_git/src/lib.rs", "go", "ping");
    assert_eq!(vfoo_rel.target_file, None);
    assert_ne!(vfoo_rel.target_symbol, "X.ping");
    let gfoo_rel = find_call_short("app_git/src/lib.rs", "go", "pong");
    assert_eq!(gfoo_rel.target_symbol, "Y.pong");
    assert_eq!(
        gfoo_rel.target_file.as_deref(),
        Some("app_git/vendor/gfoo/src/lib.rs")
    );

    let mem_rel = find_call_short("ws_mem/crates/mem/src/lib.rs", "call_mem", "hit");
    assert_eq!(mem_rel.target_file, None);
    assert_ne!(mem_rel.target_symbol, "Z.hit");
    let solo_rel = find_call_short("ws_mem/solo/src/lib.rs", "call_solo", "hit");
    assert_eq!(solo_rel.target_symbol, "Z.hit");
    assert_eq!(
        solo_rel.target_file.as_deref(),
        Some("ws_mem/vendor/cfoo/src/lib.rs")
    );

    assert_eq!(
        find_call_short("esc_app/src/lib.rs", "check_esc", "esc_fn").target_file,
        None
    );
    assert_eq!(
        find_call_short("esc_app/src/lib.rs", "check_esc", "helper").target_file,
        None
    );
}

#[test]
fn rust_inherent_precedence_and_unresolved_sanitization() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"inh\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod client;\npub mod reader;\npub mod user;\n",
            ),
            (
                "src/client.rs",
                "pub struct C;\nimpl C { pub fn read(&self) -> u8 { 0 } pub fn ping(&self) -> u8 { 0 } }\n",
            ),
            (
                "src/reader.rs",
                r"
use crate::client::C;
pub trait R { fn read(&self) -> u8; fn ping(&self) -> u8; }
impl R for C {
    fn read(&self) -> u8 { C::read(self) }
    fn ping(&self) -> u8 { self.ping() }
}
pub fn other(c: &C) -> u8 { c.read() }
pub fn ext_call(x: ext_crate::Missing) {
    let _ = x.missing();
    let _ = ext_crate::Missing::build();
}
",
            ),
            (
                "src/user.rs",
                r"
use crate::client::C;
use crate::reader::R;
pub fn go(c: &C) -> u8 {
    <C as R>::read(c) + R::read(c) + c.missing_method()
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let r = &out["src/reader.rs"];
    let r_cread = find_call(r, "C.read", "C.read");
    assert_eq!(r_cread.target_file.as_deref(), Some("src/client.rs"));
    let r_self_ping = find_call(r, "C.ping", "C.ping");
    assert_eq!(r_self_ping.target_file.as_deref(), Some("src/client.rs"));
    let r_other = find_call(r, "other", "C.read");
    assert_eq!(r_other.target_file.as_deref(), Some("src/client.rs"));

    for rel in r.relationships.iter().filter(|rel| {
        rel.source_symbol == "ext_call" && rel.relationship_type == RelationshipType::Calls
    }) {
        assert_eq!(rel.target_file, None, "{rel:?}");
        assert_eq!(
            rel.annotations.get("resolution").and_then(Value::as_str),
            Some("unresolved"),
            "{rel:?}"
        );
        for banned in [
            "receiver_type",
            "module_path",
            "is_constructor",
            "variant_of",
            "self_type",
            "self_field",
        ] {
            assert!(rel.annotations.get(banned).is_none(), "{banned} in {rel:?}");
        }
    }
    let build_rel = find_call(r, "ext_call", "<unresolved>.build");
    assert_eq!(build_rel.target_file, None);
    assert_eq!(
        build_rel.annotations.get("unresolved_receiver"),
        Some(&Value::Bool(true))
    );

    let u = &out["src/user.rs"];
    let trait_qual = find_call(u, "go", "C.read");
    assert_eq!(trait_qual.target_file.as_deref(), Some("src/reader.rs"));
    let trait_path = find_call(u, "go", "R.read");
    assert_eq!(trait_path.target_file.as_deref(), Some("src/reader.rs"));
    let missing = find_call(u, "go", "c.missing_method");
    assert_eq!(missing.target_file, None);
    assert!(missing.annotations.get("receiver_type").is_none());
    assert_eq!(
        missing
            .annotations
            .get("resolution")
            .and_then(Value::as_str),
        Some("unresolved")
    );
}

#[test]
fn rust_allowlisted_error_types_and_trait_objects() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"allow\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod types;\npub mod calls;\n"),
            (
                "src/types.rs",
                r"
pub struct Error;
impl Error { pub fn code(&self) -> u8 { 0 } }
pub trait Svc { type Error; }
pub struct S1;
impl Svc for S1 { type Error = Error; }
pub trait Checker { fn check(&self) -> u8; }
pub struct Holder<T: Svc> { pub e: T::Error }
",
            ),
            (
                "src/calls.rs",
                r"
use crate::types::{Checker, Holder, S1, Svc};
pub fn mk_boxed() -> Result<u8, Box<dyn std::error::Error + Send + Sync>> { Ok(1) }
pub fn mk_dyn_ref() -> Result<u8, &'static dyn std::error::Error> { Ok(1) }
pub fn mk_impl_dbg() -> Result<u8, impl std::fmt::Debug> { Ok::<u8, u8>(1) }
pub fn mk_assoc() -> Result<u8, <S1 as Svc>::Error> { Ok(1) }
pub fn run<T: Svc>(h: Holder<S1>, e_tp: T::Error, chk: &dyn Checker) -> u8 {
    if let Err(e) = mk_boxed() { let _ = e.code(); }
    if let Err(e) = mk_dyn_ref() { let _ = e.code(); }
    if let Err(e) = mk_impl_dbg() { let _ = e.code(); }
    if let Err(e) = mk_assoc() { let _ = e.code(); }
    let _ = h.e.code();
    let _ = e_tp.code();
    chk.check()
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let c = &out["src/calls.rs"];
    for rel in c.relationships.iter().filter(|r| {
        r.source_symbol == "run"
            && r.relationship_type == RelationshipType::Calls
            && r.target_symbol.ends_with("code")
    }) {
        assert_eq!(
            rel.target_file, None,
            "non-allowlisted error/projection must stay unresolved: {rel:?}"
        );
        assert!(rel.annotations.get("receiver_type").is_none(), "{rel:?}");
    }
    let chk = find_call(c, "run", "Checker.check");
    assert_eq!(chk.target_file.as_deref(), Some("src/types.rs"));
}

#[test]
fn rust_opaque_blocks_and_cfg_duplicate_scopes() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"scopes\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod defs;
pub use crate::defs::LocalErr;
pub fn helper() {}
type Result<T> = std::result::Result<T, crate::defs::LocalErr>;
macro_rules! io_res { () => { use crate::defs::AltErr as LocalErr; }; }
pub fn test_opaque_macro() {
    use crate::defs::{LocalErr, dup_fn, dup_ty_call};
    io_res!();
    let r: Result<u8> = Ok(1);
    if let Err(e) = r { e.ping(); }
    LocalErr::ping();
    dup_fn();
    dup_ty_call();
}
pub fn test_opaque_glob() {
    use std::io::*;
    let r: Result<u8> = Ok(1);
    if let Err(e) = r { e.ping(); }
    {
        use ext_dep::*;
        LocalErr::ping();
    }
}
pub fn test_transparent_scoped_macro() {
    tracing::info!("ok");
    let r: Result<u8> = Ok(1);
    if let Err(e) = r { e.ping(); }
    LocalErr::ping();
}
"#,
            ),
            (
                "src/defs.rs",
                r"
pub struct LocalErr;
impl LocalErr { pub fn ping(&self) {} }
pub struct AltErr;
impl AltErr { pub fn ping(&self) {} }
#[cfg(unix)]
pub fn dup_fn() {}
#[cfg(not(unix))]
pub fn dup_fn() {}
#[cfg(unix)]
pub struct DupTy;
#[cfg(not(unix))]
pub struct DupTy;
impl DupTy { pub fn run() {} }
#[cfg(unix)]
pub struct ConflictTy;
#[cfg(not(unix))]
pub type ConflictTy = AltErr;
#[cfg(unix)]
pub fn dup_ret() -> LocalErr { LocalErr }
#[cfg(not(unix))]
pub fn dup_ret() -> AltErr { AltErr }
pub fn dup_ty_call() {
    DupTy::run();
    ConflictTy::ping();
    dup_ret().ping();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib = &out["src/lib.rs"];
    assert_eq!(
        find_call(lib, "test_opaque_macro", "e.ping").target_file,
        None
    );
    assert_eq!(
        find_call(lib, "test_opaque_macro", "dup_fn")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    assert_eq!(
        find_call(lib, "test_opaque_glob", "e.ping").target_file,
        None
    );
    assert_eq!(
        find_call(lib, "test_opaque_glob", "<unresolved>.ping").target_file,
        None
    );
    let ok_alias = find_call(lib, "test_transparent_scoped_macro", "LocalErr.ping");
    assert_eq!(ok_alias.target_file.as_deref(), Some("src/defs.rs"));
    let defs = &out["src/defs.rs"];
    assert_eq!(
        find_call(defs, "dup_ty_call", "DupTy.run")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    let unresolved_pings: Vec<_> = defs
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "dup_ty_call"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.ping"
        })
        .collect();
    assert_eq!(unresolved_pings.len(), 2, "{unresolved_pings:?}");
    for r in unresolved_pings {
        assert_eq!(r.target_file, None, "{r:?}");
        assert_eq!(
            r.annotations.get("unresolved_receiver"),
            Some(&Value::Bool(true)),
            "{r:?}"
        );
    }
}

#[test]
fn rust_workspace_membership_globs_and_excludes() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[workspace]\nmembers = [\"crates/*\", \"tools/a?\", \"libs/keep\"]\nexclude = [\"crates/legacy\", \"libs\", \"crates/skip\"]\n[patch.crates-io]\npfoo = { path = \"vendor/pfoo\" }\n",
            ),
            (
                "crates/app/Cargo.toml",
                "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\npfoo = \"1.0\"\n",
            ),
            ("crates/app/src/lib.rs", "pub fn run() { pfoo::ping(); }\n"),
            (
                "crates/legacy/Cargo.toml",
                "[package]\nname = \"legacy\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\npfoo = \"1.0\"\n",
            ),
            (
                "crates/legacy/src/lib.rs",
                "pub fn run() { pfoo::ping(); }\n",
            ),
            (
                "tools/ab/Cargo.toml",
                "[package]\nname = \"ab\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\npfoo = \"1.0\"\n",
            ),
            ("tools/ab/src/lib.rs", "pub fn run() { pfoo::ping(); }\n"),
            (
                "libs/keep/Cargo.toml",
                "[package]\nname = \"keep\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\npfoo = \"1.0\"\n",
            ),
            ("libs/keep/src/lib.rs", "pub fn run() { pfoo::ping(); }\n"),
            (
                "vendor/pfoo/Cargo.toml",
                "[package]\nname = \"pfoo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("vendor/pfoo/src/lib.rs", "pub fn ping() {}\n"),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_eq!(
        find_call(&out["crates/app/src/lib.rs"], "run", "ping")
            .target_file
            .as_deref(),
        Some("vendor/pfoo/src/lib.rs")
    );
    assert_eq!(
        find_call(&out["tools/ab/src/lib.rs"], "run", "ping")
            .target_file
            .as_deref(),
        Some("vendor/pfoo/src/lib.rs")
    );
    assert_eq!(
        find_call(&out["libs/keep/src/lib.rs"], "run", "ping")
            .target_file
            .as_deref(),
        Some("vendor/pfoo/src/lib.rs")
    );
    assert_eq!(
        find_call(&out["crates/legacy/src/lib.rs"], "run", "<unresolved>.ping").target_file,
        None
    );
}

#[test]
fn rust_macro_pattern_bindings_and_crate_macro_guards() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"macguard\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "#[macro_use]\nmod macros;\npub mod owner;\npub mod caller;\n",
            ),
            (
                "src/macros.rs",
                "macro_rules! debug { ($n:ident) => { let $n = 0u8; }; }\n",
            ),
            (
                "src/owner.rs",
                "pub struct Item;\nimpl Item { pub fn m(&self) {} }\npub fn mk() -> Item { Item }\npub fn mk_res() -> Result<fn(), ()> { Ok(|| {}) }\n",
            ),
            (
                "src/caller.rs",
                r"
use crate::owner::{mk, mk_res};
pub fn helper() {}
pub fn let_assert_shadow() {
    assert2::let_assert!(Ok(helper) = mk_res());
    helper();
}
pub fn crate_macro_guard() {
    let s = mk();
    debug!(s);
    s.m();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let c = &out["src/caller.rs"];
    assert!(
        !c.relationships.iter().any(|r| {
            r.source_symbol == "let_assert_shadow"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "helper"
        }),
        "assert2::let_assert! pattern binding must shadow free fn helper: {:?}",
        c.relationships
    );
    let m = find_call(c, "crate_macro_guard", "s.m");
    assert_eq!(m.target_file, None);
    assert!(m.annotations.get("receiver_type").is_none(), "{m:?}");
}

#[test]
fn rust_trait_bound_reference_params_and_module_namespace_and_unresolved_sanitization() {
    let out = parse_rust_repo(
        &[
            ("Cargo.toml", "[workspace]\nmembers = [\"dep\", \"app\"]\n"),
            (
                "dep/Cargo.toml",
                "[package]\nname = \"dep\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "dep/src/lib.rs",
                "pub mod probe;\npub struct Snap;\nimpl Snap { pub fn render(&self) {} }\n",
            ),
            ("dep/src/probe.rs", "pub fn check() {}\n"),
            (
                "app/Cargo.toml",
                "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\ndep = { path = \"../dep\" }\n",
            ),
            (
                "app/src/store.rs",
                "pub trait Store { fn delete(&self); fn put(&mut self); }\n",
            ),
            ("app/src/sub.rs", "pub fn run() {}\n"),
            ("app/src/healthcheck.rs", "pub fn probe() {}\n"),
            (
                "app/src/lib.rs",
                r"
use ext_crate::prelude::*;
use crate::store::Store;
pub mod sub;
pub mod healthcheck;
tokio::task_local! { static FLAG: bool; }

pub fn use_store<S: Store>(store: &S, mut_store: &mut S) {
    store.delete();
    mut_store.put();
}

pub fn check_paths(snap: &dep::Snap, owned_snap: dep::Snap) {
    sub::run();
    snap.render();
    owned_snap.render();
    let _ = healthcheck::probe();
    let _ = serde_json::to_value(1);
    let _ = serde_json::json!(1);
}

pub fn healthcheck() {}
pub fn to_value() {}
pub fn json() {}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let app_lib = &out["app/src/lib.rs"];
    assert_eq!(
        find_call(app_lib, "use_store", "Store.delete")
            .target_file
            .as_deref(),
        Some("app/src/store.rs")
    );
    assert_eq!(
        find_call(app_lib, "use_store", "Store.put")
            .target_file
            .as_deref(),
        Some("app/src/store.rs")
    );
    assert_eq!(
        find_call(app_lib, "check_paths", "run")
            .target_file
            .as_deref(),
        Some("app/src/sub.rs")
    );
    assert_eq!(
        find_call(app_lib, "check_paths", "Snap.render")
            .target_file
            .as_deref(),
        Some("dep/src/lib.rs")
    );
    let owned_snap_render = find_call(app_lib, "check_paths", "owned_snap.render");
    assert_eq!(owned_snap_render.target_file, None, "{owned_snap_render:?}");
    assert_eq!(
        find_call(app_lib, "check_paths", "probe")
            .target_file
            .as_deref(),
        Some("app/src/healthcheck.rs")
    );
    for unres_sym in ["<unresolved>.to_value", "<unresolved>.json"] {
        let rel = find_call(app_lib, "check_paths", unres_sym);
        assert_eq!(rel.target_file, None, "{rel:?}");
        assert_eq!(
            rel.annotations.get("unresolved_receiver"),
            Some(&Value::Bool(true)),
            "{rel:?}"
        );
        assert_eq!(
            rel.annotations.get("resolution").and_then(Value::as_str),
            Some("unresolved"),
            "{rel:?}"
        );
    }
}

#[test]
fn rust_blanket_trait_ufcs_never_binds_inherent_impl() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"blanket_ufcs\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod ext;\npub mod widget;\npub mod user;\n",
            ),
            (
                "src/ext.rs",
                r"
pub trait Ext: Sized {
    fn go(self) {}
}
impl<T> Ext for T {}
",
            ),
            (
                "src/widget.rs",
                r"
pub struct Widget;
impl Widget {
    pub fn go(self) {}
}
",
            ),
            (
                "src/user.rs",
                r"
use crate::ext::Ext;
use crate::widget::Widget;

pub fn via_ufcs(w: Widget) {
    <Widget as Ext>::go(w);
}

pub fn via_method(w: Widget) {
    w.go();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let user = &out["src/user.rs"];
    let ufcs = find_call(user, "via_ufcs", "Ext.go");
    assert_eq!(ufcs.target_file.as_deref(), Some("src/ext.rs"), "{ufcs:?}");
    assert!(
        !user.relationships.iter().any(|r| {
            r.source_symbol == "via_ufcs"
                && r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("src/widget.rs")
        }),
        "UFCS <Widget as Ext>::go must never link inherent impl in widget.rs: {:?}",
        user.relationships
    );

    let inh = find_call(user, "via_method", "Widget.go");
    assert_eq!(inh.target_file.as_deref(), Some("src/widget.rs"), "{inh:?}");
}

#[test]
fn rust_autoref_probe_order_and_no_self_assoc_method_dispatch() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"autoref_probe\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod a;\npub mod b;\npub mod u;\n"),
            (
                "src/a.rs",
                r"
pub struct S;
impl S {
    pub fn step(&mut self) {}
    pub fn build_assoc() -> u8 { 0 }
}
",
            ),
            (
                "src/b.rs",
                r"
use crate::a::S;
pub trait StepExt {
    fn step(&self);
    fn build_assoc(&self) {}
}
impl StepExt for S {
    fn step(&self) {}
}
",
            ),
            (
                "src/u.rs",
                r"
use crate::a::S;
#[allow(unused_imports)]
use crate::b::StepExt;

pub fn by_val() {
    let mut s = S;
    s.step();
}

pub fn by_ref(s: &S) {
    s.step();
}

pub fn by_mut(s: &mut S) {
    s.step();
}

pub fn method_on_no_self(s: &S) {
    s.build_assoc();
}

pub fn assoc_path() -> u8 {
    S::build_assoc()
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let u = &out["src/u.rs"];
    for caller in ["by_val", "by_ref"] {
        let rel = find_call(u, caller, "s.step");
        assert_eq!(rel.target_file, None, "{caller}: {rel:?}");
        assert!(
            rel.annotations.get("receiver_type").is_none(),
            "{caller}: {rel:?}"
        );
        assert_eq!(
            rel.annotations.get("resolution").and_then(Value::as_str),
            Some("unresolved"),
            "{caller}: {rel:?}"
        );
    }
    let mut_call = find_call(u, "by_mut", "S.step");
    assert_eq!(
        mut_call.target_file.as_deref(),
        Some("src/a.rs"),
        "{mut_call:?}"
    );

    let no_self = find_call(u, "method_on_no_self", "s.build_assoc");
    assert_eq!(no_self.target_file, None, "{no_self:?}");
    assert!(
        no_self.annotations.get("receiver_type").is_none(),
        "{no_self:?}"
    );

    let assoc = find_call(u, "assoc_path", "S.build_assoc");
    assert_eq!(assoc.target_file.as_deref(), Some("src/a.rs"), "{assoc:?}");
}

#[test]
fn rust_trait_impl_self_no_self_and_by_value_copy_dispatch() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"copy_and_no_self\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod d;\npub mod u;\npub mod u_no_m;\n",
            ),
            (
                "src/a.rs",
                r"
pub struct Target;
impl Target {
    pub fn x() {}
}

pub struct NonCopy;
impl NonCopy {
    pub fn m(self) {}
}

#[derive(Copy, Clone)]
pub struct CopyMutTrait;
impl CopyMutTrait {
    pub fn m(self) {}
}

#[derive(Copy, Clone)]
pub struct CopyRefTrait;
impl CopyRefTrait {
    pub fn m(self) {}
}
",
            ),
            (
                "src/d.rs",
                r"
use crate::a::{CopyMutTrait, CopyRefTrait, NonCopy, Target};

pub trait Helper {
    fn x(&self);
    fn y(&self);
}

impl Helper for Target {
    fn x(&self) {}
    fn y(&self) {
        self.x();
    }
}

pub trait RefConsume {
    fn m(&self);
}

impl RefConsume for NonCopy {
    fn m(&self) {}
}

impl RefConsume for CopyRefTrait {
    fn m(&self) {}
}

pub trait MutConsume {
    fn m(&mut self);
}

impl MutConsume for CopyMutTrait {
    fn m(&mut self) {}
}
",
            ),
            (
                "src/u.rs",
                r"
use crate::a::{CopyMutTrait, CopyRefTrait, NonCopy, Target};
#[allow(unused_imports)]
use crate::d::{Helper, MutConsume, RefConsume};

pub fn call_helper_method(t: &Target) {
    t.x();
}

pub fn call_helper_path() {
    Target::x();
}

pub fn non_copy_ref(s: &NonCopy) {
    s.m();
}

pub fn non_copy_own(s: NonCopy) {
    s.m();
}

pub fn copy_with_ref_trait(s: &CopyRefTrait) {
    s.m();
}

pub fn copy_with_mut_trait(s: &CopyMutTrait) {
    s.m();
}

pub fn copy_without_m_trait(s: &CopyMutTrait) {
    let _ = s;
}
",
            ),
            (
                "src/u_no_m.rs",
                r"
use crate::a::CopyMutTrait;
#[allow(unused_imports)]
use crate::d::Helper;

pub fn copy_without_m_trait(s: &CopyMutTrait) {
    s.m();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let d = &out["src/d.rs"];
    let self_x = find_call(d, "Target.y", "self.x");
    assert_eq!(
        self_x.target_file, None,
        "self.x() must never resolve to no-self inherent Target::x: {self_x:?}"
    );

    let u = &out["src/u.rs"];
    let t_x = find_call(u, "call_helper_method", "t.x");
    assert_eq!(
        t_x.target_file, None,
        "t.x() must never resolve to no-self inherent Target::x: {t_x:?}"
    );
    let path_x = find_call(u, "call_helper_path", "Target.x");
    assert_eq!(
        path_x.target_file.as_deref(),
        Some("src/a.rs"),
        "{path_x:?}"
    );

    let nc_ref = find_call(u, "non_copy_ref", "s.m");
    assert_eq!(nc_ref.target_file, None, "{nc_ref:?}");
    assert!(
        nc_ref.annotations.get("receiver_type").is_none(),
        "{nc_ref:?}"
    );
    let nc_own = find_call(u, "non_copy_own", "NonCopy.m");
    assert_eq!(
        nc_own.target_file.as_deref(),
        Some("src/a.rs"),
        "{nc_own:?}"
    );

    let copy_ref_t = find_call(u, "copy_with_ref_trait", "s.m");
    assert_eq!(copy_ref_t.target_file, None, "{copy_ref_t:?}");
    assert!(
        copy_ref_t.annotations.get("receiver_type").is_none(),
        "{copy_ref_t:?}"
    );
    let copy_mut_t = find_call(u, "copy_with_mut_trait", "s.m");
    assert_eq!(copy_mut_t.target_file, None, "{copy_mut_t:?}");
    let u_no_m = &out["src/u_no_m.rs"];
    let copy_no_m = find_call(u_no_m, "copy_without_m_trait", "CopyMutTrait.m");
    assert_eq!(
        copy_no_m.target_file.as_deref(),
        Some("src/a.rs"),
        "{copy_no_m:?}"
    );
}

#[test]
fn rust_field_receiver_surface_form_respects_parent_borrow() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"field_probe\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod inner;\npub mod outer;\n"),
            (
                "src/inner.rs",
                r"
pub struct Inner;
impl Inner {
    pub fn touch(&mut self) {}
}
pub trait TouchExt {
    fn touch(&self);
}
impl TouchExt for Inner {
    fn touch(&self) {}
}
",
            ),
            (
                "src/outer.rs",
                r"
use crate::inner::{Inner, TouchExt};

pub struct Outer {
    pub inner: Inner,
}

impl Outer {
    pub fn get_shared(&self) {
        self.inner.touch();
    }

    pub fn get_mut(&mut self) {
        self.inner.touch();
    }
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let outer = &out["src/outer.rs"];
    for caller in ["Outer.get_shared", "Outer.get_mut"] {
        let rel = find_call(outer, caller, "self.inner.touch");
        assert_eq!(rel.target_file, None, "{caller}: {rel:?}");
        assert!(
            rel.annotations.get("receiver_type").is_none(),
            "{caller}: {rel:?}"
        );
    }
}

#[test]
fn rust_trait_qualified_override_default_and_empty_impl() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"trait_qual\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod proto;\npub mod item;\npub mod impls;\npub mod caller;\n",
            ),
            (
                "src/proto.rs",
                r"
pub trait Proto {
    fn override_me(&self) {}
    fn default_only(&self) {}
    fn helper(&self) {}
}
",
            ),
            (
                "src/item.rs",
                r"
pub struct Item;
impl Item {
    pub fn override_me(&self) {}
    pub fn default_only(&self) {}
}

pub struct EmptyHolder;
impl EmptyHolder {
    pub fn helper(&mut self) {}
}
",
            ),
            (
                "src/impls.rs",
                r"
use crate::item::{EmptyHolder, Item};
use crate::proto::Proto;

impl Proto for Item {
    fn override_me(&self) {}
}

impl Proto for EmptyHolder {}

impl EmptyHolder {
    pub fn run(&self) {
        self.helper();
    }
}
",
            ),
            (
                "src/caller.rs",
                r"
use crate::item::Item;
use crate::proto::Proto;

pub fn call_all(x: &Item) {
    <Item as Proto>::override_me(x);
    <Item as Proto>::default_only(x);
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    let over = find_call(caller, "call_all", "Item.override_me");
    assert_eq!(
        over.target_file.as_deref(),
        Some("src/impls.rs"),
        "{over:?}"
    );
    let def_only = find_call(caller, "call_all", "Proto.default_only");
    assert_eq!(
        def_only.target_file.as_deref(),
        Some("src/proto.rs"),
        "{def_only:?}"
    );

    let impls = &out["src/impls.rs"];
    let helper = find_call(impls, "EmptyHolder.run", "self.helper");
    assert_eq!(
        helper.target_file, None,
        "empty impl Proto for EmptyHolder inherits &self default which beats &mut self inherent: {helper:?}"
    );
}

#[test]
fn rust_inherent_visibility_checks() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"vis_checks\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod group;\npub mod outside;\n"),
            (
                "src/group/mod.rs",
                r"
pub mod def_mod;
pub mod sibling;
use self::def_mod::Vis;
pub fn in_parent(v: &Vis) {
    v.sup_m();
    v.priv_m();
}
",
            ),
            (
                "src/group/def_mod.rs",
                r"
pub struct Vis;
impl Vis {
    fn priv_m(&self) {}
    pub(super) fn sup_m(&self) {}
    pub(crate) fn crate_m(&self) {}
    pub(in crate::group) fn group_m(&self) {}
    pub fn pub_m(&self) {}
}

mod child {
    use super::Vis;
    pub fn in_child(v: &Vis) {
        v.priv_m();
        Vis::priv_m(v);
    }
}
",
            ),
            (
                "src/group/sibling.rs",
                r"
use super::def_mod::Vis;
pub fn in_sibling(v: &Vis) {
    v.priv_m();
    v.group_m();
    v.sup_m();
}
",
            ),
            (
                "src/outside.rs",
                r"
use crate::group::def_mod::Vis;
pub trait PrivTr {
    fn priv_m(&self);
}
impl PrivTr for Vis {
    fn priv_m(&self) {}
}

pub fn from_outside(v: &Vis) {
    v.priv_m();
    Vis::priv_m(v);
    v.group_m();
    v.sup_m();
    v.crate_m();
    v.pub_m();
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let def_mod = &out["src/group/def_mod.rs"];
    assert_eq!(
        find_call(def_mod, "in_child", "Vis.priv_m")
            .target_file
            .as_deref(),
        Some("src/group/def_mod.rs")
    );

    let parent = &out["src/group/mod.rs"];
    assert_eq!(
        find_call(parent, "in_parent", "Vis.sup_m")
            .target_file
            .as_deref(),
        Some("src/group/def_mod.rs")
    );
    assert_eq!(find_call(parent, "in_parent", "v.priv_m").target_file, None);

    let sib = &out["src/group/sibling.rs"];
    assert_eq!(
        find_call(sib, "in_sibling", "Vis.group_m")
            .target_file
            .as_deref(),
        Some("src/group/def_mod.rs")
    );
    assert_eq!(
        find_call(sib, "in_sibling", "Vis.sup_m")
            .target_file
            .as_deref(),
        Some("src/group/def_mod.rs")
    );
    assert_eq!(find_call(sib, "in_sibling", "v.priv_m").target_file, None);

    let out_f = &out["src/outside.rs"];
    for unres in ["v.priv_m", "<unresolved>.priv_m", "v.group_m", "v.sup_m"] {
        let rel = find_call(out_f, "from_outside", unres);
        assert_eq!(rel.target_file, None, "{rel:?}");
        assert!(rel.annotations.get("receiver_type").is_none(), "{rel:?}");
    }
    for ok in ["Vis.crate_m", "Vis.pub_m"] {
        let rel = find_call(out_f, "from_outside", ok);
        assert_eq!(
            rel.target_file.as_deref(),
            Some("src/group/def_mod.rs"),
            "{rel:?}"
        );
    }
}

#[test]
fn rust_cross_file_trait_impl_vs_inherent_and_method_metadata() {
    let files = [
        (
            "Cargo.toml",
            "[package]\nname = \"cross_impl_meta\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        (
            "src/lib.rs",
            "pub mod proto;\npub mod types;\npub mod caller;\n",
        ),
        (
            "src/proto.rs",
            r"
pub trait Proto {
    fn req(&self);
    fn def_m(&self) {}
}
",
        ),
        (
            "src/types.rs",
            r"
pub struct Client;
impl Client {
    pub fn send(&self) {}
}

pub struct Hidden;
impl Hidden {
    fn send(&self) {}
}

impl crate::proto::Proto for Client {
    fn req(&self) {}
}
",
        ),
        (
            "src/caller.rs",
            r"
use crate::types::{Client, Hidden};

pub trait Transport {
    fn send(&self);
}

impl Transport for Client {
    fn send(&self) {}
}

impl Transport for Hidden {
    fn send(&self) {}
}

pub fn go(c: &Client, h: &Hidden) {
    Client::send(c);
    Hidden::send(h);
}
",
        ),
    ];

    let out = parse_rust_repo(&files, ParseOptions::ekg_v2());
    let caller = &out["src/caller.rs"];
    let c_call = find_call(caller, "go", "Client.send");
    assert_eq!(
        c_call.target_file.as_deref(),
        Some("src/types.rs"),
        "Client::send(c) must bind cross-file inherent impl, never same-file trait impl: {c_call:?}"
    );
    let h_call = find_call(caller, "go", "<unresolved>.send");
    assert_eq!(
        h_call.target_file, None,
        "Hidden::send(h) with private cross-file inherent must stay unresolved, never same-file trait impl: {h_call:?}"
    );

    let proto = &out["src/proto.rs"];
    let req_sym = proto
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("Proto.req"))
        .expect("Proto.req symbol");
    assert_eq!(
        req_sym.metadata.get("impl_kind").and_then(Value::as_str),
        Some("trait_decl")
    );
    assert_eq!(
        req_sym.metadata.get("impl_trait").and_then(Value::as_str),
        Some("Proto")
    );
    assert_eq!(
        req_sym
            .metadata
            .get("impl_trait_path")
            .and_then(Value::as_str),
        Some("Proto")
    );

    let def_sym = proto
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("Proto.def_m"))
        .expect("Proto.def_m symbol");
    assert_eq!(
        def_sym.metadata.get("impl_kind").and_then(Value::as_str),
        Some("trait_decl")
    );
    assert_eq!(
        def_sym.metadata.get("impl_trait").and_then(Value::as_str),
        Some("Proto")
    );
    assert_eq!(
        def_sym
            .metadata
            .get("impl_trait_path")
            .and_then(Value::as_str),
        Some("Proto")
    );

    let types = &out["src/types.rs"];
    let inh_sym = types
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("Client.send"))
        .expect("Client.send inherent symbol");
    assert_eq!(
        inh_sym.metadata.get("impl_kind").and_then(Value::as_str),
        Some("inherent")
    );
    assert!(inh_sym.metadata.get("impl_trait").is_none());
    assert!(inh_sym.metadata.get("impl_trait_path").is_none());

    let tr_sym = types
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("Client.req"))
        .expect("Client.req trait impl symbol");
    assert_eq!(
        tr_sym.metadata.get("impl_kind").and_then(Value::as_str),
        Some("trait")
    );
    assert_eq!(
        tr_sym.metadata.get("impl_trait").and_then(Value::as_str),
        Some("Proto")
    );
    assert_eq!(
        tr_sym
            .metadata
            .get("impl_trait_path")
            .and_then(Value::as_str),
        Some("crate::proto::Proto")
    );

    let default_out = parse_rust_repo(&files, ParseOptions::default());
    let def_req = default_out["src/proto.rs"]
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("Proto.req"))
        .expect("default Proto.req symbol");
    assert!(def_req.metadata.get("impl_kind").is_none());
    assert!(def_req.metadata.get("impl_trait_path").is_none());
}

#[test]
fn rust_block_item_macro_opacity_and_unresolved_creates_marker() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"block_macro_creates\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod m;\npub mod u;\n"),
            (
                "src/m.rs",
                r"
pub struct Entry {
    pub v: u8,
}
pub fn helper() {}
",
            ),
            (
                "src/u.rs",
                r"
pub struct Entry {
    pub c: u8,
}

pub fn opaque_block() {
    macro_rules! mk_entry {
        () => {
            struct Entry {
                c: u8,
            }
        };
    }
    mk_entry!();
    let _ = Entry { c: 1 };
}

pub fn block_glob_works() {
    use crate::m::*;
    let _ = Entry { v: 1 };
    helper();
}

pub fn external_glob_creates() {
    use ext_dep::prelude::*;
    let _ = MissingRecord { a: 1 };
}
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let u = &out["src/u.rs"];
    let opaque_cr = find_rel(
        u,
        "opaque_block",
        "<unresolved>.Entry",
        RelationshipType::Creates,
    );
    assert_eq!(opaque_cr.target_file, None, "{opaque_cr:?}");
    assert_eq!(
        opaque_cr
            .annotations
            .get("resolution")
            .and_then(Value::as_str),
        Some("unresolved")
    );
    assert!(
        !u.relationships.iter().any(|r| {
            r.source_symbol == "opaque_block"
                && r.relationship_type == RelationshipType::Creates
                && r.target_file.is_some()
        }),
        "item macro in fn block must block outer Entry resolution: {:?}",
        u.relationships
    );

    let glob_cr = find_rel(u, "block_glob_works", "Entry", RelationshipType::Creates);
    assert_eq!(
        glob_cr.target_file.as_deref(),
        Some("src/m.rs"),
        "{glob_cr:?}"
    );
    let glob_call = find_call(u, "block_glob_works", "helper");
    assert_eq!(
        glob_call.target_file.as_deref(),
        Some("src/m.rs"),
        "{glob_call:?}"
    );

    let ext_cr = find_rel(
        u,
        "external_glob_creates",
        "<unresolved>.MissingRecord",
        RelationshipType::Creates,
    );
    assert_eq!(ext_cr.target_file, None, "{ext_cr:?}");
    assert_eq!(
        ext_cr.annotations.get("resolution").and_then(Value::as_str),
        Some("unresolved")
    );
}

#[test]
fn rust_nested_block_scopes_globs_and_opaque_checks_scale_linearly() {
    use std::fmt::Write as _;

    fn run_scale(n: usize) -> usize {
        let mut lib_src = String::from("pub mod m;\npub mod u;\n");
        let mut owned: Vec<(String, String)> = vec![
            (
                "Cargo.toml".to_owned(),
                "[package]\nname = \"block_scale\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
                    .to_owned(),
            ),
            (
                "src/m.rs".to_owned(),
                "pub struct Node { pub x: usize }\npub fn ping() {}\n".to_owned(),
            ),
        ];
        let mut u_src = String::from("pub fn outer_marker() {}\n");
        for i in 0..n {
            let _ = writeln!(lib_src, "pub mod sib_{i};");
            owned.push((
                format!("src/sib_{i}.rs"),
                format!("use crate::m::Node as SibNode_{i};\npub fn sib_fn_{i}() {{ let _ = SibNode_{i} {{ x: {i} }}; }}\n"),
            ));
            if i % 3 == 0 {
                let _ = write!(
                    u_src,
                    r"
pub fn f_{i}() {{
    use crate::m::*;
    {{
        use crate::m::Node;
        {{
            {{
                {{
                    let _ = Node {{ x: {i} }};
                    ping();
                    unknown_fn_{i}();
                }}
            }}
        }}
    }}
}}
"
                );
            } else if i % 3 == 1 {
                let _ = write!(
                    u_src,
                    r"
pub fn f_{i}() {{
    macro_rules! mk_item {{ () => {{ struct Node {{ x: usize }} }}; }}
    mk_item!();
    {{
        use crate::m::*;
        {{
            {{
                {{
                    let _ = Node {{ x: {i} }};
                    unknown_fn_{i}();
                }}
            }}
        }}
    }}
}}
"
                );
            } else {
                let _ = write!(
                    u_src,
                    r"
pub fn f_{i}() {{
    use ext_crate::prelude::*;
    {{
        use crate::m::ping;
        {{
            {{
                {{
                    ping();
                    let _ = Missing_{i} {{ a: 1 }};
                }}
            }}
        }}
    }}
}}
"
                );
            }
        }
        owned.push(("src/lib.rs".to_owned(), lib_src));
        owned.push(("src/u.rs".to_owned(), u_src));
        let borrowed: Vec<(&str, &str)> = owned
            .iter()
            .map(|(k, v)| (k.as_str(), v.as_str()))
            .collect();
        let out = parse_rust_repo(&borrowed, ParseOptions::ekg_v2());
        assert!(out.contains_key("src/u.rs"));
        elitea_code_parsers::rust_lang::last_link_work_steps()
    }

    let steps_small = run_scale(150);
    let steps_large = run_scale(600);
    assert!(steps_small > 0 && steps_large > steps_small);
    assert!(
        steps_large * 2 <= steps_small * 11,
        "expected linear scaling across nested block scopes/globs/opaque checks: small={steps_small} large={steps_large}"
    );
}

#[test]
fn rust_trait_impl_poisoning_wrappers_aliases_and_external_defaults() {
    let files = [
        (
            "Cargo.toml",
            "[package]\nname = \"trait_poison\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        (
            "src/lib.rs",
            "pub mod def;\npub mod wrap;\npub mod ext_imp;\npub mod no_imp;\n",
        ),
        (
            "src/def.rs",
            r"
pub struct Item { pub v: u8 }
pub type ItemAlias = Item;

impl Item {
    pub fn work(&self) {}
}

pub trait WrapTr {
    fn work(&self);
}

pub trait AliasTr {
    fn work(self);
}

impl WrapTr for Box<Item> {
    fn work(&self) {}
}

impl WrapTr for std::sync::Arc<Item> {
    fn work(&self) {}
}

impl AliasTr for ItemAlias {
    fn work(self) {}
}

pub struct ExtTarget;
impl ExtTarget {
    pub fn work(&self) {}
}

impl ext_dep::RemoteTrait for ExtTarget {}
",
        ),
        (
            "src/wrap.rs",
            r"
use crate::def::{AliasTr, Item, WrapTr};
use std::sync::Arc;

pub struct Holder {
    pub inner: Arc<Item>,
}

pub fn via_box(b: &Box<Item>) {
    b.work();
}

pub fn via_arc(a: Arc<Item>, h: Holder) {
    a.work();
    h.inner.work();
}

pub fn via_alias(s: Item) {
    s.work();
}
",
        ),
        (
            "src/ext_imp.rs",
            r"
use crate::def::ExtTarget;
use ext_dep::RemoteTrait;

pub fn with_named_ext(t: ExtTarget) {
    t.work();
}

pub fn with_glob_ext(t: ExtTarget) {
    use ext_dep::prelude::*;
    t.work();
}
",
        ),
        (
            "src/no_imp.rs",
            r"
use crate::def::ExtTarget;

pub fn without_ext_in_scope(t: ExtTarget) {
    t.work();
}
",
        ),
    ];

    let out = parse_rust_repo(&files, ParseOptions::ekg_v2());
    let wrap = &out["src/wrap.rs"];
    assert_eq!(find_call(wrap, "via_box", "b.work").target_file, None);
    let arc_calls: Vec<_> = wrap
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "via_arc"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol
                    .rsplit_once('.')
                    .is_some_and(|(_, m)| m == "work")
        })
        .collect();
    assert_eq!(arc_calls.len(), 2);
    for r in arc_calls {
        assert_eq!(
            r.target_file, None,
            "Arc<Item> / Holder.inner trait poison: {r:?}"
        );
    }
    assert_eq!(find_call(wrap, "via_alias", "s.work").target_file, None);

    let ext_imp = &out["src/ext_imp.rs"];
    assert_eq!(
        find_call(ext_imp, "with_named_ext", "t.work").target_file,
        None
    );
    assert_eq!(
        find_call(ext_imp, "with_glob_ext", "t.work").target_file,
        None
    );

    let no_imp = &out["src/no_imp.rs"];
    let clean = find_call(no_imp, "without_ext_in_scope", "ExtTarget.work");
    assert_eq!(clean.target_file.as_deref(), Some("src/def.rs"));
}

#[test]
fn rust_generic_inherent_impl_args_and_bounds_dispatch() {
    let files = [
        (
            "Cargo.toml",
            "[package]\nname = \"gen_inherent\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        ("src/lib.rs", "pub mod defs;\npub mod caller;\n"),
        (
            "src/defs.rs",
            r"
pub struct Boxed<T>(pub T);

impl Boxed<u8> {
    pub fn build() -> Self { Boxed(0) }
    pub fn only_u8(&self) {}
}

impl Boxed<u16> {
    pub fn only_u16(&self) {}
}

impl<T: Copy> Boxed<T> {
    pub fn copy_only(&self) {}
}

pub struct Uncon<T>(pub T);

impl<T> Uncon<T> {
    pub fn any_t(&self) {}
    pub fn mk() -> Self { panic!() }
}

pub trait AltTr {
    fn only_u8(&self);
    fn build();
    fn copy_only(&self);
}

impl AltTr for Boxed<u16> {
    fn only_u8(&self) {}
    fn build() {}
    fn copy_only(&self) {}
}
",
        ),
        (
            "src/caller.rs",
            r"
use crate::defs::{AltTr, Boxed, Uncon};

pub fn call_match_u8(a: &Boxed<u8>, b: &Boxed<u16>, u: &Uncon<String>) {
    let _ = Boxed::<u8>::build();
    let _ = <Boxed<u8>>::build();
    a.only_u8();
    b.only_u16();
    u.any_t();
    let _ = Uncon::<String>::mk();
}

pub fn call_mismatch_must_not_bind(a: &Boxed<u8>, b: &Boxed<u16>, s: &Boxed<String>) {
    let _ = Boxed::<u16>::build();
    let _ = <Boxed<u16>>::build();
    b.only_u8();
    a.only_u16();
    s.copy_only();
}
",
        ),
    ];

    let out = parse_rust_repo(&files, ParseOptions::ekg_v2());
    let caller = &out["src/caller.rs"];

    let build_hits: Vec<_> = caller
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "call_match_u8"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Boxed.build"
        })
        .collect();
    assert_eq!(build_hits.len(), 2);
    for r in build_hits {
        assert_eq!(r.target_file.as_deref(), Some("src/defs.rs"));
    }
    assert_eq!(
        find_call(caller, "call_match_u8", "Boxed.only_u8")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    assert_eq!(
        find_call(caller, "call_match_u8", "Boxed.only_u16")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    assert_eq!(
        find_call(caller, "call_match_u8", "Uncon.any_t")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    assert_eq!(
        find_call(caller, "call_match_u8", "Uncon.mk")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );

    for r in caller.relationships.iter().filter(|r| {
        r.source_symbol == "call_mismatch_must_not_bind"
            && r.relationship_type == RelationshipType::Calls
    }) {
        assert_eq!(
            r.target_file, None,
            "mismatched concrete/bounded generic inherent call must stay unresolved: {r:?}"
        );
    }
}

#[test]
fn rust_block_stmt_macro_and_textual_order_macro_opacity() {
    let files = [
        (
            "Cargo.toml",
            "[package]\nname = \"block_macro_order\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        (
            "src/lib.rs",
            r"
pub struct Top { pub f: u8 }
pub fn helper() {}

#[macro_export]
macro_rules! outer_mk {
    () => {
        pub struct Top { pub g: u8 }
    };
}

pub fn stmt_fragment_opaque() {
    macro_rules! run_stmt {
        ($s:stmt) => { $s };
    }
    run_stmt!(struct Top { pub c: u8 });
    let _ = Top { c: 1 };
    run_stmt!(fn helper() {});
    helper();
}

pub fn textual_order_outer_before_local_def() {
    outer_mk!();
    macro_rules! outer_mk {
        () => {};
    }
    let _ = Top { g: 2 };
}
",
        ),
    ];

    let out = parse_rust_repo(&files, ParseOptions::ekg_v2());
    let lib = &out["src/lib.rs"];
    assert_eq!(
        find_rel(
            lib,
            "stmt_fragment_opaque",
            "<unresolved>.Top",
            RelationshipType::Creates
        )
        .target_file,
        None
    );
    assert_eq!(
        find_call(lib, "stmt_fragment_opaque", "<unresolved>.helper").target_file,
        None
    );
    assert_eq!(
        find_rel(
            lib,
            "textual_order_outer_before_local_def",
            "<unresolved>.Top",
            RelationshipType::Creates
        )
        .target_file,
        None
    );
}

#[test]
fn rust_mut_ref_and_unwrapped_result_option_receiver_recovery() {
    let files = [
        (
            "Cargo.toml",
            "[package]\nname = \"mut_unwrap_recv\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        ("src/lib.rs", "pub mod state;\npub mod callers;\n"),
        (
            "src/state.rs",
            r"
pub struct State;
impl State {
    pub fn touch(&mut self) {}
}

pub struct Guarded;
impl Guarded {
    pub fn touch(&mut self) {}
}
pub trait Tr {
    fn touch(&self);
}
impl Tr for Guarded {
    fn touch(&self) {}
}

pub fn make_res() -> Result<State, ()> { Ok(State) }
pub fn make_opt() -> Option<State> { Some(State) }
pub fn make_ref_res<'a>(s: &'a mut State) -> Result<&'a mut State, ()> { Ok(s) }
pub fn make_guarded_res() -> Result<Guarded, ()> { Ok(Guarded) }
pub fn make_guarded_opt() -> Option<Guarded> { Some(Guarded) }
",
        ),
        (
            "src/callers.rs",
            r"
use crate::state::{
    make_guarded_opt, make_guarded_res, make_opt, make_ref_res, make_res, Guarded, State,
};

pub fn recover_try() -> Result<(), ()> {
    let mut s = make_res()?;
    s.touch();
    Ok(())
}

pub fn recover_unwrap_chain() {
    make_res().unwrap().touch();
    let mut opt = make_opt();
    opt.as_mut().unwrap().touch();
    let mut raw = State;
    let r = make_ref_res(&mut raw).unwrap();
    r.touch();
    (*r).touch();
    let mut g_opt = make_guarded_opt();
    {
        use crate::state::Tr;
        g_opt.as_mut().unwrap().touch();
    }
}

pub fn immutable_and_if_let_stay_unresolved(opt: &Option<State>) -> Result<(), ()> {
    use crate::state::Tr;
    let im = make_res().unwrap();
    im.touch();
    if let Some(v) = opt {
        v.touch();
    }
    let mut g = make_guarded_res()?;
    g.touch();
    Ok(())
}
",
        ),
    ];

    let out = parse_rust_repo(&files, ParseOptions::ekg_v2());
    let callers = &out["src/callers.rs"];
    assert_eq!(
        find_call(callers, "recover_try", "State.touch")
            .target_file
            .as_deref(),
        Some("src/state.rs")
    );
    let unwrap_hits: Vec<_> = callers
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "recover_unwrap_chain"
                && r.relationship_type == RelationshipType::Calls
                && matches!(r.target_symbol.as_str(), "State.touch" | "Guarded.touch")
        })
        .collect();
    assert_eq!(
        unwrap_hits.len(),
        5,
        "expected all 5 unwrap/&mut calls to resolve: {unwrap_hits:?}"
    );
    for r in unwrap_hits {
        assert_eq!(r.target_file.as_deref(), Some("src/state.rs"));
    }

    let refused: Vec<_> = callers
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "immutable_and_if_let_stay_unresolved"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol
                    .rsplit_once('.')
                    .is_some_and(|(_, m)| m == "touch")
        })
        .collect();
    assert_eq!(refused.len(), 3);
    for r in refused {
        assert_eq!(
            r.target_file, None,
            "immutable / pattern unwrap / trait-shadowed &mut must stay unresolved: {r:?}"
        );
    }
}

#[test]
fn rust_raw_identifier_method_normalization() {
    let files = [(
        "src/lib.rs",
        r"
pub struct Query;
impl Query {
    pub fn r#where(&self) {}
    pub fn run(&self) {
        self.r#where();
    }
}
",
    )];

    let ekg_out = parse_rust_repo(&files, ParseOptions::ekg_v2());
    let lib = &ekg_out["src/lib.rs"];
    assert!(
        lib.symbols
            .iter()
            .any(|s| s.full_name.as_deref() == Some("Query.where")),
        "expected normalized symbol Query.where, got: {:?}",
        lib.symbols.iter().map(|s| &s.full_name).collect::<Vec<_>>()
    );
    let call = find_call(lib, "Query.run", "Query.where");
    assert_eq!(call.target_file.as_deref(), Some("src/lib.rs"));

    let def_out = parse_rust_repo(&files, ParseOptions::default());
    let def_lib = &def_out["src/lib.rs"];
    assert!(
        def_lib
            .symbols
            .iter()
            .any(|s| s.full_name.as_deref() == Some("Query.r#where")),
        "default mode must keep legacy raw identifier spelling"
    );
}

#[test]
fn rust_method_dispatch_and_trait_masks_scale_linearly() {
    fn run_scale(n: usize) -> usize {
        let mut defs_src = String::from(
            "pub trait Blanket { fn b_call(&self); }\nimpl<T> Blanket for T { fn b_call(&self) {} }\npub struct Gen<T>(pub std::marker::PhantomData<T>);\n",
        );
        let mut caller_src = String::from("use crate::defs::*;\n");
        for i in 0..n {
            let _ = write!(
                defs_src,
                "pub struct Item_{i};\nimpl Item_{i} {{ pub fn step(&self) {{}} }}\npub type Alias_{i} = Item_{i};\nimpl Gen<Item_{i}> {{ pub fn gen_step(&self) {{}} }}\npub struct Unk_{i};\nimpl &Unk_{i} {{ pub fn step(&self) {{}} }}\npub trait Tr_{i} {{ fn tr_m(&self); }}\nimpl Tr_{i} for Item_{i} {{ fn tr_m(&self) {{}} }}\n"
            );
            let _ = write!(
                caller_src,
                r"
pub fn call_{i}(x: &Item_{i}, gb: &Box<Gen<Item_{i}>>, unk: &Unk_{i}) {{
    use crate::defs::Tr_{i};
    use ext_pkg_{i}::HelperTrait_{i};
    {{
        x.step();
        x.b_call();
        Alias_{i}::step(x);
        gb.gen_step();
        unk.step();
    }}
}}
pub fn glob_call_{i}(gb: &Box<Gen<Item_{i}>>) {{
    use ext_glob_{i}::*;
    gb.gen_step();
}}
"
            );
        }
        let owned = [
            (
                "Cargo.toml".to_owned(),
                "[package]\nname = \"scale_dispatch\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
                    .to_owned(),
            ),
            (
                "src/lib.rs".to_owned(),
                "pub mod defs;\npub mod caller;\n".to_owned(),
            ),
            ("src/defs.rs".to_owned(), defs_src),
            ("src/caller.rs".to_owned(), caller_src),
        ];
        let borrowed: Vec<(&str, &str)> = owned
            .iter()
            .map(|(k, v)| (k.as_str(), v.as_str()))
            .collect();
        let out = parse_rust_repo(&borrowed, ParseOptions::ekg_v2());
        assert!(out.contains_key("src/caller.rs"));
        elitea_code_parsers::rust_lang::last_link_work_steps()
    }

    let steps_small = run_scale(250);
    let steps_large = run_scale(1000);
    assert!(steps_small > 0 && steps_large > steps_small);
    assert!(
        steps_large <= steps_small * 5,
        "expected linear scaling for method dispatch & trait masks: small={steps_small} large={steps_large}"
    );
}

#[test]
fn step_zero_receivers_multi_layer_unwraps_aliases_and_shadowed_std_names() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"dispatch_rules\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod types;\npub mod tr;\npub mod box_tr;\npub mod caller;\n",
            ),
            (
                "src/types.rs",
                concat!(
                    "pub struct String;\n",
                    "#[derive(Clone, Copy)]\n",
                    "pub struct Val;\n",
                    "impl Val {\n",
                    "    pub fn mv(&mut self) {}\n",
                    "    pub fn sv(&self) {}\n",
                    "    pub fn ov(self) {}\n",
                    "}\n",
                    "pub type ValAlias = Val;\n",
                    "impl ValAlias {\n",
                    "    pub fn alias_fn() {}\n",
                    "}\n",
                    "pub struct Holder<'a> {\n",
                    "    pub r: &'a mut Val,\n",
                    "    pub v: Val,\n",
                    "    pub ob: Option<Box<Val>>,\n",
                    "}\n",
                    "pub struct Gen<T>(pub std::marker::PhantomData<T>);\n",
                    "impl Gen<String> {\n",
                    "    pub fn gen_call(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/tr.rs",
                concat!(
                    "pub trait Blanket { fn sv(&self); fn ov(self) where Self: Sized; fn mv(&mut self); }\n",
                    "impl<T> Blanket for T { fn sv(&self) {} fn ov(self) {} fn mv(&mut self) {} }\n",
                ),
            ),
            (
                "src/box_tr.rs",
                concat!(
                    "use crate::types::Val;\n",
                    "pub trait BoxTrait { fn mv(&mut self); fn sv(&self); fn ov(self) where Self: Sized; }\n",
                    "impl BoxTrait for Box<Val> { fn mv(&mut self) {} fn sv(&self) {} fn ov(self) {} }\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::types::{Val, ValAlias, Holder, Gen, String};\n",
                    "use crate::tr::Blanket;\n",
                    "pub fn step_zero_wins(r: &Val, rm: &mut Val, v: Val, rr: &mut &mut Val) {\n",
                    "    r.sv();\n",
                    "    rm.mv();\n",
                    "    v.ov();\n",
                    "    (*rr).mv();\n",
                    "}\n",
                    "pub fn autoderef_loses_to_visible_blanket(rm: &mut Val, rr: &mut Box<Val>) {\n",
                    "    rm.sv();\n",
                    "    rr.mv();\n",
                    "}\n",
                    "pub fn option_box_as_mut_and_holder_fields(o: &mut Option<Box<Val>>, h: Holder<'_>, hr: &Holder<'_>) {\n",
                    "    use crate::box_tr::BoxTrait;\n",
                    "    o.as_mut().unwrap().mv();\n",
                    "    h.r.mv();\n",
                    "    hr.v.sv();\n",
                    "}\n",
                    "pub fn alias_and_shadowed_string_resolve(g_local: &Gen<String>, g_std: &Gen<std::string::String>) {\n",
                    "    ValAlias::alias_fn();\n",
                    "    g_local.gen_call();\n",
                    "    g_std.gen_call();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    assert_eq!(
        find_rel(caller, "step_zero_wins", "Val.sv", RelationshipType::Calls)
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );
    let step_zero_mvs: Vec<&Relationship> = caller
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "step_zero_wins"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Val.mv"
        })
        .collect();
    assert_eq!(step_zero_mvs.len(), 2, "{step_zero_mvs:?}");
    for mv_rel in step_zero_mvs {
        assert_eq!(mv_rel.target_file.as_deref(), Some("src/types.rs"));
    }
    assert_eq!(
        find_rel(caller, "step_zero_wins", "Val.ov", RelationshipType::Calls)
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );
    assert!(
        !caller.relationships.iter().any(|r| {
            r.source_symbol == "autoderef_loses_to_visible_blanket"
                && r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("src/types.rs")
        }),
        "autoderef calls covered by visible blanket must not bind to inherent impl"
    );
    assert_eq!(
        find_rel(
            caller,
            "option_box_as_mut_and_holder_fields",
            "Val.sv",
            RelationshipType::Calls
        )
        .target_file
        .as_deref(),
        Some("src/types.rs"),
        "shared value field hr.v resolves Val::sv(&self) at step 0 over Blanket::sv(&self)"
    );
    let mv_calls: Vec<&Relationship> = caller
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "option_box_as_mut_and_holder_fields"
                && r.relationship_type == RelationshipType::Calls
                && (r.target_symbol == "Val.mv"
                    || r.target_symbol
                        .rsplit_once('.')
                        .is_some_and(|(_, m)| m == "mv"))
        })
        .collect();
    assert_eq!(mv_calls.len(), 2, "{mv_calls:?}");
    assert_eq!(
        mv_calls[0].target_file.as_deref(),
        None,
        "&mut Box<Val> from Option::as_mut().unwrap() must not beat BoxTrait::mv via autoderef"
    );
    assert_eq!(
        mv_calls[1].target_file.as_deref(),
        Some("src/types.rs"),
        "h.r (&mut Val) on owned Holder must win at step 0 via Rule A"
    );
    let alias_fn_rel = find_rel(
        caller,
        "alias_and_shadowed_string_resolve",
        "ValAlias.alias_fn",
        RelationshipType::Calls,
    );
    assert_eq!(alias_fn_rel.target_file.as_deref(), Some("src/types.rs"));
    assert_eq!(
        alias_fn_rel.annotations.get("receiver_type"),
        Some(&Value::String("Val".to_owned()))
    );
    assert_has_target_symbol(&out["src/types.rs"], "ValAlias.alias_fn");
    let g_calls: Vec<&Relationship> = caller
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "alias_and_shadowed_string_resolve"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with(".gen_call")
        })
        .collect();
    assert_eq!(g_calls.len(), 2);
    assert_eq!(g_calls[0].target_file.as_deref(), Some("src/types.rs"));
    assert_eq!(g_calls[1].target_file.as_deref(), None);
}

#[test]
fn step_zero_bitmask_and_typed_self_receivers_matrix() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"dispatch_matrix\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod item;\npub mod traits;\npub mod caller;\n",
            ),
            (
                "src/item.rs",
                concat!(
                    "use std::rc::Rc;\n",
                    "use std::sync::Arc;\n",
                    "pub struct Item;\n",
                    "impl Item {\n",
                    "    pub fn read_val(&self) {}\n",
                    "    pub fn read_lose_val(&self) {}\n",
                    "    pub fn write_mut_only(&mut self) {}\n",
                    "    pub fn take_val(self) {}\n",
                    "    pub fn write_val(&mut self) {}\n",
                    "    pub fn edit_val(&mut self) {}\n",
                    "    pub fn by_arc(self: Arc<Self>) {}\n",
                    "    pub fn by_ref_arc(self: &Arc<Self>) {}\n",
                    "    pub fn by_rc(self: Rc<Self>) {}\n",
                    "    pub fn by_ref_rc(self: &Rc<Self>) {}\n",
                    "    pub fn by_box(self: Box<Self>) {}\n",
                    "    pub fn by_ref_box(self: &Box<Self>) {}\n",
                    "    pub fn by_explicit_val(self: Self) {}\n",
                    "    pub fn by_explicit_ref(self: &Self) {}\n",
                    "    pub fn by_explicit_mut(self: &mut Self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/traits.rs",
                concat!(
                    "pub trait OnlyMut { fn read_val(&mut self); fn write_mut_only(&mut self); }\n",
                    "impl<T> OnlyMut for T { fn read_val(&mut self) {} fn write_mut_only(&mut self) {} }\n",
                    "pub trait OnlyShared { fn take_val(&self); }\n",
                    "impl<T> OnlyShared for T { fn take_val(&self) {} }\n",
                    "pub trait ByValConflict { fn write_val(self) where Self: Sized; fn read_lose_val(self) where Self: Sized; }\n",
                    "impl<T> ByValConflict for T { fn write_val(self) {} fn read_lose_val(self) {} }\n",
                    "pub trait SharedBeatsMut { fn edit_val(&self); }\n",
                    "impl<T> SharedBeatsMut for T { fn edit_val(&self) {} }\n",
                    "pub trait CompetingRef { fn by_ref_arc(&self); }\n",
                    "impl<T> CompetingRef for T { fn by_ref_arc(&self) {} }\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use std::rc::Rc;\n",
                    "use std::sync::Arc;\n",
                    "use crate::item::Item;\n",
                    "use crate::traits::{ByValConflict, CompetingRef, OnlyMut, OnlyShared, SharedBeatsMut};\n",
                    "pub fn bitmask_winners(mut owned: Item, own_for_val: Item) {\n",
                    "    owned.read_val();\n",
                    "    owned.write_mut_only();\n",
                    "    own_for_val.take_val();\n",
                    "}\n",
                    "pub fn bitmask_losers(mut owned: Item) {\n",
                    "    owned.write_val();\n",
                    "    owned.edit_val();\n",
                    "    owned.read_lose_val();\n",
                    "}\n",
                    "pub fn smart_ptr_typed_self(\n",
                    "    a: Arc<Item>,\n",
                    "    ra: &Arc<Item>,\n",
                    "    r_rc: &Rc<Item>,\n",
                    "    b: Box<Item>,\n",
                    "    rb: &Box<Item>,\n",
                    ") {\n",
                    "    Arc::new(Item).by_arc();\n",
                    "    a.by_ref_arc();\n",
                    "    ra.by_ref_arc();\n",
                    "    Rc::new(Item).by_rc();\n",
                    "    r_rc.by_ref_rc();\n",
                    "    b.by_box();\n",
                    "    rb.by_ref_box();\n",
                    "}\n",
                    "pub fn plain_typed_self(owned: Item, r: &Item, rm: &mut Item) {\n",
                    "    r.by_explicit_ref();\n",
                    "    rm.by_explicit_mut();\n",
                    "    owned.by_explicit_val();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    for (src_fn, method) in [
        ("bitmask_winners", "read_val"),
        ("bitmask_winners", "write_mut_only"),
        ("bitmask_winners", "take_val"),
        ("smart_ptr_typed_self", "by_arc"),
        ("smart_ptr_typed_self", "by_ref_arc"),
        ("smart_ptr_typed_self", "by_rc"),
        ("smart_ptr_typed_self", "by_ref_rc"),
        ("smart_ptr_typed_self", "by_box"),
        ("smart_ptr_typed_self", "by_ref_box"),
        ("plain_typed_self", "by_explicit_ref"),
        ("plain_typed_self", "by_explicit_mut"),
        ("plain_typed_self", "by_explicit_val"),
    ] {
        let rel = find_rel(
            caller,
            src_fn,
            &format!("Item.{method}"),
            RelationshipType::Calls,
        );
        assert_eq!(
            rel.target_file.as_deref(),
            Some("src/item.rs"),
            "{src_fn} -> {method}: {rel:?}"
        );
    }

    for loser in ["owned.write_val", "owned.edit_val", "owned.read_lose_val"] {
        let rel = find_call(caller, "bitmask_losers", loser);
        assert_eq!(rel.target_file, None, "loser {loser}: {rel:?}");
    }
}

#[test]
fn pattern_bindings_and_strict_non_trait_provenance_matrix() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"provenance_matrix\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod target;\npub mod reexports;\npub mod provenance;\npub mod blocked;\n",
            ),
            (
                "src/target.rs",
                concat!(
                    "pub struct LocalSvc;\n",
                    "impl LocalSvc {\n",
                    "    pub fn serve(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/reexports.rs",
                concat!(
                    "pub mod inner {\n",
                    "    pub use foreign_pkg::sub;\n",
                    "    pub use foreign_pkg::sub::PatternTuple;\n",
                    "}\n",
                    "pub use inner as mid;\n",
                ),
            ),
            (
                "src/provenance.rs",
                concat!(
                    "use crate::reexports::mid::PatternTuple;\n",
                    "use crate::reexports::mid::sub::{GuardToken, RecordStruct, TuplePat};\n",
                    "use crate::target::LocalSvc;\n",
                    "pub enum Choice {\n",
                    "    One(u32),\n",
                    "    Two(u32),\n",
                    "}\n",
                    "pub fn pattern_and_provenance(svc: LocalSvc, choice: Choice, val: Option<u32>, guard_ok: fn(usize) -> bool) {\n",
                    "    let _built = RecordStruct { value: 1 };\n",
                    "    if let TuplePat(x) = val {\n",
                    "        let _ = x;\n",
                    "    }\n",
                    "    match val {\n",
                    "        PatternTuple(inner) => { let _ = inner; }\n",
                    "        _ => {}\n",
                    "    }\n",
                    "    match choice {\n",
                    "        Choice::One(bound_name) if guard_ok(GuardToken) => {\n",
                    "            let _ = bound_name;\n",
                    "        }\n",
                    "        Choice::Two(0..=10) => {}\n",
                    "        _ => {}\n",
                    "    }\n",
                    "    svc.serve();\n",
                    "}\n",
                ),
            ),
            (
                "src/blocked.rs",
                concat!(
                    "use foreign_pkg::extra::BoundMaybeTrait;\n",
                    "use crate::target::LocalSvc;\n",
                    "pub fn trait_zone_blocks_ambiguous<T: BoundMaybeTrait>(svc: LocalSvc, _t: &T) {\n",
                    "    svc.serve();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let prov = &out["src/provenance.rs"];
    let resolved = find_rel(
        prov,
        "pattern_and_provenance",
        "LocalSvc.serve",
        RelationshipType::Calls,
    );
    assert_eq!(resolved.target_file.as_deref(), Some("src/target.rs"));

    let blk = &out["src/blocked.rs"];
    let blocked = find_call(blk, "trait_zone_blocks_ambiguous", "svc.serve");
    assert_eq!(blocked.target_file, None, "{blocked:?}");
}

#[test]
fn known_external_crate_trait_masks_matrix() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"ext_masks_matrix\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod holder;\npub mod caller;\n"),
            (
                "src/holder.rs",
                concat!(
                    "pub struct BufferHolder;\n",
                    "impl BufferHolder {\n",
                    "    pub fn unrelated(&self) {}\n",
                    "    pub fn chunk(&self) {}\n",
                    "    pub fn put_u8(&mut self) {}\n",
                    "    pub fn remaining_mut(&mut self) {}\n",
                    "    pub fn take(&self) {}\n",
                    "    pub fn poll_read(&self) {}\n",
                    "    pub fn deserialize(&self) {}\n",
                    "}\n",
                    "pub struct CertHolder;\n",
                    "impl CertHolder {\n",
                    "    pub fn custom_cert(&self) {}\n",
                    "    pub fn from_pem(&self) {}\n",
                    "}\n",
                    "pub struct ConstrainedItem<T>(pub T);\n",
                    "impl<T: Send> ConstrainedItem<T> {\n",
                    "    pub fn from_pem_slice() {}\n",
                    "    pub fn unrelated_assoc() {}\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use bytes::{Buf, BufMut};\n",
                    "use rustls_pki_types::pem::PemObject;\n",
                    "use serde::de::DeserializeOwned;\n",
                    "use tokio::io::AsyncRead;\n",
                    "use crate::holder::{BufferHolder, CertHolder, ConstrainedItem};\n",
                    "pub fn dispatch_checks(owned: BufferHolder, mut own_mut: BufferHolder, cert: CertHolder) {\n",
                    "    own_mut.unrelated();\n",
                    "    owned.chunk();\n",
                    "    own_mut.put_u8();\n",
                    "    owned.take();\n",
                    "    owned.poll_read();\n",
                    "    owned.deserialize();\n",
                    "    own_mut.remaining_mut();\n",
                    "    cert.custom_cert();\n",
                    "    cert.from_pem();\n",
                    "    ConstrainedItem::<u8>::from_pem_slice();\n",
                    "    ConstrainedItem::<u8>::unrelated_assoc();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    for (target_sym, expected) in [
        ("BufferHolder.unrelated", Some("src/holder.rs")),
        ("BufferHolder.chunk", Some("src/holder.rs")),
        ("BufferHolder.put_u8", Some("src/holder.rs")),
        ("BufferHolder.poll_read", Some("src/holder.rs")),
        ("BufferHolder.deserialize", Some("src/holder.rs")),
        ("CertHolder.custom_cert", Some("src/holder.rs")),
        ("CertHolder.from_pem", Some("src/holder.rs")),
        ("ConstrainedItem.unrelated_assoc", Some("src/holder.rs")),
    ] {
        let rel = find_rel(
            caller,
            "dispatch_checks",
            target_sym,
            RelationshipType::Calls,
        );
        assert_eq!(
            rel.target_file.as_deref(),
            expected,
            "{target_sym}: {rel:?}"
        );
    }

    for (raw_call, desc) in [
        (
            "owned.take",
            "Buf::take(self) blocks BufferHolder::take(&self) at step 0",
        ),
        (
            "own_mut.remaining_mut",
            "BufMut::remaining_mut(&self) beats StepZeroMutRef on mut BufferHolder",
        ),
        (
            "<unresolved>.from_pem_slice",
            "PemObject::from_pem_slice blocks constrained assoc fn",
        ),
    ] {
        let rel = find_call(caller, "dispatch_checks", raw_call);
        assert_eq!(rel.target_file, None, "{desc}: {rel:?}");
    }
}

#[test]
fn method_call_aliased_receivers_resolve_to_canonical_type_name() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"alias_targets\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod caller;\npub mod defs;\n"),
            (
                "src/defs.rs",
                concat!(
                    "pub struct Real;\n",
                    "impl Real {\n",
                    "    pub fn work(&self) {}\n",
                    "    pub fn make() -> Self { Self }\n",
                    "}\n",
                    "pub struct Alias;\n",
                    "impl Alias {\n",
                    "    pub fn work(&self) {}\n",
                    "}\n",
                    "pub struct OnlyReal;\n",
                    "impl OnlyReal {\n",
                    "    pub fn work(&self) {}\n",
                    "}\n",
                    "pub trait RealTr {\n",
                    "    fn ping(&self);\n",
                    "}\n",
                    "pub trait AliasTr {\n",
                    "    fn ping(&self);\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::defs::{\n",
                    "    OnlyReal as Renamed,\n",
                    "    Real as Alias,\n",
                    "    RealTr as AliasTr,\n",
                    "};\n",
                    "fn make_alias() -> Alias { Alias::make() }\n",
                    "fn make_dyn() -> Box<dyn AliasTr> { todo!() }\n",
                    "pub fn by_param(v: Alias) {\n",
                    "    v.work();\n",
                    "}\n",
                    "pub fn by_ref_param(v: &Alias) {\n",
                    "    v.work();\n",
                    "}\n",
                    "pub fn by_let_binding() {\n",
                    "    let a: Alias = make_alias();\n",
                    "    a.work();\n",
                    "    let b = Alias::make();\n",
                    "    b.work();\n",
                    "}\n",
                    "pub fn by_return_type() {\n",
                    "    make_alias().work();\n",
                    "}\n",
                    "pub fn by_dyn_trait(t: &dyn AliasTr, boxed: Box<dyn AliasTr>) {\n",
                    "    t.ping();\n",
                    "    boxed.ping();\n",
                    "    make_dyn().ping();\n",
                    "}\n",
                    "pub fn by_non_colliding_alias(r: Renamed) {\n",
                    "    r.work();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    for (src_fn, expected_tgt, expected_recv) in [
        ("by_param", "Real.work", "Real"),
        ("by_ref_param", "Real.work", "Real"),
        ("by_let_binding", "Real.work", "Real"),
        ("by_return_type", "Real.work", "Real"),
        ("by_dyn_trait", "RealTr.ping", "RealTr"),
        ("by_non_colliding_alias", "OnlyReal.work", "OnlyReal"),
    ] {
        let matched: Vec<_> = caller
            .relationships
            .iter()
            .filter(|r| {
                r.source_symbol == src_fn
                    && r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == expected_tgt
            })
            .collect();
        assert!(
            !matched.is_empty(),
            "{src_fn} must emit {expected_tgt}: {:?}",
            caller.relationships
        );
        for r in matched {
            assert_eq!(r.target_file.as_deref(), Some("src/defs.rs"), "{r:?}");
            assert_eq!(
                r.annotations.get("receiver_type"),
                Some(&Value::String(expected_recv.to_owned())),
                "{r:?}"
            );
        }
        assert!(
            !caller.relationships.iter().any(|r| {
                r.source_symbol == src_fn
                    && r.relationship_type == RelationshipType::Calls
                    && matches!(
                        r.target_symbol.as_str(),
                        "Alias.work" | "AliasTr.ping" | "Renamed.work"
                    )
            }),
            "{src_fn} must not emit alias name in target_symbol: {:?}",
            caller.relationships
        );
    }
    let let_count = caller
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "by_let_binding"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Real.work"
                && r.target_file.as_deref() == Some("src/defs.rs")
        })
        .count();
    assert_eq!(let_count, 2, "{:?}", caller.relationships);
    let dyn_count = caller
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "by_dyn_trait"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "RealTr.ping"
                && r.target_file.as_deref() == Some("src/defs.rs")
        })
        .count();
    assert_eq!(dyn_count, 3, "{:?}", caller.relationships);
}

#[test]
fn ancestor_glob_propagates_private_traits_and_globs_without_leaking_to_siblings() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"anc_vis\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\next_dep = \"0.1\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod types;\n",
                    "pub mod traits;\n",
                    "pub mod pub_traits;\n",
                    "pub mod holder_own;\n",
                    "pub mod holder_use;\n",
                    "pub mod holder_neg;\n",
                    "pub mod holder_glob;\n",
                    "pub mod holder_ext;\n",
                    "pub mod sibling;\n",
                    "pub mod child_use;\n",
                    "pub mod child_ext;\n",
                    "pub mod child_glob;\n",
                    "pub mod sub;\n",
                    "trait RootPrivTr { fn root_priv(self) where Self: Sized; }\n",
                    "use crate::traits::RootHiddenTr;\n",
                    "use crate::pub_traits::*;\n",
                ),
            ),
            (
                "src/types.rs",
                concat!(
                    "#[derive(Copy, Clone)]\n",
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn custom(&self) {}\n",
                    "    pub fn from_use(&self) {}\n",
                    "    pub fn neg(&self) {}\n",
                    "    pub fn from_priv_glob(&self) {}\n",
                    "    pub fn from_ext_glob(&self) {}\n",
                    "    pub fn root_priv(&self) {}\n",
                    "    pub fn from_root_use(&self) {}\n",
                    "    pub fn unrelated(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/traits.rs",
                concat!(
                    "pub trait HiddenTr { fn from_use(self) where Self: Sized; }\n",
                    "pub trait RootHiddenTr { fn from_root_use(self) where Self: Sized; }\n",
                ),
            ),
            (
                "src/pub_traits.rs",
                "pub trait GlobPubTr { fn from_priv_glob(self) where Self: Sized; }\n",
            ),
            (
                "src/holder_own/mod.rs",
                concat!(
                    "pub mod child;\n",
                    "trait PrivTr { fn custom(self) where Self: Sized; }\n",
                ),
            ),
            (
                "src/holder_own/child.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_own(s: S) {\n",
                    "    s.custom();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
            (
                "src/holder_use/mod.rs",
                concat!("pub mod child;\n", "use crate::traits::HiddenTr;\n",),
            ),
            (
                "src/holder_use/child.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_use(s: S) {\n",
                    "    s.from_use();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
            (
                "src/holder_neg/mod.rs",
                concat!("pub mod child;\n", "use std::ops::Neg;\n",),
            ),
            (
                "src/holder_neg/child.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_neg(s: S) {\n",
                    "    s.neg();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
            (
                "src/holder_glob/mod.rs",
                concat!("pub mod child;\n", "use crate::pub_traits::*;\n",),
            ),
            (
                "src/holder_glob/child.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_glob(s: S) {\n",
                    "    s.from_priv_glob();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
            (
                "src/holder_ext/mod.rs",
                concat!("pub mod child;\n", "use ext_dep::*;\n",),
            ),
            (
                "src/holder_ext/child.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_ext(s: S) {\n",
                    "    s.from_ext_glob();\n",
                    "}\n",
                ),
            ),
            (
                "src/child_use.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_root_items(s: S) {\n",
                    "    s.root_priv();\n",
                    "    s.from_root_use();\n",
                    "    s.from_priv_glob();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
            (
                "src/child_ext.rs",
                concat!(
                    "use crate::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_via_crate_glob(s: S) {\n",
                    "    s.root_priv();\n",
                    "    s.from_root_use();\n",
                    "}\n",
                ),
            ),
            (
                "src/child_glob.rs",
                concat!(
                    "use crate::pub_traits::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_direct_pub_glob(s: S) {\n",
                    "    s.from_priv_glob();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
            ("src/sub/mod.rs", "pub mod deep;\nuse super::*;\n"),
            (
                "src/sub/deep.rs",
                concat!(
                    "use super::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_nested_super(s: S) {\n",
                    "    s.root_priv();\n",
                    "    s.from_root_use();\n",
                    "    s.from_priv_glob();\n",
                    "}\n",
                    "pub fn call_nested_crate(s: S) {\n",
                    "    use crate::*;\n",
                    "    s.root_priv();\n",
                    "}\n",
                ),
            ),
            (
                "src/sibling.rs",
                concat!(
                    "use crate::holder_own::*;\n",
                    "use crate::holder_use::*;\n",
                    "use crate::holder_neg::*;\n",
                    "use crate::holder_glob::*;\n",
                    "use crate::types::S;\n",
                    "pub fn call_sibling(s: S) {\n",
                    "    s.custom();\n",
                    "    s.from_use();\n",
                    "    s.neg();\n",
                    "    s.from_priv_glob();\n",
                    "    s.unrelated();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_eq!(
        find_call(&out["src/holder_own/child.rs"], "call_own", "s.custom").target_file,
        None
    );
    assert_eq!(
        find_call(&out["src/holder_own/child.rs"], "call_own", "S.unrelated")
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );
    assert_eq!(
        find_call(&out["src/holder_use/child.rs"], "call_use", "s.from_use").target_file,
        None
    );
    assert_eq!(
        find_call(&out["src/holder_use/child.rs"], "call_use", "S.unrelated")
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );
    assert_eq!(
        find_call(&out["src/holder_neg/child.rs"], "call_neg", "s.neg").target_file,
        None
    );
    assert_eq!(
        find_call(&out["src/holder_neg/child.rs"], "call_neg", "S.unrelated")
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );
    assert_eq!(
        find_call(
            &out["src/holder_glob/child.rs"],
            "call_glob",
            "s.from_priv_glob"
        )
        .target_file,
        None
    );
    assert_eq!(
        find_call(&out["src/holder_glob/child.rs"], "call_glob", "S.unrelated")
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );
    assert_eq!(
        find_call(
            &out["src/holder_ext/child.rs"],
            "call_ext",
            "s.from_ext_glob"
        )
        .target_file,
        None
    );

    let child_use = &out["src/child_use.rs"];
    for target in ["s.root_priv", "s.from_root_use", "s.from_priv_glob"] {
        let rel = find_call(child_use, "call_root_items", target);
        assert_eq!(rel.target_file, None, "child_use {target}: {rel:?}");
    }
    assert_eq!(
        find_call(child_use, "call_root_items", "S.unrelated")
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );

    let child_ext = &out["src/child_ext.rs"];
    for target in ["s.root_priv", "s.from_root_use"] {
        let rel = find_call(child_ext, "call_via_crate_glob", target);
        assert_eq!(rel.target_file, None, "child_ext {target}: {rel:?}");
    }

    let deep = &out["src/sub/deep.rs"];
    for (fn_name, target) in [
        ("call_nested_super", "s.root_priv"),
        ("call_nested_super", "s.from_root_use"),
        ("call_nested_super", "s.from_priv_glob"),
        ("call_nested_crate", "s.root_priv"),
    ] {
        let rel = find_call(deep, fn_name, target);
        assert_eq!(rel.target_file, None, "deep {fn_name} {target}: {rel:?}");
    }

    let child_glob = &out["src/child_glob.rs"];
    assert_eq!(
        find_call(child_glob, "call_direct_pub_glob", "s.from_priv_glob").target_file,
        None
    );
    assert_eq!(
        find_call(child_glob, "call_direct_pub_glob", "S.unrelated")
            .target_file
            .as_deref(),
        Some("src/types.rs")
    );

    let sibling = &out["src/sibling.rs"];
    for target in [
        "S.custom",
        "S.from_use",
        "S.neg",
        "S.from_priv_glob",
        "S.unrelated",
    ] {
        let rel = find_call(sibling, "call_sibling", target);
        assert_eq!(
            rel.target_file.as_deref(),
            Some("src/types.rs"),
            "sibling must not inherit holder's private {target}: {rel:?}"
        );
    }
}

#[test]
fn std_module_globs_and_exact_size_iterator_len_guard_dispatch() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"std_globs\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod prelude_facade {\n",
                    "    pub use std::io::prelude::*;\n",
                    "}\n",
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn read(&self) {}\n",
                    "    pub fn neg(&self) {}\n",
                    "    pub fn custom(&self) {}\n",
                    "}\n",
                    "pub fn with_io_prelude(s: S) {\n",
                    "    use std::io::prelude::*;\n",
                    "    s.read();\n",
                    "    s.custom();\n",
                    "}\n",
                    "pub fn with_io_glob(s: S) {\n",
                    "    use std::io::*;\n",
                    "    s.read();\n",
                    "}\n",
                    "pub fn with_ops_glob(s: S) {\n",
                    "    use std::ops::*;\n",
                    "    s.neg();\n",
                    "}\n",
                    "pub fn with_facade_prelude(s: S) {\n",
                    "    use crate::prelude_facade::*;\n",
                    "    s.read();\n",
                    "}\n",
                    "pub struct Counter;\n",
                    "impl Counter {\n",
                    "    pub fn len(&self) -> usize { 0 }\n",
                    "    pub fn count(&self) -> usize { 0 }\n",
                    "}\n",
                    "pub struct MutCounter;\n",
                    "impl MutCounter {\n",
                    "    pub fn len(&mut self) -> usize { 0 }\n",
                    "}\n",
                    "pub fn test_prelude_len_and_count(\n",
                    "    c: Counter,\n",
                    "    r_c: &Counter,\n",
                    "    r_mut_c: &mut Counter,\n",
                    "    mut m_c: MutCounter,\n",
                    ") {\n",
                    "    c.len();\n",
                    "    r_c.len();\n",
                    "    r_mut_c.len();\n",
                    "    m_c.len();\n",
                    "    c.count();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib = &out["src/lib.rs"];
    for (fn_name, target) in [
        ("with_io_prelude", "s.read"),
        ("with_io_prelude", "s.custom"),
        ("with_io_glob", "s.read"),
        ("with_ops_glob", "s.neg"),
        ("with_facade_prelude", "s.read"),
        ("test_prelude_len_and_count", "r_mut_c.len"),
        ("test_prelude_len_and_count", "m_c.len"),
        ("test_prelude_len_and_count", "c.count"),
    ] {
        let rel = find_call(lib, fn_name, target);
        assert_eq!(rel.target_file, None, "{fn_name} {target}: {rel:?}");
    }
    let resolved_counter_lens: Vec<_> = lib
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "test_prelude_len_and_count"
                && r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Counter.len"
                && r.target_file.as_deref() == Some("src/lib.rs")
        })
        .collect();
    assert_eq!(
        resolved_counter_lens.len(),
        2,
        "c.len and r_c.len must resolve while r_mut_c.len stays unlinked: {:?}",
        lib.relationships
    );
}

#[test]
fn dispatch_visibility_and_step_zero_mutation_pins() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"vis_pins\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\next_dep = \"0.1\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod mod_ext_glob;\n",
                    "pub mod mod_opaque_macro;\n",
                    "pub mod mod_macro_trait;\n",
                    "pub mod other_trait_mod;\n",
                    "pub mod macro_trait_mod;\n",
                    "pub mod mod_ws_macro_body;\n",
                    "pub mod tr_def;\n",
                    "pub mod mod_outer_scope;\n",
                    "pub mod competing_shared;\n",
                    "pub mod mod_constrained;\n",
                    "pub mod competing_unproven;\n",
                    "pub mod mod_unproven_layers;\n",
                    "pub mod mod_unknown_inherent;\n",
                    "pub mod reexport_inner_glob;\n",
                    "pub mod reexport_facade_glob;\n",
                    "pub mod reexport_inner_named;\n",
                    "pub mod reexport_facade_named;\n",
                    "pub mod mod_reexport_caller;\n",
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn custom(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/mod_ext_glob.rs",
                concat!(
                    "use crate::S;\n",
                    "pub fn with_glob(s: S) {\n",
                    "    use ext_dep::*;\n",
                    "    s.custom();\n",
                    "}\n",
                    "pub fn without_glob(s: S) {\n",
                    "    s.custom();\n",
                    "}\n",
                ),
            ),
            (
                "src/mod_opaque_macro.rs",
                concat!(
                    "use crate::S;\n",
                    "pub fn with_macro(s: S) {\n",
                    "    ext_dep::gen_stuff!();\n",
                    "    s.custom();\n",
                    "}\n",
                ),
            ),
            (
                "src/mod_macro_trait.rs",
                concat!(
                    "use crate::S;\n",
                    "macro_rules! def_hidden_tr {\n",
                    "    () => {\n",
                    "        trait HiddenTr { fn custom(&self); }\n",
                    "    };\n",
                    "}\n",
                    "pub fn with_macro_trait_name(s: S) {\n",
                    "    s.custom();\n",
                    "}\n",
                ),
            ),
            (
                "src/other_trait_mod.rs",
                "pub trait UnrelatedTrait {\n    fn custom(&self);\n}\n",
            ),
            (
                "src/macro_trait_mod.rs",
                "pub trait MacroBodyTrait {\n    ext_dep::gen_methods!();\n}\n",
            ),
            (
                "src/mod_ws_macro_body.rs",
                concat!(
                    "use crate::S;\n",
                    "use crate::macro_trait_mod::MacroBodyTrait;\n",
                    "pub fn with_macro_body_trait(s: S) {\n",
                    "    s.custom();\n",
                    "}\n",
                ),
            ),
            (
                "src/tr_def.rs",
                "pub trait OuterTrait {\n    fn custom(self) where Self: Sized;\n}\n",
            ),
            (
                "src/mod_outer_scope.rs",
                concat!(
                    "use crate::S;\n",
                    "use crate::tr_def::OuterTrait;\n",
                    "pub fn nested_block_sees_outer(s: S) {\n",
                    "    if true {\n",
                    "        {\n",
                    "            struct InnerDummy;\n",
                    "            s.custom();\n",
                    "        }\n",
                    "    }\n",
                    "}\n",
                    "pub fn nested_block_sees_block_use(s: S) {\n",
                    "    use crate::tr_def::OuterTrait;\n",
                    "    if true {\n",
                    "        {\n",
                    "            struct InnerDummy;\n",
                    "            s.custom();\n",
                    "        }\n",
                    "    }\n",
                    "}\n",
                ),
            ),
            (
                "src/competing_shared.rs",
                "pub trait CompetingShared {\n    fn custom(&self);\n}\n",
            ),
            (
                "src/mod_constrained.rs",
                concat!(
                    "use crate::competing_shared::CompetingShared;\n",
                    "pub struct Boxed<T>(pub T);\n",
                    "pub trait Marker {}\n",
                    "impl<T: Marker> Boxed<T> {\n",
                    "    pub fn custom(&self) {}\n",
                    "}\n",
                    "pub fn call_constrained(r: &Boxed<u32>, owned: Boxed<u32>) {\n",
                    "    r.custom();\n",
                    "    owned.custom();\n",
                    "}\n",
                ),
            ),
            (
                "src/competing_unproven.rs",
                "pub trait Competing {\n    fn take_it(&self);\n    fn read_it(&self);\n}\n",
            ),
            (
                "src/mod_unproven_layers.rs",
                concat!(
                    "use crate::competing_unproven::Competing;\n",
                    "#[derive(Copy, Clone)]\n",
                    "pub struct Item;\n",
                    "impl Item {\n",
                    "    pub fn take_it(self) {}\n",
                    "    pub fn read_it(&self) {}\n",
                    "}\n",
                    "pub fn make_items() -> Vec<Item> {\n",
                    "    Vec::new()\n",
                    "}\n",
                    "pub fn call_unproven() {\n",
                    "    for x in make_items() {\n",
                    "        x.take_it();\n",
                    "        x.read_it();\n",
                    "    }\n",
                    "}\n",
                ),
            ),
            (
                "src/mod_unknown_inherent.rs",
                concat!(
                    "pub struct GenericBox<T>(pub T);\n",
                    "impl<T> GenericBox<T> {\n",
                    "    pub fn custom(&self) {}\n",
                    "}\n",
                    "impl<T> GenericBox<Box<T>> {\n",
                    "    pub fn other(&self) {}\n",
                    "}\n",
                    "pub fn call_with_unknown_impl(r: &GenericBox<u32>, owned: GenericBox<u32>) {\n",
                    "    r.custom();\n",
                    "    owned.custom();\n",
                    "    GenericBox::<u32>::custom(&owned);\n",
                    "}\n",
                ),
            ),
            ("src/reexport_inner_glob.rs", "pub use ext_dep::*;\n"),
            (
                "src/reexport_facade_glob.rs",
                "pub use crate::reexport_inner_glob::*;\n",
            ),
            (
                "src/reexport_inner_named.rs",
                "pub use ext_dep::SomeUnknownTrait;\n",
            ),
            (
                "src/reexport_facade_named.rs",
                "pub use crate::reexport_inner_named::*;\n",
            ),
            (
                "src/mod_reexport_caller.rs",
                concat!(
                    "use crate::S;\n",
                    "pub fn call_via_glob_reexport(s: S) {\n",
                    "    use crate::reexport_facade_glob::*;\n",
                    "    s.custom();\n",
                    "}\n",
                    "pub fn call_via_named_glob_reexport(s: S) {\n",
                    "    use crate::reexport_facade_named::*;\n",
                    "    s.custom();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_eq!(
        find_call(&out["src/mod_ext_glob.rs"], "with_glob", "s.custom").target_file,
        None
    );
    assert_eq!(
        find_call(&out["src/mod_ext_glob.rs"], "without_glob", "S.custom")
            .target_file
            .as_deref(),
        Some("src/lib.rs")
    );
    assert_eq!(
        find_call(&out["src/mod_opaque_macro.rs"], "with_macro", "s.custom").target_file,
        None
    );
    assert_eq!(
        find_call(
            &out["src/mod_macro_trait.rs"],
            "with_macro_trait_name",
            "s.custom"
        )
        .target_file,
        None
    );
    assert_eq!(
        find_call(
            &out["src/mod_ws_macro_body.rs"],
            "with_macro_body_trait",
            "s.custom"
        )
        .target_file,
        None
    );
    assert_eq!(
        find_call(
            &out["src/mod_outer_scope.rs"],
            "nested_block_sees_outer",
            "s.custom"
        )
        .target_file,
        None
    );
    assert_eq!(
        find_call(
            &out["src/mod_outer_scope.rs"],
            "nested_block_sees_block_use",
            "s.custom"
        )
        .target_file,
        None
    );

    let constrained_calls: Vec<_> = out["src/mod_constrained.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "call_constrained" && r.relationship_type == RelationshipType::Calls
        })
        .collect();
    assert_eq!(constrained_calls.len(), 2, "{constrained_calls:?}");
    for r in constrained_calls {
        assert_eq!(r.target_file, None, "constrained must stay unlinked: {r:?}");
    }

    for tgt in ["x.take_it", "x.read_it"] {
        let rel = find_call(&out["src/mod_unproven_layers.rs"], "call_unproven", tgt);
        assert_eq!(rel.target_file, None, "unproven {tgt}: {rel:?}");
    }

    let unknown_calls: Vec<_> = out["src/mod_unknown_inherent.rs"]
        .relationships
        .iter()
        .filter(|r| {
            r.source_symbol == "call_with_unknown_impl"
                && r.relationship_type == RelationshipType::Calls
        })
        .collect();
    assert_eq!(unknown_calls.len(), 3, "{unknown_calls:?}");
    for r in unknown_calls {
        assert_eq!(r.target_file, None, "unknown inherent impl: {r:?}");
    }

    for fn_name in ["call_via_glob_reexport", "call_via_named_glob_reexport"] {
        let rel = find_call(&out["src/mod_reexport_caller.rs"], fn_name, "s.custom");
        assert_eq!(rel.target_file, None, "{fn_name}: {rel:?}");
    }
}

fn assert_has_target_symbol(res: &ParseResult, expected: &str) {
    assert!(
        res.symbols
            .iter()
            .any(|s| s.full_name.as_deref() == Some(expected) || s.name == expected),
        "missing symbol {expected} in {}; present: {:?}",
        res.file_path,
        res.symbols
            .iter()
            .map(|s| s.full_name.as_deref().unwrap_or(s.name.as_str()))
            .collect::<Vec<_>>()
    );
}

#[test]
fn rust_impl_on_type_alias_targets_alias_symbol_and_avoids_same_file_real_collision() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"alias_impl_targets\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod a;\npub mod b;\npub mod caller;\n"),
            (
                "src/a.rs",
                concat!(
                    "use std::marker::PhantomData;\n",
                    "pub struct Real;\n",
                    "pub struct Gen<T = u8>(pub PhantomData<T>);\n",
                    "pub type SmallGen = Gen<u8>;\n",
                    "impl SmallGen {\n",
                    "    pub fn alias_new() -> u8 { 1 }\n",
                    "    pub fn alias_method(&self) -> u8 { 1 }\n",
                    "}\n",
                ),
            ),
            (
                "src/b.rs",
                concat!(
                    "pub type Alias = crate::a::Real;\n",
                    "impl Alias {\n",
                    "    pub fn make() -> crate::a::Real { crate::a::Real }\n",
                    "    pub fn work(&self) {}\n",
                    "}\n",
                    "pub struct Real;\n",
                    "impl Real {\n",
                    "    pub fn make() -> Real { Real }\n",
                    "    pub fn work(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::a::{Gen, Real as CrateReal, SmallGen};\n",
                    "use crate::b::Alias;\n",
                    "pub fn call_alias_assoc_and_method(r: CrateReal) {\n",
                    "    let _ = Alias::make();\n",
                    "    let _ = CrateReal::make();\n",
                    "    r.work();\n",
                    "}\n",
                    "pub fn call_generic_alias(g: &Gen<u8>) {\n",
                    "    let _ = SmallGen::alias_new();\n",
                    "    let _ = Gen::<u8>::alias_new();\n",
                    "    g.alias_method();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let a_file = &out["src/a.rs"];
    let b_file = &out["src/b.rs"];
    let caller = &out["src/caller.rs"];
    for (src_fn, tgt_sym, expected_file, expected_recv, tgt_res, expected_count) in [
        (
            "call_alias_assoc_and_method",
            "Alias.make",
            "src/b.rs",
            "Real",
            b_file,
            2usize,
        ),
        (
            "call_alias_assoc_and_method",
            "Alias.work",
            "src/b.rs",
            "Real",
            b_file,
            1usize,
        ),
        (
            "call_generic_alias",
            "SmallGen.alias_new",
            "src/a.rs",
            "Gen",
            a_file,
            2usize,
        ),
        (
            "call_generic_alias",
            "SmallGen.alias_method",
            "src/a.rs",
            "Gen",
            a_file,
            1usize,
        ),
    ] {
        assert_has_target_symbol(tgt_res, tgt_sym);
        let matched: Vec<_> = caller
            .relationships
            .iter()
            .filter(|r| {
                r.source_symbol == src_fn
                    && r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == tgt_sym
            })
            .collect();
        assert_eq!(
            matched.len(),
            expected_count,
            "{src_fn} -> {tgt_sym}: {:?}",
            caller.relationships
        );
        for rel in matched {
            assert_eq!(rel.target_file.as_deref(), Some(expected_file), "{rel:?}");
            assert_eq!(
                rel.annotations.get("receiver_type"),
                Some(&Value::String(expected_recv.to_owned())),
                "{rel:?}"
            );
        }
    }
    assert!(
        !caller.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && matches!(
                    r.target_symbol.as_str(),
                    "Real.make" | "Real.work" | "Gen.alias_new" | "Gen.alias_method"
                )
        }),
        "calls to alias impls must emit alias owner symbols, not real type names: {:?}",
        caller.relationships
    );
}

#[derive(Copy, Clone)]
enum AncestorGlobShape {
    PrivateNames,
    PrivateTraits,
    PubUse,
    ChildFiles,
}

fn measure_ancestor_glob_scale(shape: AncestorGlobShape, n: usize) -> (std::time::Duration, usize) {
    let mut owned: Vec<(String, String)> = vec![(
        "Cargo.toml".to_owned(),
        "[package]\nname = \"anc_scale\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\next = \"0.1\"\n".to_owned(),
    )];
    match shape {
        AncestorGlobShape::PrivateNames => {
            let mut lib = String::from("pub struct S;\nimpl S { pub fn own(&self) {} }\n");
            for i in 0..n {
                let _ = writeln!(lib, "use ext::Item{i};");
            }
            for i in 0..n {
                let _ = writeln!(
                    lib,
                    "pub mod c{i} {{ use super::*; pub fn f(s: &crate::S) {{ s.own(); }} }}"
                );
            }
            owned.push(("src/lib.rs".to_owned(), lib));
        }
        AncestorGlobShape::PrivateTraits => {
            let mut lib =
                String::from("pub struct S;\nimpl S { pub fn tm0(&self) {} }\npub mod outside;\n");
            for i in 0..n {
                let _ = writeln!(lib, "trait Tr{i} {{ fn tm{i}(self); }}");
            }
            for i in 0..n {
                let _ = writeln!(
                    lib,
                    "pub mod c{i} {{ use super::*; pub fn f(s: crate::S) {{ s.tm0(); }} }}"
                );
            }
            owned.push(("src/lib.rs".to_owned(), lib));
            owned.push((
                "src/outside.rs".to_owned(),
                "pub fn call_outside(s: crate::S) {\n    s.tm0();\n}\n".to_owned(),
            ));
        }
        AncestorGlobShape::PubUse => {
            let mut src_mod = String::new();
            for i in 0..n {
                let _ = writeln!(src_mod, "pub use ext::PubExt{i};");
                let _ = writeln!(src_mod, "pub trait PT{i} {{ fn pm{i}(self); }}");
            }
            owned.push(("src/src_mod.rs".to_owned(), src_mod));
            let mut lib = String::from(
                "pub struct S;\nimpl S { pub fn pm0(&self) {} }\npub mod src_mod;\npub mod other { pub fn call_other(s: crate::S) { s.pm0(); } }\n",
            );
            for i in 0..n {
                let _ = writeln!(
                    lib,
                    "pub mod c{i} {{ pub use crate::src_mod::*; pub fn f() {{}} }}"
                );
            }
            lib.push_str(
                "pub mod consumer { use super::c0::*; pub fn g(s: crate::S) { s.pm0(); } }\n",
            );
            owned.push(("src/lib.rs".to_owned(), lib));
        }
        AncestorGlobShape::ChildFiles => {
            let mut lib =
                String::from("pub struct S;\nimpl S { pub fn fm0(&self) {} }\npub mod outside;\n");
            for i in 0..n {
                let _ = writeln!(lib, "use ext::FExt{i};");
                let _ = writeln!(lib, "trait FT{i} {{ fn fm{i}(self); }}");
                let _ = writeln!(lib, "pub mod f{i};");
            }
            owned.push(("src/lib.rs".to_owned(), lib));
            owned.push((
                "src/outside.rs".to_owned(),
                "pub fn call_outside(s: crate::S) {\n    s.fm0();\n}\n".to_owned(),
            ));
            for i in 0..n {
                owned.push((
                    format!("src/f{i}.rs"),
                    "use super::*;\npub fn run(s: crate::S) {\n    s.fm0();\n}\n".to_owned(),
                ));
            }
        }
    }
    let borrowed: Vec<(&str, &str)> = owned
        .iter()
        .map(|(k, v)| (k.as_str(), v.as_str()))
        .collect();
    let started = Instant::now();
    let out = parse_rust_repo(&borrowed, ParseOptions::ekg_v2());
    let elapsed = started.elapsed();
    let steps = elitea_code_parsers::rust_lang::last_link_work_steps();

    let lib = &out["src/lib.rs"];
    match shape {
        AncestorGlobShape::PrivateNames => {
            assert_eq!(
                find_call(lib, "f", "S.own").target_file.as_deref(),
                Some("src/lib.rs")
            );
        }
        AncestorGlobShape::PrivateTraits => {
            assert_eq!(find_call(lib, "f", "s.tm0").target_file, None);
            assert_eq!(
                find_call(&out["src/outside.rs"], "call_outside", "S.tm0")
                    .target_file
                    .as_deref(),
                Some("src/lib.rs")
            );
        }
        AncestorGlobShape::PubUse => {
            assert_eq!(find_call(lib, "g", "s.pm0").target_file, None);
            assert_eq!(
                find_call(lib, "call_other", "S.pm0").target_file.as_deref(),
                Some("src/lib.rs")
            );
        }
        AncestorGlobShape::ChildFiles => {
            assert_eq!(
                find_call(&out["src/f0.rs"], "run", "s.fm0").target_file,
                None
            );
            assert_eq!(
                find_call(&out["src/outside.rs"], "call_outside", "S.fm0")
                    .target_file
                    .as_deref(),
                Some("src/lib.rs")
            );
        }
    }
    (elapsed, steps)
}

fn assert_ancestor_glob_scales(shape: AncestorGlobShape, label: &str) {
    let _ = measure_ancestor_glob_scale(shape, 20);
    let (elapsed_500, steps_500) = measure_ancestor_glob_scale(shape, 500);
    let (elapsed_2000, steps_2000) = measure_ancestor_glob_scale(shape, 2_000);
    let step_ratio_x100 = (steps_2000.saturating_mul(100)) / steps_500.max(1);
    assert!(
        steps_500 > 0 && steps_2000 > steps_500,
        "{label}: unexpected step counts s500={steps_500} s2000={steps_2000}"
    );
    assert!(
        step_ratio_x100 <= 650,
        "{label}: expected linear scaling from n=500 to n=2000 (ratio={step_ratio_x100}%, s500={steps_500}, s2000={steps_2000})"
    );
    let max_ms = if cfg!(debug_assertions) {
        12_000
    } else {
        3_000
    };
    assert!(
        elapsed_2000.as_millis() <= max_ms,
        "{label}: n=2000 took {} ms (budget {max_ms} ms; n=500 took {} ms)",
        elapsed_2000.as_millis(),
        elapsed_500.as_millis()
    );
}

#[test]
fn rust_ancestor_glob_private_names_scale_linearly() {
    assert_ancestor_glob_scales(AncestorGlobShape::PrivateNames, "private_names");
}

#[test]
fn rust_ancestor_glob_private_traits_scale_linearly() {
    assert_ancestor_glob_scales(AncestorGlobShape::PrivateTraits, "private_traits");
}

#[test]
fn rust_ancestor_glob_pub_use_scale_linearly() {
    assert_ancestor_glob_scales(AncestorGlobShape::PubUse, "pub_use");
}

#[test]
fn rust_ancestor_glob_child_files_scale_linearly() {
    assert_ancestor_glob_scales(AncestorGlobShape::ChildFiles, "child_files");
}

#[test]
fn rust_arbitrary_ref_arc_self_receiver_only_matches_borrowed_arc() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"ref_arc_pin\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod defs;\npub mod caller;\n"),
            (
                "src/defs.rs",
                concat!(
                    "use std::sync::Arc;\n",
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn m(self: &Arc<Self>) {}\n",
                    "}\n",
                    "pub trait Tr {\n",
                    "    fn m(self);\n",
                    "}\n",
                    "impl Tr for Arc<S> {\n",
                    "    fn m(self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use std::sync::Arc;\n",
                    "use crate::defs::{S, Tr};\n",
                    "pub fn call_owned_arc(owned: Arc<S>) {\n",
                    "    owned.m();\n",
                    "}\n",
                    "pub fn call_borrowed_arc(borrowed: &Arc<S>) {\n",
                    "    borrowed.m();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    assert_eq!(
        find_call(caller, "call_owned_arc", "owned.m").target_file,
        None
    );
    let borrowed = find_call(caller, "call_borrowed_arc", "S.m");
    assert_eq!(borrowed.target_file.as_deref(), Some("src/defs.rs"));
    assert_eq!(
        borrowed.annotations.get("receiver_type"),
        Some(&Value::String("S".to_owned()))
    );
    assert_has_target_symbol(&out["src/defs.rs"], "S.m");
}

#[test]
fn rust_wrapper_methods_do_not_dispatch_to_inner_type() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"wrapper_methods_pin\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod defs;\npub mod caller;\n"),
            (
                "src/defs.rs",
                concat!(
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn custom(&self) {}\n",
                    "    pub fn is_some(&self) {}\n",
                    "    pub fn is_ok(&self) {}\n",
                    "    pub fn unwrap(&self) {}\n",
                    "    pub fn lock(&self) {}\n",
                    "    pub fn borrow(&self) {}\n",
                    "    pub fn clone(&self) {}\n",
                    "    pub fn into_inner(&self) {}\n",
                    "    pub fn ping(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use std::cell::RefCell;\n",
                    "use std::sync::{Arc, Mutex};\n",
                    "use crate::defs::S;\n",
                    "fn get_opts() -> Vec<Option<S>> { todo!() }\n",
                    "fn get_res() -> Vec<Result<S, ()>> { todo!() }\n",
                    "fn get_locks() -> Vec<Mutex<S>> { todo!() }\n",
                    "fn get_cells() -> Vec<RefCell<S>> { todo!() }\n",
                    "pub fn option_result_lock_cell_unproven_layers() {\n",
                    "    for o in get_opts() {\n",
                    "        o.custom();\n",
                    "        let _ = o.is_some();\n",
                    "    }\n",
                    "    for r in get_res() {\n",
                    "        r.custom();\n",
                    "        let _ = r.is_ok();\n",
                    "    }\n",
                    "    for m in get_locks() {\n",
                    "        m.custom();\n",
                    "        let _ = m.lock();\n",
                    "    }\n",
                    "    for c in get_cells() {\n",
                    "        c.custom();\n",
                    "        let _ = c.borrow();\n",
                    "    }\n",
                    "    for o in get_opts() {\n",
                    "        o.unwrap().ping();\n",
                    "    }\n",
                    "}\n",
                    "pub fn lock_result_guard_methods() {\n",
                    "    for m in get_locks() {\n",
                    "        let _ = m.lock().unwrap();\n",
                    "        let _ = m.lock().is_ok();\n",
                    "    }\n",
                    "    for m in get_locks() {\n",
                    "        m.lock().unwrap().ping();\n",
                    "    }\n",
                    "}\n",
                    "pub fn smart_ptr_and_guard_blanket_methods(a: Arc<S>, b: Box<S>, m: Mutex<S>) {\n",
                    "    let _ = a.clone();\n",
                    "    let _ = b.clone();\n",
                    "    let _ = a.into_inner();\n",
                    "    let g = m.lock().unwrap();\n",
                    "    let _ = g.clone();\n",
                    "    a.ping();\n",
                    "    b.ping();\n",
                    "    g.ping();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let defs = &out["src/defs.rs"];
    let caller = &out["src/caller.rs"];
    assert_has_target_symbol(defs, "S.ping");

    let assert_wrapper_fn =
        |src_fn: &str, expected_unlinked_total: usize, expected_pings: usize| {
            let calls: Vec<_> = caller
                .relationships
                .iter()
                .filter(|r| {
                    r.source_symbol == src_fn
                        && r.relationship_type == RelationshipType::Calls
                        && r.annotations.get("is_method_call") == Some(&Value::Bool(true))
                })
                .collect();
            let linked_pings: Vec<_> = calls
                .iter()
                .copied()
                .filter(|r| r.target_symbol == "S.ping")
                .collect();
            assert_eq!(linked_pings.len(), expected_pings, "{src_fn}: {calls:?}");
            for rel in linked_pings {
                assert_eq!(rel.target_file.as_deref(), Some("src/defs.rs"), "{rel:?}");
                assert_eq!(
                    rel.annotations.get("receiver_type"),
                    Some(&Value::String("S".to_owned())),
                    "{rel:?}"
                );
            }
            let non_ping: Vec<_> = calls
                .iter()
                .copied()
                .filter(|r| r.target_symbol != "S.ping")
                .collect();
            assert_eq!(
                non_ping.len(),
                expected_unlinked_total,
                "{src_fn} non-ping calls: {calls:?}"
            );
            for rel in non_ping {
                assert_eq!(
                    rel.target_file, None,
                    "{src_fn} wrapper call must stay unlinked: {rel:?}"
                );
            }
        };

    assert_wrapper_fn("option_result_lock_cell_unproven_layers", 9, 1);
    assert_wrapper_fn("lock_result_guard_methods", 6, 1);
    assert_wrapper_fn("smart_ptr_and_guard_blanket_methods", 6, 3);
}

#[test]
fn rust_external_use_path_head_does_not_prove_non_trait_repo_wide() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"path_head_proof\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\next_dep = \"0.1\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod defs;\npub mod path_head_only;\npub mod caller_unknown;\npub mod strict_type_use;\npub mod caller_proven;\n",
            ),
            (
                "src/defs.rs",
                concat!(
                    "use std::marker::PhantomData;\n",
                    "pub trait Mk {}\n",
                    "pub struct Con<T>(pub PhantomData<T>);\n",
                    "impl<T: Mk> Con<T> {\n",
                    "    pub fn act(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/path_head_only.rs",
                concat!(
                    "use ext_dep::MaybeTrait;\n",
                    "pub fn use_head() {\n",
                    "    let _ = MaybeTrait::make();\n",
                    "}\n",
                ),
            ),
            (
                "src/caller_unknown.rs",
                concat!(
                    "use ext_dep::MaybeTrait;\n",
                    "use crate::defs::Con;\n",
                    "pub fn call_with_unproven(c: &Con<u8>) {\n",
                    "    c.act();\n",
                    "}\n",
                ),
            ),
            (
                "src/strict_type_use.rs",
                concat!(
                    "use ext_dep::ProvenType;\n",
                    "pub fn takes(_: ProvenType) {}\n",
                ),
            ),
            (
                "src/caller_proven.rs",
                concat!(
                    "use ext_dep::ProvenType;\n",
                    "use crate::defs::Con;\n",
                    "pub fn call_with_proven(c: &Con<u8>) {\n",
                    "    c.act();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_has_target_symbol(&out["src/defs.rs"], "Con.act");
    assert_eq!(
        find_call(&out["src/caller_unknown.rs"], "call_with_unproven", "c.act").target_file,
        None
    );
    let proven_rel = find_call(&out["src/caller_proven.rs"], "call_with_proven", "Con.act");
    assert_eq!(proven_rel.target_file.as_deref(), Some("src/defs.rs"));
    assert_eq!(
        proven_rel.annotations.get("receiver_type"),
        Some(&Value::String("Con".to_owned()))
    );
}

#[test]
fn rust_generic_default_type_arg_matches_concrete_impl_map() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"default_type_arg\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod defs;\npub mod defs_u8;\npub mod defs_u16;\npub mod caller;\n",
            ),
            (
                "src/defs.rs",
                concat!(
                    "use std::marker::PhantomData;\n",
                    "pub struct Pair<T, U = u8>(pub PhantomData<(T, U)>);\n",
                    "pub struct TwoArgs<T, U>(pub PhantomData<(T, U)>);\n",
                ),
            ),
            (
                "src/defs_u8.rs",
                concat!(
                    "use crate::defs::{Pair, TwoArgs};\n",
                    "impl Pair<String, u8> {\n",
                    "    pub fn run(&self) {}\n",
                    "    pub fn make() -> u8 { 1 }\n",
                    "}\n",
                    "impl TwoArgs<String, u8> {\n",
                    "    pub fn run(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/defs_u16.rs",
                concat!(
                    "use crate::defs::{Pair, TwoArgs};\n",
                    "impl Pair<String, u16> {\n",
                    "    pub fn run(&self) {}\n",
                    "}\n",
                    "impl TwoArgs<String, u16> {\n",
                    "    pub fn run(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::defs::{Pair, TwoArgs};\n",
                    "pub fn with_default_arg(p: &Pair<String>) {\n",
                    "    p.run();\n",
                    "    let _ = Pair::<String>::make();\n",
                    "}\n",
                    "pub fn with_explicit_u16(p: &Pair<String, u16>) {\n",
                    "    p.run();\n",
                    "}\n",
                    "pub fn incomplete_args(x: &TwoArgs<String>) {\n",
                    "    x.run();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    assert_has_target_symbol(&out["src/defs_u8.rs"], "Pair.run");
    assert_has_target_symbol(&out["src/defs_u8.rs"], "Pair.make");
    assert_has_target_symbol(&out["src/defs_u16.rs"], "Pair.run");

    let def_run = find_call(caller, "with_default_arg", "Pair.run");
    assert_eq!(def_run.target_file.as_deref(), Some("src/defs_u8.rs"));
    assert_eq!(
        def_run.annotations.get("receiver_type"),
        Some(&Value::String("Pair".to_owned()))
    );
    let def_make = find_call(caller, "with_default_arg", "Pair.make");
    assert_eq!(def_make.target_file.as_deref(), Some("src/defs_u8.rs"));
    assert_eq!(
        def_make.annotations.get("receiver_type"),
        Some(&Value::String("Pair".to_owned()))
    );

    let u16_run = find_call(caller, "with_explicit_u16", "Pair.run");
    assert_eq!(u16_run.target_file.as_deref(), Some("src/defs_u16.rs"));
    assert_eq!(
        u16_run.annotations.get("receiver_type"),
        Some(&Value::String("Pair".to_owned()))
    );

    assert_eq!(
        find_call(caller, "incomplete_args", "x.run").target_file,
        None
    );
}

#[test]
fn rust_private_external_glob_chain_propagates_only_to_descendants() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"priv_ext_chain\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\next_dep = \"0.1\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "use ext_dep::RootFileExt;\n",
                    "pub mod defs;\n",
                    "pub mod mid_file;\n",
                    "pub mod sibling_file;\n",
                    "pub mod root_priv {\n",
                    "    use ext_dep::HiddenExt;\n",
                    "    pub mod mid {\n",
                    "        use super::*;\n",
                    "        pub mod leaf {\n",
                    "            use super::*;\n",
                    "            pub fn in_grandchild(c: &crate::defs::Con<u8>) {\n",
                    "                c.act();\n",
                    "            }\n",
                    "        }\n",
                    "    }\n",
                    "}\n",
                    "pub mod sibling_pub_glob {\n",
                    "    use crate::root_priv::mid::*;\n",
                    "    pub fn cannot_see_private(c: &crate::defs::Con<u8>) {\n",
                    "        c.act();\n",
                    "    }\n",
                    "}\n",
                ),
            ),
            (
                "src/defs.rs",
                concat!(
                    "use std::marker::PhantomData;\n",
                    "pub trait Mk {}\n",
                    "pub struct Con<T>(pub PhantomData<T>);\n",
                    "impl<T: Mk> Con<T> {\n",
                    "    pub fn act(&self) {}\n",
                    "}\n",
                ),
            ),
            ("src/mid_file.rs", "use super::*;\npub mod leaf_file;\n"),
            (
                "src/mid_file/leaf_file.rs",
                "use super::*;\npub fn in_grandchild_file(c: &crate::defs::Con<u8>) {\n    c.act();\n}\n",
            ),
            (
                "src/sibling_file.rs",
                "use crate::mid_file::*;\npub fn cannot_see_root_priv(c: &crate::defs::Con<u8>) {\n    c.act();\n}\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let lib = &out["src/lib.rs"];
    assert_has_target_symbol(&out["src/defs.rs"], "Con.act");
    assert_eq!(find_call(lib, "in_grandchild", "c.act").target_file, None);
    assert_eq!(
        find_call(
            &out["src/mid_file/leaf_file.rs"],
            "in_grandchild_file",
            "c.act"
        )
        .target_file,
        None
    );

    let sibling_inline = find_call(lib, "cannot_see_private", "Con.act");
    assert_eq!(sibling_inline.target_file.as_deref(), Some("src/defs.rs"));
    assert_eq!(
        sibling_inline.annotations.get("receiver_type"),
        Some(&Value::String("Con".to_owned()))
    );

    let sibling_file = find_call(
        &out["src/sibling_file.rs"],
        "cannot_see_root_priv",
        "Con.act",
    );
    assert_eq!(sibling_file.target_file.as_deref(), Some("src/defs.rs"));
    assert_eq!(
        sibling_file.annotations.get("receiver_type"),
        Some(&Value::String("Con".to_owned()))
    );
}

#[test]
fn rust_builtin_named_local_type_methods_are_filtered() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"builtin_name_filter\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod defs;\npub mod caller;\n"),
            (
                "src/defs.rs",
                concat!(
                    "pub struct String;\n",
                    "pub use self::String as LocalString;\n",
                    "impl LocalString {\n",
                    "    pub fn custom(&self) {}\n",
                    "}\n",
                    "pub trait Display {\n",
                    "    fn render(&self);\n",
                    "}\n",
                    "pub struct CustomText;\n",
                    "pub use self::CustomText as LocalText;\n",
                    "impl LocalText {\n",
                    "    pub fn custom(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::defs::{Display as LocalDisplay, LocalString, LocalText};\n",
                    "pub fn call_builtin_named(a: &LocalString, d: &dyn LocalDisplay, ok: &LocalText) {\n",
                    "    a.custom();\n",
                    "    d.render();\n",
                    "    ok.custom();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    assert_eq!(
        find_call(caller, "call_builtin_named", "a.custom").target_file,
        None
    );
    assert_eq!(
        find_call(caller, "call_builtin_named", "d.render").target_file,
        None
    );
    let ok_rel = find_call(caller, "call_builtin_named", "LocalText.custom");
    assert_eq!(ok_rel.target_file.as_deref(), Some("src/defs.rs"));
    assert_eq!(
        ok_rel.annotations.get("receiver_type"),
        Some(&Value::String("CustomText".to_owned()))
    );
    assert_has_target_symbol(&out["src/defs.rs"], "LocalText.custom");
}

fn parse_rust_repo_owned(
    entries: &[(String, String)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let borrowed: Vec<(&str, &str)> = entries
        .iter()
        .map(|(p, s)| (p.as_str(), s.as_str()))
        .collect();
    parse_rust_repo(&borrowed, options)
}

#[test]
fn rust_refused_file_blocks_dependent_name_and_method_resolution() {
    let mut huge_derive_file = String::from(
        "pub trait Tr { fn m(self); }\nimpl<T> Tr for T { fn m(self) {} }\n#[derive(D0",
    );
    for i in 1..3_000 {
        let _ = write!(huge_derive_file, ",D{i}");
    }
    huge_derive_file.push_str(")]\npub struct HugeDerive;\n");

    let deep_file = format!(
        "pub trait DeepTr {{ fn m(self); }}\nimpl<T> DeepTr for T {{ fn m(self) {{}} }}\nconst _: i32 = {}1{};\n",
        "(".repeat(4_050),
        ")".repeat(4_050),
    );

    let entries = vec![
        (
            "Cargo.toml".to_owned(),
            "[package]\nname = \"refused_file_blocks\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
                .to_owned(),
        ),
        (
            "src/lib.rs".to_owned(),
            concat!(
                "pub mod a;\n",
                "pub mod t;\n",
                "pub mod t_deep;\n",
                "pub mod m;\n",
                "pub mod u;\n",
                "pub mod ud;\n",
                "pub mod ub;\n",
                "pub mod un;\n",
                "pub mod ua;\n",
                "pub mod v;\n",
                "pub mod vm;\n",
            )
            .to_owned(),
        ),
        (
            "src/a.rs".to_owned(),
            "pub struct S;\nimpl S { pub fn m(&self) {} }\n".to_owned(),
        ),
        ("src/t.rs".to_owned(), huge_derive_file),
        ("src/t_deep.rs".to_owned(), deep_file),
        ("src/m.rs".to_owned(), "pub use crate::t::*;\n".to_owned()),
        (
            "src/u.rs".to_owned(),
            "use crate::a::S;\nuse crate::t::*;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "src/ud.rs".to_owned(),
            "use crate::a::S;\nuse crate::t_deep::*;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "src/ub.rs".to_owned(),
            "use crate::a::S;\nuse crate::m::*;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "src/un.rs".to_owned(),
            "use crate::a::S;\nuse crate::t::Tr;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "src/ua.rs".to_owned(),
            "use crate::a::S;\nuse crate::t::Tr as _;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "src/v.rs".to_owned(),
            "use crate::a::S;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "src/vm.rs".to_owned(),
            "use crate::a::S;\nuse crate::t;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
    ];

    let out = parse_rust_repo_owned(&entries, ParseOptions::ekg_v2());
    assert_eq!(out["src/t.rs"].errors.len(), 1);
    assert!(out["src/t.rs"].errors[0].contains("output limit exceeded"));
    assert_eq!(out["src/t_deep.rs"].errors.len(), 1);
    assert!(out["src/t_deep.rs"].errors[0].contains("maximum recursion depth exceeded"));

    for blocked in [
        "src/u.rs",
        "src/ud.rs",
        "src/ub.rs",
        "src/un.rs",
        "src/ua.rs",
    ] {
        assert_eq!(
            find_call(&out[blocked], "f", "s.m").target_file,
            None,
            "{blocked} must not resolve inherent method across refused import"
        );
    }
    for allowed in ["src/v.rs", "src/vm.rs"] {
        assert_eq!(
            find_call(&out[allowed], "f", "S.m").target_file.as_deref(),
            Some("src/a.rs"),
            "{allowed} must still resolve inherent method"
        );
    }
}

#[test]
fn rust_glob_reexport_cycles_propagate_traits_to_all_callers() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"glob_cycles\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod s;\npub mod a;\npub mod b;\npub mod c;\npub mod ua;\npub mod ub;\npub mod uc;\n",
            ),
            (
                "src/s.rs",
                concat!(
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn fa(&self) {}\n",
                    "    pub fn fb(&self) {}\n",
                    "    pub fn fc(&self) {}\n",
                    "    pub fn unrelated(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/a.rs",
                "pub use crate::b::*;\npub trait Ta { fn fa(self); }\nimpl<T> Ta for T { fn fa(self) {} }\n",
            ),
            (
                "src/b.rs",
                "pub use crate::c::*;\npub trait Tb { fn fb(self); }\nimpl<T> Tb for T { fn fb(self) {} }\n",
            ),
            (
                "src/c.rs",
                "pub use crate::a::*;\npub trait Tc { fn fc(self); }\nimpl<T> Tc for T { fn fc(self) {} }\n",
            ),
            (
                "src/ua.rs",
                "use crate::s::S;\nuse crate::a::*;\npub fn run(s: S) { s.fa(); s.fb(); s.fc(); s.unrelated(); }\n",
            ),
            (
                "src/ub.rs",
                "use crate::s::S;\nuse crate::b::*;\npub fn run(s: S) { s.fa(); s.fb(); s.fc(); s.unrelated(); }\n",
            ),
            (
                "src/uc.rs",
                "use crate::s::S;\nuse crate::c::*;\npub fn run(s: S) { s.fa(); s.fb(); s.fc(); s.unrelated(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    for caller_path in ["src/ua.rs", "src/ub.rs", "src/uc.rs"] {
        let caller = &out[caller_path];
        for blocked in ["s.fa", "s.fb", "s.fc"] {
            assert_eq!(
                find_call(caller, "run", blocked).target_file,
                None,
                "{caller_path} {blocked} must stay blocked across glob cycle"
            );
        }
        assert_eq!(
            find_call(caller, "run", "S.unrelated")
                .target_file
                .as_deref(),
            Some("src/s.rs"),
            "{caller_path} S.unrelated must resolve"
        );
    }
}

#[test]
fn rust_ancestor_glob_super_receives_public_names_from_parent() {
    let ws_out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"anc_pub_ws\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod a;\npub mod dep;\npub mod p;\n"),
            (
                "src/a.rs",
                concat!(
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn m_dep(&self) {}\n",
                    "    pub fn m_pub(&self) {}\n",
                    "    pub fn m_safe(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/dep.rs",
                "pub trait DepTr { fn m_dep(self); }\nimpl<T> DepTr for T { fn m_dep(self) {} }\n",
            ),
            (
                "src/p/mod.rs",
                concat!(
                    "pub use crate::dep::*;\n",
                    "pub trait DirectPub { fn m_pub(self); }\n",
                    "impl<T> DirectPub for T { fn m_pub(self) {} }\n",
                    "pub mod child;\n",
                ),
            ),
            (
                "src/p/child.rs",
                concat!(
                    "use crate::a::S;\n",
                    "use super::*;\n",
                    "pub fn run(s: S) {\n",
                    "    s.m_dep();\n",
                    "    s.m_pub();\n",
                    "    s.m_safe();\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let ws_child = &ws_out["src/p/child.rs"];
    assert_eq!(find_call(ws_child, "run", "s.m_dep").target_file, None);
    assert_eq!(find_call(ws_child, "run", "s.m_pub").target_file, None);
    assert_eq!(
        find_call(ws_child, "run", "S.m_safe")
            .target_file
            .as_deref(),
        Some("src/a.rs")
    );

    let ext_out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"anc_pub_ext\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod a;\npub mod dep;\npub mod p;\n"),
            (
                "src/a.rs",
                "pub struct S;\nimpl S { pub fn m_safe(&self) {} }\n",
            ),
            ("src/dep.rs", "pub use ext_pkg::UnknownExt;\n"),
            ("src/p/mod.rs", "pub use crate::dep::*;\npub mod child;\n"),
            (
                "src/p/child.rs",
                "use crate::a::S;\nuse super::*;\npub fn run(s: S) { s.m_safe(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );
    assert_eq!(
        find_call(&ext_out["src/p/child.rs"], "run", "s.m_safe").target_file,
        None
    );
}

#[test]
fn rust_many_globs_in_scope_spill_past_shared_set_cap() {
    const MOD_COUNT: usize = 18;
    let mut entries = vec![(
        "Cargo.toml".to_owned(),
        "[package]\nname = \"many_globs_cap\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
            .to_owned(),
    )];
    let mut lib_rs = String::from("pub mod a;\npub mod u;\n");
    let mut a_rs = String::from("pub struct S;\nimpl S {\n");
    let mut u_rs = String::from("use crate::a::S;\n");

    for i in 0..MOD_COUNT {
        let _ = writeln!(lib_rs, "pub mod m{i:02};");
        let _ = writeln!(a_rs, "    pub fn f{i:02}(&self) {{}}");
        let _ = writeln!(u_rs, "use crate::m{i:02}::*;");
        entries.push((
            format!("src/m{i:02}.rs"),
            format!(
                "pub trait Tr{i:02} {{ fn f{i:02}(self); }}\nimpl<T> Tr{i:02} for T {{ fn f{i:02}(self) {{}} }}\n"
            ),
        ));
    }
    a_rs.push_str("    pub fn safe(&self) {}\n}\n");
    u_rs.push_str(
        "pub fn run(s: S) {\n    s.f00();\n    s.f15();\n    s.f16();\n    s.f17();\n    s.safe();\n}\n",
    );
    entries.push(("src/lib.rs".to_owned(), lib_rs));
    entries.push(("src/a.rs".to_owned(), a_rs));
    entries.push(("src/u.rs".to_owned(), u_rs));

    let out = parse_rust_repo_owned(&entries, ParseOptions::ekg_v2());
    let u = &out["src/u.rs"];
    for blocked in ["s.f00", "s.f15", "s.f16", "s.f17"] {
        assert_eq!(
            find_call(u, "run", blocked).target_file,
            None,
            "{blocked} must stay blocked past shared set cap"
        );
    }
    assert_eq!(
        find_call(u, "run", "S.safe").target_file.as_deref(),
        Some("src/a.rs")
    );
}

#[test]
fn rust_glob_summary_cache_separates_ancestor_private_from_public_views() {
    for child_first in [true, false] {
        let mut ws_entries = vec![
            (
                "Cargo.toml",
                "[package]\nname = \"ws_cache_split\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod d1;\npub mod d2;\npub mod p;\npub mod outside;\n",
            ),
            (
                "src/a.rs",
                concat!(
                    "pub struct S;\n",
                    "impl S {\n",
                    "    pub fn d1(&self) {}\n",
                    "    pub fn d2(&self) {}\n",
                    "    pub fn priv_m(&self) {}\n",
                    "    pub fn safe(&self) {}\n",
                    "}\n",
                ),
            ),
            (
                "src/d1.rs",
                "pub trait D1 { fn d1(self); }\nimpl<T> D1 for T { fn d1(self) {} }\n",
            ),
            (
                "src/d2.rs",
                "pub trait D2 { fn d2(self); }\nimpl<T> D2 for T { fn d2(self) {} }\n",
            ),
            (
                "src/p/mod.rs",
                concat!(
                    "pub use crate::d1::*;\n",
                    "pub use crate::d2::*;\n",
                    "trait PrivTr { fn priv_m(self); }\n",
                    "impl<T> PrivTr for T { fn priv_m(self) {} }\n",
                    "pub mod child;\n",
                ),
            ),
        ];
        let child_entry = (
            "src/p/child.rs",
            concat!(
                "use crate::a::S;\n",
                "use super::*;\n",
                "pub fn run(s: S) { s.d1(); s.priv_m(); s.safe(); }\n",
            ),
        );
        let outside_entry = (
            "src/outside.rs",
            concat!(
                "use crate::a::S;\n",
                "use crate::p::*;\n",
                "pub fn run(s: S) { s.d1(); s.priv_m(); s.safe(); }\n",
            ),
        );
        if child_first {
            ws_entries.push(child_entry);
            ws_entries.push(outside_entry);
        } else {
            ws_entries.push(outside_entry);
            ws_entries.push(child_entry);
        }

        let ws_out = parse_rust_repo(&ws_entries, ParseOptions::ekg_v2());
        let child = &ws_out["src/p/child.rs"];
        let outside = &ws_out["src/outside.rs"];
        assert_eq!(find_call(child, "run", "s.d1").target_file, None);
        assert_eq!(find_call(child, "run", "s.priv_m").target_file, None);
        assert_eq!(
            find_call(child, "run", "S.safe").target_file.as_deref(),
            Some("src/a.rs")
        );
        assert_eq!(find_call(outside, "run", "s.d1").target_file, None);
        assert_eq!(
            find_call(outside, "run", "S.priv_m").target_file.as_deref(),
            Some("src/a.rs")
        );
        assert_eq!(
            find_call(outside, "run", "S.safe").target_file.as_deref(),
            Some("src/a.rs")
        );

        let mut ext_entries = vec![
            (
                "Cargo.toml",
                "[package]\nname = \"ext_cache_split\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod a;\npub mod p;\npub mod outside;\n"),
            (
                "src/a.rs",
                "pub struct S;\nimpl S { pub fn take(&self) {} pub fn priv_only(&self) {} }\n",
            ),
            (
                "src/p/mod.rs",
                "pub use std::io::Read;\nuse ext_priv::UnknownPriv;\npub mod child;\n",
            ),
        ];
        let ext_child = (
            "src/p/child.rs",
            "use crate::a::S;\nuse super::*;\npub fn run(s: S) { s.take(); s.priv_only(); }\n",
        );
        let ext_outside = (
            "src/outside.rs",
            "use crate::a::S;\nuse crate::p::*;\npub fn run(s: S) { s.take(); s.priv_only(); }\n",
        );
        if child_first {
            ext_entries.push(ext_child);
            ext_entries.push(ext_outside);
        } else {
            ext_entries.push(ext_outside);
            ext_entries.push(ext_child);
        }

        let ext_out = parse_rust_repo(&ext_entries, ParseOptions::ekg_v2());
        assert_eq!(
            find_call(&ext_out["src/p/child.rs"], "run", "s.priv_only").target_file,
            None
        );
        assert_eq!(
            find_call(&ext_out["src/outside.rs"], "run", "s.take").target_file,
            None
        );
        assert_eq!(
            find_call(&ext_out["src/outside.rs"], "run", "S.priv_only")
                .target_file
                .as_deref(),
            Some("src/a.rs")
        );
    }
}

#[test]
fn rust_glob_propagates_macro_body_trait_flag() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"glob_macro_trait\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod ws_other;\npub mod m;\npub mod barrel;\npub mod u;\npub mod p;\n",
            ),
            (
                "src/a.rs",
                "pub struct S;\nimpl S { pub fn m(&self) {} pub fn only_inherent(&self) {} }\n",
            ),
            (
                "src/ws_other.rs",
                "pub trait OtherTrait { fn m(self); }\nimpl<T> OtherTrait for T { fn m(self) {} }\n",
            ),
            ("src/m.rs", "pub trait MacroTr { gen_methods!(); }\n"),
            ("src/barrel.rs", "pub use crate::m::*;\n"),
            (
                "src/u.rs",
                "use crate::a::S;\nuse crate::barrel::*;\npub fn run(s: S) { s.m(); s.only_inherent(); }\n",
            ),
            (
                "src/p/mod.rs",
                "trait PrivMacro { gen_methods!(); }\npub mod child;\n",
            ),
            (
                "src/p/child.rs",
                "use crate::a::S;\nuse super::*;\npub fn run(s: S) { s.m(); s.only_inherent(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_eq!(find_call(&out["src/u.rs"], "run", "s.m").target_file, None);
    assert_eq!(
        find_call(&out["src/u.rs"], "run", "S.only_inherent")
            .target_file
            .as_deref(),
        Some("src/a.rs")
    );
    assert_eq!(
        find_call(&out["src/p/child.rs"], "run", "s.m").target_file,
        None
    );
    assert_eq!(
        find_call(&out["src/p/child.rs"], "run", "S.only_inherent")
            .target_file
            .as_deref(),
        Some("src/a.rs")
    );
}

#[test]
fn rust_self_assoc_call_uses_alias_impl_owner_symbol() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"self_alias_owner\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            ("src/lib.rs", "pub mod a;\npub mod b;\npub mod c;\n"),
            (
                "src/a.rs",
                concat!(
                    "use std::marker::PhantomData;\n",
                    "pub struct Real;\n",
                    "pub struct Gen<T = u8>(pub PhantomData<T>);\n",
                ),
            ),
            (
                "src/b.rs",
                concat!(
                    "pub type Alias = crate::a::Real;\n",
                    "impl Alias {\n",
                    "    pub fn helper_alias() {}\n",
                    "    pub fn entry() { Self::helper_alias(); }\n",
                    "}\n",
                    "pub type SmallGen = crate::a::Gen<u8>;\n",
                    "impl SmallGen {\n",
                    "    pub fn helper_gen() {}\n",
                    "    pub fn entry() { Self::helper_gen(); }\n",
                    "}\n",
                ),
            ),
            (
                "src/c.rs",
                concat!(
                    "use crate::a::Real as UseAlias;\n",
                    "impl UseAlias {\n",
                    "    pub fn helper_use() {}\n",
                    "    pub fn entry() { Self::helper_use(); }\n",
                    "}\n",
                ),
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let b = &out["src/b.rs"];
    assert_has_target_symbol(b, "Alias.helper_alias");
    let alias_call = find_call(b, "Alias.entry", "Alias.helper_alias");
    assert_eq!(alias_call.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        alias_call.annotations.get("receiver_type"),
        Some(&Value::String("Real".to_owned()))
    );

    assert_has_target_symbol(b, "SmallGen.helper_gen");
    let gen_call = find_call(b, "SmallGen.entry", "SmallGen.helper_gen");
    assert_eq!(gen_call.target_file.as_deref(), Some("src/b.rs"));
    assert_eq!(
        gen_call.annotations.get("receiver_type"),
        Some(&Value::String("Gen".to_owned()))
    );

    let c = &out["src/c.rs"];
    assert_has_target_symbol(c, "UseAlias.helper_use");
    let use_call = find_call(c, "UseAlias.entry", "UseAlias.helper_use");
    assert_eq!(use_call.target_file.as_deref(), Some("src/c.rs"));
    assert_eq!(
        use_call.annotations.get("receiver_type"),
        Some(&Value::String("Real".to_owned()))
    );
}

#[test]
fn rust_external_type_also_used_in_trait_zone_still_blocks_inherent_method() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"ext_type_and_trait\"\nversion = \"0.1.0\"\nedition = \"2018\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod a;\npub mod f1;\npub mod f2;\npub mod caller;\npub mod p;\npub mod u;\n",
            ),
            ("src/a.rs", "pub struct S;\nimpl S { pub fn m(&self) {} }\n"),
            ("src/f1.rs", "use ext_pkg::Extra;\npub fn g(_: &Extra) {}\n"),
            (
                "src/f2.rs",
                "use ext_pkg::Extra;\npub struct Dummy;\nimpl Extra for Dummy {}\n",
            ),
            (
                "src/caller.rs",
                concat!(
                    "use crate::a::S;\n",
                    "use ext_pkg::Extra;\n",
                    "pub fn run(s: S) { s.m(); }\n",
                ),
            ),
            (
                "src/p.rs",
                "pub use ext_pkg::Extra;\npub fn g(_: &Extra) {}\n",
            ),
            (
                "src/u.rs",
                "use crate::a::S;\nuse crate::p::*;\npub fn run(s: S) { s.m(); }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_eq!(
        find_call(&out["src/caller.rs"], "run", "s.m").target_file,
        None
    );
    assert_eq!(find_call(&out["src/u.rs"], "run", "s.m").target_file, None);
}
