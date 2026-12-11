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
    NamespaceOpen(Vec<String>),
    /// Expands to closing namespace brace(s) `}`.
    NamespaceClose,
}

/// Output of [`MacroTable::neutralize_with_spans`], pairing the byte/line-preserving
/// neutralized C++ text with balanced multi-segment namespace macro spans `(start_byte, end_byte, segments)`
/// that could not be rewritten inline without drifting byte offsets.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct NeutralizedSource {
    pub(super) text: String,
    pub(super) ns_spans: Vec<(usize, usize, Vec<String>)>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum FuncMacroClass {
    Blank,
    EnableIf,
    CatchKeyword,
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
    /// Function-like macros `#define M(p0, ...)` whose body forwards `. <p_k>` / `-> <p_k>`.
    member_arg_macros: HashMap<String, HashSet<usize>>,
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
        let member_arg_macros = harvest_member_arg_macros(raw_funcs);

        Self {
            object_macros: resolved,
            func_macros,
            all_macros,
            macro_callees,
            inline_namespaces,
            member_arg_macros,
        }
    }

    pub(super) fn inline_namespaces(&self) -> &HashSet<String> {
        &self.inline_namespaces
    }

    pub(super) fn member_arg_indices(&self, name: &str) -> Option<&HashSet<usize>> {
        let short = name.rsplit("::").next().unwrap_or(name);
        self.member_arg_macros
            .get(name)
            .or_else(|| self.member_arg_macros.get(short))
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
        if looks_like_all_caps_macro(ident) && ident.ends_with("_CATCH") && ident.len() >= 7 {
            return Some(FuncMacroClass::CatchKeyword);
        }
        is_known_attribute_func_macro(ident).then_some(FuncMacroClass::Blank)
    }

    /// Rewrite recognized macro invocations inside `text` while preserving the
    /// exact byte length and `\n` byte index of every line.
    #[cfg_attr(not(test), allow(dead_code))]
    #[must_use]
    pub(super) fn neutralize(&self, text: &str) -> String {
        self.neutralize_with_spans(text).text
    }

    /// Rewrite recognized macro invocations inside `text` while preserving exact
    /// byte offsets and recording balanced namespace macro spans `(start, end, segments)`
    /// that could not be expanded inline without overflowing token lengths.
    #[must_use]
    #[allow(clippy::too_many_lines)]
    pub(super) fn neutralize_with_spans(&self, text: &str) -> NeutralizedSource {
        let mut out = text.as_bytes().to_vec();
        let changed_docs = blank_doc_only_ifdefs(&mut out);
        let pre_str = if changed_docs {
            std::str::from_utf8(&out).unwrap_or(text)
        } else {
            text
        };
        let tokens = scan_neutralizable_tokens(pre_str, self);
        if tokens.is_empty() {
            return NeutralizedSource {
                text: if changed_docs {
                    String::from_utf8(out).unwrap_or_else(|_| text.to_owned())
                } else {
                    text.to_owned()
                },
                ns_spans: Vec::new(),
            };
        }

        let len = out.len();

        // Track per-family Open/Close balance across this file so `#ifdef`
        // imbalanced namespace macros never emit an unmatched `{` or `}`.
        let mut open_counts: HashMap<String, usize> = HashMap::new();
        let mut close_counts: HashMap<String, usize> = HashMap::new();
        for tok in &tokens {
            let is_func_handled =
                tok.func_call_end.is_some() && self.func_macro_class(&tok.ident).is_some();
            if !is_func_handled && let Some(cls) = self.classify_scanned_token(tok) {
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

        let mut open_stack: HashMap<String, Vec<(usize, Vec<String>, bool)>> = HashMap::new();
        let mut ns_spans: Vec<(usize, usize, Vec<String>)> = Vec::new();

        let has_short_obj_catch = tokens.iter().any(|tok| {
            tok.func_call_end.is_none()
                && (tok.ident.ends_with("_CATCH")
                    || self.object_macros.get(&tok.ident)
                        == Some(&MacroClass::Keyword("catch(...)")))
                && tok.end.saturating_sub(tok.start) < 10
        });

        for tok in tokens {
            if let Some(call_end) = tok.func_call_end
                && let Some(fcls) = self.func_macro_class(&tok.ident)
            {
                match fcls {
                    FuncMacroClass::CatchKeyword => {
                        if tok.end <= len && tok.start + 5 <= tok.end {
                            blank_preserving_newlines(&mut out[tok.start..tok.end]);
                            out[tok.start..tok.start + 5].copy_from_slice(b"catch");
                        }
                    }
                    FuncMacroClass::Blank | FuncMacroClass::EnableIf => {
                        if call_end <= len && tok.start < call_end {
                            neutralize_func_call(&mut out, tok.start, call_end, fcls);
                        }
                    }
                }
                continue;
            }

            let Some(cls) = self.classify_scanned_token(&tok) else {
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
                    let eff_kw = if has_short_obj_catch && kw == "try" {
                        "if(1)"
                    } else {
                        kw
                    };
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    if span_len >= eff_kw.len() {
                        out[tok.start..tok.start + eff_kw.len()].copy_from_slice(eff_kw.as_bytes());
                    }
                }
                MacroClass::NamespaceOpen(segs) => {
                    let fam = namespace_family(&tok.ident);
                    let balanced = open_counts.get(&fam).copied().unwrap_or(0) > 0
                        && open_counts.get(&fam) == close_counts.get(&fam);
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    let mut emitted_brace = false;
                    if balanced && segs.len() == 1 {
                        let repl = format!("namespace {} {{", segs[0]);
                        if repl.len() <= span_len {
                            out[tok.start..tok.start + repl.len()].copy_from_slice(repl.as_bytes());
                            emitted_brace = true;
                        }
                    }
                    if balanced {
                        open_stack
                            .entry(fam)
                            .or_default()
                            .push((tok.start, segs, emitted_brace));
                    }
                }
                MacroClass::NamespaceClose => {
                    let fam = namespace_family(&tok.ident);
                    let balanced = close_counts.get(&fam).copied().unwrap_or(0) > 0
                        && open_counts.get(&fam) == close_counts.get(&fam);
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    if balanced
                        && let Some((open_start, segs, emitted_brace)) =
                            open_stack.get_mut(&fam).and_then(Vec::pop)
                    {
                        if emitted_brace {
                            out[tok.start] = b'}';
                        } else if !segs.is_empty() {
                            ns_spans.push((open_start, tok.end, segs));
                        }
                    }
                }
            }
        }

        ns_spans.sort_by_key(|(s, e, _)| (*s, *e));
        NeutralizedSource {
            text: String::from_utf8(out).unwrap_or_else(|_| text.to_owned()),
            ns_spans,
        }
    }

    fn classify_scanned_token(&self, tok: &ScannedToken) -> Option<MacroClass> {
        if let Some(cls) = self.object_macros.get(&tok.ident) {
            if *cls != MacroClass::Blank
                || tok.decl_spec_blank
                || tok.line_alone
                || tok.next_ident.as_deref().is_some_and(is_decl_lead_token)
                || has_decl_attr_suffix(&tok.ident)
            {
                return Some(cls.clone());
            }
            return None;
        }
        if tok.decl_spec_blank {
            return Some(MacroClass::Blank);
        }
        if looks_like_all_caps_macro(&tok.ident) {
            if tok.ident == "IF_CONSTEXPR" || tok.ident.ends_with("_IF_CONSTEXPR") {
                return Some(MacroClass::Keyword("if constexpr"));
            }
            if tok.ident.ends_with("_TRY") && tok.ident.len() >= 5 {
                return Some(MacroClass::Keyword("try"));
            }
            if tok.func_call_end.is_none() && tok.ident.ends_with("_CATCH") {
                if tok.ident.len() >= 10 {
                    return Some(MacroClass::Keyword("catch(...)"));
                }
                if tok.ident.len() >= 4 {
                    return Some(MacroClass::Keyword("else"));
                }
            }
            if tok.ident.ends_with("_CATCH_END") {
                return Some(MacroClass::Blank);
            }
            if let Some(next) = tok.next_ident.as_deref()
                && matches!(
                    next,
                    "template" | "class" | "struct" | "namespace" | "enum" | "using" | "inline"
                )
            {
                return Some(MacroClass::Blank);
            }
            if tok.line_alone
                && (tok.ident.ends_with("_BEGIN_NAMESPACE")
                    || tok.ident.ends_with("_NAMESPACE_BEGIN")
                    || tok.ident.ends_with("_END_NAMESPACE")
                    || tok.ident.ends_with("_NAMESPACE_END")
                    || tok.ident.ends_with("_NS_BEGIN")
                    || tok.ident.ends_with("_NS_END"))
            {
                return Some(MacroClass::Blank);
            }
        }
        None
    }
}

