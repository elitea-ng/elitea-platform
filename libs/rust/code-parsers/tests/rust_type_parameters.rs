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
#[allow(clippy::too_many_lines)]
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

pub fn hrtb_with_lifetime<T>()
where
    for<'a> T: 'static + Send,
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
    assert_type_params(
        doc,
        "hrtb_with_lifetime",
        SymbolType::Function,
        &[("T", "'static + for<'a> Send")],
    );

    let def = parse_repo("rust", &[("src/lib.rs", src)], ParseOptions::default());
    let def_doc = &def["src/lib.rs"];
    assert_eq!(
        find_sym(def_doc, "RawSlot", SymbolType::Struct)
            .signature
            .as_deref(),
        Some("union RawSlot")
    );
    assert_type_params(def_doc, "RawSlot", SymbolType::Struct, &[]);
    assert_const_params(def_doc, "RawSlot", SymbolType::Struct, &[]);
}

const LIB_RS_PATH_BYTES: usize = "src/lib.rs".len() * 2;
const ANNOTATION_ARRAY_ELEM_BYTES: usize = 96;

fn assert_budget_boundary(
    prefix_src: &str,
    expected_symbols: usize,
    charged_metadata_bytes: usize,
) {
    assert_budget_boundary_at_path(
        "src/lib.rs",
        prefix_src,
        expected_symbols,
        charged_metadata_bytes,
    );
}

fn assert_budget_boundary_at_path(
    path: &str,
    prefix_src: &str,
    expected_symbols: usize,
    charged_metadata_bytes: usize,
) {
    const MAX_OUT: usize = 256 << 20;
    let remaining = MAX_OUT - charged_metadata_bytes;
    let pad_shell_len = "fn pad() { /*  */ }".len();
    let exact_pad_len = remaining - pad_shell_len;

    let at_limit = format!(
        "{prefix_src}\nfn pad() {{ /* {} */ }}\n",
        "0".repeat(exact_pad_len)
    );
    let over_limit = format!(
        "{prefix_src}\nfn pad() {{ /* {} */ }}\n",
        "0".repeat(exact_pad_len + 1)
    );

    let ok_res = parse_repo("rust", &[(path, &at_limit)], ParseOptions::ekg_v2());
    let ok_doc = &ok_res[path];
    assert!(ok_doc.errors.is_empty(), "{:?}", ok_doc.errors);
    assert_eq!(ok_doc.symbols.len(), expected_symbols);

    let err_res = parse_repo("rust", &[(path, &over_limit)], ParseOptions::ekg_v2());
    let err_doc = &err_res[path];
    assert_eq!(err_doc.symbols.len(), 0);
    assert_eq!(err_doc.errors.len(), 1);
    assert!(
        err_doc.errors[0].contains("output limit exceeded"),
        "{:?}",
        err_doc.errors
    );
}

fn defines_edges_charge(count: usize, owner: &str, member_len: usize, member_type: &str) -> usize {
    count
        * (owner.len()
            + (owner.len() + 1 + member_len)
            + member_type.len()
            + LIB_RS_PATH_BYTES
            + 128)
}

fn assert_assoc_items_budget(
    header: &str,
    count: usize,
    item_fmt: impl Fn(usize) -> String,
    inherited_per_item: usize,
    owner: &str,
    member_type: &str,
) {
    use std::fmt::Write;
    let mut src = format!("{header} {{\n");
    let mut item_bytes = 0usize;
    for i in 0..count {
        let item = item_fmt(i);
        item_bytes += item.len();
        let _ = writeln!(src, "    {item}");
    }
    src.push('}');
    assert_budget_boundary(
        &src,
        count + 1,
        item_bytes
            + count * inherited_per_item
            + defines_edges_charge(count, owner, 4, member_type),
    );
}

fn assert_shape_overflows(label: &str, src: &str) {
    for (mode, opts) in [
        ("ekg_v2", ParseOptions::ekg_v2()),
        ("default", ParseOptions::default()),
    ] {
        let parsed = parse_repo("rust", &[("src/lib.rs", src)], opts);
        let doc = &parsed["src/lib.rs"];
        assert_eq!(
            doc.symbols.len(),
            0,
            "{label} ({mode}) should clear symbols on budget overflow"
        );
        assert_eq!(
            doc.errors.len(),
            1,
            "{label} ({mode}) should report output limit error: {:?}",
            doc.errors
        );
        assert!(
            doc.errors[0].contains("output limit exceeded"),
            "{label} ({mode}) unexpected error: {:?}",
            doc.errors
        );
    }
}

