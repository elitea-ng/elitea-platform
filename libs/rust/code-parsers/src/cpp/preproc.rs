//! Two-pass intra-repository `#define` harvester and byte/line-preserving
//! AST-driven macro neutralizer for C++ (`ParseOptions::ekg_v2()`).
//!
//! Tree-sitter C++ runs without a C preprocessor, so project macros such as
//! namespace wrappers, export/visibility specifiers, constexpr modifiers, or
//! SFINAE/concept helpers wrap namespaces and classes in `ERROR` nodes or turn
//! conditional attributes into spurious function declarations.
//!
//! [`MacroTable::collect`] harvests `preproc_def`, `preproc_function_def`, and
//! `#ifdef`/`#ifndef`/`#if` branches directly from the `tree-sitter-cpp` AST
//! and classifies declaration/namespace macros solely by their `preproc_arg`
//! expansion bodies. [`MacroTable::neutralize_with_spans`] then blanks
//! doc-only `#ifdef` guards and neutralizes recognized repository macro
//! occurrences located via the AST (preserving every byte offset and newline).
//! For unexpanded external macros, [`collect_shape_macro_exclusions`] detects
//! error-recovery AST shapes so `cpp::mod` can re-parse with
//! `Parser::set_included_ranges`.

use crate::input::Sources;
use crate::limits;
use elitea_engine_core::pystr::{Errors, decode_text};
use std::cell::RefCell;
use std::collections::{HashMap, HashSet};
use tree_sitter::{Node, Parser, Point, Range, Tree};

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

pub(super) fn parse_cpp_ast(text: &str, included_ranges: Option<&[Range]>) -> Option<Tree> {
    thread_local! {
        static CPP_PARSER: RefCell<Option<Parser>> = const { RefCell::new(None) };
    }
    CPP_PARSER.with(|cell| {
        let mut borrow = cell.borrow_mut();
        if borrow.is_none() {
            let mut parser = Parser::new();
            if parser
                .set_language(&tree_sitter_cpp::LANGUAGE.into())
                .is_err()
            {
                return None;
            }
            *borrow = Some(parser);
        }
        let parser = borrow.as_mut()?;
        let ranges_ok = match included_ranges {
            Some(ranges) => parser.set_included_ranges(ranges).is_ok(),
            None => parser.set_included_ranges(&[]).is_ok(),
        };
        if !ranges_ok {
            let _ = parser.set_included_ranges(&[]);
            return None;
        }
        let tree = parser.parse(text.as_bytes(), None);
        if included_ranges.is_some() {
            let _ = parser.set_included_ranges(&[]);
        }
        tree
    })
}

fn node_text<'a>(node: Node<'_>, text: &'a str) -> &'a str {
    text.get(node.byte_range()).unwrap_or("")
}

