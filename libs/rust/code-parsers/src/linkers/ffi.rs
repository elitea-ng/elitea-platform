//! AST- and symbol-backed FFI / ABI linker (zero regex).
//!
//! Connects native binary/ABI producers (`#[no_mangle]`, `#[wasm_bindgen]`,
//! `#[pyfunction]`, C/C++ `extern "C"`, JNI `Java_*`, Go `//export`) with
//! foreign-language consumers (Python `ctypes`/`cffi`, Java `native`, C#
//! `[DllImport]`/`[LibraryImport]`, Go `import "C"`, Rust `extern "C"`,
//! TS/JS `Deno.dlopen` / `wasm` calls) through `SymbolType::Contract` nodes
//! (`ffi:<symbol>`, `ffi:jni:<Class>.<method>`, `ffi:py:<symbol>`), bounded
//! by [`MAX_FFI_AST_NODES`] and [`MAX_CONTRACT_FANOUT`].

use crate::grammar_for;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet};
use tree_sitter::Node;

/// Hard AST node bound per file in FFI surface scanning.
pub const MAX_FFI_AST_NODES: usize = 200_000;
/// Maximum endpoints paired on any single FFI contract key (`limit`/`limit+1`).
pub const MAX_CONTRACT_FANOUT: usize = 64;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum FfiRole {
    Producer,
    Consumer,
}

#[derive(Debug, Clone)]
struct FfiHit {
    contract_key: String,
    symbol_name: String,
    file_path: String,
    language: String,
    callable: String,
    line: u32,
    role: FfiRole,
}

fn enclosing_callable_name(res: &ParseResult, line: u32, file_path: &str) -> String {
    let mut best: Option<(u32, String)> = None;
    for sym in &res.symbols {
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor
        ) && sym.range.start.line <= line
            && line <= sym.range.end.line
        {
            let span = sym.range.end.line.saturating_sub(sym.range.start.line);
            if best.as_ref().is_none_or(|(b, _)| span < *b) {
                best = Some((span, sym.qualified_name()));
            }
        }
    }
    best.map_or_else(|| own_stem(file_path), |(_, q)| q)
}

fn own_stem(path: &str) -> String {
    let f = path.rsplit('/').next().unwrap_or(path);
    f.rsplit_once('.').map_or(f, |(s, _)| s).to_owned()
}

fn line_slice<'a>(text: &'a str, sym: &'a Symbol) -> &'a str {
    if let Some(s) = sym.source_text.as_deref()
        && !s.is_empty()
    {
        return s;
    }
    let start = usize::try_from(sym.range.start.line.saturating_sub(1)).unwrap_or(0);
    let end = usize::try_from(sym.range.end.line.max(sym.range.start.line)).unwrap_or(start + 1);
    let mut offset = 0_usize;
    let mut b_start = None;
    let mut b_end = text.len();
    for (idx, line) in text.split_inclusive('\n').enumerate() {
        if idx == start {
            b_start = Some(offset);
        }
        offset += line.len();
        if idx + 1 >= end {
            b_end = offset;
            break;
        }
    }
    b_start.and_then(|s| text.get(s..b_end)).unwrap_or("")
}

fn preceding_window(lines: &[&str], line_1based: u32, lookback: usize) -> String {
    let end = usize::try_from(line_1based).unwrap_or(0).min(lines.len());
    let start = end.saturating_sub(lookback);
    lines[start..end].join("\n")
}

/// Demangle JNI `Java_pkg_sub_Class_method` -> `("pkg.sub.Class.method", "method")`.
fn demangle_jni_name(raw_fn: &str) -> Option<(String, String)> {
    let rest = raw_fn.strip_prefix("Java_")?;
    let mut segments = Vec::new();
    let mut cur = String::new();
    let chars: Vec<char> = rest.chars().collect();
    let mut i = 0_usize;
    while i < chars.len() {
        if chars[i] == '_' {
            match chars.get(i + 1) {
                Some('1') => {
                    cur.push('_');
                    i += 2;
                    continue;
                }
                Some('2') => {
                    cur.push(';');
                    i += 2;
                    continue;
                }
                Some('3') => {
                    cur.push('[');
                    i += 2;
                    continue;
                }
                _ => {
                    segments.push(std::mem::take(&mut cur));
                    i += 1;
                    continue;
                }
            }
        }
        cur.push(chars[i]);
        i += 1;
    }
    if !cur.is_empty() {
        segments.push(cur);
    }
    if segments.len() < 2 {
        return None;
    }
    let method = segments.last()?.clone();
    let cls = segments[segments.len() - 2].clone();
    Some((format!("{cls}.{method}"), method))
}