#[test]
fn rust_copied_parameters_are_counted_in_output_budget() {
    use std::fmt::Write;

    // Charge bound text and copied parameters before building them.
    const PAIR_OVERHEAD: usize = 96;
    const METHOD_COUNT: usize = 256;
    const BINDER_TERMS: usize = 128;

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
    assert_budget_boundary(
        &trait_src,
        1 + METHOD_COUNT + 1,
        trait_src.len()
            + method_src_bytes
            + total_param_charge
            + defines_edges_charge(METHOD_COUNT, "BudgetTrait", 4, "method"),
    );

    // Const parameters are charged too.
    let long_const_ty = "U".repeat(1_040_000);
    let mut const_trait_src = format!("pub trait ConstBudgetTrait<const N: {long_const_ty}> {{\n");
    let mut const_method_bytes = 0usize;
    for i in 0..METHOD_COUNT {
        let sig = format!("fn c{i:03}();");
        const_method_bytes += sig.len();
        let _ = writeln!(const_trait_src, "    {sig}");
    }
    const_trait_src.push('}');
    let const_charge_per_copy = 1 + long_const_ty.len() + PAIR_OVERHEAD;
    let total_const_charge = (1 + METHOD_COUNT) * const_charge_per_copy;
    assert_budget_boundary(
        &const_trait_src,
        1 + METHOD_COUNT + 1,
        const_trait_src.len()
            + const_method_bytes
            + total_const_charge
            + defines_edges_charge(METHOD_COUNT, "ConstBudgetTrait", 4, "method"),
    );

    // Associated const & type items charge inherited parameters alongside their own generics.
    assert_assoc_items_budget(
        &format!("impl<T: {long_bound}> AssocConstHolder<T>"),
        METHOD_COUNT,
        |i| format!("pub const C{i:03}: usize = 0;"),
        param_charge_per_copy,
        "AssocConstHolder",
        "constant",
    );
    assert_assoc_items_budget(
        &format!("impl<const N: {long_const_ty}> AssocConstTyHolder<N>"),
        METHOD_COUNT,
        |i| format!("pub const K{i:03}: usize = 0;"),
        const_charge_per_copy,
        "AssocConstTyHolder",
        "constant",
    );
    assert_assoc_items_budget(
        &format!("impl<T: {long_bound}> AssocTypeHolder<T>"),
        METHOD_COUNT,
        |i| format!("pub type A{i:03} = u8;"),
        param_charge_per_copy,
        "AssocTypeHolder",
        "type",
    );

    // Implementation edge generics are charged alongside the impl target.
    let impl_edge_src = format!("impl<T: {long_bound}> Repo for S {{}}");
    let impl_edge_charge = 1 + long_bound.len() + PAIR_OVERHEAD;
    let impl_rel_edge_charge =
        1 + "Repo".len() + "Repo".len() + 1 + "trait".len() + LIB_RS_PATH_BYTES + 128;
    assert_budget_boundary(&impl_edge_src, 1, impl_edge_charge + impl_rel_edge_charge);

    // Repeating for<...> binders in where clauses charge bound text while building.
    let binder_lt = format!("'{}", "a".repeat(2_000));
    let mut binder_src = format!("pub fn binder_budget<T>() where for<{binder_lt}> T: ");
    for i in 0..BINDER_TERMS {
        if i > 0 {
            binder_src.push_str(" + ");
        }
        let _ = write!(binder_src, "B{i:03}");
    }
    binder_src.push_str(" {}");
    let expected_binder_bound_len = (0..BINDER_TERMS)
        .map(|i| format!("for<{binder_lt}> B{i:03}").len())
        .sum::<usize>()
        + (BINDER_TERMS - 1) * 3;
    let binder_edge_charge =
        BINDER_TERMS * ("binder_budget".len() + 4 + "where_bound".len() + LIB_RS_PATH_BYTES + 128);
    let binder_charge =
        binder_src.len() + 1 + expected_binder_bound_len + PAIR_OVERHEAD + binder_edge_charge;
    assert_budget_boundary(&binder_src, 2, binder_charge);
}

