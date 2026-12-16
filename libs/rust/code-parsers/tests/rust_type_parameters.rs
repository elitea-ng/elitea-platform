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

fn assert_param_list(
    doc: &ParseResult,
    name: &str,
    kind: SymbolType,
    key: &str,
    expected: &[(&str, &str)],
) {
    let got = find_sym(doc, name, kind).metadata.get(key);
    if expected.is_empty() {
        assert_eq!(got, None, "expected no {key} for {name} ({kind:?})");
    } else {
        let exp: Vec<serde_json::Value> = expected.iter().map(|(n, b)| json!([n, b])).collect();
        assert_eq!(
            got,
            Some(&serde_json::Value::Array(exp)),
            "unexpected {key} for {name} ({kind:?})"
        );
    }
}

fn assert_type_params(doc: &ParseResult, name: &str, kind: SymbolType, expected: &[(&str, &str)]) {
    assert_param_list(doc, name, kind, "type_parameters", expected);
}

fn assert_const_params(doc: &ParseResult, name: &str, kind: SymbolType, expected: &[(&str, &str)]) {
    assert_param_list(doc, name, kind, "const_parameters", expected);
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
    assert_type_params(doc, "Boxed", SymbolType::Struct, &[("T", "")]);
    assert_const_params(doc, "Boxed", SymbolType::Struct, &[("N", "usize")]);
    assert_eq!(
        find_sym(doc, "Boxed", SymbolType::Struct)
            .signature
            .as_deref(),
        Some("struct Boxed")
    );
    assert_type_params(doc, "Choice", SymbolType::Enum, &[("T", "Clone")]);
    assert_eq!(
        find_sym(doc, "Choice", SymbolType::Enum)
            .signature
            .as_deref(),
        Some("enum Choice")
    );
    assert_type_params(
        doc,
        "AliasPair",
        SymbolType::TypeAlias,
        &[("K", ""), ("V", "Clone")],
    );
    assert_type_params(doc, "standalone", SymbolType::Function, &[]);
    assert_type_params(doc, "takes_impl_trait", SymbolType::Function, &[]);
    assert_const_params(doc, "takes_impl_trait", SymbolType::Function, &[]);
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
    assert_eq!(
        find_sym(doc, "Repo", SymbolType::Trait)
            .signature
            .as_deref(),
        Some("trait Repo")
    );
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
    assert_eq!(trait_impl_rel.annotations.get("const_parameters"), None);

    let def = parse_repo(
        "rust",
        &[("src/lib.rs", RUST_GENERICS_SRC)],
        ParseOptions::default(),
    );
    assert_type_params(&def["src/lib.rs"], "f", SymbolType::Function, &[]);
    assert_const_params(&def["src/lib.rs"], "Boxed", SymbolType::Struct, &[]);

    let py = parse_repo(
        "python",
        &[("a.py", "def f():\n    return 1\n")],
        ParseOptions::ekg_v2(),
    );
    assert_eq!(py["a.py"].symbols[0].metadata.get("type_parameters"), None);
}

#[test]
fn rust_enhanced_generics_handle_unions_const_params_hrtb_where_comments_and_raw_idents() {
    let src = r"
pub trait Make {}
pub trait Repo<'a, T> {
    fn tag() -> usize;
}

pub union RawSlot<T: Copy, const WIDTH: usize>
where
    T: Send,
{
    pub val: T,
    pub raw: usize,
}

impl<T: Copy, const WIDTH: usize> RawSlot<T, WIDTH> {
    pub fn width() -> usize {
        WIDTH
    }
}

impl<T: Copy + Make, const WIDTH: usize> Repo<'_, T> for RawSlot<T, WIDTH> {
    fn tag() -> usize {
        WIDTH
    }
}

pub fn const_only<const G: usize>() -> usize {
    G
}

pub fn apply_hrtb<F, T>()
where
    for<'a> F: /* lead */ Fn(&'a T) + // line comment
        Send,
    T: /* mid */ Clone + /* end */ ?/* q */Sized,
{
}