fn blank_preserving_newlines(slice: &mut [u8]) {
    for b in slice {
        if *b != b'\n' && *b != b'\r' {
            *b = b' ';
        }
    }
}

fn has_decl_attr_suffix(ident: &str) -> bool {
    ident.ends_with("_EXPORT")
        || ident.ends_with("_API")
        || ident.ends_with("_DECL")
        || ident.ends_with("_FORCEINLINE")
        || ident.ends_with("_NOINLINE")
        || ident.ends_with("_FN")
        || ident.ends_with("_FUNCTION")
}

fn fit_macro_class(macro_name: &str, cls: MacroClass) -> MacroClass {
    match cls {
        MacroClass::Keyword(kw) if macro_name.len() >= kw.len() => MacroClass::Keyword(kw),
        MacroClass::Keyword(_) => MacroClass::Blank,
        MacroClass::NamespaceOpen(segs) => MacroClass::NamespaceOpen(segs),
        other => other,
    }
}

fn merge_macro_class(
    entry: std::collections::hash_map::Entry<'_, String, MacroClass>,
    incoming: MacroClass,
) {
    let prio = |c: &MacroClass| -> u8 {
        match c {
            MacroClass::NamespaceOpen(segs) if !segs.is_empty() => 5,
            MacroClass::NamespaceClose => 4,
            MacroClass::NamespaceOpen(_) => 3,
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
        .or_else(|| name.strip_suffix("_NS_BEGIN"))
        .or_else(|| name.strip_suffix("_NS_END"))
        .or_else(|| name.strip_suffix("_BEGIN_NS"))
        .or_else(|| name.strip_suffix("_END_NS"))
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
        let has_catch = branches.iter().any(|d| {
            let clean = strip_comments(&d.body);
            lex_simple_tokens(&clean).first().map(String::as_str) == Some("catch")
        });
        if has_enable_if {
            func_macros.insert(name.clone(), FuncMacroClass::EnableIf);
        } else if has_catch {
            func_macros.insert(name.clone(), FuncMacroClass::CatchKeyword);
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

fn harvest_member_arg_macros(
    raw_funcs: &HashMap<String, Vec<RawFuncDef>>,
) -> HashMap<String, HashSet<usize>> {
    let mut out: HashMap<String, HashSet<usize>> = HashMap::new();
    for (name, branches) in raw_funcs {
        let mut indices = HashSet::new();
        for def in branches {
            if def.ndebug_branch || def.params.is_empty() {
                continue;
            }
            let clean = strip_comments(&def.body);
            let toks = lex_simple_tokens(&clean);
            for j in 1..toks.len() {
                if matches!(toks[j - 1].as_str(), "." | ">")
                    && let Some(param_idx) = def.params.iter().position(|p| p == &toks[j])
                {
                    indices.insert(param_idx);
                }
            }
        }
        if !indices.is_empty() {
            out.insert(name.clone(), indices);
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

fn classify_control_flow_macro(
    macro_name: &str,
    trimmed: &str,
    tokens: &[String],
    open_braces: usize,
    close_braces: usize,
) -> Option<MacroClass> {
    if tokens == ["try"] && macro_name.len() >= 3 {
        return Some(MacroClass::Keyword("try"));
    }
    if tokens.first().map(String::as_str) == Some("catch")
        && open_braces == 0
        && close_braces == 0
        && trimmed.contains('(')
        && trimmed.ends_with(')')
        && macro_name.len() >= 10
    {
        return Some(MacroClass::Keyword("catch(...)"));
    }
    if tokens == ["if", "constexpr"] {
        return Some(if macro_name.len() >= 12 {
            MacroClass::Keyword("if constexpr")
        } else if macro_name.len() >= 2 {
            MacroClass::Keyword("if")
        } else {
            MacroClass::Blank
        });
    }
    (tokens == ["if"] && macro_name.len() >= 2).then_some(MacroClass::Keyword("if"))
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
        let mut segs: Vec<String> = Vec::new();
        let mut idx = 0_usize;
        while idx + 1 < tokens.len() {
            if tokens[idx] == "namespace" {
                let is_inline = idx > 0 && tokens[idx - 1] == "inline";
                let candidate = &tokens[idx + 1];
                if (segs.is_empty() || !is_inline) && is_cpp_ident(candidate) && candidate != "{" {
                    segs.push(candidate.clone());
                }
            }
            idx += 1;
        }
        return Some(MacroClass::NamespaceOpen(segs));
    }
    if tokens.as_slice() == ["export", "{"] {
        return Some(MacroClass::Blank);
    }
    if close_braces > open_braces
        && !macro_name.ends_with("_EXPORT")
        && tokens.iter().all(|t| t == "}" || t == ";")
    {
        return Some(MacroClass::NamespaceClose);
    }
    if let Some(cf) =
        classify_control_flow_macro(macro_name, trimmed, &tokens, open_braces, close_braces)
    {
        return Some(cf);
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
    decl_spec_blank: bool,
}

#[derive(Clone, Debug, PartialEq, Eq)]
enum LexKind {
    Ident(String, Option<usize>),
    StringLit,
    Semi,
    LBrace,
    RBrace,
    LParen,
    RParen,
    LAngle,
    RAngle,
    ColonColon,
    Colon,
    Star,
    Amp,
    Tilde,
    Other,
}

/// Lex identifier and syntactic tokens in `text` outside comments, string/char
/// literals, and `#` preprocessor directives.
#[allow(clippy::too_many_lines)]
fn scan_neutralizable_tokens(text: &str, table: &MacroTable) -> Vec<ScannedToken> {
    let b = text.as_bytes();
    let mut raw: Vec<(String, usize, usize, Option<usize>)> = Vec::new();
    let mut lex: Vec<LexKind> = Vec::new();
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
            lex.push(LexKind::StringLit);
            continue;
        }

        if ch.is_ascii_alphabetic() || ch == b'_' {
            let start = i;
            i += 1;
            while i < b.len() && (b[i].is_ascii_alphanumeric() || b[i] == b'_') {
                i += 1;
            }
            let ident = text[start..i].to_owned();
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
            let out_idx = raw.len();
            raw.push((ident.clone(), start, i, func_call_end));
            lex.push(LexKind::Ident(ident, Some(out_idx)));
            continue;
        }

        if ch == b':' && b.get(i + 1) == Some(&b':') {
            lex.push(LexKind::ColonColon);
            i += 2;
            continue;
        }
        if (ch == b'-' && b.get(i + 1) == Some(&b'>'))
            || (ch == b'<' && matches!(b.get(i + 1), Some(&b'<' | &b'=')))
            || (ch == b'>' && b.get(i + 1) == Some(&b'='))
            || (matches!(ch, b'=' | b'!') && b.get(i + 1) == Some(&b'='))
            || (ch == b'&' && b.get(i + 1) == Some(&b'&'))
            || (ch == b'|' && b.get(i + 1) == Some(&b'|'))
        {
            lex.push(LexKind::Other);
            i += 2;
            continue;
        }
        let kind = match ch {
            b';' => LexKind::Semi,
            b'{' => LexKind::LBrace,
            b'}' => LexKind::RBrace,
            b'(' => LexKind::LParen,
            b')' => LexKind::RParen,
            b'<' => LexKind::LAngle,
            b'>' => LexKind::RAngle,
            b':' => LexKind::Colon,
            b'*' => LexKind::Star,
            b'&' => LexKind::Amp,
            b'~' => LexKind::Tilde,
            _ => LexKind::Other,
        };
        lex.push(kind);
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
            decl_spec_blank: false,
        });
    }
    mark_decl_spec_blanks(&lex, &mut out, table);
    out
}

fn is_decl_spec_macro_candidate(
    lex: &[LexKind],
    pos: usize,
    out: &[ScannedToken],
    table: &MacroTable,
) -> Option<(usize, String)> {
    let Some(LexKind::Ident(text, Some(out_idx))) = lex.get(pos) else {
        return None;
    };
    if out[*out_idx].func_call_end.is_some() || !looks_like_all_caps_macro(text) {
        return None;
    }
    if matches!(
        table.object_macros.get(text),
        Some(MacroClass::Keyword(_) | MacroClass::NamespaceOpen(_) | MacroClass::NamespaceClose)
    ) {
        return None;
    }
    Some((*out_idx, text.clone()))
}

fn is_decl_keyword(kw: &str) -> bool {
    matches!(
        kw,
        "template"
            | "class"
            | "struct"
            | "union"
            | "enum"
            | "namespace"
            | "using"
            | "typedef"
            | "inline"
            | "static"
            | "virtual"
            | "explicit"
            | "constexpr"
            | "consteval"
            | "constinit"
            | "friend"
            | "extern"
            | "typename"
            | "auto"
            | "void"
            | "bool"
            | "char"
            | "wchar_t"
            | "char8_t"
            | "char16_t"
            | "char32_t"
            | "short"
            | "int"
            | "long"
            | "signed"
            | "unsigned"
            | "float"
            | "double"
    )
}

fn is_decl_spec_prefix_word(w: &str, table: &MacroTable) -> bool {
    matches!(
        w,
        "inline"
            | "static"
            | "virtual"
            | "explicit"
            | "constexpr"
            | "consteval"
            | "constinit"
            | "friend"
            | "extern"
    ) || matches!(
        table.object_macros.get(w),
        Some(MacroClass::Keyword(kw)) if is_decl_keyword(kw)
    )
}

fn skip_balanced_angles(lex: &[LexKind], start: usize) -> Option<usize> {
    if lex.get(start) != Some(&LexKind::LAngle) {
        return None;
    }
    let mut depth = 0_usize;
    let mut i = start;
    let limit = (start + 48).min(lex.len());
    while i < limit {
        match lex[i] {
            LexKind::LAngle => depth += 1,
            LexKind::RAngle => {
                depth = depth.saturating_sub(1);
                if depth == 0 {
                    return Some(i + 1);
                }
            }
            LexKind::Semi | LexKind::LBrace | LexKind::RBrace => return None,
            _ => {}
        }
        i += 1;
    }
    None
}

fn at_decl_boundary(lex: &[LexKind], mut idx: usize, table: &MacroTable) -> bool {
    loop {
        if idx == 0 {
            return true;
        }
        match &lex[idx - 1] {
            LexKind::Semi | LexKind::LBrace | LexKind::RBrace => return true,
            LexKind::Ident(w, _)
                if matches!(
                    table.object_macros.get(w),
                    Some(MacroClass::NamespaceOpen(_) | MacroClass::NamespaceClose)
                ) =>
            {
                return true;
            }
            LexKind::Colon => {
                return idx >= 2
                    && matches!(
                        &lex[idx - 2],
                        LexKind::Ident(w, _) if matches!(w.as_str(), "public" | "protected" | "private")
                    );
            }
            LexKind::StringLit => {
                return idx >= 2 && matches!(&lex[idx - 2], LexKind::Ident(w, _) if w == "extern");
            }
            LexKind::Ident(w, _) if is_decl_spec_prefix_word(w, table) => {
                idx -= 1;
            }
            LexKind::RAngle => {
                // Check closing `>` of `template <...>`
                let mut depth = 1_usize;
                let mut j = idx - 1;
                let lower = idx.saturating_sub(64);
                let mut matched_open = None;
                while j > lower {
                    j -= 1;
                    match lex[j] {
                        LexKind::RAngle => depth += 1,
                        LexKind::LAngle => {
                            depth = depth.saturating_sub(1);
                            if depth == 0 {
                                matched_open = Some(j);
                                break;
                            }
                        }
                        LexKind::Semi | LexKind::LBrace | LexKind::RBrace => return false,
                        _ => {}
                    }
                }
                if let Some(open_pos) = matched_open
                    && open_pos >= 1
                    && matches!(&lex[open_pos - 1], LexKind::Ident(w, _) if w == "template")
                {
                    idx = open_pos - 1;
                    continue;
                }
                return false;
            }
            _ => return false,
        }
    }
}

fn is_non_type_control_kw(w: &str) -> bool {
    matches!(
        w,
        "if" | "else"
            | "for"
            | "while"
            | "do"
            | "switch"
            | "case"
            | "default"
            | "return"
            | "break"
            | "continue"
            | "goto"
            | "try"
            | "catch"
            | "throw"
            | "new"
            | "delete"
            | "sizeof"
            | "alignof"
            | "decltype"
            | "operator"
    )
}

fn skip_type_expr(lex: &[LexKind], mut pos: usize, table: &MacroTable) -> Option<usize> {
    while let Some(LexKind::Ident(w, _)) = lex.get(pos) {
        if matches!(
            w.as_str(),
            "const" | "volatile" | "typename" | "struct" | "class" | "enum" | "union"
        ) {
            pos += 1;
        } else {
            break;
        }
    }
    if lex.get(pos) == Some(&LexKind::ColonColon) {
        pos += 1;
    }
    let Some(LexKind::Ident(first_w, _)) = lex.get(pos) else {
        return None;
    };
    if is_non_type_control_kw(first_w)
        || matches!(
            table.object_macros.get(first_w),
            Some(MacroClass::NamespaceOpen(_) | MacroClass::NamespaceClose | MacroClass::Blank)
        )
        || matches!(
            table.object_macros.get(first_w),
            Some(MacroClass::Keyword(kw)) if !is_decl_keyword(kw)
        )
    {
        return None;
    }
    pos += 1;
    if let Some(next_p) = skip_balanced_angles(lex, pos) {
        pos = next_p;
    }
    while lex.get(pos) == Some(&LexKind::ColonColon) {
        let Some(LexKind::Ident(seg, _)) = lex.get(pos + 1) else {
            return None;
        };
        if seg == "operator" {
            return None;
        }
        pos += 2;
        if let Some(next_p) = skip_balanced_angles(lex, pos) {
            pos = next_p;
        }
    }
    while matches!(lex.get(pos), Some(LexKind::Star | LexKind::Amp))
        || matches!(lex.get(pos), Some(LexKind::Ident(w, _)) if matches!(w.as_str(), "const" | "volatile"))
    {
        pos += 1;
    }
    Some(pos)
}

fn is_qualified_ctor_or_dtor_call(lex: &[LexKind], mut pos: usize) -> bool {
    if lex.get(pos) == Some(&LexKind::ColonColon) {
        pos += 1;
    }
    let mut segs: Vec<&str> = Vec::new();
    let Some(LexKind::Ident(first, _)) = lex.get(pos) else {
        return false;
    };
    segs.push(first.as_str());
    pos += 1;
    if let Some(np) = skip_balanced_angles(lex, pos) {
        pos = np;
    }
    while lex.get(pos) == Some(&LexKind::ColonColon) {
        if lex.get(pos + 1) == Some(&LexKind::Tilde)
            && let Some(LexKind::Ident(dtor, _)) = lex.get(pos + 2)
        {
            return segs.last() == Some(&dtor.as_str())
                && lex.get(pos + 3) == Some(&LexKind::LParen);
        }
        let Some(LexKind::Ident(seg, _)) = lex.get(pos + 1) else {
            return false;
        };
        pos += 2;
        if let Some(np) = skip_balanced_angles(lex, pos) {
            pos = np;
        }
        if lex.get(pos) == Some(&LexKind::LParen) && segs.last() == Some(&seg.as_str()) {
            return true;
        }
        segs.push(seg.as_str());
    }
    false
}

fn matches_declarator_before_lparen(lex: &[LexKind], mut pos: usize) -> bool {
    if lex.get(pos) == Some(&LexKind::Tilde) {
        return matches!(lex.get(pos + 1), Some(LexKind::Ident(_, _)))
            && lex.get(pos + 2) == Some(&LexKind::LParen);
    }
    if matches!(lex.get(pos), Some(LexKind::Ident(w, _)) if w == "operator") {
        let mut p = pos + 1;
        while p < (pos + 8).min(lex.len()) {
            if lex[p] == LexKind::LParen && p > pos + 1 {
                return true;
            }
            if matches!(lex[p], LexKind::Semi | LexKind::LBrace | LexKind::RBrace) {
                return false;
            }
            p += 1;
        }
        return false;
    }
    let Some(LexKind::Ident(first, _)) = lex.get(pos) else {
        return false;
    };
    if is_non_type_control_kw(first) {
        return false;
    }
    pos += 1;
    if let Some(np) = skip_balanced_angles(lex, pos) {
        pos = np;
    }
    while lex.get(pos) == Some(&LexKind::ColonColon) {
        if lex.get(pos + 1) == Some(&LexKind::Tilde)
            && matches!(lex.get(pos + 2), Some(LexKind::Ident(_, _)))
        {
            return lex.get(pos + 3) == Some(&LexKind::LParen);
        }
        if matches!(lex.get(pos + 1), Some(LexKind::Ident(w, _)) if w == "operator") {
            let mut p = pos + 2;
            while p < (pos + 10).min(lex.len()) {
                if lex[p] == LexKind::LParen && p > pos + 2 {
                    return true;
                }
                if matches!(lex[p], LexKind::Semi | LexKind::LBrace | LexKind::RBrace) {
                    return false;
                }
                p += 1;
            }
            return false;
        }
        let Some(LexKind::Ident(_, _)) = lex.get(pos + 1) else {
            return false;
        };
        pos += 2;
        if let Some(np) = skip_balanced_angles(lex, pos) {
            pos = np;
        }
    }
    lex.get(pos) == Some(&LexKind::LParen)
}

enum DeclSpecMatch {
    MatchedNoMid,
    MatchedMid(usize),
}

fn match_ret_type_and_declarator(
    lex: &[LexKind],
    after: usize,
    out: &[ScannedToken],
    table: &MacroTable,
) -> Option<DeclSpecMatch> {
    // Direct operator declarator (conversion/member operator)
    if matches_declarator_before_lparen(lex, after)
        && (matches!(lex.get(after), Some(LexKind::Ident(w, _)) if w == "operator")
            || is_qualified_operator(lex, after))
    {
        return Some(DeclSpecMatch::MatchedNoMid);
    }
    let after_ret = skip_type_expr(lex, after, table)?;
    if matches_declarator_before_lparen(lex, after_ret) {
        return Some(DeclSpecMatch::MatchedNoMid);
    }
    if let Some((mid_out_idx, _)) = is_decl_spec_macro_candidate(lex, after_ret, out, table)
        && matches_declarator_before_lparen(lex, after_ret + 1)
    {
        return Some(DeclSpecMatch::MatchedMid(mid_out_idx));
    }
    None
}

fn is_qualified_operator(lex: &[LexKind], mut pos: usize) -> bool {
    if lex.get(pos) == Some(&LexKind::ColonColon) {
        pos += 1;
    }
    while matches!(lex.get(pos), Some(LexKind::Ident(_, _))) {
        pos += 1;
        if let Some(np) = skip_balanced_angles(lex, pos) {
            pos = np;
        }
        if lex.get(pos) == Some(&LexKind::ColonColon) {
            if matches!(lex.get(pos + 1), Some(LexKind::Ident(w, _)) if w == "operator") {
                return true;
            }
            pos += 1;
        } else {
            break;
        }
    }
    false
}

fn mark_decl_spec_blanks(lex: &[LexKind], out: &mut [ScannedToken], table: &MacroTable) {
    let n = lex.len();
    let mut pos = 0_usize;
    while pos < n {
        // Class/struct/enum attribute macro: `class BOOST_SYMBOL_EXPORT Foo {`
        if let LexKind::Ident(w, _) = &lex[pos]
            && matches!(w.as_str(), "class" | "struct" | "union" | "enum")
            && at_decl_boundary(lex, pos, table)
        {
            let mut p = pos + 1;
            if *w == "enum"
                && matches!(&lex.get(p), Some(LexKind::Ident(k, _)) if matches!(k.as_str(), "class" | "struct"))
            {
                p += 1;
            }
            if let Some((m_out_idx, _)) = is_decl_spec_macro_candidate(lex, p, out, table)
                && matches!(lex.get(p + 1), Some(LexKind::Ident(_, _)))
                && (matches!(
                    lex.get(p + 2),
                    Some(LexKind::LBrace | LexKind::Colon | LexKind::Semi | LexKind::LAngle)
                ) || matches!(lex.get(p + 2), Some(LexKind::Ident(f, _)) if f == "final"))
            {
                out[m_out_idx].decl_spec_blank = true;
                pos = p + 1;
                continue;
            }
        }

        if at_decl_boundary(lex, pos, table) {
            let mut run: Vec<usize> = Vec::new();
            while run.len() < 4 && pos + run.len() < n {
                if let Some((out_idx, _)) =
                    is_decl_spec_macro_candidate(lex, pos + run.len(), out, table)
                {
                    run.push(out_idx);
                } else {
                    break;
                }
            }
            let mut matched = false;
            for len in (1..=run.len()).rev() {
                let after = pos + len;
                if let Some(LexKind::Ident(w, _)) = lex.get(after) {
                    let is_kw_spec = is_decl_keyword(w)
                        || matches!(
                            table.object_macros.get(w),
                            Some(MacroClass::Keyword(kw)) if is_decl_keyword(kw)
                        );
                    if is_kw_spec {
                        for &oi in &run[..len] {
                            out[oi].decl_spec_blank = true;
                        }
                        matched = true;
                        break;
                    }
                    if matches!(w.as_str(), "const" | "volatile") {
                        let next_kw_or_decl = matches!(lex.get(after + 1), Some(LexKind::Ident(nw, _)) if is_decl_keyword(nw))
                            || match_ret_type_and_declarator(lex, after, out, table).is_some();
                        if next_kw_or_decl {
                            for &oi in &run[..len] {
                                out[oi].decl_spec_blank = true;
                            }
                            matched = true;
                            break;
                        }
                    }
                }
                if is_qualified_ctor_or_dtor_call(lex, after) {
                    for &oi in &run[..len] {
                        out[oi].decl_spec_blank = true;
                    }
                    matched = true;
                    break;
                }
                if let Some(m) = match_ret_type_and_declarator(lex, after, out, table) {
                    for &oi in &run[..len] {
                        out[oi].decl_spec_blank = true;
                    }
                    if let DeclSpecMatch::MatchedMid(mid) = m {
                        out[mid].decl_spec_blank = true;
                    }
                    matched = true;
                    break;
                }
            }
            if !matched {
                // Mid-declaration calling-convention macro after non-macro return type:
                // `std::wstring PUGIXML_FUNCTION as_wide(...)`
                if let Some(after_ret) = skip_type_expr(lex, pos, table)
                    && let Some((mid_idx, _)) =
                        is_decl_spec_macro_candidate(lex, after_ret, out, table)
                    && matches_declarator_before_lparen(lex, after_ret + 1)
                {
                    out[mid_idx].decl_spec_blank = true;
                }
            }
        }
        pos += 1;
    }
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

fn is_doc_macro(id: &str) -> bool {
    id == "DOXYGEN"
        || id == "GENERATING_DOCUMENTATION"
        || id.ends_with("_DOXYGEN")
        || id.ends_with("_DOCS")
}

fn classify_doc_guard(kw: &str, rest: &str) -> Option<bool> {
    let mut cleaned = String::with_capacity(rest.len());
    let bytes = rest.as_bytes();
    let mut i = 0;
    while i < bytes.len() {
        if i + 1 < bytes.len() && bytes[i] == b'/' && bytes[i + 1] == b'/' {
            break;
        }
        if i + 1 < bytes.len() && bytes[i] == b'/' && bytes[i + 1] == b'*' {
            i += 2;
            while i + 1 < bytes.len() && !(bytes[i] == b'*' && bytes[i + 1] == b'/') {
                i += 1;
            }
            i = (i + 2).min(bytes.len());
            cleaned.push(' ');
            continue;
        }
        if !bytes[i].is_ascii() {
            return None;
        }
        cleaned.push(bytes[i] as char);
        i += 1;
    }

    let mut toks: Vec<String> = Vec::new();
    let cb = cleaned.as_bytes();
    let mut p = 0;
    while p < cb.len() {
        let ch = cb[p] as char;
        if ch.is_ascii_whitespace() {
            p += 1;
        } else if ch == '!' || ch == '(' || ch == ')' {
            toks.push(ch.to_string());
            p += 1;
        } else if ch.is_ascii_alphabetic() || ch == '_' {
            let start = p;
            p += 1;
            while p < cb.len() && (cb[p].is_ascii_alphanumeric() || cb[p] == b'_') {
                p += 1;
            }
            toks.push(cleaned[start..p].to_owned());
        } else {
            return None;
        }
    }
    let refs: Vec<&str> = toks.iter().map(String::as_str).collect();
    match kw {
        "ifdef" => match refs.as_slice() {
            [id] if is_doc_macro(id) => Some(false),
            _ => None,
        },
        "ifndef" => match refs.as_slice() {
            [id] if is_doc_macro(id) => Some(true),
            _ => None,
        },
        "if" => match refs.as_slice() {
            [id] | ["(", id, ")"] | ["defined", id] | ["defined", "(", id, ")"]
                if *id != "defined" && is_doc_macro(id) =>
            {
                Some(false)
            }
            ["!", id]
            | ["!", "(", id, ")"]
            | ["(", "!", id, ")"]
            | ["!", "defined", id]
            | ["!", "defined", "(", id, ")"]
            | ["(", "!", "defined", id, ")"]
            | ["(", "!", "defined", "(", id, ")", ")"]
                if *id != "defined" && is_doc_macro(id) =>
            {
                Some(true)
            }
            _ => None,
        },
        _ => None,
    }
}

fn line_has_code_outside_comments(line: &[u8], in_block_comment: &mut bool) -> bool {
    let mut j = 0_usize;
    let mut has_code = false;
    while j < line.len() {
        if *in_block_comment {
            if j + 1 < line.len() && line[j] == b'*' && line[j + 1] == b'/' {
                *in_block_comment = false;
                j += 2;
            } else {
                j += 1;
            }
        } else if j + 1 < line.len() && line[j] == b'/' && line[j + 1] == b'/' {
            break;
        } else if j + 1 < line.len() && line[j] == b'/' && line[j + 1] == b'*' {
            *in_block_comment = true;
            j += 2;
        } else if line[j] == b'"' || line[j] == b'\'' {
            has_code = true;
            let q = line[j];
            j += 1;
            while j < line.len() {
                if line[j] == b'\\' {
                    j += 2;
                } else if line[j] == q {
                    j += 1;
                    break;
                } else {
                    j += 1;
                }
            }
        } else {
            if !line[j].is_ascii_whitespace() {
                has_code = true;
            }
            j += 1;
        }
    }
    has_code
}

fn read_continued_directive(
    buf: &[u8],
    line_end_raw: usize,
    next_pos: usize,
    trimmed_start: usize,
    line: &[u8],
) -> (usize, usize, String) {
    let len = buf.len();
    let mut dir_end = line_end_raw;
    let mut cur_next = next_pos;
    let mut combined = String::new();
    let push_seg = |dst: &mut String, seg: &[u8]| {
        let mut trimmed = seg;
        if trimmed.last() == Some(&b'\r') {
            trimmed = &trimmed[..trimmed.len() - 1];
        }
        let has_cont = trimmed.last() == Some(&b'\\');
        if has_cont {
            trimmed = &trimmed[..trimmed.len() - 1];
        }
        if let Ok(s) = std::str::from_utf8(trimmed) {
            dst.push_str(s);
            dst.push(' ');
        }
        has_cont
    };
    let mut cont = push_seg(&mut combined, &line[trimmed_start + 1..]);
    while cont && cur_next < len {
        let seg_start = cur_next;
        let seg_end = buf[seg_start..]
            .iter()
            .position(|&b| b == b'\n')
            .map_or(len, |off| seg_start + off);
        dir_end = seg_end;
        cur_next = if seg_end < len { seg_end + 1 } else { len };
        cont = push_seg(&mut combined, &buf[seg_start..seg_end]);
    }
    (dir_end, cur_next, combined)
}

#[allow(
    clippy::too_many_lines,
    reason = "tracks nested #if/#else/#endif frames across line continuations"
)]
fn blank_doc_only_ifdefs(buf: &mut [u8]) -> bool {
    enum Frame {
        Doc {
            if_start: usize,
            if_end: usize,
            keep_then: bool,
            else_range: Option<(usize, usize)>,
            aborted: bool,
        },
        Other {
            if_start: usize,
            pragma_only: bool,
            has_pragma: bool,
        },
    }

    let invalidate_outer_pragmas = |stk: &mut [Frame]| {
        for f in stk {
            if let Frame::Other { pragma_only, .. } = f {
                *pragma_only = false;
            }
        }
    };

    let mut ranges: Vec<(usize, usize)> = Vec::new();
    let mut stack: Vec<Frame> = Vec::new();
    let len = buf.len();
    let mut pos = 0_usize;
    let mut in_block_comment = false;

    while pos < len {
        let line_start = pos;
        let line_end_raw = buf[pos..]
            .iter()
            .position(|&b| b == b'\n')
            .map_or(len, |off| pos + off);
        let next_pos = if line_end_raw < len {
            line_end_raw + 1
        } else {
            len
        };

        let line = &buf[line_start..line_end_raw];
        let trimmed_start = line
            .iter()
            .position(|&b| !b.is_ascii_whitespace())
            .unwrap_or(line.len());

        if !in_block_comment && trimmed_start < line.len() && line[trimmed_start] == b'#' {
            let (dir_end, cur_next, combined) =
                read_continued_directive(buf, line_end_raw, next_pos, trimmed_start, line);
            pos = cur_next;

            let trimmed_dir = combined.trim_start();
            let kw_end = trimmed_dir
                .bytes()
                .take_while(u8::is_ascii_alphabetic)
                .count();
            let kw = &trimmed_dir[..kw_end];
            let rest = &trimmed_dir[kw_end..];
            match kw {
                "ifdef" | "ifndef" | "if" => {
                    invalidate_outer_pragmas(&mut stack);
                    if let Some(keep_then) = classify_doc_guard(kw, rest) {
                        stack.push(Frame::Doc {
                            if_start: line_start,
                            if_end: dir_end,
                            keep_then,
                            else_range: None,
                            aborted: false,
                        });
                    } else {
                        stack.push(Frame::Other {
                            if_start: line_start,
                            pragma_only: true,
                            has_pragma: false,
                        });
                    }
                }
                "pragma" => {
                    if let Some(Frame::Other { has_pragma, .. }) = stack.last_mut() {
                        *has_pragma = true;
                    }
                }
                "elif" | "elifdef" | "elifndef" => {
                    if let Some(Frame::Doc { aborted, .. }) = stack.last_mut() {
                        *aborted = true;
                    }
                }
                "else" => {
                    if let Some(Frame::Doc {
                        else_range,
                        aborted,
                        ..
                    }) = stack.last_mut()
                    {
                        if else_range.is_some() {
                            *aborted = true;
                        } else {
                            *else_range = Some((line_start, dir_end));
                        }
                    }
                }
                "endif" => {
                    if let Some(frame) = stack.pop() {
                        match frame {
                            Frame::Doc {
                                if_start,
                                if_end,
                                keep_then,
                                else_range,
                                aborted: false,
                            } => {
                                ranges.push((if_start, if_end));
                                ranges.push((line_start, dir_end));
                                if let Some((es, ee)) = else_range {
                                    ranges.push((es, ee));
                                    ranges.push(if keep_then {
                                        (ee, line_start)
                                    } else {
                                        (if_end, es)
                                    });
                                } else if !keep_then {
                                    ranges.push((if_end, line_start));
                                }
                            }
                            Frame::Other {
                                if_start,
                                pragma_only: true,
                                has_pragma: true,
                            } => {
                                ranges.push((if_start, dir_end));
                            }
                            _ => {}
                        }
                    }
                }
                _ => {
                    invalidate_outer_pragmas(&mut stack);
                }
            }
            continue;
        }

        if line_has_code_outside_comments(line, &mut in_block_comment) {
            invalidate_outer_pragmas(&mut stack);
        }
        pos = next_pos;
    }

    if ranges.is_empty() {
        return false;
    }
    for (s, e) in ranges {
        let s = s.min(len);
        let e = e.min(len);
        if s < e {
            blank_preserving_newlines(&mut buf[s..e]);
        }
    }
    true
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
#define PUGI_IMPL_NS_BEGIN namespace pugi { namespace impl {
#define PUGI_IMPL_NS_END } }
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
PUGI_IMPL_NS_BEGIN
struct helper {};
PUGI_IMPL_NS_END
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
        let res = table.neutralize_with_spans(src);
        let neutralized = &res.text;
        assert_eq!(neutralized.len(), src.len());
        let orig_nl: Vec<usize> = src.match_indices('\n').map(|(i, _)| i).collect();
        let neut_nl: Vec<usize> = neutralized.match_indices('\n').map(|(i, _)| i).collect();
        assert_eq!(orig_nl, neut_nl);
        assert_eq!(res.ns_spans.len(), 1);
        assert_eq!(res.ns_spans[0].2, ["pugi", "impl"]);
        assert!(neutralized.contains("namespace demo_ns {"));
        assert!(!neutralized.contains("LIB_BEGIN_NAMESPACE"));
        assert!(!neutralized.contains("LIB_END_NAMESPACE"));
        assert!(!neutralized.contains("PUGI_IMPL_NS_BEGIN"));
        assert!(!neutralized.contains("PUGI_IMPL_NS_END"));
        assert!(neutralized.contains("if constexpr       (sizeof(T) > 0)"));
        assert!(!neutralized.contains("LIB_EXPORT"));
        assert!(!neutralized.contains("LIB_VISIBILITY"));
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

    #[test]
    fn blank_doc_only_ifdefs_preserves_real_branches_and_offsets() {
        let src = r"template<class Handler>
class async_base
#if ! BOOST_BEAST_DOXYGEN
    : public detail::base<Handler>
#endif
{
public:
    using executor_type =
#if BOOST_BEAST_DOXYGEN
        __implementation_defined__;
#else
        typename Handler::executor_type;
#endif
    void keep_if_msvc();
#if BOOST_BEAST_DOXYGEN || !defined(BOOST_MSVC)
    void compound_guard();
#endif
};
";
        let files_map: BTreeMap<String, &[u8]> =
            BTreeMap::from([("async_base.hpp".to_owned(), src.as_bytes())]);
        let table = MacroTable::collect(
            &["async_base.hpp".to_owned()],
            Sources::MemoryOnly(&files_map),
        );
        let neutralized = table.neutralize(src);
        assert_eq!(neutralized.len(), src.len());
        let orig_nl: Vec<usize> = src.match_indices('\n').map(|(i, _)| i).collect();
        let neut_nl: Vec<usize> = neutralized.match_indices('\n').map(|(i, _)| i).collect();
        assert_eq!(orig_nl, neut_nl);
        assert!(neutralized.contains(": public detail::base<Handler>"));
        assert!(!neutralized.contains("BOOST_BEAST_DOXYGEN\n"));
        assert!(!neutralized.contains("__implementation_defined__"));
        assert!(neutralized.contains("typename Handler::executor_type;"));
        assert!(neutralized.contains("#if BOOST_BEAST_DOXYGEN || !defined(BOOST_MSVC)"));
    }
}
