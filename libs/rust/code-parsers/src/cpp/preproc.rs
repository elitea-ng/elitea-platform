//! Two-pass intra-repository `#define` harvester and byte/line-preserving
//! lexical macro neutralizer for C++ (`ParseOptions::ekg_v2()`).
//!
//! Tree-sitter C++ runs without a C preprocessor, so project macros such as
//! `FMT_BEGIN_NAMESPACE`, `FMT_EXPORT`, `FMT_CONSTEXPR20`, or
//! `SEASTAR_CONCEPT(...)` wrap namespaces and classes in `ERROR` nodes or turn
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

#[derive(Debug, Clone, PartialEq, Eq)]
struct RawMacroDef {
    func_like: bool,
    body: String,
}

/// Classified intra-repository `#define` table for C++ macro neutralization.
#[derive(Debug, Default, Clone)]
pub(super) struct MacroTable {
    object_macros: HashMap<String, MacroClass>,
    func_macros_blank: HashSet<String>,
}

impl MacroTable {
    /// Scan header/source `#define` directives across `files` and build a
    /// classified table of declaration, namespace, and attribute macros.
    #[must_use]
    pub(super) fn collect(files: &[String], sources: Sources<'_>) -> Self {
        let mut raw_objs: HashMap<String, Vec<String>> = HashMap::new();
        let mut func_macros_blank: HashSet<String> = HashSet::new();

        for path in files {
            let Ok(bytes) = sources.read(path) else {
                continue;
            };
            let text = decode_text(&bytes, Errors::Ignore);
            collect_defines_from_text(&text, &mut raw_objs, &mut func_macros_blank);
        }

        let mut resolved: HashMap<String, MacroClass> = HashMap::new();
        // First pass: direct non-alias classifications.
        for (name, bodies) in &raw_objs {
            for body in bodies {
                if let Some(cls) = classify_macro_body(name, body) {
                    merge_macro_class(resolved.entry(name.clone()), cls);
                }
            }
        }
        // Bounded multi-hop resolution for `#define A B` aliases (e.g. `FMT_FUNC FMT_INLINE`).
        for _ in 0..MAX_MACRO_ALIAS_HOPS {
            let mut changed = false;
            for (name, bodies) in &raw_objs {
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

        Self {
            object_macros: resolved,
            func_macros_blank,
        }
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
            let is_attr_func_call = tok.func_call_end.is_some()
                && (self.func_macros_blank.contains(&tok.ident)
                    || is_known_attribute_func_macro(&tok.ident));
            if !is_attr_func_call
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
                && (self.func_macros_blank.contains(&tok.ident)
                    || is_known_attribute_func_macro(&tok.ident))
            {
                if call_end <= len && tok.start < call_end {
                    blank_preserving_newlines(&mut out[tok.start..call_end]);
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
            || name.starts_with("SEASTAR_CONCEPT"))
}

fn looks_like_all_caps_macro(ident: &str) -> bool {
    ident.len() >= 3
        && ident.contains('_')
        && ident
            .bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
        && ident.bytes().next().is_some_and(|b| b.is_ascii_uppercase())
}

fn collect_defines_from_text(
    text: &str,
    raw_objs: &mut HashMap<String, Vec<String>>,
    func_macros_blank: &mut HashSet<String>,
) {
    let lines: Vec<&str> = text.lines().collect();
    let mut i = 0_usize;
    while i < lines.len() {
        let trimmed = lines[i].trim_start();
        if let Some(after_hash) = trimmed.strip_prefix('#') {
            let after_ws = after_hash.trim_start();
            if let Some(after_def) = after_ws.strip_prefix("define")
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
                    if def.func_like {
                        if is_blank_func_macro_body(&def.body) {
                            func_macros_blank.insert(name);
                        }
                    } else {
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
        // Function-like macro: find closing `)` and take remaining body.
        let close = after_paren.find(')')?;
        let body = after_paren[close + 1..].trim().to_owned();
        Some((
            name,
            RawMacroDef {
                func_like: true,
                body,
            },
        ))
    } else {
        Some((
            name,
            RawMacroDef {
                func_like: false,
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
        let hdr = r"#define FMT_EXPORT
#define FMT_CONSTEXPR20 constexpr
#define FMT_BEGIN_NAMESPACE namespace fmt { inline namespace v12 {
#define FMT_END_NAMESPACE } }
#define FMT_VISIBILITY(v) __attribute__((visibility(v)))
";
        let src = r#"FMT_BEGIN_NAMESPACE
namespace detail {
FMT_EXPORT template <typename T>
class FMT_VISIBILITY("default") store {
 public:
  void run() {
    if FMT_CONSTEXPR20 (sizeof(T) > 0) {}
  }
};
}
FMT_END_NAMESPACE
"#;
        let mut files_map: BTreeMap<String, &[u8]> = BTreeMap::new();
        files_map.insert("include/fmt/core.h".to_owned(), hdr.as_bytes());
        files_map.insert("include/fmt/args.h".to_owned(), src.as_bytes());
        let file_list = vec![
            "include/fmt/core.h".to_owned(),
            "include/fmt/args.h".to_owned(),
        ];

        let table = MacroTable::collect(&file_list, Sources::MemoryOnly(&files_map));
        let neutralized = table.neutralize(src);
        assert_eq!(neutralized.len(), src.len());
        let orig_nl: Vec<usize> = src.match_indices('\n').map(|(i, _)| i).collect();
        let neut_nl: Vec<usize> = neutralized.match_indices('\n').map(|(i, _)| i).collect();
        assert_eq!(orig_nl, neut_nl);
        assert!(neutralized.starts_with("namespace fmt {"));
        assert!(neutralized.contains("if constexpr       (sizeof(T) > 0)"));
        assert!(!neutralized.contains("FMT_EXPORT"));
        assert!(!neutralized.contains("FMT_VISIBILITY"));
        assert_eq!(neutralized.lines().last(), Some("}                "));
    }

    #[test]
    fn imbalanced_ifdef_namespace_macros_are_blanked_safely() {
        let hdr = "#define FMT_BEGIN_NAMESPACE namespace fmt {\n#define FMT_END_NAMESPACE }\n";
        let imbalanced = "#ifdef X\nFMT_BEGIN_NAMESPACE\n#else\nFMT_BEGIN_NAMESPACE\n#endif\nvoid f() {}\nFMT_END_NAMESPACE\n";
        let mut files_map: BTreeMap<String, &[u8]> = BTreeMap::new();
        files_map.insert("core.h".to_owned(), hdr.as_bytes());
        files_map.insert("bad.h".to_owned(), imbalanced.as_bytes());
        let table = MacroTable::collect(
            &["core.h".to_owned(), "bad.h".to_owned()],
            Sources::MemoryOnly(&files_map),
        );
        let neutralized = table.neutralize(imbalanced);
        assert_eq!(neutralized.len(), imbalanced.len());
        assert!(!neutralized.contains("namespace fmt {"));
        assert_eq!(
            neutralized.matches('{').count(),
            neutralized.matches('}').count()
        );
    }
}