fn extract_quoted_value(window: &str, key: &str) -> Option<String> {
    let pos = window.find(key)?;
    let rest = &window[pos + key.len()..];
    let bound = rest.floor_char_boundary(rest.len().min(64));
    let slice = &rest[..bound];
    let qpos = slice.find(['"', '\''])?;
    let q = slice.as_bytes()[qpos] as char;
    let after = &slice[qpos + 1..];
    let end = after.find(q)?;
    let val = after[..end].trim();
    (!val.is_empty()).then(|| val.to_owned())
}

fn extract_python_ffi_hits(
    file_path: &str,
    text: &str,
    res: &ParseResult,
    grammar: &tree_sitter::Language,
) -> Vec<FfiHit> {
    let mut parser = tree_sitter::Parser::new();
    if parser.set_language(grammar).is_err() {
        return Vec::new();
    }
    let Some(tree) = parser.parse(text, None) else {
        return Vec::new();
    };
    let mut lib_vars: BTreeSet<String> = BTreeSet::new();
    let mut call_nodes: Vec<Node<'_>> = Vec::new();
    let mut stack = vec![tree.root_node()];
    let mut visited = 0_usize;
    while let Some(node) = stack.pop() {
        visited += 1;
        if visited > MAX_FFI_AST_NODES {
            break;
        }
        let kind = node.kind();
        if kind.contains("comment") {
            continue;
        }
        if kind == "assignment" {
            let mut cursor = node.walk();
            let kids: Vec<Node<'_>> = node.named_children(&mut cursor).collect();
            if kids.len() >= 2
                && kids[0].kind() == "identifier"
                && let Some(lhs) = crate::visit_support::ident(text, kids[0])
                && let Some(rhs) = crate::visit_support::raw_node_text_opt(text, kids[1])
                && (rhs.contains("CDLL")
                    || rhs.contains("WinDLL")
                    || rhs.contains("OleDLL")
                    || rhs.contains("LoadLibrary")
                    || rhs.contains("dlopen"))
            {
                lib_vars.insert(lhs.to_owned());
            }
        } else if kind == "call" {
            call_nodes.push(node);
        }
        let mut cursor = node.walk();
        for child in node.children(&mut cursor) {
            stack.push(child);
        }
    }
    if lib_vars.is_empty() {
        return Vec::new();
    }
    let mut hits = Vec::new();
    for call in call_nodes {
        let mut cursor = call.walk();
        let Some(func) = call.children(&mut cursor).next() else {
            continue;
        };
        if func.kind() != "attribute" {
            continue;
        }
        let Some(raw) = crate::visit_support::raw_node_text_opt(text, func) else {
            continue;
        };
        let Some((var, fn_name)) = raw.split_once('.') else {
            continue;
        };
        if lib_vars.contains(var.trim()) && !fn_name.is_empty() && !fn_name.starts_with('_') {
            let line = u32::try_from(call.start_position().row).unwrap_or(0) + 1;
            let callable = enclosing_callable_name(res, line, file_path);
            let sym = fn_name.trim();
            hits.push(FfiHit {
                contract_key: format!("ffi:{sym}"),
                symbol_name: sym.to_owned(),
                file_path: file_path.to_owned(),
                language: res.language.clone(),
                callable,
                line,
                role: FfiRole::Consumer,
            });
        }
    }
    hits
}