#[test]
fn rust_repeated_inherited_parameters_are_counted_in_output_budget() {
    use std::fmt::Write;

    const PAIR_OVERHEAD: usize = 96;
    const REPEAT_METHODS: usize = 128;

    let long_bound = "B".repeat(1_040_000);
    let param_charge_per_copy = 1 + long_bound.len() + PAIR_OVERHEAD;
    let mut repeated_src = format!(
        "impl<#[cfg(a)] T: {long_bound}, #[cfg(b)] T: {long_bound}> RepeatedHolder<T> {{\n"
    );
    let mut repeated_method_bytes = 0usize;
    for i in 0..REPEAT_METHODS {
        let sig = format!("fn r{i:03}<T>() {{}}");
        repeated_method_bytes += sig.len();
        let _ = writeln!(repeated_src, "    {sig}");
    }
    repeated_src.push('}');
    let own_t_charge = 1 + PAIR_OVERHEAD;
    let repeated_edge_charge = REPEAT_METHODS
        * ("RepeatedHolder".len()
            + "RepeatedHolder.r000".len()
            + "method".len()
            + "inherent".len()
            + LIB_RS_PATH_BYTES
            + 128);
    let repeated_charge = repeated_method_bytes
        + REPEAT_METHODS * (2 * param_charge_per_copy + own_t_charge)
        + repeated_edge_charge;
    assert_budget_boundary(&repeated_src, REPEAT_METHODS + 1, repeated_charge);
}

#[test]
fn rust_function_parameter_bounds_are_counted_in_output_budget() {
    use std::fmt::Write;

    const PAIR_OVERHEAD: usize = 96;
    const FN_BOUND_TERMS: usize = 128;

    let long_param_name = "P".repeat(20_000);
    let mut fn_bounds_src = format!("pub fn fn_param_bounds<{long_param_name}: ");
    for i in 0..FN_BOUND_TERMS {
        if i > 0 {
            fn_bounds_src.push_str(" + ");
        }
        let _ = write!(fn_bounds_src, "B{i:03}");
    }
    fn_bounds_src.push_str(">() {}");
    let fn_bounds_str_len = (0..FN_BOUND_TERMS)
        .map(|i| format!("B{i:03}").len())
        .sum::<usize>()
        + (FN_BOUND_TERMS - 1) * 3;
    let fn_bound_edge_charge = FN_BOUND_TERMS
        * ("fn_param_bounds".len()
            + 4
            + "generic_bound".len()
            + long_param_name.len()
            + LIB_RS_PATH_BYTES
            + 128);
    let fn_bounds_charge = fn_bounds_src.len()
        + long_param_name.len()
        + fn_bounds_str_len
        + PAIR_OVERHEAD
        + fn_bound_edge_charge;
    assert_budget_boundary(&fn_bounds_src, 2, fn_bounds_charge);
}

fn check_derive_path_and_cfg_budget_edges() {
    use std::fmt::Write;

    const EDGE_FIXED_BYTES: usize = 128;
    const EDGE_TERMS: usize = 64;

    // Derive annotation lists count list element overhead and string bytes per Annotates edge.
    let mut derive_names = String::new();
    for i in 0..EDGE_TERMS {
        if i > 0 {
            derive_names.push_str(", ");
        }
        let _ = write!(derive_names, "D{i:02}");
    }
    let derive_decl = "pub struct DeriveHolder;";
    let derive_src = format!("#[derive({derive_names})]\n{derive_decl}");
    let derive_list_bytes = EDGE_TERMS * (ANNOTATION_ARRAY_ELEM_BYTES + 3);
    let derive_edge_charge = EDGE_TERMS
        * (3 + "DeriveHolder".len() + derive_list_bytes + LIB_RS_PATH_BYTES + EDGE_FIXED_BYTES);
    assert_budget_boundary(&derive_src, 2, derive_decl.len() + derive_edge_charge);

    // Long file paths count twice per edge (source_file and target_file).
    let long_path = format!("src/{}/lib.rs", "d".repeat(600));
    let long_path_bytes = long_path.len() * 2;
    let mut path_super_src = "pub trait PathOwner: ".to_owned();
    for i in 0..EDGE_TERMS {
        if i > 0 {
            path_super_src.push_str(" + ");
        }
        let _ = write!(path_super_src, "T{i:02}");
    }
    path_super_src.push_str(" {}");
    let path_super_edge_charge =
        EDGE_TERMS * ("PathOwner".len() + 3 + long_path_bytes + EDGE_FIXED_BYTES);
    assert_budget_boundary_at_path(
        &long_path,
        &path_super_src,
        2,
        path_super_src.len() + path_super_edge_charge,
    );

    // Active cfg predicates count their byte length once per emitted edge.
    let long_feat = "f".repeat(20_000);
    let cfg_pred = format!("feature = \"{long_feat}\"");
    let mut cfg_decl = "pub trait CfgOwner: ".to_owned();
    for i in 0..EDGE_TERMS {
        if i > 0 {
            cfg_decl.push_str(" + ");
        }
        let _ = write!(cfg_decl, "T{i:02}");
    }
    cfg_decl.push_str(" {}");
    let cfg_src = format!("#[cfg({cfg_pred})]\n{cfg_decl}");
    let cfg_edge_charge =
        EDGE_TERMS * ("CfgOwner".len() + 3 + cfg_pred.len() + LIB_RS_PATH_BYTES + EDGE_FIXED_BYTES);
    assert_budget_boundary(&cfg_src, 2, cfg_decl.len() + cfg_edge_charge);
}

