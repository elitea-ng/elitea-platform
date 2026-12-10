//! Deterministic test-to-production linker (`tested_by` edges via
//! `RelationshipType::References` with `link_kind: "tested_by"`), preserving the
//! invariant that `Calls` never links production code into test code.

use crate::model::{ParseResult, Relationship, RelationshipType, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap};

const TEST_DIR_TOKENS: &[&str] = &["/tests/", "/test/", "/__tests__/", "/spec/"];

/// Returns `true` when `path` identifies a test file by directory or naming convention.
#[must_use]
pub(crate) fn is_test_path(path: &str) -> bool {
    let lower = path.to_ascii_lowercase();
    if lower.starts_with("tests/")
        || lower.starts_with("test/")
        || TEST_DIR_TOKENS.iter().any(|tok| lower.contains(tok))
    {
        return true;
    }
    let file = lower.rsplit('/').next().unwrap_or(&lower);
    if file == "conftest.py"
        || file.contains(".test.")
        || file.contains(".spec.")
        || file.ends_with("test.java")
        || file.ends_with("tests.java")
        || file.ends_with("test.cs")
        || file.ends_with("tests.cs")
    {
        return true;
    }
    let stem = file.rsplit_once('.').map_or(file, |(s, _)| s);
    stem.starts_with("test_")
        || stem.starts_with("test-")
        || stem.ends_with("_test")
        || stem.ends_with("-test")
}

/// Returns `true` when `path` or symbol `metadata["is_test"]` marks test code.
#[must_use]
pub fn is_test_symbol(path: &str, sym: &Symbol) -> bool {
    if sym
        .metadata
        .get("is_test")
        .and_then(Value::as_bool)
        .unwrap_or(false)
    {
        return true;
    }
    is_test_path(path)
}

fn file_stem(path: &str) -> String {
    let f = path.rsplit('/').next().unwrap_or(path);
    f.rsplit_once('.')
        .map_or(f, |(s, _)| s)
        .to_ascii_lowercase()
}

fn strip_test_file_stem(stem: &str) -> String {
    stem.strip_prefix("test_")
        .or_else(|| stem.strip_prefix("test-"))
        .unwrap_or(stem)
        .strip_suffix("_test")
        .or_else(|| {
            stem.strip_prefix("test_")
                .or_else(|| stem.strip_prefix("test-"))
                .unwrap_or(stem)
                .strip_suffix("-test")
        })
        .unwrap_or_else(|| {
            stem.strip_prefix("test_")
                .or_else(|| stem.strip_prefix("test-"))
                .unwrap_or(stem)
        })
        .to_owned()
}

fn strip_test_class_name(name: &str) -> Option<&str> {
    if let Some(rest) = name.strip_prefix("Test")
        && !rest.is_empty()
    {
        return Some(rest);
    }
    if let Some(head) = name.strip_suffix("Tests").filter(|h| !h.is_empty()) {
        return Some(head);
    }
    name.strip_suffix("Test").filter(|h| !h.is_empty())
}

fn is_arch_target(sym: &Symbol) -> bool {
    !matches!(
        sym.symbol_type,
        SymbolType::Parameter | SymbolType::Variable | SymbolType::Field | SymbolType::Property
    )
}