#[allow(
    clippy::too_many_lines,
    reason = "AST extractor for Go cgo, C/C++ extern C, Rust extern C, and Deno.dlopen"
)]
fn extract_cgo_or_wasm_calls(
    file_path: &str,
    text: &str,
    res: &ParseResult,
    grammar: &tree_sitter::Language,
) -> Vec<FfiHit> {
    let lang = res.language.as_str();
    let has_cgo = lang == "go" && res.imports.iter().any(|imp| imp == "C");
    let mut parser = tree_sitter::Parser::new();
    if parser.set_language(grammar).is_err() {
        return Vec::new();
    }
    let Some(tree) = parser.parse(text, None) else {
        return Vec::new();
    };
    let mut hits = Vec::new();
    let mut stack = vec![tree.root_node()];
    let mut visited = 0_usize;
    while let Some(node) = stack.pop() {
        visited += 1;
        if visited > MAX_FFI_AST_NODES {
            break;
        }
        let kind = node.kind();
        if kind.contains("comment") {
            continue;
        }
        if kind == "call_expression" {
            let line = u32::try_from(node.start_position().row).unwrap_or(0) + 1;
            let callable = enclosing_callable_name(res, line, file_path);
            let raw = crate::visit_support::raw_node_text(text, node);
            if has_cgo
                && let Some(callee) = node.children(&mut node.walk()).next()
                && callee.kind() == "selector_expression"
                && let Some(ctext) = crate::visit_support::raw_node_text_opt(text, callee)
                && let Some(c_fn) = ctext.strip_prefix("C.")
                && !c_fn.is_empty()
                && !matches!(c_fn, "CString" | "GoString" | "free" | "malloc")
            {
                hits.push(FfiHit {
                    contract_key: format!("ffi:{c_fn}"),
                    symbol_name: c_fn.to_owned(),
                    file_path: file_path.to_owned(),
                    language: res.language.clone(),
                    callable,
                    line,
                    role: FfiRole::Consumer,
                });
            } else if matches!(lang, "typescript" | "javascript")
                && raw.contains("dlopen(")
                && let Some(args) = node.child_by_field_name("arguments")
            {
                let mut ac = args.walk();
                for arg in args.named_children(&mut ac) {
                    if arg.kind() == "object" {
                        let mut oc = arg.walk();
                        for pair in arg.named_children(&mut oc) {
                            if pair.kind() == "pair"
                                && let Some(key_node) = pair.child_by_field_name("key")
                                && let Some(fn_name) =
                                    crate::visit_support::raw_node_text_opt(text, key_node)
                            {
                                let clean = fn_name.trim_matches(|c| matches!(c, '"' | '\''));
                                if !clean.is_empty()
                                    && clean.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
                                {
                                    hits.push(FfiHit {
                                        contract_key: format!("ffi:{clean}"),
                                        symbol_name: clean.to_owned(),
                                        file_path: file_path.to_owned(),
                                        language: res.language.clone(),
                                        callable: callable.clone(),
                                        line,
                                        role: FfiRole::Consumer,
                                    });
                                }
                            }
                        }
                    }
                }
            }
        } else if lang == "cpp"
            && kind == "linkage_specification"
            && let Some(raw) = crate::visit_support::raw_node_text_opt(text, node)
            && raw.contains("\"C\"")
        {
            // Check function definitions vs declarations inside extern "C"
            let mut inner = vec![node];
            while let Some(n) = inner.pop() {
                visited += 1;
                if visited > MAX_FFI_AST_NODES {
                    break;
                }
                if n.kind() == "function_definition" {
                    let line = u32::try_from(n.start_position().row).unwrap_or(0) + 1;
                    let callable = enclosing_callable_name(res, line, file_path);
                    let bare = callable.rsplit('.').next().unwrap_or(&callable);
                    if !bare.is_empty() {
                        hits.push(FfiHit {
                            contract_key: format!("ffi:{bare}"),
                            symbol_name: bare.to_owned(),
                            file_path: file_path.to_owned(),
                            language: res.language.clone(),
                            callable: callable.clone(),
                            line,
                            role: FfiRole::Producer,
                        });
                    }
                } else {
                    let mut c = n.walk();
                    for ch in n.children(&mut c) {
                        inner.push(ch);
                    }
                }
            }
            continue;
        } else if lang == "rust" && kind == "foreign_mod_item" {
            // extern "C" { fn foo(...); }
            let mut inner = vec![node];
            while let Some(n) = inner.pop() {
                visited += 1;
                if visited > MAX_FFI_AST_NODES {
                    break;
                }
                if n.kind() == "function_signature_item" {
                    let mut c = n.walk();
                    if let Some(id) = n.children(&mut c).find(|k| k.kind() == "identifier")
                        && let Some(fname) = crate::visit_support::ident(text, id)
                    {
                        let line = u32::try_from(n.start_position().row).unwrap_or(0) + 1;
                        let callable = enclosing_callable_name(res, line, file_path);
                        hits.push(FfiHit {
                            contract_key: format!("ffi:{fname}"),
                            symbol_name: fname.to_owned(),
                            file_path: file_path.to_owned(),
                            language: res.language.clone(),
                            callable,
                            line,
                            role: FfiRole::Consumer,
                        });
                    }
                } else {
                    let mut c = n.walk();
                    for ch in n.children(&mut c) {
                        inner.push(ch);
                    }
                }
            }
            continue;
        }
        let mut cursor = node.walk();
        for child in node.children(&mut cursor) {
            stack.push(child);
        }
    }
    hits
}