impl MacroTable {
    /// Scan header/source `#define` directives across `files` via the
    /// `tree-sitter-cpp` AST and build a classified macro table.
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
                collect_defines_from_ast(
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
                collect_defines_from_ast(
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
        // text: A-ident isolated identifier or namespace::ident split on "::"
        let short = name.rsplit("::").next().unwrap_or(name);
        self.member_arg_macros
            .get(name)
            .or_else(|| self.member_arg_macros.get(short))
    }

    pub(super) fn is_macro(&self, name: &str) -> bool {
        // text: A-ident isolated identifier or namespace::ident split on "::"
        let short = name.rsplit("::").next().unwrap_or(name);
        self.all_macros.contains(name) || self.all_macros.contains(short)
    }

    pub(super) fn callees_of(&self, name: &str) -> &[String] {
        // text: A-ident isolated identifier or namespace::ident split on "::"
        let short = name.rsplit("::").next().unwrap_or(name);
        self.macro_callees
            .get(name)
            .or_else(|| self.macro_callees.get(short))
            .map_or(&[][..], Vec::as_slice)
    }

    fn func_macro_class(&self, ident: &str) -> Option<FuncMacroClass> {
        self.func_macros.get(ident).copied()
    }

    /// Rewrite recognized macro invocations inside `text` while preserving the
    /// exact byte length and `\n` byte index of every line.
    #[cfg_attr(not(test), allow(dead_code))]
    #[must_use]
    pub(super) fn neutralize(&self, text: &str) -> String {
        self.neutralize_with_spans(text).text
    }

    /// Rewrite recognized repository macro invocations inside `text` while
    /// preserving exact byte offsets and recording balanced multi-segment
    /// namespace macro spans `(start, end, segments)`.
    #[must_use]
    #[allow(clippy::too_many_lines)]
    pub(super) fn neutralize_with_spans(&self, text: &str) -> NeutralizedSource {
        let mut out = text.as_bytes().to_vec();
        let changed_docs = blank_doc_only_ifdefs_ast(&mut out);
        let pre_str = if changed_docs {
            std::str::from_utf8(&out).unwrap_or(text)
        } else {
            text
        };
        let tokens = scan_ast_tokens(pre_str);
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

        // Track NamespaceOpen / NamespaceClose balance across this file so
        // `#ifdef`-imbalanced namespace macros never emit an unmatched `{` or `}`.
        let mut open_count = 0_usize;
        let mut close_count = 0_usize;
        for tok in &tokens {
            let is_func_handled =
                tok.func_call_end.is_some() && self.func_macro_class(&tok.ident).is_some();
            if !is_func_handled && let Some(cls) = self.classify_ast_token(tok) {
                match cls {
                    MacroClass::NamespaceOpen(_) => open_count += 1,
                    MacroClass::NamespaceClose => close_count += 1,
                    MacroClass::Blank | MacroClass::Keyword(_) => {}
                }
            }
        }
        let ns_balanced = open_count > 0 && open_count == close_count;

        let mut open_stack: Vec<(usize, Vec<String>, bool)> = Vec::new();
        let mut ns_spans: Vec<(usize, usize, Vec<String>)> = Vec::new();

        let has_short_obj_catch = tokens.iter().any(|tok| {
            tok.func_call_end.is_none()
                && self.object_macros.get(&tok.ident) == Some(&MacroClass::Keyword("else"))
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

            let Some(cls) = self.classify_ast_token(&tok) else {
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
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    let mut emitted_brace = false;
                    if ns_balanced && segs.len() == 1 {
                        let repl = format!("namespace {} {{", segs[0]);
                        if repl.len() <= span_len {
                            out[tok.start..tok.start + repl.len()].copy_from_slice(repl.as_bytes());
                            emitted_brace = true;
                        }
                    }
                    if ns_balanced {
                        open_stack.push((tok.start, segs, emitted_brace));
                    }
                }
                MacroClass::NamespaceClose => {
                    blank_preserving_newlines(&mut out[tok.start..tok.end]);
                    if ns_balanced && let Some((open_start, segs, emitted_brace)) = open_stack.pop()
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

    fn classify_ast_token(&self, tok: &AstToken) -> Option<MacroClass> {
        let cls = self.object_macros.get(&tok.ident)?;
        if tok.prev_is_member_op {
            return None;
        }
        if *cls != MacroClass::Blank
            || tok.in_error
            || tok.line_alone
            || tok.prev_is_tag
            || tok
                .next_ident
                .as_deref()
                .is_some_and(|n| is_decl_lead_token(n) || is_cpp_ident(n))
        {
            return Some(cls.clone());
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

fn fit_macro_class(macro_name: &str, cls: MacroClass) -> MacroClass {
    match cls {
        MacroClass::Keyword("catch(...)") if macro_name.len() < 10 && macro_name.len() >= 4 => {
            MacroClass::Keyword("else")
        }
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

fn is_decl_lead_token(tok: &str) -> bool {
    matches!(
        tok,
        "template"
            | "class"
            | "struct"
            | "union"
            | "enum"
            | "namespace"
            | "inline"
            | "static"
            | "virtual"
            | "explicit"
            | "constexpr"
            | "consteval"
            | "constinit"
            | "friend"
            | "extern"
            | "using"
            | "typename"
            | "void"
            | "bool"
            | "auto"
            | "int"
            | "long"
            | "short"
            | "unsigned"
            | "signed"
            | "char"
            | "float"
            | "double"
            | "size_t"
    )
}

fn is_test_header_or_source(path: &str) -> bool {
    // text: A-path normalized file path filter for test headers/sources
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

fn collapse_preproc_continuations(raw: &str) -> String {
    let b = raw.as_bytes();
    let mut out = String::with_capacity(raw.len());
    let mut i = 0_usize;
    while i < b.len() {
        if b[i] == b'\\' {
            if b.get(i + 1) == Some(&b'\n') {
                out.push(' ');
                i += 2;
                continue;
            }
            if b.get(i + 1) == Some(&b'\r') && b.get(i + 2) == Some(&b'\n') {
                out.push(' ');
                i += 3;
                continue;
            }
        }
        if let Some(ch) = raw.get(i..).and_then(|s| s.chars().next()) {
            out.push(ch);
            i += ch.len_utf8();
        } else {
            break;
        }
    }
    out
}

fn collect_defines_from_ast(
    text: &str,
    is_test_file: bool,
    raw_objs: &mut HashMap<String, Vec<String>>,
    raw_funcs: &mut HashMap<String, Vec<RawFuncDef>>,
    all_macros: &mut HashSet<String>,
) {
    let Some(tree) = parse_cpp_ast(text, None) else {
        return;
    };
    collect_defines_walk(
        tree.root_node(),
        text,
        is_test_file,
        false,
        0,
        raw_objs,
        raw_funcs,
        all_macros,
    );
}

#[allow(clippy::too_many_arguments, clippy::too_many_lines)]
fn collect_defines_walk(
    node: Node<'_>,
    text: &str,
    is_test_file: bool,
    ndebug_branch: bool,
    depth: usize,
    raw_objs: &mut HashMap<String, Vec<String>>,
    raw_funcs: &mut HashMap<String, Vec<RawFuncDef>>,
    all_macros: &mut HashSet<String>,
) {
    if depth > limits::MAX_TREE_DEPTH {
        return;
    }
    match node.kind() {
        "comment" | "string_literal" | "raw_string_literal" | "char_literal" => {}
        "preproc_def" => {
            if let Some(name_node) = node.child_by_field_name("name") {
                let name = node_text(name_node, text);
                if !name.is_empty() {
                    let body = node
                        .child_by_field_name("value")
                        .map(|v| collapse_preproc_continuations(node_text(v, text)))
                        .unwrap_or_default();
                    let body = trim_ascii_ws(&body).to_owned();
                    all_macros.insert(name.to_owned());
                    if !is_test_file || !raw_objs.contains_key(name) {
                        raw_objs.entry(name.to_owned()).or_default().push(body);
                    }
                }
            }
        }
        "preproc_function_def" => {
            if let Some(name_node) = node.child_by_field_name("name") {
                let name = node_text(name_node, text);
                if !name.is_empty() {
                    let mut params = Vec::new();
                    if let Some(plist) = node.child_by_field_name("parameters") {
                        let mut cur = plist.walk();
                        for child in plist.children(&mut cur) {
                            if child.kind() == "identifier" {
                                let p = node_text(child, text);
                                if !p.is_empty() {
                                    params.push(p.to_owned());
                                }
                            }
                        }
                    }
                    let body = node
                        .child_by_field_name("value")
                        .map(|v| collapse_preproc_continuations(node_text(v, text)))
                        .unwrap_or_default();
                    let body = trim_ascii_ws(&body).to_owned();
                    all_macros.insert(name.to_owned());
                    if !is_test_file || !raw_funcs.contains_key(name) {
                        raw_funcs
                            .entry(name.to_owned())
                            .or_default()
                            .push(RawFuncDef {
                                params,
                                body,
                                ndebug_branch,
                            });
                    }
                }
            }
        }
        "preproc_ifdef" | "preproc_elifdef" => {
            let mut is_ifdef = true;
            let mut cur = node.walk();
            for child in node.children(&mut cur) {
                if !child.is_named() {
                    if matches!(child.kind(), "#ifndef" | "#elifndef") {
                        is_ifdef = false;
                        break;
                    }
                    if matches!(child.kind(), "#ifdef" | "#elifdef") {
                        break;
                    }
                }
            }
            let cond_is_ndebug = node
                .child_by_field_name("name")
                .is_some_and(|n| node_text(n, text) == "NDEBUG");
            let then_ndebug = ndebug_branch || (is_ifdef && cond_is_ndebug);
            let else_ndebug = ndebug_branch || (!is_ifdef && cond_is_ndebug);
            walk_preproc_branch(
                node,
                text,
                is_test_file,
                then_ndebug,
                else_ndebug,
                depth,
                raw_objs,
                raw_funcs,
                all_macros,
            );
        }
        "preproc_if" | "preproc_elif" => {
            let cond_ndebug = node
                .child_by_field_name("condition")
                .is_some_and(|c| cond_has_positive_ndebug(c, text));
            let then_ndebug = ndebug_branch || cond_ndebug;
            walk_preproc_branch(
                node,
                text,
                is_test_file,
                then_ndebug,
                ndebug_branch,
                depth,
                raw_objs,
                raw_funcs,
                all_macros,
            );
        }
        _ => {
            let mut cur = node.walk();
            for child in node.children(&mut cur) {
                collect_defines_walk(
                    child,
                    text,
                    is_test_file,
                    ndebug_branch,
                    depth + 1,
                    raw_objs,
                    raw_funcs,
                    all_macros,
                );
            }
        }
    }
}

#[allow(clippy::too_many_arguments)]
fn walk_preproc_branch(
    node: Node<'_>,
    text: &str,
    is_test_file: bool,
    then_ndebug: bool,
    else_ndebug: bool,
    depth: usize,
    raw_objs: &mut HashMap<String, Vec<String>>,
    raw_funcs: &mut HashMap<String, Vec<RawFuncDef>>,
    all_macros: &mut HashSet<String>,
) {
    let alt = node.child_by_field_name("alternative");
    let alt_id = alt.map(|a| a.id());
    let mut cur = node.walk();
    for child in node.children(&mut cur) {
        if Some(child.id()) == alt_id {
            continue;
        }
        collect_defines_walk(
            child,
            text,
            is_test_file,
            then_ndebug,
            depth + 1,
            raw_objs,
            raw_funcs,
            all_macros,
        );
    }
    if let Some(alt_node) = alt {
        collect_defines_walk(
            alt_node,
            text,
            is_test_file,
            else_ndebug,
            depth + 1,
            raw_objs,
            raw_funcs,
            all_macros,
        );
    }
}

fn cond_has_positive_ndebug(cond: Node<'_>, text: &str) -> bool {
    match cond.kind() {
        "identifier" => node_text(cond, text) == "NDEBUG",
        "preproc_defined" => {
            let mut cur = cond.walk();
            cond.children(&mut cur)
                .any(|c| c.kind() == "identifier" && node_text(c, text) == "NDEBUG")
        }
        "parenthesized_expression" => {
            let mut cur = cond.walk();
            cond.named_children(&mut cur)
                .any(|c| cond_has_positive_ndebug(c, text))
        }
        "unary_expression" => {
            let is_not = cond
                .child_by_field_name("operator")
                .is_some_and(|op| op.kind() == "!");
            if is_not {
                return false;
            }
            cond.child_by_field_name("argument")
                .is_some_and(|a| cond_has_positive_ndebug(a, text))
        }
        "binary_expression" => {
            let left = cond
                .child_by_field_name("left")
                .is_some_and(|l| cond_has_positive_ndebug(l, text));
            let right = cond
                .child_by_field_name("right")
                .is_some_and(|r| cond_has_positive_ndebug(r, text));
            left || right
        }
        _ => false,
    }
}

fn trim_ascii_ws(s: &str) -> &str {
    // text: A-preproc-body leading/trailing ASCII whitespace trim on preproc_arg
    s.trim_matches(|c: char| c.is_ascii_whitespace())
}

fn harvest_inline_namespaces(raw_objs: &HashMap<String, Vec<String>>) -> HashSet<String> {
    let mut out = HashSet::new();
    for bodies in raw_objs.values() {
        for body in bodies {
            // text: A-preproc-body unparsed macro body tokenized for inline namespace detection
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
                // text: A-preproc-body alias chain resolution on single-ident macro body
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
        // text: A-preproc-body classify enable_if / catch / blank function macros from body tokens
        let has_enable_if = branches.iter().any(|d| {
            let clean = strip_comments(&d.body);
            lex_simple_tokens(&clean)
                .iter()
                .any(|t| t == "enable_if" || t == "enable_if_t")
        });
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
    // text: A-preproc-body alias call wrapper in preproc_arg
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
    // text: A-ident compiler builtin prefix check on isolated identifier token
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
    // text: A-preproc-body extract callee identifiers inside preproc_arg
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
                // text: A-ident split "::"-joined name built in extract_calls_from_macro_body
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
            // text: A-ident split "::"-joined name built in extract_calls_from_macro_body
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
            // text: A-preproc-body tokenize macro body to locate .param / ->param member access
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

fn is_blank_func_macro_body(body: &str) -> bool {
    // text: A-preproc-body check leading tokens of function-like macro preproc_arg
    let clean = strip_comments(body);
    let tokens = lex_simple_tokens(&clean);
    tokens.is_empty()
        || matches!(
            tokens.first().map(String::as_str),
            Some("__attribute__" | "__declspec" | "requires" | "_Pragma" | "__pragma")
        )
        || (tokens.len() >= 2 && tokens[0] == "[" && tokens[1] == "[")
}

fn classify_control_flow_macro(
    macro_name: &str,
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
        && tokens.get(1).map(String::as_str) == Some("(")
        && tokens.last().map(String::as_str) == Some(")")
    {
        if macro_name.len() >= 10 {
            return Some(MacroClass::Keyword("catch(...)"));
        }
        if macro_name.len() >= 4 {
            return Some(MacroClass::Keyword("else"));
        }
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
    // text: A-preproc-body tokenize object macro preproc_arg body
    let clean = strip_comments(body);
    let tokens = lex_simple_tokens(&clean);
    if tokens.is_empty() {
        return Some(MacroClass::Blank);
    }
    if matches!(
        tokens.first().map(String::as_str),
        Some("__attribute__" | "__declspec" | "_Pragma" | "__pragma")
    ) || (tokens.len() >= 2 && tokens[0] == "[" && tokens[1] == "[")
    {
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
    if close_braces > open_braces && tokens.iter().all(|t| t == "}" || t == ";") {
        return Some(MacroClass::NamespaceClose);
    }
    if let Some(cf) = classify_control_flow_macro(macro_name, &tokens, open_braces, close_braces) {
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
                    | "__attribute"
                    | "__declspec"
                    | "constexpr"
                    | "("
                    | ")"
                    | "["
                    | "]"
                    | ","
            ) || is_cpp_ident(t)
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
    let b = tok.as_bytes();
    b.first()
        .is_some_and(|c| c.is_ascii_alphabetic() || *c == b'_')
        && b.iter().all(|c| c.is_ascii_alphanumeric() || *c == b'_')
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

struct AstLeaf {
    kind: String,
    text: String,
    start: usize,
    end: usize,
    start_row: usize,
    end_row: usize,
    in_error: bool,
}

#[allow(clippy::struct_excessive_bools)]
struct AstToken {
    ident: String,
    start: usize,
    end: usize,
    func_call_end: Option<usize>,
    line_alone: bool,
    next_ident: Option<String>,
    prev_is_member_op: bool,
    prev_is_tag: bool,
    in_error: bool,
}

fn scan_ast_tokens(text: &str) -> Vec<AstToken> {
    let Some(tree) = parse_cpp_ast(text, None) else {
        return Vec::new();
    };
    let mut leaves = Vec::new();
    collect_ast_leaves(tree.root_node(), text, false, 0, &mut leaves);

    let mut out = Vec::new();
    for (idx, leaf) in leaves.iter().enumerate() {
        if !matches!(
            leaf.kind.as_str(),
            "identifier" | "type_identifier" | "namespace_identifier" | "field_identifier"
        ) {
            continue;
        }
        let func_call_end = if leaves.get(idx + 1).is_some_and(|l| l.kind == "(") {
            find_matching_paren_leaf(&leaves, idx + 1)
        } else {
            None
        };
        let prev = idx.checked_sub(1).and_then(|p| leaves.get(p));
        let next = leaves.get(idx + 1);
        let line_alone = prev.is_none_or(|p| p.end_row < leaf.start_row)
            && next.is_none_or(|n| n.start_row > leaf.end_row);
        let prev_is_member_op = prev.is_some_and(|p| matches!(p.kind.as_str(), "." | "->"));
        let prev_is_tag =
            prev.is_some_and(|p| matches!(p.kind.as_str(), "class" | "struct" | "union" | "enum"));
        let next_ident = next.and_then(|n| {
            (!matches!(
                n.kind.as_str(),
                "(" | ")" | "{" | "}" | ";" | "," | "." | "->" | "::" | "<" | ">" | ":"
            ) && is_cpp_ident(&n.text))
            .then(|| n.text.clone())
        });
        out.push(AstToken {
            ident: leaf.text.clone(),
            start: leaf.start,
            end: leaf.end,
            func_call_end,
            line_alone,
            next_ident,
            prev_is_member_op,
            prev_is_tag,
            in_error: leaf.in_error,
        });
    }
    out
}

fn collect_ast_leaves(
    node: Node<'_>,
    text: &str,
    in_error: bool,
    depth: usize,
    out: &mut Vec<AstLeaf>,
) {
    if depth > limits::MAX_TREE_DEPTH {
        return;
    }
    let kind = node.kind();
    if matches!(
        kind,
        "comment"
            | "string_literal"
            | "raw_string_literal"
            | "char_literal"
            | "user_defined_literal"
            | "system_lib_string"
            | "preproc_include"
            | "preproc_def"
            | "preproc_function_def"
            | "preproc_call"
            | "preproc_params"
            | "preproc_arg"
            | "preproc_directive"
            | "preproc_defined"
    ) {
        return;
    }
    let now_error = in_error || kind == "ERROR";
    if matches!(
        kind,
        "preproc_ifdef" | "preproc_elifdef" | "preproc_if" | "preproc_elif" | "preproc_else"
    ) {
        let cond_id = node.child_by_field_name("condition").map(|c| c.id());
        let name_id = node.child_by_field_name("name").map(|n| n.id());
        let mut cur = node.walk();
        for child in node.children(&mut cur) {
            if Some(child.id()) == cond_id
                || Some(child.id()) == name_id
                || (!child.is_named() && child.kind().starts_with('#'))
            {
                // text: A-ident preprocessor directive keyword token check
                continue;
            }
            collect_ast_leaves(child, text, now_error, depth + 1, out);
        }
        return;
    }
    if node.child_count() == 0 {
        let leaf_text = node_text(node, text);
        if !leaf_text.is_empty() {
            out.push(AstLeaf {
                kind: kind.to_owned(),
                text: leaf_text.to_owned(),
                start: node.start_byte(),
                end: node.end_byte(),
                start_row: node.start_position().row,
                end_row: node.end_position().row,
                in_error: now_error,
            });
        }
        return;
    }
    let mut cur = node.walk();
    for child in node.children(&mut cur) {
        collect_ast_leaves(child, text, now_error, depth + 1, out);
    }
}

fn find_matching_paren_leaf(leaves: &[AstLeaf], open_idx: usize) -> Option<usize> {
    let mut depth = 0_usize;
    for leaf in &leaves[open_idx..] {
        if leaf.kind == "(" {
            depth += 1;
        } else if leaf.kind == ")" {
            depth = depth.saturating_sub(1);
            if depth == 0 {
                return Some(leaf.end);
            }
        }
    }
    None
}

fn is_doc_macro(id: &str) -> bool {
    // text: A-ident isolated identifier in preproc_ifdef.name / preproc_if.condition
    id == "DOXYGEN"
        || id == "GENERATING_DOCUMENTATION"
        || id.ends_with("_DOXYGEN")
        || id.ends_with("_DOCS")
}

fn eval_doc_cond_ast(cond: Node<'_>, text: &str) -> Option<bool> {
    match cond.kind() {
        "identifier" => is_doc_macro(node_text(cond, text)).then_some(false),
        "preproc_defined" => {
            let mut cur = cond.walk();
            let has_doc = cond
                .children(&mut cur)
                .any(|c| c.kind() == "identifier" && is_doc_macro(node_text(c, text)));
            has_doc.then_some(false)
        }
        "parenthesized_expression" => {
            let mut cur = cond.walk();
            let inner = cond.named_children(&mut cur).next()?;
            eval_doc_cond_ast(inner, text)
        }
        "unary_expression" => {
            let is_not = cond
                .child_by_field_name("operator")
                .is_some_and(|op| op.kind() == "!");
            if !is_not {
                return None;
            }
            let arg = cond.child_by_field_name("argument")?;
            eval_doc_cond_ast(arg, text).map(|b| !b)
        }
        _ => None,
    }
}

fn collect_non_code_spans(node: Node<'_>, depth: usize, out: &mut Vec<(usize, usize)>) {
    if depth > limits::MAX_TREE_DEPTH {
        return;
    }
    if matches!(
        node.kind(),
        "comment" | "string_literal" | "raw_string_literal" | "char_literal"
    ) {
        out.push((node.start_byte(), node.end_byte()));
        return;
    }
    let mut cur = node.walk();
    for child in node.children(&mut cur) {
        collect_non_code_spans(child, depth + 1, out);
    }
}

fn byte_in_spans(spans: &[(usize, usize)], off: usize) -> bool {
    let idx = spans.partition_point(|&(s, _)| s <= off);
    idx > 0 && off < spans[idx - 1].1
}

fn read_continued_directive_bytes(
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

fn classify_directive_doc_guard_ast(directive_kw: &str, body_after_hash: &str) -> Option<bool> {
    let wrapped = format!("#{body_after_hash}\n#endif\n");
    let tree = parse_cpp_ast(&wrapped, None)?;
    let mut cur = tree.root_node().walk();
    let node = tree.root_node().named_children(&mut cur).next()?;
    match (directive_kw, node.kind()) {
        ("ifdef", "preproc_ifdef") => node
            .child_by_field_name("name")
            .filter(|n| is_doc_macro(node_text(*n, &wrapped)))
            .map(|_| false),
        ("ifndef", "preproc_ifdef") => node
            .child_by_field_name("name")
            .filter(|n| is_doc_macro(node_text(*n, &wrapped)))
            .map(|_| true),
        ("if", "preproc_if") => node
            .child_by_field_name("condition")
            .and_then(|c| eval_doc_cond_ast(c, &wrapped)),
        _ => None,
    }
}

#[allow(
    clippy::too_many_lines,
    reason = "tracks nested #if/#else/#endif frames with AST condition parsing"
)]
fn blank_doc_only_ifdefs_ast(buf: &mut [u8]) -> bool {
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

    let Ok(text) = std::str::from_utf8(buf) else {
        return false;
    };
    let mut non_code_spans: Vec<(usize, usize)> = Vec::new();
    if let Some(tree) = parse_cpp_ast(text, None) {
        collect_non_code_spans(tree.root_node(), 0, &mut non_code_spans);
        non_code_spans.sort_unstable();
    }

    let mut ranges: Vec<(usize, usize)> = Vec::new();
    let mut stack: Vec<Frame> = Vec::new();
    let len = buf.len();
    let mut pos = 0_usize;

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

        if trimmed_start < line.len()
            && line[trimmed_start] == b'#'
            && !byte_in_spans(&non_code_spans, line_start + trimmed_start)
        {
            let (dir_end, cur_next, combined) =
                read_continued_directive_bytes(buf, line_end_raw, next_pos, trimmed_start, line);
            pos = cur_next;

            let trimmed_dir = combined.trim_start_matches(|c: char| c.is_ascii_whitespace());
            // text: A-ident preprocessor directive keyword extraction at line start
            let kw_end = trimmed_dir
                .bytes()
                .take_while(u8::is_ascii_alphabetic)
                .count();
            let kw = &trimmed_dir[..kw_end];
            match kw {
                "ifdef" | "ifndef" | "if" => {
                    invalidate_outer_pragmas(&mut stack);
                    if let Some(keep_then) = classify_directive_doc_guard_ast(kw, trimmed_dir) {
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

        let has_code = (trimmed_start..line.len()).any(|idx| {
            !line[idx].is_ascii_whitespace() && !byte_in_spans(&non_code_spans, line_start + idx)
        });
        if has_code {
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

/// Detect unexpanded out-of-repo macro tokens solely from `tree-sitter-cpp`
/// error-recovery AST shapes (no name-suffix heuristics), returning sorted byte
/// spans to exclude via `Parser::set_included_ranges`.
pub(super) fn collect_shape_macro_exclusions(root: Node<'_>, bytes: &[u8]) -> Vec<(usize, usize)> {
    let mut out = Vec::new();
    collect_shape_walk(root, bytes, 0, &mut out);
    out.sort_unstable();
    out.dedup();
    out
}

fn is_shape2_spec_or_kw(kind: &str, token_bytes: &[u8]) -> bool {
    matches!(
        kind,
        "primitive_type"
            | "sized_type_specifier"
            | "type_identifier"
            | "type_qualifier"
            | "storage_class_specifier"
            | "placeholder_type_specifier"
            | "class"
            | "struct"
            | "enum"
            | "union"
            | "template"
            | "inline"
            | "constexpr"
            | "consteval"
            | "constinit"
            | "static"
            | "virtual"
            | "explicit"
            | "extern"
            | "friend"
            | "typename"
            | "using"
            | "typedef"
            | "auto"
            | "void"
    ) || matches!(
        token_bytes,
        b"class"
            | b"struct"
            | b"enum"
            | b"union"
            | b"template"
            | b"inline"
            | b"constexpr"
            | b"consteval"
            | b"constinit"
            | b"static"
            | b"virtual"
            | b"explicit"
            | b"extern"
            | b"friend"
            | b"typename"
            | b"using"
            | b"typedef"
            | b"int"
            | b"void"
            | b"bool"
            | b"auto"
    )
}

fn error_starts_with_decl_lead(err: Node<'_>, bytes: &[u8]) -> bool {
    let mut cur = err.walk();
    let Some(first) = err.children(&mut cur).next() else {
        return false;
    };
    let tok = bytes.get(first.byte_range()).unwrap_or(&[]);
    is_shape2_spec_or_kw(first.kind(), tok)
}

fn error_has_type_token(err: Node<'_>, bytes: &[u8]) -> bool {
    let mut cur = err.walk();
    for child in err.children(&mut cur) {
        let tok = bytes.get(child.byte_range()).unwrap_or(&[]);
        if is_shape2_spec_or_kw(child.kind(), tok) {
            return true;
        }
        if child.kind() == "ERROR" && error_has_type_token(child, bytes) {
            return true;
        }
    }
    false
}

#[allow(clippy::too_many_lines)]
fn collect_shape_walk(node: Node<'_>, bytes: &[u8], depth: usize, out: &mut Vec<(usize, usize)>) {
    if depth > limits::MAX_TREE_DEPTH {
        return;
    }
    let kind = node.kind();

    // Shape 3: `MACRO_NS_END` (bare identifier) or `MACRO_DECLARE(Foo)` at namespace/TU scope.
    if matches!(
        kind,
        "translation_unit"
            | "declaration_list"
            | "preproc_ifdef"
            | "preproc_elifdef"
            | "preproc_if"
            | "preproc_elif"
            | "preproc_else"
    ) {
        let mut cur = node.walk();
        for child in node.children(&mut cur) {
            if child.kind() == "expression_statement" {
                let mut has_semi = false;
                let mut sole_named: Option<Node<'_>> = None;
                let mut named_count = 0_usize;
                let mut child_cur = child.walk();
                for gc in child.children(&mut child_cur) {
                    if !gc.is_named() && gc.kind() == ";" && !gc.is_missing() {
                        has_semi = true;
                    } else if gc.is_named() {
                        named_count += 1;
                        sole_named = Some(gc);
                    }
                }
                if named_count == 1
                    && let Some(expr) = sole_named
                    && (expr.kind() == "identifier"
                        || (expr.kind() == "call_expression" && (!has_semi || child.has_error())))
                {
                    out.push((child.start_byte(), child.end_byte()));
                }
            }
        }
    }

    // Shapes 1, 2, 4 on malformed function_definition / declaration / field_declaration.
    if matches!(
        kind,
        "function_definition" | "declaration" | "field_declaration"
    ) && let Some(ty) = node.child_by_field_name("type")
    {
        // Shape 1: `class MACRO Name : Base { ... }` / `struct MACRO Plain { ... }`
        if matches!(
            ty.kind(),
            "class_specifier" | "struct_specifier" | "union_specifier" | "enum_specifier"
        ) && ty.child_by_field_name("body").is_none()
            && let Some(name_node) = ty.child_by_field_name("name")
            && matches!(name_node.kind(), "type_identifier" | "identifier")
        {
            let bare_ident_decl = node
                .child_by_field_name("declarator")
                .is_some_and(|d| d.kind() == "identifier");
            let has_err = {
                let mut cur = node.walk();
                node.children(&mut cur).any(|c| c.kind() == "ERROR")
            };
            if bare_ident_decl || has_err {
                out.push((name_node.start_byte(), name_node.end_byte()));
            }
        }

        // Shapes 2 & 4: `type_identifier(MACRO)` followed by `ERROR` holding a type or decl keyword (`class` / `int`).
        if ty.kind() == "type_identifier" {
            let mut cur = node.walk();
            let err_follows_type = node.children(&mut cur).any(|c| {
                c.kind() == "ERROR"
                    && c.start_byte() >= ty.end_byte()
                    && (error_starts_with_decl_lead(c, bytes) || error_has_type_token(c, bytes))
            });
            if err_follows_type {
                out.push((ty.start_byte(), ty.end_byte()));
            }
        }
    }

    // Error recovery nodes directly swallowing `MACRO(args)` before a declaration/keyword, or `MACRO class Name`.
    if kind == "ERROR" {
        let mut cur = node.walk();
        let children: Vec<Node<'_>> = node.children(&mut cur).collect();
        if let Some(first) = children.first()
            && matches!(
                first.kind(),
                "identifier" | "type_identifier" | "call_expression"
            )
            && let Some(second) = children.get(1)
        {
            let tok2 = bytes.get(second.byte_range()).unwrap_or(&[]);
            if is_shape2_spec_or_kw(second.kind(), tok2) {
                out.push((first.start_byte(), first.end_byte()));
            } else if second.kind() == "argument_list"
                && children.get(2).is_some_and(|c| {
                    let t3 = bytes.get(c.byte_range()).unwrap_or(&[]);
                    is_shape2_spec_or_kw(c.kind(), t3)
                })
            {
                out.push((first.start_byte(), second.end_byte()));
            }
        }
    }

    let mut cur = node.walk();
    for child in node.children(&mut cur) {
        collect_shape_walk(child, bytes, depth + 1, out);
    }
}

/// Invert `exclusions` into sorted, non-empty `tree_sitter::Range` slices
/// over `0..text.len()` preserving original byte offsets and `Point`s.
pub(super) fn included_ranges_excluding(text: &[u8], exclusions: &[(usize, usize)]) -> Vec<Range> {
    let len = text.len();
    if len == 0 {
        return Vec::new();
    }
    let mut merged: Vec<(usize, usize)> = exclusions
        .iter()
        .filter_map(|&(s, e)| {
            let s = s.min(len);
            let e = e.min(len);
            (s < e).then_some((s, e))
        })
        .collect();
    merged.sort_unstable();
    let mut coalesced: Vec<(usize, usize)> = Vec::with_capacity(merged.len());
    for (s, e) in merged {
        if let Some(last) = coalesced.last_mut()
            && s <= last.1
        {
            last.1 = last.1.max(e);
            continue;
        }
        coalesced.push((s, e));
    }

    let mut line_starts = vec![0_usize];
    for (idx, &b) in text.iter().enumerate() {
        if b == b'\n' {
            line_starts.push(idx + 1);
        }
    }
    let point_at = |off: usize| -> Point {
        let line_idx = line_starts
            .partition_point(|&ls| ls <= off)
            .saturating_sub(1);
        Point::new(line_idx, off.saturating_sub(line_starts[line_idx]))
    };

    let mut out = Vec::new();
    let mut cursor = 0_usize;
    for (s, e) in coalesced {
        if cursor < s {
            out.push(Range {
                start_byte: cursor,
                end_byte: s,
                start_point: point_at(cursor),
                end_point: point_at(s),
            });
        }
        cursor = cursor.max(e);
    }
    if cursor < len {
        out.push(Range {
            start_byte: cursor,
            end_byte: len,
            start_point: point_at(cursor),
            end_point: point_at(len),
        });
    }
    out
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