#[test]
fn rust_edges_are_counted_in_output_budget_across_all_shapes() {
    use std::fmt::Write;

    const EDGE_FIXED_BYTES: usize = 128;
    const EDGE_TERMS: usize = 64;

    let long_owner = "S".repeat(16_000);

    // Trait supertrait Inheritance edges count owner, target, path, and fixed edge overhead.
    let mut super_src = format!("pub trait {long_owner}: ");
    for i in 0..EDGE_TERMS {
        if i > 0 {
            super_src.push_str(" + ");
        }
        let _ = write!(super_src, "T{i:02}");
    }
    super_src.push_str(" {}");
    let super_edge_charge =
        EDGE_TERMS * (long_owner.len() + 3 + LIB_RS_PATH_BYTES + EDGE_FIXED_BYTES);
    assert_budget_boundary(&super_src, 2, super_src.len() + super_edge_charge);

    check_derive_path_and_cfg_budget_edges();

    // Struct fields Defines edges count owner, qualified target, member_type annotation, and fixed overhead.
    let mut field_src = format!("pub struct {long_owner} {{\n");
    let mut field_decl_bytes = 0usize;
    for i in 0..EDGE_TERMS {
        let decl = format!("pub f{i:02}: u8");
        field_decl_bytes += decl.len();
        let _ = writeln!(field_src, "    {decl},");
    }
    field_src.push('}');
    assert_budget_boundary(
        &field_src,
        1 + EDGE_TERMS + 1,
        field_src.len()
            + field_decl_bytes
            + defines_edges_charge(EDGE_TERMS, &long_owner, 3, "field"),
    );

    // All five 60k-character-owner shapes exceed the default 256 MiB output budget cleanly.
    let huge_owner = "O".repeat(60_000);

    let mut huge_struct = format!("pub struct {huge_owner} {{\n");
    for i in 0..7_000 {
        let _ = writeln!(huge_struct, "    f{i}: u8,");
    }
    huge_struct.push('}');

    let mut huge_enum = format!("pub enum {huge_owner} {{\n");
    for i in 0..7_000 {
        let _ = writeln!(huge_enum, "    V{i},");
    }
    huge_enum.push('}');

    let mut huge_trait = format!("pub trait {huge_owner}: T0");
    for i in 1..25_000 {
        let _ = write!(huge_trait, "+T{i}");
    }
    huge_trait.push_str(" {}");

    let mut huge_calls = format!("pub fn {huge_owner}() {{\n");
    for i in 0..12_000 {
        let _ = writeln!(huge_calls, "    c{i}();");
    }
    huge_calls.push('}');

    let mut huge_dyn = format!("pub fn {huge_owner}(");
    for i in 0..7_000 {
        if i > 0 {
            huge_dyn.push(',');
        }
        let _ = write!(huge_dyn, "p{i}:&dyn T{i}");
    }
    huge_dyn.push_str(") {}");

    let mut huge_derive = "#[derive(D0".to_owned();
    for i in 1..3_000 {
        let _ = write!(huge_derive, ",D{i}");
    }
    huge_derive.push_str(")]\npub struct HugeDerive;");

    for (label, src) in [
        ("struct_fields", huge_struct.as_str()),
        ("enum_variants", huge_enum.as_str()),
        ("trait_supertraits", huge_trait.as_str()),
        ("fn_calls", huge_calls.as_str()),
        ("fn_dyn_params", huge_dyn.as_str()),
        ("struct_derives", huge_derive.as_str()),
    ] {
        assert_shape_overflows(label, src);
    }
}