fn push_ffi_hit(by_key: &mut BTreeMap<String, Vec<FfiHit>>, hit: FfiHit) {
    by_key
        .entry(hit.contract_key.clone())
        .or_default()
        .push(hit);
}

/// Extract FFI/ABI contracts (`ffi:<symbol>`, `ffi:jni:<Class>.<method>`),
/// `Defines` / `Consumes` edges, and cross-language `Calls` links.
#[must_use]
#[allow(clippy::too_many_lines, reason = "multi-language FFI extractor")]
pub fn link_ffi_surfaces(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> (Vec<(String, Symbol)>, Vec<Relationship>, usize) {
    let mut by_key: BTreeMap<String, Vec<FfiHit>> = BTreeMap::new();

    for (file_path, res) in results {
        let Some(text) = source_texts.get(file_path) else {
            continue;
        };
        let lang = res.language.as_str();
        let lines: Vec<&str> = text.lines().collect();

        if lang == "python"
            && (text.contains("ctypes") || text.contains("dlopen"))
            && let Some(grammar) = grammar_for(lang, file_path)
        {
            for hit in extract_python_ffi_hits(file_path, text, res, &grammar) {
                push_ffi_hit(&mut by_key, hit);
            }
        }
        if ((lang == "go" && res.imports.iter().any(|i| i == "C"))
            || (lang == "cpp" && text.contains("extern \"C\""))
            || (lang == "rust" && text.contains("extern \"C\""))
            || (matches!(lang, "typescript" | "javascript") && text.contains("dlopen(")))
            && let Some(grammar) = grammar_for(lang, file_path)
        {
            for hit in extract_cgo_or_wasm_calls(file_path, text, res, &grammar) {
                push_ffi_hit(&mut by_key, hit);
            }
        }

        // Symbol-driven FFI attributes across Rust, C/C++, Go cgo, Java, C#, TS wasm
        for sym in &res.symbols {
            if !matches!(
                sym.symbol_type,
                SymbolType::Function | SymbolType::Method | SymbolType::Constructor
            ) {
                continue;
            }
            let qual = sym.qualified_name();
            let slice = line_slice(text, sym);
            let win = preceding_window(&lines, sym.range.start.line, 4);
            let combined = format!("{win}\n{slice}");
            let bare = sym.name.as_str();

            if lang == "rust"
                && (combined.contains("no_mangle")
                    || combined.contains("export_name")
                    || combined.contains("wasm_bindgen")
                    || combined.contains("pyfunction"))
            {
                let export_sym = extract_quoted_value(&combined, "export_name")
                    .unwrap_or_else(|| bare.to_owned());
                push_ffi_hit(
                    &mut by_key,
                    FfiHit {
                        contract_key: format!("ffi:{export_sym}"),
                        symbol_name: export_sym.clone(),
                        file_path: file_path.clone(),
                        language: res.language.clone(),
                        callable: qual.clone(),
                        line: sym.range.start.line,
                        role: FfiRole::Producer,
                    },
                );
                if combined.contains("pyfunction") {
                    push_ffi_hit(
                        &mut by_key,
                        FfiHit {
                            contract_key: format!("ffi:py:{export_sym}"),
                            symbol_name: export_sym,
                            file_path: file_path.clone(),
                            language: res.language.clone(),
                            callable: qual,
                            line: sym.range.start.line,
                            role: FfiRole::Producer,
                        },
                    );
                }
            } else if lang == "cpp" && bare.starts_with("Java_") {
                push_ffi_hit(
                    &mut by_key,
                    FfiHit {
                        contract_key: format!("ffi:{bare}"),
                        symbol_name: bare.to_owned(),
                        file_path: file_path.clone(),
                        language: res.language.clone(),
                        callable: qual.clone(),
                        line: sym.range.start.line,
                        role: FfiRole::Producer,
                    },
                );
                if let Some((jni_cls_meth, meth)) = demangle_jni_name(bare) {
                    push_ffi_hit(
                        &mut by_key,
                        FfiHit {
                            contract_key: format!("ffi:jni:{jni_cls_meth}"),
                            symbol_name: jni_cls_meth,
                            file_path: file_path.clone(),
                            language: res.language.clone(),
                            callable: qual.clone(),
                            line: sym.range.start.line,
                            role: FfiRole::Producer,
                        },
                    );
                    push_ffi_hit(
                        &mut by_key,
                        FfiHit {
                            contract_key: format!("ffi:{meth}"),
                            symbol_name: meth,
                            file_path: file_path.clone(),
                            language: res.language.clone(),
                            callable: qual,
                            line: sym.range.start.line,
                            role: FfiRole::Producer,
                        },
                    );
                }
            } else if lang == "go" && win.contains("//export ") {
                for line in win.lines() {
                    if let Some(exp) = line.trim().strip_prefix("//export ") {
                        let sym_name = exp.trim();
                        if !sym_name.is_empty() {
                            push_ffi_hit(
                                &mut by_key,
                                FfiHit {
                                    contract_key: format!("ffi:{sym_name}"),
                                    symbol_name: sym_name.to_owned(),
                                    file_path: file_path.clone(),
                                    language: res.language.clone(),
                                    callable: qual.clone(),
                                    line: sym.range.start.line,
                                    role: FfiRole::Producer,
                                },
                            );
                        }
                    }
                }
            } else if lang == "java" && slice.contains(" native ") {
                push_ffi_hit(
                    &mut by_key,
                    FfiHit {
                        contract_key: format!("ffi:jni:{qual}"),
                        symbol_name: qual.clone(),
                        file_path: file_path.clone(),
                        language: res.language.clone(),
                        callable: qual.clone(),
                        line: sym.range.start.line,
                        role: FfiRole::Consumer,
                    },
                );
                push_ffi_hit(
                    &mut by_key,
                    FfiHit {
                        contract_key: format!("ffi:{bare}"),
                        symbol_name: bare.to_owned(),
                        file_path: file_path.clone(),
                        language: res.language.clone(),
                        callable: qual,
                        line: sym.range.start.line,
                        role: FfiRole::Consumer,
                    },
                );
            } else if lang == "csharp"
                && (combined.contains("DllImport") || combined.contains("LibraryImport"))
            {
                let entry_sym = extract_quoted_value(&combined, "EntryPoint")
                    .unwrap_or_else(|| bare.to_owned());
                push_ffi_hit(
                    &mut by_key,
                    FfiHit {
                        contract_key: format!("ffi:{entry_sym}"),
                        symbol_name: entry_sym,
                        file_path: file_path.clone(),
                        language: res.language.clone(),
                        callable: qual,
                        line: sym.range.start.line,
                        role: FfiRole::Consumer,
                    },
                );
            }
        }
    }

    // Link TS/JS Calls to imported `.wasm` exported symbol matching known `ffi:<sym>` Producer
    let wasm_exports: BTreeSet<String> = by_key
        .iter()
        .filter_map(|(k, hits)| {
            hits.iter()
                .any(|h| h.role == FfiRole::Producer)
                .then(|| k.strip_prefix("ffi:").map(str::to_owned))
                .flatten()
        })
        .collect();
    if !wasm_exports.is_empty() {
        for (file_path, res) in results {
            if !matches!(res.language.as_str(), "typescript" | "javascript") {
                continue;
            }
            let imports_wasm = res.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Imports
                    && (r.target_symbol.contains("wasm") || r.target_symbol.ends_with("_bg"))
            });
            if !imports_wasm {
                continue;
            }
            for rel in &res.relationships {
                if rel.relationship_type == RelationshipType::Calls {
                    let bare = rel
                        .target_symbol
                        .rsplit('.')
                        .next()
                        .unwrap_or(&rel.target_symbol);
                    if wasm_exports.contains(bare) {
                        push_ffi_hit(
                            &mut by_key,
                            FfiHit {
                                contract_key: format!("ffi:{bare}"),
                                symbol_name: bare.to_owned(),
                                file_path: file_path.clone(),
                                language: res.language.clone(),
                                callable: rel.source_symbol.clone(),
                                line: rel.source_range.map_or(1, |r| r.start.line),
                                role: FfiRole::Consumer,
                            },
                        );
                    }
                }
            }
        }
    }

    let mut contracts: BTreeMap<String, (String, Symbol)> = BTreeMap::new();
    let mut rels = Vec::new();
    let mut cross_count = 0_usize;
    let mut seen_cross: BTreeSet<(String, String, String, String)> = BTreeSet::new();

    for (key, hits) in &by_key {
        let mut producers = Vec::new();
        let mut consumers = Vec::new();
        let mut seen_ep = BTreeSet::new();
        for h in hits {
            if !seen_ep.insert((
                h.file_path.clone(),
                h.callable.clone(),
                h.role == FfiRole::Producer,
            )) {
                continue;
            }
            match h.role {
                FfiRole::Producer => producers.push(h),
                FfiRole::Consumer => consumers.push(h),
            }
        }
        if producers.is_empty() {
            continue;
        }
        let anchor = producers[0];
        let contract_file = &anchor.file_path;
        contracts.entry(key.clone()).or_insert_with(|| {
            let mut s = Symbol::new(
                key.clone(),
                SymbolType::Contract,
                Scope::Global,
                Range::new(anchor.line, 0, anchor.line, 0),
                contract_file,
            );
            s.full_name = Some(key.clone());
            s.metadata
                .insert("contract_kind".to_owned(), Value::String("ffi".to_owned()));
            s.metadata.insert(
                "abi_symbol".to_owned(),
                Value::String(anchor.symbol_name.clone()),
            );
            (contract_file.clone(), s)
        });

        for ep in producers
            .iter()
            .chain(consumers.iter())
            .take(MAX_CONTRACT_FANOUT)
        {
            let rel_type = if ep.role == FfiRole::Producer {
                RelationshipType::Defines
            } else {
                RelationshipType::Consumes
            };
            let mut r =
                Relationship::new(ep.callable.clone(), key.clone(), rel_type, &ep.file_path);
            r.target_file = Some(contract_file.clone());
            r.source_range = Some(Range::new(ep.line, 0, ep.line, 0));
            r.annotations
                .insert("obj_kind".to_owned(), Value::String("ffi".to_owned()));
            rels.push(r);
        }

        if producers.len().saturating_mul(consumers.len())
            > MAX_CONTRACT_FANOUT * MAX_CONTRACT_FANOUT
        {
            continue;
        }
        for c in consumers.iter().take(MAX_CONTRACT_FANOUT) {
            for p in producers.iter().take(MAX_CONTRACT_FANOUT) {
                if c.file_path == p.file_path
                    || !seen_cross.insert((
                        c.file_path.clone(),
                        c.callable.clone(),
                        p.file_path.clone(),
                        p.callable.clone(),
                    ))
                {
                    continue;
                }
                let mut r = Relationship::new(
                    c.callable.clone(),
                    p.callable.clone(),
                    RelationshipType::Calls,
                    &c.file_path,
                );
                r.target_file = Some(p.file_path.clone());
                r.source_range = Some(Range::new(c.line, 0, c.line, 0));
                let is_cross = c.language != p.language;
                r.annotations = Map::from_iter([
                    ("cross_language".to_owned(), Value::Bool(is_cross)),
                    ("cross_concern".to_owned(), Value::Bool(true)),
                    ("via_contract".to_owned(), Value::String(key.clone())),
                ]);
                rels.push(r);
                if is_cross {
                    cross_count += 1;
                }
            }
        }
    }

    (contracts.into_values().collect(), rels, cross_count)
}