/// Emit deterministic test-to-production relationships (reverse direction: test
/// symbol `--[References (tested_by)]-->` production symbol, plus same-stem
/// module pairing).
#[must_use]
#[allow(clippy::too_many_lines, reason = "stem and symbol matching passes")]
pub fn link_tests_to_production(results: &BTreeMap<String, ParseResult>) -> Vec<Relationship> {
    // Index production symbols by bare name and by `(language, stripped_stem)`.
    let mut prod_by_stem: HashMap<(String, String), Vec<(&str, String)>> = HashMap::new();
    let mut prod_by_name: HashMap<(String, String), Vec<(&str, String)>> = HashMap::new();

    for (file_path, res) in results {
        // Index module symbols AND top-level arch targets by file stem so languages
        // whose AST parser omits explicit Module nodes still participate in stem matching.
        let stem = file_stem(file_path);
        for sym in &res.symbols {
            if is_test_symbol(file_path, sym) || !is_arch_target(sym) {
                continue;
            }
            let qual = sym.qualified_name();
            if sym.symbol_type == SymbolType::Module
                || (matches!(
                    sym.symbol_type,
                    SymbolType::Class
                        | SymbolType::Struct
                        | SymbolType::Interface
                        | SymbolType::Trait
                        | SymbolType::Function
                ) && sym
                    .parent_symbol
                    .as_deref()
                    .is_none_or(|p| p.eq_ignore_ascii_case(&stem)))
            {
                prod_by_stem
                    .entry((res.language.clone(), stem.clone()))
                    .or_default()
                    .push((file_path.as_str(), qual.clone()));
            }
            if matches!(
                sym.symbol_type,
                SymbolType::Class
                    | SymbolType::Struct
                    | SymbolType::Interface
                    | SymbolType::Trait
                    | SymbolType::Function
                    | SymbolType::Method
            ) {
                prod_by_name
                    .entry((res.language.clone(), sym.name.clone()))
                    .or_default()
                    .push((file_path.as_str(), qual));
            }
        }
    }

    let mut out = Vec::new();
    let mut seen: BTreeSet<(String, String, String)> = BTreeSet::new();

    for (file_path, res) in results {
        // 1. Class proxy, same-stem fallback, & direct test calls onto production symbols.
        let target_stem = strip_test_file_stem(&file_stem(file_path));
        for sym in &res.symbols {
            if !is_test_symbol(file_path, sym) || !is_arch_target(sym) {
                continue;
            }
            let src_qual = sym.qualified_name();
            if (sym.symbol_type == SymbolType::Module
                || (is_test_symbol(file_path, sym)
                    && matches!(sym.symbol_type, SymbolType::Function | SymbolType::Class)))
                && let Some(hits) = prod_by_stem.get(&(res.language.clone(), target_stem.clone()))
            {
                for (tf, tq) in hits {
                    if seen.insert((file_path.clone(), src_qual.clone(), tq.clone())) {
                        out.push(make_test_rel(
                            file_path,
                            &src_qual,
                            tf,
                            tq,
                            "same_stem",
                            sym,
                        ));
                    }
                }
            }
            if let Some(prod_cls) = strip_test_class_name(&sym.name)
                && let Some(hits) = prod_by_name.get(&(res.language.clone(), prod_cls.to_owned()))
                && hits.len() <= 2
            {
                for (tf, tq) in hits {
                    if seen.insert((file_path.clone(), src_qual.clone(), tq.clone())) {
                        out.push(make_test_rel(
                            file_path,
                            &src_qual,
                            tf,
                            tq,
                            "class_proxy",
                            sym,
                        ));
                    }
                }
            }
        }

        // 2. Test calls targeting production functions/methods -> explicit tested_by.
        let mut sym_by_name: HashMap<String, &Symbol> =
            HashMap::with_capacity(res.symbols.len() * 2);
        for sym in &res.symbols {
            sym_by_name.entry(sym.qualified_name()).or_insert(sym);
            sym_by_name.entry(sym.name.clone()).or_insert(sym);
        }
        for rel in &res.relationships {
            if !matches!(
                rel.relationship_type,
                RelationshipType::Calls | RelationshipType::Creates
            ) {
                continue;
            }
            let src_sym = sym_by_name.get(&rel.source_symbol).copied();
            let is_test = src_sym.map_or_else(
                || TEST_DIR_TOKENS.iter().any(|t| file_path.contains(t)),
                |s| is_test_symbol(file_path, s),
            );
            if !is_test {
                continue;
            }
            let bare_target = rel
                .target_symbol
                .rsplit('.')
                .next()
                .unwrap_or(&rel.target_symbol);
            if let Some(hits) = prod_by_name.get(&(res.language.clone(), bare_target.to_owned()))
                && hits.len() == 1
            {
                let (tf, tq) = &hits[0];
                if seen.insert((file_path.clone(), rel.source_symbol.clone(), tq.clone())) {
                    let mut r = Relationship::new(
                        rel.source_symbol.clone(),
                        tq.clone(),
                        RelationshipType::References,
                        file_path,
                    );
                    r.target_file = Some((*tf).to_owned());
                    r.source_range = rel.source_range;
                    r.annotations = Map::from_iter([
                        (
                            "link_kind".to_owned(),
                            Value::String("tested_by".to_owned()),
                        ),
                        (
                            "matcher".to_owned(),
                            Value::String("test_call_target".to_owned()),
                        ),
                    ]);
                    out.push(r);
                }
            }
        }
    }

    out
}

fn make_test_rel(
    src_file: &str,
    src_qual: &str,
    target_file: &str,
    target_qual: &str,
    matcher: &str,
    sym: &Symbol,
) -> Relationship {
    let mut r = Relationship::new(
        src_qual.to_owned(),
        target_qual.to_owned(),
        RelationshipType::References,
        src_file,
    );
    r.target_file = Some(target_file.to_owned());
    r.source_range = Some(sym.range);
    r.annotations = Map::from_iter([
        (
            "link_kind".to_owned(),
            Value::String("tested_by".to_owned()),
        ),
        ("matcher".to_owned(), Value::String(matcher.to_owned())),
    ]);
    r
}
