//! Integration tests verifying enhanced-mode Rust `type_parameters`
//! metadata on generic items, methods, impls, traits, const generics, defaults,
//! where-clauses, and default-mode parity.

use elitea_code_parsers::model::{ParseResult, RelationshipType, SymbolType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::json;
use std::collections::BTreeMap;

fn parse_repo(
    language: &str,
    files: &[(&str, &str)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for(language).expect("parser exists");
    let names: Vec<String> = files.iter().map(|(p, _)| (*p).to_owned()).collect();
    let borrowed: BTreeMap<String, &[u8]> = files
        .iter()
        .map(|(p, s)| ((*p).to_owned(), s.as_bytes()))
        .collect();
    parser.parse_with(&names, Sources::MemoryOnly(&borrowed), options)
}

const RUST_GENERICS_SRC: &str = r"
pub trait Make {
    fn make() -> Self;
}

pub trait Debug {}
pub trait Send {}
pub trait Sync {}

pub fn f<G: Make>() -> G {
    G::make()
}

pub fn with_where<T, U: Clone>(x: T, y: U) -> (T, U)
where
    T: Send + Sync,
    U: Debug,
{
    (x, y)
}

pub struct Boxed<T, const N: usize = 4> {
    val: T,
}

pub enum Choice<'a, T: Clone = u32> {
    Borrowed(&'a T),
    Owned(T),
}

pub trait Repo<'a, T: Make> {
    type Assoc<V>;
    const TAG: usize;
    fn fetch(&self, key: &'a str) -> T;
    fn transform<U: Make>(&self, seed: U) -> T {
        let _ = seed;
        T::make()
    }
}

pub type AliasPair<K, V: Clone> = (K, V);

impl<T: Clone> Boxed<T, 4> {
    pub fn get(&self) -> &T {
        &self.val
    }
    pub fn map<U: Make>(&self, _u: U) -> T {
        self.val.clone()
    }
}

impl<T: Make> Repo<'_, T> for Boxed<T, 4> {
    type Assoc<V> = (T, V);
    const TAG: usize = 1;
    fn fetch(&self, _key: &str) -> T {
        T::make()
    }
}

pub fn takes_impl_trait(_x: impl Make) {}

pub mod inner {
    pub struct Nested<X> {
        x: X,
    }
    impl<X: Clone> Nested<X> {
        pub fn dup<Y>(&self, _y: Y) -> X {
            self.x.clone()
        }
    }
    pub fn standalone() {}
}
";

fn find_sym<'a>(
    doc: &'a ParseResult,
    name: &str,
    kind: SymbolType,
) -> &'a elitea_code_parsers::model::Symbol {
    doc.symbols
        .iter()
        .find(|s| s.symbol_type == kind && (s.full_name.as_deref() == Some(name) || s.name == name))
        .unwrap_or_else(|| panic!("missing symbol {name} ({kind:?}) in {:?}", doc.symbols))
}

fn assert_type_params(doc: &ParseResult, name: &str, kind: SymbolType, expected: &[(&str, &str)]) {
    let got = find_sym(doc, name, kind).metadata.get("type_parameters");
    if expected.is_empty() {
        assert_eq!(
            got, None,
            "expected no type_parameters for {name} ({kind:?})"
        );
    } else {
        let exp: Vec<serde_json::Value> = expected.iter().map(|(n, b)| json!([n, b])).collect();
        assert_eq!(
            got,
            Some(&serde_json::Value::Array(exp)),
            "unexpected type_parameters for {name} ({kind:?})"
        );
    }
}

#[test]
fn rust_enhanced_type_parameters_cover_generic_items_and_where_clauses() {
    let res = parse_repo(
        "rust",
        &[("src/lib.rs", RUST_GENERICS_SRC)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["src/lib.rs"];

    assert_type_params(doc, "f", SymbolType::Function, &[("G", "Make")]);
    assert_type_params(
        doc,
        "with_where",
        SymbolType::Function,
        &[("T", "Send + Sync"), ("U", "Clone + Debug")],
    );
    assert_type_params(
        doc,
        "Boxed",
        SymbolType::Struct,
        &[("T", ""), ("N", "usize")],
    );
    assert_type_params(doc, "Choice", SymbolType::Enum, &[("T", "Clone")]);
    assert_type_params(
        doc,
        "AliasPair",
        SymbolType::TypeAlias,
        &[("K", ""), ("V", "Clone")],
    );
    assert_type_params(doc, "standalone", SymbolType::Function, &[]);
    assert_type_params(doc, "takes_impl_trait", SymbolType::Function, &[]);
}

#[test]
fn rust_enhanced_type_parameters_inherit_impl_trait_and_preserve_default_parity() {
    let res = parse_repo(
        "rust",
        &[("src/lib.rs", RUST_GENERICS_SRC)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["src/lib.rs"];

    assert_type_params(doc, "Repo", SymbolType::Trait, &[("T", "Make")]);
    assert_type_params(doc, "Repo.fetch", SymbolType::Method, &[("T", "Make")]);
    assert_type_params(
        doc,
        "Repo.transform",
        SymbolType::Method,
        &[("T", "Make"), ("U", "Make")],
    );
    assert_type_params(doc, "Repo.TAG", SymbolType::Constant, &[("T", "Make")]);
    assert_type_params(doc, "Boxed.get", SymbolType::Method, &[("T", "Clone")]);
    assert_type_params(
        doc,
        "Boxed.map",
        SymbolType::Method,
        &[("T", "Clone"), ("U", "Make")],
    );
    assert_type_params(
        doc,
        "Boxed.Assoc",
        SymbolType::TypeAlias,
        &[("T", "Make"), ("V", "")],
    );
    assert_type_params(doc, "Boxed.TAG", SymbolType::Constant, &[("T", "Make")]);
    assert_type_params(doc, "Boxed.fetch", SymbolType::Method, &[("T", "Make")]);
    assert_type_params(
        doc,
        "Nested.dup",
        SymbolType::Method,
        &[("X", "Clone"), ("Y", "")],
    );

    let trait_impl_rel = doc
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Implementation
                && r.source_symbol == "Boxed"
                && r.target_symbol == "Repo"
        })
        .expect("missing Boxed -> Repo implementation edge");
    assert_eq!(
        trait_impl_rel.annotations.get("type_parameters"),
        Some(&json!([["T", "Make"]]))
    );

    let def = parse_repo(
        "rust",
        &[("src/lib.rs", RUST_GENERICS_SRC)],
        ParseOptions::default(),
    );
    assert_type_params(&def["src/lib.rs"], "f", SymbolType::Function, &[]);

    let py = parse_repo(
        "python",
        &[("a.py", "def f():\n    return 1\n")],
        ParseOptions::ekg_v2(),
    );
    assert_eq!(py["a.py"].symbols[0].metadata.get("type_parameters"), None);
}