pub fn raw_params<r#G: Make, const r#N: usize>()
where
    for<'x> r#G: Send,
{
}
";
    let res = parse_repo("rust", &[("src/lib.rs", src)], ParseOptions::ekg_v2());
    let doc = &res["src/lib.rs"];

    assert_type_params(doc, "RawSlot", SymbolType::Struct, &[("T", "Copy + Send")]);
    assert_const_params(doc, "RawSlot", SymbolType::Struct, &[("WIDTH", "usize")]);
    assert_eq!(
        find_sym(doc, "RawSlot", SymbolType::Struct)
            .signature
            .as_deref(),
        Some("union RawSlot")
    );
    assert_type_params(doc, "RawSlot.width", SymbolType::Method, &[("T", "Copy")]);
    assert_const_params(
        doc,
        "RawSlot.width",
        SymbolType::Method,
        &[("WIDTH", "usize")],
    );
    let trait_impl_rel = doc
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Implementation
                && r.source_symbol == "RawSlot"
                && r.target_symbol == "Repo"
        })
        .expect("missing RawSlot -> Repo implementation edge");
    assert_eq!(
        trait_impl_rel.annotations.get("type_parameters"),
        Some(&json!([["T", "Copy + Make"]]))
    );
    assert_eq!(
        trait_impl_rel.annotations.get("const_parameters"),
        Some(&json!([["WIDTH", "usize"]]))
    );

    assert_type_params(doc, "const_only", SymbolType::Function, &[]);
    assert_const_params(doc, "const_only", SymbolType::Function, &[("G", "usize")]);

    assert_type_params(
        doc,
        "apply_hrtb",
        SymbolType::Function,
        &[
            ("F", "for<'a> Fn(&'a T) + for<'a> Send"),
            ("T", "Clone + ?Sized"),
        ],
    );
    assert_type_params(
        doc,
        "raw_params",
        SymbolType::Function,
        &[("G", "Make + for<'x> Send")],
    );
    assert_const_params(doc, "raw_params", SymbolType::Function, &[("N", "usize")]);
}

#[test]
fn rust_copied_parameters_are_counted_in_output_budget() {
    use std::fmt::Write;

    // Count copied parameters in the output budget.
    const MAX_OUT: usize = 256 << 20;
    const PAIR_OVERHEAD: usize = 96;
    const METHOD_COUNT: usize = 256;

    let long_bound = "B".repeat(1_040_000);
    let mut trait_src = format!("pub trait BudgetTrait<T: {long_bound}> {{\n");
    let mut method_src_bytes = 0usize;
    for i in 0..METHOD_COUNT {
        let sig = format!("fn m{i:03}();");
        method_src_bytes += sig.len();
        let _ = writeln!(trait_src, "    {sig}");
    }
    trait_src.push('}');

    let param_charge_per_copy = 1 + long_bound.len() + PAIR_OVERHEAD;
    let total_param_charge = (1 + METHOD_COUNT) * param_charge_per_copy;
    let trait_charged = trait_src.len() + method_src_bytes + total_param_charge;
    let remaining = MAX_OUT - trait_charged;
    let pad_shell_len = "fn pad() { /*  */ }".len();
    let exact_pad_len = remaining - pad_shell_len;

    let at_limit = format!(
        "{trait_src}\nfn pad() {{ /* {} */ }}\n",
        "0".repeat(exact_pad_len)
    );
    let over_limit = format!(
        "{trait_src}\nfn pad() {{ /* {} */ }}\n",
        "0".repeat(exact_pad_len + 1)
    );

    let ok_res = parse_repo("rust", &[("src/lib.rs", &at_limit)], ParseOptions::ekg_v2());
    let ok_doc = &ok_res["src/lib.rs"];
    assert!(ok_doc.errors.is_empty(), "{:?}", ok_doc.errors);
    assert_eq!(ok_doc.symbols.len(), 1 + METHOD_COUNT + 1);

    let err_res = parse_repo(
        "rust",
        &[("src/lib.rs", &over_limit)],
        ParseOptions::ekg_v2(),
    );
    let err_doc = &err_res["src/lib.rs"];
    assert_eq!(err_doc.symbols.len(), 0);
    assert_eq!(err_doc.errors.len(), 1);
    assert!(
        err_doc.errors[0].contains("output limit exceeded"),
        "{:?}",
        err_doc.errors
    );
}
