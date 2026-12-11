//! Two-pass intra-repository `#define` harvester and byte/line-preserving
//! lexical macro neutralizer for C++ (`ParseOptions::ekg_v2()`).
//!
//! Tree-sitter C++ runs without a C preprocessor, so project macros such as
//! namespace wrappers, export/visibility specifiers, constexpr modifiers, or
//! SFINAE/concept helpers wrap namespaces and classes in `ERROR` nodes or turn
//! conditional attributes into spurious function declarations.
//!
//! [`MacroTable::collect`] scans `#define` directives across repository files
//! and classifies declaration/namespace macros by their C++ expansion tokens.
//! [`MacroTable::neutralize`] then rewrites recognized macro tokens into
//! valid C++ keywords, balanced `namespace <id> {` / `}` pairs, or ASCII
//! spaces of the **exact same byte length and newline layout**, keeping every
//! AST `Range` and original `source_text` byte-accurate.

use crate::input::Sources;
use elitea_engine_core::pystr::{Errors, decode_text};
use std::collections::{HashMap, HashSet};

/// Maximum `#define` continuation lines scanned per directive.
const MAX_DEFINE_CONTINUATIONS: usize = 256;
/// Maximum hops when resolving single-identifier `#define A B` chains.
const MAX_MACRO_ALIAS_HOPS: usize = 4;
/// Maximum callees recorded per function-like macro definition.
const MAX_MACRO_CALLEES_PER_DEF: usize = 8;
/// Maximum hops when expanding macro-to-macro calls.
const MAX_MACRO_CALLEE_HOPS: usize = 2;

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum MacroClass {
    /// Expands to empty, attribute (`[[...]]`, `__attribute__`, `__declspec`),
    /// linkage/pragma, or visibility specifier.
    Blank,
    /// Expands to a C++ declaration/statement modifier keyword such as
    /// `constexpr`, `consteval`, `constinit`, `noexcept`, `inline`, etc.
    Keyword(&'static str),
    /// Expands to one or more `namespace [inline] <id> {` blocks.
    NamespaceOpen(Option<String>),
    /// Expands to closing namespace brace(s) `}`.
    NamespaceClose,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum FuncMacroClass {
    Blank,
    EnableIf,
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct RawMacroDef {
    func_like: bool,
    params: Vec<String>,
    body: String,
}

#[derive(Debug, Clone)]
struct RawFuncDef {
    params: Vec<String>,
    body: String,
    ndebug_branch: bool,
}

/// Classified intra-repository `#define` table for C++ macro neutralization
/// and macro-body callee attribution.
#[derive(Debug, Default, Clone)]
pub(super) struct MacroTable {
    object_macros: HashMap<String, MacroClass>,
    func_macros: HashMap<String, FuncMacroClass>,
    all_macros: HashSet<String>,
    macro_callees: HashMap<String, Vec<String>>,
    inline_namespaces: HashSet<String>,
}

impl MacroTable {
    /// Scan header/source `#define` directives across `files` and build a
    /// classified table of declaration, namespace, SFINAE, and callee macros.
    #[cfg_attr(not(test), allow(dead_code))]
    #[must_use]
    pub(super) fn collect(files: &[String], sources: Sources<'_>) -> Self {
        let mut raw_objs: HashMap<String, Vec<String>> = HashMap::new();
        let mut raw_funcs: HashMap<String, Vec<RawFuncDef>> = HashMap::new();
        let mut all_macros: HashSet<String> = HashSet::new();

        for is_test_pass in [false, true] {
            for path in files {
                if is_test_header_or_source(path) != is_test_pass {
                    continue;
                }
                let Ok(bytes) = sources.read(path) else {
                    continue;
                };
                let text = decode_text(&bytes, Errors::Ignore);
                collect_defines_from_text(
                    &text,
                    is_test_pass,
                    &mut raw_objs,
                    &mut raw_funcs,
                    &mut all_macros,
                );
            }
        }

        Self::finish_collect(&raw_objs, &raw_funcs, all_macros)
    }

    /// Build a [`MacroTable`] from already-decoded `(path, text)` pairs without
    /// re-reading files from `Sources`.
    #[must_use]
    pub(super) fn collect_from_texts<'a, I>(items: I) -> Self
    where
        I: IntoIterator<Item = (&'a str, &'a str)>,
    {
        let items: Vec<(&'a str, &'a str)> = items.into_iter().collect();
        let mut raw_objs: HashMap<String, Vec<String>> = HashMap::new();
        let mut raw_funcs: HashMap<String, Vec<RawFuncDef>> = HashMap::new();
        let mut all_macros: HashSet<String> = HashSet::new();

        for is_test_pass in [false, true] {
            for &(path, text) in &items {
                if is_test_header_or_source(path) != is_test_pass {
                    continue;
                }
                collect_defines_from_text(
                    text,
                    is_test_pass,
                    &mut raw_objs,
                    &mut raw_funcs,
                    &mut all_macros,
                );
            }
        }

        Self::finish_collect(&raw_objs, &raw_funcs, all_macros)
    }

    fn finish_collect(
        raw_objs: &HashMap<String, Vec<String>>,
        raw_funcs: &HashMap<String, Vec<RawFuncDef>>,
        all_macros: HashSet<String>,
    ) -> Self {
        let inline_namespaces = harvest_inline_namespaces(raw_objs);
        let resolved = resolve_object_macros(raw_objs);
        let func_macros = classify_function_macros(raw_funcs);
        let macro_callees = harvest_macro_callees(raw_funcs, &func_macros, &all_macros);

        Self {
            object_macros: resolved,
            func_macros,
            all_macros,
            macro_callees,
            inline_namespaces,
        }
    }

    pub(super) fn inline_namespaces(&self) -> &HashSet<String> {
        &self.inline_namespaces
    }

    pub(super) fn is_macro(&self, name: &str) -> bool {
        let short = name.rsplit("::").next().unwrap_or(name);
        self.all_macros.contains(name) || self.all_macros.contains(short)
    }

    pub(super) fn callees_of(&self, name: &str) -> &[String] {
        let short = name.rsplit("::").next().unwrap_or(name);
        self.macro_callees
            .get(name)
            .or_else(|| self.macro_callees.get(short))
            .map_or(&[][..], Vec::as_slice)
    }

    fn func_macro_class(&self, ident: &str) -> Option<FuncMacroClass> {
        if let Some(&cls) = self.func_macros.get(ident) {
            return Some(cls);
        }
        is_known_attribute_func_macro(ident).then_some(FuncMacroClass::Blank)
    }

    /// Rewrite recognized macro invocations inside `text` while preserving the
    /// exact byte length and `\n` byte index of every line.
    #[must_use]
    pub(super) fn neutralize(&self, text: &str) -> String {
        let mut out = text.as_bytes().to_vec();
        let len = out.len();

        let tokens = scan_neutralizable_tokens(text);
        if tokens.is_empty() {
            return text.to_owned();
        }

        // Track per-family Open/Close balance across this file so `#ifdef`
        // imbalanced namespace macros never emit an unmatched `{` or `}`.
        let mut open_counts: HashMap<String, usize> = HashMap::new();
        let mut close_counts: HashMap<String, usize> = HashMap::new();
        for tok in &tokens {
            let is_func_handled =
                tok.func_call_end.is_some() && self.func_macro_class(&tok.ident).is_some();
            if !is_func_handled
                && let Some(cls) =
                    self.classify_token(&tok.ident, tok.line_alone, tok.next_ident.as_deref())
            {
                let fam = namespace_family(&tok.ident);
                match cls {
                    MacroClass::NamespaceOpen(_) => {
                        *open_counts.entry(fam).or_default() += 1;
                    }
                    MacroClass::NamespaceClose => {
                        *close_counts.entry(fam).or_default() += 1;
                    }
                    MacroClass::Blank | MacroClass::Keyword(_) => {}
                }
            }
        }

        for tok in tokens {
            if let Some(call_end) = tok.func_call_end
                && let Some(fcls) = self.func_macro_class(&tok.ident)
            {
                if call_end <= len && tok.start < call_end {
                    neutralize_func_call(&mut out, tok.start, call_end, fcls);
                }
                continue;
            }

            let Some(cls) =
                self.classify_token(&tok.ident, tok.line_alone, tok.next_ident.as_deref())
            else {
                continue;
            };
            let span_len = tok.end.saturating_sub(tok.start);
            if span_len == 0 || tok.end > len {
                continue;
            }
            match cls {
                MacroClass::Blank => {
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                }
                MacroClass::Keyword(kw) => {
                    if span_len >= kw.len() {
                        blank_preserving_newlines(&mut out[tok.start..tok.end]);
                        out[tok.start..tok.start + kw.len()].copy_from_slice(kw.as_bytes());
                    } else {
                        blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    }
                }
                MacroClass::NamespaceOpen(ns_opt) => {
                    let fam = namespace_family(&tok.ident);
                    let balanced = open_counts.get(&fam).copied().unwrap_or(0) > 0
                        && open_counts.get(&fam) == close_counts.get(&fam);
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    if balanced && let Some(ns) = ns_opt {
                        let repl = format!("namespace {ns} {{");
                        if repl.len() <= span_len {
                            out[tok.start..tok.start + repl.len()].copy_from_slice(repl.as_bytes());
                        }
                    }
                }
                MacroClass::NamespaceClose => {
                    // Emit `}` if any paired `NamespaceOpen` in this file actually
                    // emitted a `namespace ... {`; otherwise blank cleanly too.
                    let fam = namespace_family(&tok.ident);
                    let balanced = close_counts.get(&fam).copied().unwrap_or(0) > 0
                        && open_counts.get(&fam) == close_counts.get(&fam);
                    let emits_open_brace = balanced && self.has_balanced_emitting_open(&fam, &out);
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    if emits_open_brace {
                        out[tok.start] = b'}';
                    }
                }
            }
        }

        String::from_utf8(out).unwrap_or_else(|_| text.to_owned())
    }

    fn classify_token(
        &self,
        ident: &str,
        line_alone: bool,
        next_ident: Option<&str>,
    ) -> Option<MacroClass> {
        if let Some(cls) = self.object_macros.get(ident) {
            // Avoid blanking an empty-defined guard macro inside expressions unless it
            // sits in declaration/attribute/namespace position or was non-empty.
            if *cls != MacroClass::Blank
                || line_alone
                || next_ident.is_some_and(is_decl_lead_token)
                || ident.ends_with("_EXPORT")
                || ident.ends_with("_API")
            {
                return Some(cls.clone());
            }
            return None;
        }
        // Fallback for external/SDK declaration attributes not defined in local headers.
        if looks_like_all_caps_macro(ident) {
            if let Some(next) = next_ident
                && matches!(
                    next,
                    "template" | "class" | "struct" | "namespace" | "enum" | "using" | "inline"
                )
            {
                return Some(MacroClass::Blank);
            }
            if line_alone
                && (ident.ends_with("_BEGIN_NAMESPACE")
                    || ident.ends_with("_NAMESPACE_BEGIN")
                    || ident.ends_with("_END_NAMESPACE")
                    || ident.ends_with("_NAMESPACE_END"))
            {
                return Some(MacroClass::Blank);
            }
        }
        None
    }

    fn has_balanced_emitting_open(&self, fam: &str, current_bytes: &[u8]) -> bool {
        let _ = current_bytes;
        self.object_macros.iter().any(|(name, cls)| {
            namespace_family(name) == fam && matches!(cls, MacroClass::NamespaceOpen(Some(_)))
        })
    }
}

fn blank_preserving_newlines(slice: &mut [u8]) {
    for b in slice {
        if *b != b'\n' && *b != b'\r' {
            *b = b' ';
        }
    }
}

fn fit_macro_class(macro_name: &str, cls: MacroClass) -> MacroClass {
    match cls {
        MacroClass::Keyword(kw) if macro_name.len() >= kw.len() => MacroClass::Keyword(kw),
        MacroClass::Keyword(_) => MacroClass::Blank,
        MacroClass::NamespaceOpen(Some(ns))
            if format!("namespace {ns} {{").len() <= macro_name.len() =>
        {
            MacroClass::NamespaceOpen(Some(ns))
        }
        MacroClass::NamespaceOpen(_) => MacroClass::NamespaceOpen(None),
        other => other,
    }
}

fn merge_macro_class(
    entry: std::collections::hash_map::Entry<'_, String, MacroClass>,
    incoming: MacroClass,
) {
    let prio = |c: &MacroClass| -> u8 {
        match c {
            MacroClass::NamespaceOpen(Some(_)) => 5,
            MacroClass::NamespaceClose => 4,
            MacroClass::NamespaceOpen(None) => 3,
            MacroClass::Keyword(_) => 2,
            MacroClass::Blank => 1,
        }
    };
    match entry {
        std::collections::hash_map::Entry::Vacant(v) => {
            v.insert(incoming);
        }
        std::collections::hash_map::Entry::Occupied(mut o) => {
            if prio(&incoming) > prio(o.get()) {
                o.insert(incoming);
            }
        }
    }
}

fn namespace_family(name: &str) -> String {
    if name.contains("_DETAIL_") {
        return "detail".to_owned();
    }
    if let Some(stem) = name
        .strip_suffix("_BEGIN_NAMESPACE")
        .or_else(|| name.strip_suffix("_END_NAMESPACE"))
        .or_else(|| name.strip_suffix("_NAMESPACE_BEGIN"))
        .or_else(|| name.strip_suffix("_NAMESPACE_END"))
    {
        return stem.to_owned();
    }
    "default".to_owned()
}

fn is_decl_lead_token(tok: &str) -> bool {
    matches!(
        tok,
        "template"
            | "class"
            | "struct"
            | "enum"
            | "namespace"
            | "inline"
            | "static"
            | "virtual"
            | "explicit"
            | "constexpr"
            | "consteval"
            | "void"
            | "bool"
            | "auto"
            | "int"
            | "size_t"
            | "friend"
            | "using"
    )
}

fn is_known_attribute_func_macro(name: &str) -> bool {
    looks_like_all_caps_macro(name)
        && (name.contains("_ATTR")
            || name.contains("_VISIBILITY")
            || name.contains("_PRAGMA")
            || name.ends_with("_CONCEPT")
            || name.contains("_CONCEPT_"))
}

fn looks_like_all_caps_macro(ident: &str) -> bool {
    ident.len() >= 3
        && ident.contains('_')
        && ident
            .bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
        && ident.bytes().next().is_some_and(|b| b.is_ascii_uppercase())
}

fn is_test_header_or_source(path: &str) -> bool {
    let norm = path.replace('\\', "/");
    norm.starts_with("test/")
        || norm.starts_with("tests/")
        || norm.contains("/test/")
        || norm.contains("/tests/")
        || norm.ends_with("-test.cc")
        || norm.ends_with("_test.cc")
}

fn neutralize_func_call(out: &mut [u8], start: usize, call_end: usize, cls: FuncMacroClass) {
    blank_preserving_newlines(&mut out[start..call_end]);
    if cls == FuncMacroClass::EnableIf
        && start + 7 <= call_end
        && out[start..start + 7]
            .iter()
            .all(|&b| b != b'\n' && b != b'\r')
    {
        out[start..start + 7].copy_from_slice(b"int = 0");
    }
}

fn harvest_inline_namespaces(raw_objs: &HashMap<String, Vec<String>>) -> HashSet<String> {
    let mut out = HashSet::new();
    for bodies in raw_objs.values() {
        for body in bodies {
            let clean = strip_comments(body);
            let tokens = lex_simple_tokens(&clean);
            for window in tokens.windows(3) {
                if window[0] == "inline" && window[1] == "namespace" && is_cpp_ident(&window[2]) {
                    out.insert(window[2].clone());
                }
            }
        }
    }
    out
}

fn resolve_object_macros(raw_objs: &HashMap<String, Vec<String>>) -> HashMap<String, MacroClass> {
    let mut resolved: HashMap<String, MacroClass> = HashMap::new();
    for (name, bodies) in raw_objs {
        for body in bodies {
            if let Some(cls) = classify_macro_body(name, body) {
                merge_macro_class(resolved.entry(name.clone()), cls);
            }
        }
    }
    for _ in 0..MAX_MACRO_ALIAS_HOPS {
        let mut changed = false;
        for (name, bodies) in raw_objs {
            for body in bodies {
                let clean = strip_comments(body);
                let tokens = lex_simple_tokens(&clean);
                if tokens.len() == 1
                    && let Some(target_cls) = resolved.get(&tokens[0]).cloned()
                {
                    let adjusted = fit_macro_class(name, target_cls);
                    let before = resolved.get(name).cloned();
                    merge_macro_class(resolved.entry(name.clone()), adjusted);
                    if resolved.get(name) != before.as_ref() {
                        changed = true;
                    }
                }
            }
        }
        if !changed {
            break;
        }
    }
    resolved
}

fn classify_function_macros(
    raw_funcs: &HashMap<String, Vec<RawFuncDef>>,
) -> HashMap<String, FuncMacroClass> {
    let mut func_macros = HashMap::new();
    for (name, branches) in raw_funcs {
        let has_enable_if = branches.iter().any(|d| d.body.contains("enable_if"));
        if has_enable_if {
            func_macros.insert(name.clone(), FuncMacroClass::EnableIf);
        } else if !branches.is_empty() && branches.iter().all(|d| is_blank_func_macro_body(&d.body))
        {
            func_macros.insert(name.clone(), FuncMacroClass::Blank);
        }
    }
    for _ in 0..2 {
        let mut changed = false;
        for (name, branches) in raw_funcs {
            if func_macros.contains_key(name) || branches.is_empty() {
                continue;
            }
            let all_blank_or_alias = branches.iter().all(|d| {
                is_blank_func_macro_body(&d.body)
                    || single_macro_call_name(&d.body)
                        .is_some_and(|tgt| func_macros.get(&tgt) == Some(&FuncMacroClass::Blank))
            });
            if all_blank_or_alias {
                func_macros.insert(name.clone(), FuncMacroClass::Blank);
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }
    func_macros
}

fn single_macro_call_name(body: &str) -> Option<String> {
    let clean = strip_comments(body);
    let toks = lex_simple_tokens(&clean);
    if toks.len() >= 4
        && is_cpp_ident(&toks[0])
        && toks[1] == "("
        && toks.last().is_some_and(|t| t == ")")
    {
        return Some(toks[0].clone());
    }
    None
}

fn is_non_callee_token(tok: &str) -> bool {
    matches!(
        tok,
        "if" | "while"
            | "for"
            | "switch"
            | "catch"
            | "return"
            | "sizeof"
            | "alignof"
            | "decltype"
            | "noexcept"
            | "static_cast"
            | "reinterpret_cast"
            | "const_cast"
            | "dynamic_cast"
            | "void"
            | "bool"
            | "int"
            | "unsigned"
            | "char"
            | "long"
            | "short"
            | "double"
            | "float"
            | "size_t"
            | "uint8_t"
            | "uint16_t"
            | "uint32_t"
            | "uint64_t"
            | "int32_t"
            | "int64_t"
            | "defined"
    ) || tok.starts_with("__builtin_")
        || tok.starts_with("__has_")
}

fn extract_calls_from_macro_body(body: &str, params: &[String]) -> Vec<String> {
    let clean = strip_comments(body);
    let toks = lex_simple_tokens(&clean);
    let mut out = Vec::new();
    let mut i = 0_usize;
    while i + 1 < toks.len() {
        if is_cpp_ident(&toks[i]) {
            let mut segs = vec![toks[i].clone()];
            let mut j = i + 1;
            while j + 2 < toks.len()
                && toks[j] == ":"
                && toks[j + 1] == ":"
                && is_cpp_ident(&toks[j + 2])
            {
                segs.push(toks[j + 2].clone());
                j += 3;
            }
            let prev_is_member = i > 0 && matches!(toks[i - 1].as_str(), "." | ">");
            if !prev_is_member
                && j < toks.len()
                && toks[j] == "("
                && let Some(last) = segs.last()
                && !params.iter().any(|p| p == last)
                && !is_non_callee_token(last)
            {
                out.push(segs.join("::"));
                i = j + 1;
                continue;
            }
        }
        i += 1;
    }
    out
}

fn harvest_macro_callees(
    raw_funcs: &HashMap<String, Vec<RawFuncDef>>,
    func_macros: &HashMap<String, FuncMacroClass>,
    all_macros: &HashSet<String>,
) -> HashMap<String, Vec<String>> {
    let mut raw_calls: HashMap<String, Vec<String>> = HashMap::new();
    for (name, branches) in raw_funcs {
        if func_macros.contains_key(name) {
            continue;
        }
        let mut calls = Vec::new();
        for def in branches {
            if def.ndebug_branch {
                continue;
            }
            for c in extract_calls_from_macro_body(&def.body, &def.params) {
                if !calls.contains(&c) {
                    calls.push(c);
                }
            }
        }
        if !calls.is_empty() {
            raw_calls.insert(name.clone(), calls);
        }
    }
    let mut out: HashMap<String, Vec<String>> = HashMap::new();
    for (name, direct) in &raw_calls {
        let mut frontier = direct.clone();
        for _ in 0..MAX_MACRO_CALLEE_HOPS {
            let mut next_frontier = Vec::new();
            for item in &frontier {
                let short = item.rsplit("::").next().unwrap_or(item);
                if item != name
                    && short != name
                    && let Some(nested) = raw_calls.get(short)
                {
                    for sub in nested {
                        if !next_frontier.contains(sub) {
                            next_frontier.push(sub.clone());
                        }
                    }
                } else if !next_frontier.contains(item) {
                    next_frontier.push(item.clone());
                }
            }
            frontier = next_frontier;
        }
        let mut resolved = Vec::new();
        for c in frontier {
            let short = c.rsplit("::").next().unwrap_or(&c);
            if !all_macros.contains(&c) && !all_macros.contains(short) && !resolved.contains(&c) {
                resolved.push(c);
                if resolved.len() >= MAX_MACRO_CALLEES_PER_DEF {
                    break;
                }
            }
        }
        if !resolved.is_empty() {
            out.insert(name.clone(), resolved);
        }
    }
    out
}

fn collect_defines_from_text(
    text: &str,
    is_test_file: bool,
    raw_objs: &mut HashMap<String, Vec<String>>,
    raw_funcs: &mut HashMap<String, Vec<RawFuncDef>>,
    all_macros: &mut HashSet<String>,
) {
    let lines: Vec<&str> = text.lines().collect();
    let mut i = 0_usize;
    let mut ndebug_stack: Vec<bool> = Vec::new();
    while i < lines.len() {
        let trimmed = lines[i].trim_start();
        if let Some(after_hash) = trimmed.strip_prefix('#') {
            let after_ws = after_hash.trim_start();
            if after_ws.starts_with("ifdef")
                || after_ws.starts_with("if ")
                || after_ws.starts_with("if\t")
            {
                ndebug_stack.push(after_ws.contains("NDEBUG") && !after_ws.contains("!defined"));
            } else if after_ws.starts_with("elif") {
                if let Some(top) = ndebug_stack.last_mut() {
                    *top = after_ws.contains("NDEBUG") && !after_ws.contains("!defined");
                }
            } else if after_ws.starts_with("else") {
                if let Some(top) = ndebug_stack.last_mut() {
                    *top = false;
                }
            } else if after_ws.starts_with("endif") {
                ndebug_stack.pop();
            } else if let Some(after_def) = after_ws.strip_prefix("define")
                && after_def.chars().next().is_some_and(char::is_whitespace)
            {
                let mut combined = after_def.trim_start().to_owned();
                let mut cont = 0_usize;
                while combined.trim_end().ends_with('\\')
                    && i + 1 < lines.len()
                    && cont < MAX_DEFINE_CONTINUATIONS
                {
                    let end = combined.rfind('\\').unwrap_or(combined.len());
                    combined.truncate(end);
                    combined.push(' ');
                    i += 1;
                    cont += 1;
                    combined.push_str(lines[i].trim_start());
                }
                if let Some((name, def)) = parse_define_line(&combined) {
                    let ndebug_branch = ndebug_stack.iter().any(|&v| v);
                    all_macros.insert(name.clone());
                    if def.func_like {
                        if !is_test_file || !raw_funcs.contains_key(&name) {
                            raw_funcs.entry(name).or_default().push(RawFuncDef {
                                params: def.params,
                                body: def.body,
                                ndebug_branch,
                            });
                        }
                    } else if !is_test_file || !raw_objs.contains_key(&name) {
                        raw_objs.entry(name).or_default().push(def.body);
                    }
                }
            }
        }
        i += 1;
    }
}

fn parse_define_line(rest: &str) -> Option<(String, RawMacroDef)> {
    let bytes = rest.as_bytes();
    let mut end = 0_usize;
    while end < bytes.len() && (bytes[end].is_ascii_alphanumeric() || bytes[end] == b'_') {
        end += 1;
    }
    if end == 0 {
        return None;
    }
    let name = rest[..end].to_owned();
    let tail = &rest[end..];
    if let Some(after_paren) = tail.strip_prefix('(') {
        let close = after_paren.find(')')?;
        let params = after_paren[..close]
            .split(',')
            .map(str::trim)
            .filter(|s| !s.is_empty() && *s != "...")
            .map(ToOwned::to_owned)
            .collect();
        let body = after_paren[close + 1..].trim().to_owned();
        Some((
            name,
            RawMacroDef {
                func_like: true,
                params,
                body,
            },
        ))
    } else {
        Some((
            name,
            RawMacroDef {
                func_like: false,
                params: Vec::new(),
                body: tail.trim().to_owned(),
            },
        ))
    }
}

fn is_blank_func_macro_body(body: &str) -> bool {
    let clean = strip_comments(body);
    let trimmed = clean.trim();
    trimmed.is_empty()
        || trimmed.starts_with("__attribute__")
        || trimmed.starts_with("__declspec")
        || trimmed.starts_with("[[")
        || trimmed.starts_with("requires ")
        || trimmed.starts_with("_Pragma")
}

fn classify_macro_body(macro_name: &str, body: &str) -> Option<MacroClass> {
    let clean = strip_comments(body);
    let trimmed = clean.trim();
    if trimmed.is_empty() {
        return Some(MacroClass::Blank);
    }
    if trimmed.starts_with("[[")
        || trimmed.starts_with("__attribute__")
        || trimmed.starts_with("__declspec")
        || trimmed.starts_with("_Pragma")
        || trimmed.starts_with("__pragma")
    {
        return Some(MacroClass::Blank);
    }

    let tokens = lex_simple_tokens(trimmed);
    if tokens.is_empty() {
        return Some(MacroClass::Blank);
    }

    // Check namespace opener / closer macros.
    let open_braces = tokens.iter().filter(|t| t.as_str() == "{").count();
    let close_braces = tokens.iter().filter(|t| t.as_str() == "}").count();
    if open_braces > close_braces && tokens.iter().any(|t| t == "namespace") {
        let mut ns_ident: Option<String> = None;
        let mut idx = 0_usize;
        while idx + 1 < tokens.len() {
            if tokens[idx] == "namespace" {
                let is_inline = idx > 0 && tokens[idx - 1] == "inline";
                let candidate = &tokens[idx + 1];
                if (!is_inline || ns_ident.is_none()) && candidate != "{" && is_cpp_ident(candidate)
                {
                    ns_ident = Some(candidate.clone());
                }
            }
            idx += 1;
        }
        let fitted = ns_ident.filter(|ns| format!("namespace {ns} {{").len() <= macro_name.len());
        return Some(MacroClass::NamespaceOpen(fitted));
    }
    if close_braces > open_braces && tokens.iter().all(|t| t == "}" || t == ";") {
        return Some(MacroClass::NamespaceClose);
    }

    // Check keyword/specifier macros (`constexpr`, `consteval`, `inline`, etc.).
    let head = tokens[0].as_str();
    let kw_opt = match head {
        "constexpr" => Some("constexpr"),
        "consteval" => Some("consteval"),
        "constinit" => Some("constinit"),
        "noexcept" => Some("noexcept"),
        "inline" | "__inline" | "__inline__" | "__forceinline" => Some("inline"),
        "explicit" => Some("explicit"),
        "override" => Some("override"),
        "final" => Some("final"),
        _ => None,
    };
    if let Some(kw) = kw_opt {
        let rest_is_attrs = tokens[1..].iter().all(|t| {
            matches!(
                t.as_str(),
                "inline"
                    | "__attribute__"
                    | "__declspec"
                    | "constexpr"
                    | "("
                    | ")"
                    | "["
                    | "]"
                    | ","
            ) || t.starts_with("__attribute")
                || is_cpp_ident(t)
        });
        if rest_is_attrs && (tokens.len() == 1 || head != "inline" || macro_name.len() >= kw.len())
        {
            return Some(if macro_name.len() >= kw.len() {
                MacroClass::Keyword(kw)
            } else {
                MacroClass::Blank
            });
        }
    }

    if tokens
        .iter()
        .all(|t| matches!(t.as_str(), "extern" | "export" | "static"))
    {
        return Some(MacroClass::Blank);
    }

    None
}

fn is_cpp_ident(tok: &str) -> bool {
    let mut chars = tok.chars();
    chars
        .next()
        .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
        && chars.all(|c| c.is_ascii_alphanumeric() || c == '_')
}

fn strip_comments(src: &str) -> String {
    let b = src.as_bytes();
    let mut out = String::with_capacity(src.len());
    let mut i = 0_usize;
    while i < b.len() {
        if b[i] == b'/' && b.get(i + 1) == Some(&b'/') {
            break;
        }
        if b[i] == b'/' && b.get(i + 1) == Some(&b'*') {
            i += 2;
            while i + 1 < b.len() && !(b[i] == b'*' && b[i + 1] == b'/') {
                i += 1;
            }
            i = (i + 2).min(b.len());
            out.push(' ');
            continue;
        }
        out.push(b[i] as char);
        i += 1;
    }
    out
}

fn lex_simple_tokens(src: &str) -> Vec<String> {
    let b = src.as_bytes();
    let mut toks = Vec::new();
    let mut i = 0_usize;
    while i < b.len() {
        if b[i].is_ascii_whitespace() {
            i += 1;
            continue;
        }
        if b[i].is_ascii_alphabetic() || b[i] == b'_' {
            let start = i;
            i += 1;
            while i < b.len() && (b[i].is_ascii_alphanumeric() || b[i] == b'_') {
                i += 1;
            }
            toks.push(src[start..i].to_owned());
        } else {
            toks.push(src[i..=i].to_owned());
            i += 1;
        }
    }
    toks
}

struct ScannedToken {
    ident: String,
    start: usize,
    end: usize,
    func_call_end: Option<usize>,
    line_alone: bool,
    next_ident: Option<String>,
}

/// Lex identifier tokens in `text` outside comments, string/char literals, and
/// `#` preprocessor directives.
#[allow(clippy::too_many_lines)]
fn scan_neutralizable_tokens(text: &str) -> Vec<ScannedToken> {
    let b = text.as_bytes();
    let mut raw: Vec<(String, usize, usize, Option<usize>)> = Vec::new();
    let mut i = 0_usize;
    let mut at_line_start = true;

    while i < b.len() {
        let ch = b[i];
        if ch == b'\n' {
            at_line_start = true;
            i += 1;
            continue;
        }
        if ch.is_ascii_whitespace() {
            i += 1;
            continue;
        }
        // Skip comments cleanly.
        if ch == b'/' && b.get(i + 1) == Some(&b'/') {
            while i < b.len() && b[i] != b'\n' {
                i += 1;
            }
            continue;
        }
        if ch == b'/' && b.get(i + 1) == Some(&b'*') {
            i += 2;
            while i + 1 < b.len() && !(b[i] == b'*' && b[i + 1] == b'/') {
                i += 1;
            }
            i = (i + 2).min(b.len());
            continue;
        }
        // Skip entire `#...` preprocessor directive lines (including `\` continuations).
        if at_line_start && ch == b'#' {
            while i < b.len() {
                if b[i] == b'\n' {
                    let prev_bs = i > 0 && b[i - 1] == b'\\';
                    i += 1;
                    if !prev_bs {
                        break;
                    }
                    continue;
                }
                i += 1;
            }
            at_line_start = true;
            continue;
        }
        at_line_start = false;

        // Skip strings and char literals cleanly.
        if ch == b'"' || ch == b'\'' {
            let quote = ch;
            i += 1;
            while i < b.len() {
                if b[i] == b'\\' {
                    i = (i + 2).min(b.len());
                    continue;
                }
                if b[i] == quote {
                    i += 1;
                    break;
                }
                i += 1;
            }
            continue;
        }

        if ch.is_ascii_alphabetic() || ch == b'_' {
            let start = i;
            i += 1;
            while i < b.len() && (b[i].is_ascii_alphanumeric() || b[i] == b'_') {
                i += 1;
            }
            let ident = text[start..i].to_owned();
            // Detect optional `IDENT(...)` balanced call span for function-like attr macros.
            let mut j = i;
            while j < b.len() && matches!(b[j], b' ' | b'\t') {
                j += 1;
            }
            let mut func_call_end = None;
            if j < b.len()
                && b[j] == b'('
                && let Some(close_pos) = find_matching_paren(b, j)
            {
                func_call_end = Some(close_pos + 1);
            }
            raw.push((ident, start, i, func_call_end));
            continue;
        }
        i += 1;
    }

    let mut out = Vec::with_capacity(raw.len());
    for idx in 0..raw.len() {
        let (ref ident, start, end, func_call_end) = raw[idx];
        let line_start = text[..start].rfind('\n').map_or(0, |p| p + 1);
        let line_end = text[end..].find('\n').map_or(text.len(), |p| end + p);
        let before_empty = text[line_start..start].trim().is_empty();
        let after_empty = strip_comments(text[end..line_end].trim()).trim().is_empty();
        let next_ident = raw.get(idx + 1).map(|t| t.0.clone());
        out.push(ScannedToken {
            ident: ident.clone(),
            start,
            end,
            func_call_end,
            line_alone: before_empty && after_empty,
            next_ident,
        });
    }
    out
}

fn find_matching_paren(b: &[u8], open_idx: usize) -> Option<usize> {
    let mut depth = 0_usize;
    let mut i = open_idx;
    while i < b.len() {
        match b[i] {
            b'"' | b'\'' => {
                let q = b[i];
                i += 1;
                while i < b.len() {
                    if b[i] == b'\\' {
                        i = (i + 2).min(b.len());
                        continue;
                    }
                    if b[i] == q {
                        break;
                    }
                    i += 1;
                }
            }
            b'(' => depth += 1,
            b')' => {
                depth = depth.saturating_sub(1);
                if depth == 0 {
                    return Some(i);
                }
            }
            _ => {}
        }
        i += 1;
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    #[test]
    fn neutralizes_namespace_constexpr_and_export_preserving_bytes_and_lines() {
        let hdr = r"#define LIB_EXPORT
#define LIB_CONSTEXPR20 constexpr
#define LIB_BEGIN_NAMESPACE namespace demo_ns { inline namespace v12 {
#define LIB_END_NAMESPACE } }
#define LIB_VISIBILITY(v) __attribute__((visibility(v)))
";
        let src = r#"LIB_BEGIN_NAMESPACE
namespace detail {
LIB_EXPORT template <typename T>
class LIB_VISIBILITY("default") store {
 public:
  void run() {
    if LIB_CONSTEXPR20 (sizeof(T) > 0) {}
  }
};
}
LIB_END_NAMESPACE
"#;
        let mut files_map: BTreeMap<String, &[u8]> = BTreeMap::new();
        files_map.insert("include/demo_ns/core.h".to_owned(), hdr.as_bytes());
        files_map.insert("include/demo_ns/args.h".to_owned(), src.as_bytes());
        let file_list = vec![
            "include/demo_ns/core.h".to_owned(),
            "include/demo_ns/args.h".to_owned(),
        ];

        let table = MacroTable::collect(&file_list, Sources::MemoryOnly(&files_map));
        assert!(table.inline_namespaces().contains("v12"));
        let neutralized = table.neutralize(src);
        assert_eq!(neutralized.len(), src.len());
        let orig_nl: Vec<usize> = src.match_indices('\n').map(|(i, _)| i).collect();
        let neut_nl: Vec<usize> = neutralized.match_indices('\n').map(|(i, _)| i).collect();
        assert_eq!(orig_nl, neut_nl);
        assert!(neutralized.starts_with("namespace demo_ns {"));
        assert!(neutralized.contains("if constexpr       (sizeof(T) > 0)"));
        assert!(!neutralized.contains("LIB_EXPORT"));
        assert!(!neutralized.contains("LIB_VISIBILITY"));
        assert_eq!(neutralized.lines().last(), Some("}                "));
    }

    #[test]
    fn imbalanced_ifdef_namespace_macros_are_blanked_safely() {
        let hdr = "#define LIB_BEGIN_NAMESPACE namespace demo_ns {\n#define LIB_END_NAMESPACE }\n";
        let imbalanced = "#ifdef X\nLIB_BEGIN_NAMESPACE\n#else\nLIB_BEGIN_NAMESPACE\n#endif\nvoid f() {}\nLIB_END_NAMESPACE\n";
        let mut files_map: BTreeMap<String, &[u8]> = BTreeMap::new();
        files_map.insert("core.h".to_owned(), hdr.as_bytes());
        files_map.insert("bad.h".to_owned(), imbalanced.as_bytes());
        let table = MacroTable::collect(
            &["core.h".to_owned(), "bad.h".to_owned()],
            Sources::MemoryOnly(&files_map),
        );
        let neutralized = table.neutralize(imbalanced);
        assert_eq!(neutralized.len(), imbalanced.len());
        assert!(!neutralized.contains("namespace demo_ns {"));
        assert_eq!(
            neutralized.matches('{').count(),
            neutralized.matches('}').count()
        );
    }

    #[test]
    fn multi_branch_enable_if_and_macro_callees_work() {
        let hdr = r"#ifdef NDEBUG
#  define MY_ASSERT(cond, msg) ignore_unused((cond), (msg))
#else
#  define MY_ASSERT(cond, msg) ((cond) ? (void)0 : ::demo::assert_fail(__FILE__, __LINE__, (msg)))
#endif
#if 0
#  define MY_ENABLE_IF(...)
#else
#  define MY_ENABLE_IF(...) demo::enable_if_t<(__VA_ARGS__), int> = 0
#endif
";
        let src = r"template <typename T, MY_ENABLE_IF(sizeof(T) > 0)>
void guarded(T x) {
  MY_ASSERT(x > 0, nullptr);
}
";
        let mut files_map: BTreeMap<String, &[u8]> = BTreeMap::new();
        files_map.insert("include/demo.h".to_owned(), hdr.as_bytes());
        files_map.insert("include/use.h".to_owned(), src.as_bytes());
        let table = MacroTable::collect(
            &["include/demo.h".to_owned(), "include/use.h".to_owned()],
            Sources::MemoryOnly(&files_map),
        );
        let neutralized = table.neutralize(src);
        assert_eq!(neutralized.len(), src.len());
        assert!(neutralized.contains("int = 0"));
        assert!(!neutralized.contains("MY_ENABLE_IF"));
        assert!(table.is_macro("MY_ASSERT"));
        assert_eq!(table.callees_of("MY_ASSERT"), ["demo::assert_fail"]);
    }
}
