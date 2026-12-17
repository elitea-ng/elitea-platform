//! One JavaScript file: the Python `JavaScriptVisitorParser.parse_file`.
//!
//! Every rule here is the Python visitor's, quirks included, because the
//! graph gate compares this output with the Python output field by field.
//! Each quirk the port keeps on purpose is marked "Python quirk". Node kinds
//! are the `tree-sitter-javascript` 0.25.0 grammar's, which is the grammar
//! `tree_sitter_language_pack` 1.16.1 ships (1870 parse states, 36 fields,
//! 265 node kinds, identical kind and field names; only the ABI number of
//! the generated table differs, 15 here against 14).
//!
//! The file is processed in four steps, as in Python: the recursive visit
//! (symbols, imports, exports, calls, `new`, JSX tags), the JSX flush, the
//! class → member `defines`, and the body scan for `references`.
//!
//! What the Python parser never fills, this one does not either: no
//! `docstring`, `signature`, `comments`, `return_type`, `parameter_types`,
//! `dependencies` or `module_docstring`.

use crate::java::source::Source;
use crate::limits;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use crate::visit_support::{
    is_clean_ident_segment, is_clean_member_key, member_root_ident, next_scope_ordinal,
    single_unquoted_string_fragment,
};
use indexmap::IndexMap;
use regex::Regex;
use serde_json::{Map, Value};
use std::collections::{HashMap, HashSet};
use std::sync::LazyLock;
use tree_sitter::Node;

/// `DEFAULT_EXPORT_SENTINEL`: the export name of `export default …`.
pub(super) const DEFAULT_EXPORT: &str = "<default>";

/// `_JS_KEYWORDS`: names the body scan never turns into a reference.
const JS_KEYWORDS: &[&str] = &[
    "break",
    "case",
    "catch",
    "continue",
    "debugger",
    "default",
    "delete",
    "do",
    "else",
    "export",
    "extends",
    "finally",
    "for",
    "function",
    "if",
    "import",
    "in",
    "instanceof",
    "new",
    "return",
    "switch",
    "this",
    "throw",
    "try",
    "typeof",
    "var",
    "void",
    "while",
    "with",
    "class",
    "const",
    "enum",
    "let",
    "static",
    "yield",
    "await",
    "async",
    "super",
    "implements",
    "interface",
    "package",
    "private",
    "protected",
    "public",
    "true",
    "false",
    "null",
    "undefined",
    "NaN",
    "Infinity",
    "arguments",
    "eval",
    "console",
    "window",
    "document",
    "global",
    "globalThis",
    "process",
    "require",
    "module",
    "exports",
    "setTimeout",
    "setInterval",
    "clearTimeout",
    "clearInterval",
    "fetch",
    "Response",
    "Request",
    "Headers",
    "URL",
    "Array",
    "Object",
    "String",
    "Number",
    "Boolean",
    "Symbol",
    "BigInt",
    "Date",
    "Math",
    "JSON",
    "RegExp",
    "Map",
    "Set",
    "WeakMap",
    "WeakSet",
    "Promise",
    "Proxy",
    "Reflect",
    "Error",
    "TypeError",
    "RangeError",
    "SyntaxError",
    "ReferenceError",
    "parseInt",
    "parseFloat",
    "isNaN",
    "isFinite",
    "encodeURIComponent",
    "decodeURIComponent",
    "encodeURI",
    "decodeURI",
    "Buffer",
    "Uint8Array",
    "Int8Array",
    "ArrayBuffer",
    "DataView",
];

/// `_BUILTIN_TYPES` of `_emit_jsdoc_references`.
const JSDOC_BUILTIN_TYPES: &[&str] = &[
    "string",
    "number",
    "boolean",
    "object",
    "undefined",
    "null",
    "void",
    "any",
    "symbol",
    "bigint",
    "never",
    "unknown",
    "String",
    "Number",
    "Boolean",
    "Object",
    "Function",
    "Array",
    "Promise",
    "Map",
    "Set",
    "Date",
    "RegExp",
    "Error",
    "Symbol",
    "BigInt",
];

/// The `JSDoc` patterns. Python compiles them on `str`, so `\s` and `\w` are
/// Unicode-aware there too; the regex crate's Unicode classes differ from
/// Python's only on exotic characters (combining marks in `\w`, the
/// U+001C..U+001F separators in `\s`).
static JSDOC_PARAM: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"@param\s+\{([^}]+)\}\s+(\w+)").ok());
static JSDOC_RETURNS: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"@returns?\s+\{([^}]+)\}").ok());
static JSDOC_TYPE: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"@type\s+\{([^}]+)\}").ok());
static JSDOC_IDENT: LazyLock<Option<Regex>> = LazyLock::new(|| Regex::new(r"[A-Z]\w*").ok());

/// `ImportBinding`: one local name an `import` (or a destructured
/// `require`) binds.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct ImportBinding {
    pub(super) local: String,
    /// The raw module specifier (`./utils`, `react`).
    pub(super) source_path: String,
    /// The exported name; `None` for a default import, `*` for a namespace.
    pub(super) imported: Option<String>,
    pub(super) is_namespace: bool,
    pub(super) is_default: bool,
}

/// `ExportEntry` without its file, which is the file it was found in.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct ExportEntry {
    /// The exported name, or [`DEFAULT_EXPORT`].
    pub(super) name: String,
    /// The declared name behind it.
    pub(super) internal_symbol: String,
    pub(super) is_default: bool,
}

/// Re-export edge recorded under `enhanced_graph` for barrel resolution.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum JsReExportKind {
    Wildcard,
    Namespace { exported: String },
    Named { exported: String, imported: String },
}

/// Re-export statement metadata (`export ... from '...'`) for one file.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct JsReExport {
    pub(super) source_path: String,
    pub(super) kind: JsReExportKind,
}

/// What `_parse_single_js_file` returns: the result and the per-file
/// import and export bookkeeping the multi-file pass reads.
#[derive(Debug, Clone, PartialEq)]
pub(super) struct FileOutput {
    pub(super) result: ParseResult,
    /// `_import_bindings`, a dict: a re-bound name keeps its first position
    /// and takes the last binding.
    pub(super) imports: IndexMap<String, ImportBinding>,
    pub(super) exports: Vec<ExportEntry>,
    pub(super) reexports: Vec<JsReExport>,
    pub(super) exports_complete: bool,
    pub(super) anon_scope_parents: HashMap<String, String>,
}

/// A result with only an error, as Python's exception handler builds it.
pub(super) fn failed(file_path: &str, error: impl Into<String>) -> FileOutput {
    let mut result = ParseResult::new(file_path, "javascript");
    result.errors.push(error.into());
    FileOutput {
        result,
        imports: IndexMap::new(),
        exports: Vec::new(),
        reexports: Vec::new(),
        exports_complete: false,
        anon_scope_parents: HashMap::new(),
    }
}

/// `parse_file` for decoded text (test helper).
#[cfg(test)]
pub(super) fn parse_source(file_path: &str, source: &Source) -> FileOutput {
    parse_source_with(file_path, source, false)
}

/// `parse_file` for decoded text with opt-in `enhanced_graph` (arrow functions
/// as callable `Function` scopes + exact `source_range`s on calls & instantiations).
pub(super) fn parse_source_with(
    file_path: &str,
    source: &Source,
    enhanced_graph: bool,
) -> FileOutput {
    let mut parser = tree_sitter::Parser::new();
    if parser
        .set_language(&tree_sitter_javascript::LANGUAGE.into())
        .is_err()
    {
        // Python: a parser that failed to initialise gives an empty result.
        return empty(file_path);
    }
    let Some(tree) = parser.parse(source.bytes(), None) else {
        return empty(file_path);
    };
    if limits::too_deep(tree.root_node()) {
        return failed(file_path, limits::RECURSION_ERROR);
    }
    let mut visitor = Visitor::new(source, file_path);
    visitor.enhanced_graph = enhanced_graph;
    if enhanced_graph {
        visitor.collect_js_anon_callback_scopes(tree.root_node());
    }
    visitor.visit(tree.root_node());
    visitor.flush_jsx_usages();
    visitor.extract_defines();
    visitor.scan_body_references();

    let mut result = ParseResult::new(file_path, "javascript");
    result.exports = visitor.exports.iter().map(|e| e.name.clone()).collect();
    // Python: `list({b.source_path for b in …})`, a set whose order follows
    // the string hash seed. Sorted here so the output is deterministic.
    let mut imports: Vec<String> = visitor
        .imports
        .values()
        .map(|b| b.source_path.clone())
        .collect();
    imports.sort();
    imports.dedup();
    result.imports = imports;
    result.symbols = visitor.symbols;
    result.relationships = visitor.relationships;
    let exports_complete = visitor.exports_complete && result.errors.is_empty();
    FileOutput {
        result,
        imports: visitor.imports,
        exports: visitor.exports,
        reexports: visitor.reexports,
        exports_complete,
        anon_scope_parents: visitor.anon_scope_parents,
    }
}

fn empty(file_path: &str) -> FileOutput {
    FileOutput {
        result: ParseResult::new(file_path, "javascript"),
        imports: IndexMap::new(),
        exports: Vec::new(),
        reexports: Vec::new(),
        exports_complete: true,
        anon_scope_parents: HashMap::new(),
    }
}

/// `Path(file).stem`.
pub(super) fn file_stem(file_path: &str) -> String {
    std::path::Path::new(file_path)
        .file_stem()
        .map(|s| s.to_string_lossy().into_owned())
        .unwrap_or_default()
}

/// Every child, named or anonymous, in order (Python's `node.children`).
fn children(node: Node<'_>) -> Vec<Node<'_>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).collect()
}

/// The first child whose kind is one of `kinds`, in CHILD order.
fn find_child<'t>(node: Node<'t>, kinds: &[&str]) -> Option<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor)
        .find(|child| kinds.contains(&child.kind()))
}

fn has_child(node: Node<'_>, kind: &str) -> bool {
    find_child(node, &[kind]).is_some()
}

/// Python's `str.strip('"\'')`.
fn strip_quotes(text: &str) -> &str {
    text.trim_matches(|c| c == '"' || c == '\'')
}

/// Python's `str.strip()`: Unicode whitespace plus U+001C..U+001F.
fn py_strip(text: &str) -> &str {
    text.trim_matches(|c: char| c.is_whitespace() || ('\u{1c}'..='\u{1f}').contains(&c))
}

/// `_parse_jsdoc`'s result.
#[derive(Debug, Default)]
struct JsDoc {
    /// `@param {Type} name`, a dict: a repeated name keeps its first
    /// position and takes the last type.
    params: IndexMap<String, String>,
    /// `@returns {Type}` (or `@return`), the first one.
    returns: Option<String>,
    /// `@type {Type}`, the first one.
    type_: Option<String>,
}

impl JsDoc {
    fn parse(text: &str) -> Self {
        let mut doc = Self::default();
        if let Some(re) = JSDOC_PARAM.as_ref() {
            for caps in re.captures_iter(text) {
                if let (Some(ty), Some(name)) = (caps.get(1), caps.get(2)) {
                    doc.params
                        .insert(name.as_str().to_owned(), py_strip(ty.as_str()).to_owned());
                }
            }
        }
        let first = |re: &Option<Regex>| {
            re.as_ref()
                .and_then(|re| re.captures(text))
                .and_then(|c| c.get(1))
                .map(|m| py_strip(m.as_str()).to_owned())
        };
        doc.returns = first(&JSDOC_RETURNS);
        doc.type_ = first(&JSDOC_TYPE);
        doc
    }

    /// The `jsdoc_params` / `jsdoc_returns` metadata of a function or
    /// method: each key only when non-empty (Python's truthiness).
    fn callable_metadata(&self) -> Map<String, Value> {
        let mut meta = Map::new();
        if !self.params.is_empty() {
            let params: Map<String, Value> = self
                .params
                .iter()
                .map(|(k, v)| (k.clone(), Value::String(v.clone())))
                .collect();
            meta.insert("jsdoc_params".to_owned(), Value::Object(params));
        }
        if let Some(returns) = self.returns.as_ref().filter(|r| !r.is_empty()) {
            meta.insert("jsdoc_returns".to_owned(), Value::String(returns.clone()));
        }
        meta
    }

    /// The user-defined type names `_emit_jsdoc_references` emits, in order:
    /// every capitalised identifier of the param types, then the return
    /// type, then `@type` — for a function too, although its metadata
    /// carries no `@type` — skipping the built-ins and repeats.
    fn referenced_types(&self) -> Vec<String> {
        let Some(re) = JSDOC_IDENT.as_ref() else {
            return Vec::new();
        };
        let mut seen = HashSet::new();
        let mut names = Vec::new();
        let types = self
            .params
            .values()
            .chain(self.returns.iter())
            .chain(self.type_.iter());
        for ty in types {
            for m in re.find_iter(ty) {
                let name = m.as_str();
                if !JSDOC_BUILTIN_TYPES.contains(&name) && seen.insert(name.to_owned()) {
                    names.push(name.to_owned());
                }
            }
        }
        names
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum JsParentKind {
    Object,
    ExportStatement,
    Other,
}

impl JsParentKind {
    fn from_kind(kind: &str) -> Self {
        match kind {
            "object" => Self::Object,
            "export_statement" => Self::ExportStatement,
            _ => Self::Other,
        }
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum JsLocalKind {
    OpaqueLocal,
    CallableOrClass,
    ObjectLiteral,
}

struct JsRawAssignTarget {
    name: String,
    parent: Option<String>,
    sym_type: SymbolType,
    is_syn: bool,
    recv_range: Option<Range>,
}

impl JsRawAssignTarget {
    fn func(name: String, is_syn: bool) -> Self {
        Self {
            name,
            parent: None,
            sym_type: SymbolType::Function,
            is_syn,
            recv_range: None,
        }
    }

    fn method(name: String, parent: Option<String>, recv_range: Option<Range>) -> Self {
        Self {
            name,
            parent,
            sym_type: SymbolType::Method,
            is_syn: false,
            recv_range,
        }
    }
}

struct JsAssignTarget {
    name: String,
    parent: Option<String>,
    sym_type: SymbolType,
    is_syn: bool,
    recv_loc: Option<String>,
}

/// The per-file visitor state (`_reset_file_state`).
struct Visitor<'s, 't> {
    source: &'s Source,
    file_path: &'s str,
    /// `_module_symbol_name`: the file stem.
    module: String,
    symbols: Vec<Symbol>,
    relationships: Vec<Relationship>,
    /// Starts with the module name; a class, function or method pushes
    /// its bare name.
    scope: Vec<String>,
    class_scope: Vec<String>,
    imports: IndexMap<String, ImportBinding>,
    exports: Vec<ExportEntry>,
    reexports: Vec<JsReExport>,
    /// `(raw tag, range, enclosing scope, is_local, shadowed_root)` per capitalised JSX tag.
    jsx_usages: Vec<(String, Range, String, bool, bool)>,
    /// `(full name, declaration)` of every function and method, for the
    /// body scan.
    bodies: Vec<(String, Node<'t>)>,
    exports_complete: bool,
    enhanced_graph: bool,
    fn_depth: usize,
    parent_kinds: Vec<JsParentKind>,
    in_default_export: bool,
    call_expr_depth: usize,
    current_prev_named: Option<Node<'t>>,
    claimed_callables: HashMap<usize, bool>,
    claimed_object_names: HashMap<usize, String>,
    object_stack: Vec<(usize, String, Option<String>)>,
    anon_cbs_with_decls: HashMap<usize, bool>,
    declared_containers: HashMap<String, bool>,
    local_binding_scopes: Vec<HashMap<String, JsLocalKind>>,
    scope_ordinals: HashMap<(String, String), usize>,
    anon_scope_parents: HashMap<String, String>,
}

impl<'s, 't> Visitor<'s, 't> {
    fn new(source: &'s Source, file_path: &'s str) -> Self {
        let module = file_stem(file_path);
        Self {
            source,
            file_path,
            scope: vec![module.clone()],
            class_scope: Vec::new(),
            module,
            symbols: Vec::new(),
            relationships: Vec::new(),
            imports: IndexMap::new(),
            exports: Vec::new(),
            reexports: Vec::new(),
            jsx_usages: Vec::new(),
            bodies: Vec::new(),
            exports_complete: true,
            enhanced_graph: false,
            fn_depth: 0,
            parent_kinds: Vec::new(),
            in_default_export: false,
            call_expr_depth: 0,
            current_prev_named: None,
            claimed_callables: HashMap::new(),
            claimed_object_names: HashMap::new(),
            object_stack: Vec::new(),
            anon_cbs_with_decls: HashMap::new(),
            declared_containers: HashMap::new(),
            local_binding_scopes: Vec::new(),
            scope_ordinals: HashMap::new(),
            anon_scope_parents: HashMap::new(),
        }
    }

    fn enclosing_object_parent(&self) -> String {
        let depth = self.scope.len();
        let mut parts: Vec<String> = self.scope.clone();
        for (sl, seg, _) in &self.object_stack {
            if *sl == depth {
                parts.push(seg.clone());
            }
        }
        parts.join(".")
    }

    fn push_active_object_segments(&mut self) {
        let depth = self.scope.len();
        let active: Vec<String> = self
            .object_stack
            .iter()
            .filter(|(sl, _, _)| *sl == depth)
            .map(|(_, seg, _)| seg.clone())
            .collect();
        self.scope.extend(active);
    }

    fn active_anon_object_location(&self) -> Option<String> {
        let depth = self.scope.len();
        self.object_stack
            .iter()
            .rev()
            .find_map(|(sl, _, loc)| (*sl == depth).then(|| loc.clone()).flatten())
    }

    fn unwrap_object_expr(mut expr: Node<'_>) -> Option<Node<'_>> {
        let mut steps = 0usize;
        while steps < 8 && expr.kind() == "parenthesized_expression" {
            let Some(inner) = children(expr).into_iter().find(Node::is_named) else {
                break;
            };
            expr = inner;
            steps += 1;
        }
        (expr.kind() == "object").then_some(expr)
    }

    fn js_receiver_chain(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "identifier" => {
                let s = self.text(node);
                (!s.is_empty()).then(|| s.to_owned())
            }
            "member_expression" => {
                let obj = node.child_by_field_name("object")?;
                let prop = node.child_by_field_name("property")?;
                if !matches!(prop.kind(), "property_identifier" | "identifier") {
                    return None;
                }
                let p = self.text(prop);
                if p.is_empty() {
                    return None;
                }
                if obj.kind() == "identifier" && self.text(obj) == "module" && p == "exports" {
                    return Some("exports".to_owned());
                }
                let o = self.js_receiver_chain(obj)?;
                Some(format!("{o}.{p}"))
            }
            _ => None,
        }
    }

    fn collect_js_anon_callback_scopes(&mut self, root: Node<'t>) {
        let mut claimed_ids: HashMap<usize, bool> = HashMap::new();
        let mut stack: Vec<(Node<'t>, Option<usize>)> = vec![(root, None)];
        while let Some((cur, enclosing_cb)) = stack.pop() {
            let is_decl_in_cb = self.inspect_js_cb_decl(cur, &mut claimed_ids);
            if is_decl_in_cb && let Some(cb_id) = enclosing_cb {
                self.anon_cbs_with_decls.insert(cb_id, true);
            }
            let child_cb = match cur.kind() {
                "function_declaration"
                | "generator_function_declaration"
                | "method_definition"
                | "class_declaration" => None,
                "arrow_function" | "function_expression" | "function" | "generator_function" => {
                    let is_named = matches!(
                        cur.kind(),
                        "function_expression" | "function" | "generator_function"
                    ) && find_child(cur, &["identifier"]).is_some();
                    if is_named || claimed_ids.contains_key(&cur.id()) {
                        None
                    } else {
                        Some(cur.id())
                    }
                }
                _ => enclosing_cb,
            };
            for child in children(cur) {
                stack.push((child, child_cb));
            }
        }
    }

    fn inspect_js_cb_decl(&self, cur: Node<'_>, claimed_ids: &mut HashMap<usize, bool>) -> bool {
        match cur.kind() {
            "function_declaration" | "generator_function_declaration" | "class_declaration" => {
                find_child(cur, &["identifier"]).is_some()
            }
            "method_definition" => {
                find_child(cur, &["property_identifier", "identifier"]).is_some()
            }
            "function_expression" | "function" | "generator_function" => {
                !claimed_ids.contains_key(&cur.id()) && find_child(cur, &["identifier"]).is_some()
            }
            "variable_declarator" => {
                if let Some(lhs) = cur.child_by_field_name("name") {
                    if lhs.kind() == "identifier" {
                        if let Some(val) = cur.child_by_field_name("value")
                            && let Some(fn_node) = self.unwrap_js_callable(val)
                        {
                            claimed_ids.insert(fn_node.id(), true);
                        }
                        true
                    } else {
                        let is_require = find_child(cur, &["object_pattern"]).is_some()
                            && find_child(cur, &["call_expression"])
                                .and_then(|c| find_child(c, &["identifier"]))
                                .is_some_and(|id| self.text(id) == "require");
                        if is_require {
                            false
                        } else {
                            let mut names = Vec::new();
                            self.collect_js_pattern_idents(lhs, &mut names);
                            !names.is_empty()
                        }
                    }
                } else {
                    false
                }
            }
            "pair" => {
                if cur.parent().is_some_and(|p| p.kind() == "object")
                    && let (Some(key), Some(val)) = (
                        cur.child_by_field_name("key"),
                        cur.child_by_field_name("value"),
                    )
                    && self.js_pair_key_name(key).is_some()
                    && let Some(fn_node) = self.unwrap_js_callable(val)
                {
                    claimed_ids.insert(fn_node.id(), true);
                    true
                } else {
                    false
                }
            }
            "assignment_expression" => {
                let lhs = cur
                    .child_by_field_name("left")
                    .or_else(|| children(cur).into_iter().next());
                if let (Some(l), Some(rhs)) = (lhs, cur.child_by_field_name("right"))
                    && let Some(fn_node) = self.unwrap_js_callable(rhs)
                    && self.has_js_assignment_callable_target(l, fn_node)
                {
                    claimed_ids.insert(fn_node.id(), true);
                    true
                } else {
                    false
                }
            }
            "export_statement" if has_child(cur, "default") => {
                if let Some(val) = children(cur)
                    .into_iter()
                    .find(|c| c.is_named() && c.kind() != "comment")
                {
                    if matches!(
                        val.kind(),
                        "function_declaration" | "generator_function_declaration"
                    ) && find_child(val, &["identifier"]).is_none()
                    {
                        claimed_ids.insert(val.id(), true);
                    } else if self.extract_default_export_ident(val, 0).is_none()
                        && let Some(fn_node) = self.unwrap_js_callable(val)
                    {
                        claimed_ids.insert(fn_node.id(), true);
                    }
                }
                false
            }
            _ => false,
        }
    }

    fn anon_callback_segment_name(&mut self, cb_node: Node<'_>) -> String {
        let mut cur = cb_node;
        for _ in 0..2 {
            let Some(p) = cur.parent() else { break };
            if p.kind() == "parenthesized_expression" {
                cur = p;
            } else {
                break;
            }
        }
        let mut label = "anon".to_owned();
        if let Some(args) = cur.parent()
            && args.kind() == "arguments"
            && let Some(call) = args.parent()
            && call.kind() == "call_expression"
            && let Some(callee) = call
                .child_by_field_name("function")
                .or_else(|| children(call).into_iter().find(Node::is_named))
        {
            let ident_node = match callee.kind() {
                "identifier" => Some(callee),
                "member_expression" => callee
                    .child_by_field_name("property")
                    .filter(|p| matches!(p.kind(), "property_identifier" | "identifier")),
                _ => None,
            };
            if let Some(id_node) = ident_node {
                let s = self.text(id_node);
                if is_clean_ident_segment(s) {
                    s.clone_into(&mut label);
                }
            }
        }
        let enclosing = self.scope_or_module();
        next_scope_ordinal(&mut self.scope_ordinals, enclosing, &label)
    }

    fn collect_js_declarator_bindings(&self, decl: Node<'_>, out: &mut Vec<(String, JsLocalKind)>) {
        let Some(lhs) = decl.child_by_field_name("name") else {
            return;
        };
        if lhs.kind() == "identifier" {
            let val = decl.child_by_field_name("value");
            if val.and_then(|v| self.unwrap_js_callable(v)).is_some() {
                let nm = self.text(lhs).to_owned();
                if !nm.is_empty() {
                    out.push((nm, JsLocalKind::CallableOrClass));
                }
                return;
            }
            if val.and_then(Self::unwrap_object_expr).is_some() {
                let nm = self.text(lhs).to_owned();
                if !nm.is_empty() {
                    out.push((nm, JsLocalKind::ObjectLiteral));
                }
                return;
            }
        }
        let is_require = find_child(decl, &["object_pattern"]).is_some()
            && find_child(decl, &["call_expression"])
                .and_then(|c| find_child(c, &["identifier"]))
                .is_some_and(|id| self.text(id) == "require");
        if is_require {
            return;
        }
        let mut names = Vec::new();
        self.collect_js_pattern_idents(lhs, &mut names);
        for nm in names {
            out.push((nm, JsLocalKind::OpaqueLocal));
        }
    }

    fn seed_js_hoisted_fn_locals(&mut self, fn_node: Node<'_>) {
        if !self.enhanced_graph {
            return;
        }
        let Some(body) = find_child(fn_node, &["statement_block"]) else {
            return;
        };
        let mut entries: Vec<(String, JsLocalKind)> = Vec::new();
        let mut stack = vec![body];
        while let Some(cur) = stack.pop() {
            for ch in children(cur) {
                match ch.kind() {
                    "variable_declaration" => {
                        for decl in children(ch) {
                            if decl.kind() == "variable_declarator" {
                                self.collect_js_declarator_bindings(decl, &mut entries);
                            }
                        }
                    }
                    "function_declaration" | "generator_function_declaration" => {
                        if let Some(id) = find_child(ch, &["identifier"]) {
                            entries.push((self.text(id).to_owned(), JsLocalKind::CallableOrClass));
                        }
                    }
                    "for_in_statement" => {
                        if has_child(ch, "var")
                            && let Some(left) = ch.child_by_field_name("left")
                        {
                            let mut names = Vec::new();
                            self.collect_js_pattern_idents(left, &mut names);
                            for nm in names {
                                entries.push((nm, JsLocalKind::OpaqueLocal));
                            }
                        }
                        stack.push(ch);
                    }
                    "statement_block" | "if_statement" | "else_clause" | "for_statement"
                    | "while_statement" | "do_statement" | "switch_statement" | "switch_body"
                    | "switch_case" | "switch_default" | "try_statement" | "catch_clause"
                    | "finally_clause" | "labeled_statement" => {
                        stack.push(ch);
                    }
                    _ => {}
                }
            }
        }
        if let Some(scope) = self.local_binding_scopes.last_mut() {
            for (nm, kind) in entries {
                scope.insert(nm, kind);
            }
        }
    }

    fn lookup_local_kind(&self, name: &str) -> Option<JsLocalKind> {
        self.enhanced_graph
            .then(|| {
                self.local_binding_scopes
                    .iter()
                    .rev()
                    .find_map(|s| s.get(name).copied())
            })
            .flatten()
    }

    fn is_opaque_local(&self, name: &str) -> bool {
        matches!(
            self.lookup_local_kind(name),
            Some(JsLocalKind::OpaqueLocal | JsLocalKind::ObjectLiteral)
        )
    }

    fn is_opaque_member_root(&self, name: &str) -> bool {
        self.lookup_local_kind(name) == Some(JsLocalKind::OpaqueLocal)
    }

    fn is_shadowed_by_local(&self, name: &str) -> bool {
        self.lookup_local_kind(name).is_some()
    }

    fn seed_js_fn_params(&mut self, fn_node: Node<'_>) {
        if !self.enhanced_graph {
            return;
        }
        let mut names = Vec::new();
        if let Some(params) = find_child(fn_node, &["formal_parameters"]) {
            for ch in children(params) {
                if ch.is_named() {
                    self.collect_js_pattern_idents(ch, &mut names);
                }
            }
        } else if let Some(param) = fn_node.child_by_field_name("parameter") {
            self.collect_js_pattern_idents(param, &mut names);
        }
        if let Some(scope) = self.local_binding_scopes.last_mut() {
            for nm in names {
                scope.insert(nm, JsLocalKind::OpaqueLocal);
            }
        }
    }

    fn text(&self, node: Node<'_>) -> &'s str {
        self.source.text(node)
    }

    fn range(&self, node: Node<'_>) -> Range {
        self.source.range(node)
    }

    /// `_current_scope_path`.
    fn scope_path(&self) -> String {
        self.scope.join(".")
    }

    /// `_current_scope_path() or self._module_symbol_name`.
    fn scope_or_module(&self) -> String {
        let path = self.scope_path();
        if path.is_empty() {
            self.module.clone()
        } else {
            path
        }
    }

    /// `_qualify`.
    fn qualify(&self, name: &str) -> String {
        let scope = self.scope_path();
        if scope.is_empty() {
            name.to_owned()
        } else {
            format!("{scope}.{name}")
        }
    }

    fn relationship(
        &self,
        source: impl Into<String>,
        target: impl Into<String>,
        kind: RelationshipType,
    ) -> Relationship {
        Relationship::new(source, target, kind, self.file_path)
    }

    /// `_visit_node`: a handled kind goes to its handler (which decides
    /// whether to descend); any other node descends into every child.
    fn visit(&mut self, node: Node<'t>) {
        if self.enhanced_graph && self.claimed_callables.contains_key(&node.id()) {
            return;
        }
        match node.kind() {
            "import_statement" => self.import_statement(node),
            "export_statement" => self.export_statement(node),
            "function_declaration" => self.function_declaration(node),
            "generator_function_declaration" if self.enhanced_graph => {
                self.function_declaration(node);
            }
            "class_declaration" => self.class_declaration(node),
            "class" if self.enhanced_graph => self.class_declaration(node),
            "method_definition" => self.method_definition(node),
            "field_definition" => self.field_definition(node),
            "lexical_declaration" | "variable_declaration" => self.lexical_declaration(node),
            "object" if self.enhanced_graph => {
                let (seg, loc) =
                    if let Some(claimed) = self.claimed_object_names.get(&node.id()).cloned() {
                        (claimed, None)
                    } else {
                        let enclosing = self.enclosing_object_parent();
                        let r = self.range(node);
                        let seg =
                            next_scope_ordinal(&mut self.scope_ordinals, enclosing.clone(), "obj");
                        self.anon_scope_parents
                            .insert(format!("{enclosing}.{seg}"), enclosing);
                        (seg, Some(format!("{}:{}", r.start.line, r.start.column)))
                    };
                self.object_stack.push((self.scope.len(), seg, loc));
                self.visit_children(node);
                self.object_stack.pop();
            }
            "pair" if self.enhanced_graph => self.pair_property(node),
            "assignment_expression" if self.enhanced_graph => self.assignment_expression(node),
            "arrow_function" | "function_expression" | "function" | "generator_function"
                if self.enhanced_graph =>
            {
                self.visit_js_unclaimed_callable(node);
            }
            "statement_block" | "for_statement" | "for_in_statement" | "catch_clause"
                if self.enhanced_graph && !self.local_binding_scopes.is_empty() =>
            {
                self.visit_js_scoped_block(node);
            }
            "call_expression" => self.call_expression(node),
            "new_expression" => self.new_expression(node),
            "jsx_opening_element" | "jsx_self_closing_element" => self.jsx_element(node),
            _ => self.visit_children(node),
        }
    }

    fn visit_children(&mut self, node: Node<'t>) {
        self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
        let prev_default = std::mem::replace(&mut self.in_default_export, false);
        let mut prev_named: Option<Node<'t>> = None;
        for child in children(node) {
            self.current_prev_named = prev_named;
            self.visit(child);
            if child.is_named() {
                prev_named = Some(child);
            }
        }
        self.current_prev_named = None;
        self.in_default_export = prev_default;
        self.parent_kinds.pop();
    }

    fn visit_js_scoped_block(&mut self, node: Node<'t>) {
        let mut block = HashMap::new();
        let mut entries: Vec<(String, JsLocalKind)> = Vec::new();
        if node.kind() == "catch_clause"
            && let Some(param) = node.child_by_field_name("parameter")
        {
            let mut names = Vec::new();
            self.collect_js_pattern_idents(param, &mut names);
            for nm in names {
                entries.push((nm, JsLocalKind::OpaqueLocal));
            }
        } else if node.kind() == "for_in_statement"
            && let Some(left) = node.child_by_field_name("left")
        {
            let mut names = Vec::new();
            self.collect_js_pattern_idents(left, &mut names);
            for nm in names {
                entries.push((nm, JsLocalKind::OpaqueLocal));
            }
        } else if node.kind() == "for_statement"
            && let Some(init) = node.child_by_field_name("initializer")
            && init.kind() == "lexical_declaration"
        {
            for decl in children(init) {
                if decl.kind() == "variable_declarator" {
                    self.collect_js_declarator_bindings(decl, &mut entries);
                }
            }
        } else if node.kind() == "statement_block" {
            for ch in children(node) {
                match ch.kind() {
                    "lexical_declaration" => {
                        for decl in children(ch) {
                            if decl.kind() == "variable_declarator" {
                                self.collect_js_declarator_bindings(decl, &mut entries);
                            }
                        }
                    }
                    "class_declaration"
                    | "function_declaration"
                    | "generator_function_declaration" => {
                        if let Some(id) = find_child(ch, &["identifier"]) {
                            entries.push((self.text(id).to_owned(), JsLocalKind::CallableOrClass));
                        }
                    }
                    _ => {}
                }
            }
        }
        for (nm, kind) in entries {
            block.insert(nm, kind);
        }
        self.local_binding_scopes.push(block);
        self.visit_children(node);
        self.local_binding_scopes.pop();
    }

    /// `_get_preceding_jsdoc`: a `/**` comment that is the previous named
    /// sibling, else the previous named sibling of an enclosing
    /// `export_statement`.
    fn preceding_jsdoc(&self, _node: Node<'_>) -> Option<&'s str> {
        self.current_prev_named
            .filter(|p| p.kind() == "comment")
            .map(|p| self.text(p))
            .filter(|t| t.starts_with("/**"))
    }

    /// `_emit_jsdoc_references`.
    fn emit_jsdoc_references(&mut self, doc: &JsDoc, source_symbol: &str, range: Range) {
        for name in doc.referenced_types() {
            let mut rel = self.relationship(source_symbol, name, RelationshipType::References);
            rel.source_range = Some(range);
            rel.annotations
                .insert("reference_type".to_owned(), Value::from("jsdoc"));
            self.relationships.push(rel);
        }
    }

    /// `_handle_import_statement`.
    #[allow(clippy::too_many_lines)]
    fn import_statement(&mut self, node: Node<'t>) {
        let mut source_path: Option<String> = None;
        let mut clause = None;
        for child in children(node) {
            match child.kind() {
                "string" => source_path = Some(strip_quotes(self.text(child)).to_owned()),
                "import_clause" => clause = Some(child),
                _ => {}
            }
        }
        let Some(source_path) = source_path.filter(|s| !s.is_empty()) else {
            return;
        };
        let Some(clause) = clause else {
            // A side-effect import: the specifier itself is the target.
            let mut rel = self.relationship(
                self.module.clone(),
                source_path.clone(),
                RelationshipType::Imports,
            );
            if self.enhanced_graph {
                rel.source_range = Some(self.range(node));
                rel.annotations
                    .insert("source_module".to_owned(), Value::from(source_path));
                rel.annotations
                    .insert("import_type".to_owned(), Value::from("side_effect"));
            }
            self.relationships.push(rel);
            return;
        };
        let stmt_range = self.enhanced_graph.then(|| self.range(node));
        for item in children(clause) {
            match item.kind() {
                "identifier" => {
                    let local = self.text(item).to_owned();
                    self.bind(
                        ImportBinding {
                            local,
                            source_path: source_path.clone(),
                            imported: None,
                            is_namespace: false,
                            is_default: true,
                        },
                        stmt_range,
                    );
                }
                "namespace_import" => {
                    if let Some(ident) = find_child(item, &["identifier"]) {
                        let local = self.text(ident).to_owned();
                        self.bind(
                            ImportBinding {
                                local,
                                source_path: source_path.clone(),
                                imported: Some("*".to_owned()),
                                is_namespace: true,
                                is_default: false,
                            },
                            stmt_range,
                        );
                    }
                }
                "named_imports" => {
                    for spec in children(item) {
                        if spec.kind() != "import_specifier" {
                            continue;
                        }
                        // Python quirk: the first identifier is the imported
                        // name and the second the alias, so `"a-b" as c`
                        // (a string name) imports `c` as `c`.
                        let parts: Vec<(String, bool)> = if self.enhanced_graph {
                            children(spec)
                                .into_iter()
                                .filter(|c| matches!(c.kind(), "identifier" | "default" | "string"))
                                .map(|c| {
                                    let text = if c.kind() == "string" {
                                        strip_quotes(self.text(c)).to_owned()
                                    } else {
                                        self.text(c).to_owned()
                                    };
                                    (text, c.kind() == "default")
                                })
                                .collect()
                        } else {
                            children(spec)
                                .into_iter()
                                .filter(|c| c.kind() == "identifier")
                                .map(|c| (self.text(c).to_owned(), false))
                                .collect()
                        };
                        if parts.len() >= 2 {
                            let (orig, is_def_kw) = &parts[0];
                            let local = &parts[1].0;
                            let is_default =
                                self.enhanced_graph && (*is_def_kw || orig == "default");
                            let imported = if is_default {
                                None
                            } else {
                                Some(orig.clone()).filter(|s| !s.is_empty())
                            };
                            let local = if local.is_empty() {
                                imported.clone()
                            } else {
                                Some(local.clone())
                            };
                            if let Some(local) = local {
                                self.bind(
                                    ImportBinding {
                                        local,
                                        source_path: source_path.clone(),
                                        imported,
                                        is_namespace: false,
                                        is_default,
                                    },
                                    stmt_range,
                                );
                            }
                        } else if let Some((first, is_def_kw)) = parts.into_iter().next() {
                            let is_default =
                                self.enhanced_graph && (is_def_kw || first == "default");
                            if !first.is_empty() {
                                self.bind(
                                    ImportBinding {
                                        local: first.clone(),
                                        source_path: source_path.clone(),
                                        imported: (!is_default).then_some(first),
                                        is_namespace: false,
                                        is_default,
                                    },
                                    stmt_range,
                                );
                            }
                        }
                    }
                }
                _ => {}
            }
        }
    }

    /// Record an ES import binding and its `imports` relationship.
    fn bind(&mut self, binding: ImportBinding, stmt_range: Option<Range>) {
        let mut rel = self.relationship(
            self.module.clone(),
            binding.local.clone(),
            RelationshipType::Imports,
        );
        if self.enhanced_graph {
            rel.source_range = stmt_range;
            rel.annotations.insert(
                "source_module".to_owned(),
                Value::from(binding.source_path.clone()),
            );
            let import_type = if binding.is_namespace {
                "namespace"
            } else if binding.is_default {
                "default"
            } else {
                "named"
            };
            rel.annotations
                .insert("import_type".to_owned(), Value::from(import_type));
        }
        self.relationships.push(rel);
        self.imports.insert(binding.local.clone(), binding);
    }

    fn collect_reexports(&mut self, kids: &[Node<'_>]) {
        let Some(source_path) = kids
            .iter()
            .find(|c| c.kind() == "string")
            .map(|s| strip_quotes(self.text(*s)).to_owned())
            .filter(|s| !s.is_empty())
        else {
            return;
        };
        if let Some(ns) = kids.iter().find(|c| c.kind() == "namespace_export") {
            if let Some(alias) = children(*ns)
                .into_iter()
                .find(|c| matches!(c.kind(), "identifier" | "property_identifier" | "string"))
            {
                let exported = strip_quotes(self.text(alias)).to_owned();
                if !exported.is_empty() {
                    self.reexports.push(JsReExport {
                        source_path,
                        kind: JsReExportKind::Namespace { exported },
                    });
                }
            }
        } else if kids.iter().any(|c| c.kind() == "*") {
            self.reexports.push(JsReExport {
                source_path,
                kind: JsReExportKind::Wildcard,
            });
        } else {
            for clause in kids.iter().filter(|c| c.kind() == "export_clause") {
                for spec in children(*clause) {
                    if spec.kind() != "export_specifier" {
                        continue;
                    }
                    let parts: Vec<String> = children(spec)
                        .into_iter()
                        .filter(|c| {
                            matches!(
                                c.kind(),
                                "identifier" | "property_identifier" | "default" | "string"
                            )
                        })
                        .map(|c| strip_quotes(self.text(c)).to_owned())
                        .filter(|s| !s.is_empty())
                        .collect();
                    if let (Some(original), Some(last)) = (parts.first(), parts.last()) {
                        let exported = if parts.len() > 1 {
                            last.clone()
                        } else {
                            original.clone()
                        };
                        self.reexports.push(JsReExport {
                            source_path: source_path.clone(),
                            kind: JsReExportKind::Named {
                                exported,
                                imported: original.clone(),
                            },
                        });
                    }
                }
            }
        }
    }

    fn extract_default_export_ident(&self, expr: Node<'_>, depth: usize) -> Option<String> {
        if depth > 4 {
            return None;
        }
        match expr.kind() {
            "identifier" => {
                let s = self.text(expr);
                (!s.is_empty()).then(|| s.to_owned())
            }
            "function_expression" | "function" | "generator_function" | "class" => {
                find_child(expr, &["identifier"]).and_then(|id| {
                    let s = self.text(id);
                    (!s.is_empty()).then(|| s.to_owned())
                })
            }
            "parenthesized_expression" => children(expr)
                .into_iter()
                .find(Node::is_named)
                .and_then(|inner| self.extract_default_export_ident(inner, depth + 1)),
            "call_expression" => {
                let callee = expr
                    .child_by_field_name("function")
                    .or_else(|| children(expr).into_iter().find(Node::is_named));
                let is_identity_wrapper = callee.is_some_and(|c| match c.kind() {
                    "identifier" => matches!(self.text(c), "memo" | "forwardRef"),
                    "member_expression" => {
                        let obj = c.child_by_field_name("object");
                        let prop = c.child_by_field_name("property");
                        obj.is_some_and(|o| o.kind() == "identifier" && self.text(o) == "React")
                            && prop.is_some_and(|p| {
                                matches!(p.kind(), "property_identifier" | "identifier")
                                    && matches!(self.text(p), "memo" | "forwardRef")
                            })
                    }
                    _ => false,
                });
                if is_identity_wrapper
                    && let Some(args) = find_child(expr, &["arguments"])
                    && let Some(first_arg) = children(args).into_iter().find(Node::is_named)
                {
                    return self.extract_default_export_ident(first_arg, depth + 1);
                }
                None
            }
            _ => None,
        }
    }

    fn collect_js_pattern_idents(&self, node: Node<'_>, out: &mut Vec<String>) {
        match node.kind() {
            "identifier"
            | "shorthand_property_identifier"
            | "shorthand_property_identifier_pattern" => {
                let s = self.text(node);
                if !s.is_empty() {
                    out.push(s.to_owned());
                }
            }
            "pair_pattern" => {
                let kids = children(node);
                let key = kids
                    .iter()
                    .find(|c| {
                        matches!(
                            c.kind(),
                            "property_identifier"
                                | "identifier"
                                | "string"
                                | "computed_property_name"
                        )
                    })
                    .copied();
                if let Some(val) = kids.iter().rfind(|c| Some(**c) != key && c.is_named()) {
                    self.collect_js_pattern_idents(*val, out);
                }
            }
            "assignment_pattern" | "object_assignment_pattern" => {
                if let Some(left) = node
                    .child_by_field_name("left")
                    .or_else(|| children(node).into_iter().next())
                {
                    self.collect_js_pattern_idents(left, out);
                }
            }
            "object_pattern" | "array_pattern" | "rest_pattern" => {
                for ch in children(node) {
                    if ch.is_named() {
                        self.collect_js_pattern_idents(ch, out);
                    }
                }
            }
            _ => {}
        }
    }

    /// `_handle_export_statement`: record what is exported, then visit every
    /// child (the declaration goes to its own handler).
    #[allow(clippy::too_many_lines)]
    fn export_statement(&mut self, node: Node<'t>) {
        let kids = children(node);
        let is_default = kids.iter().any(|c| c.kind() == "default");
        let before_reexports = self.reexports.len();
        let before_exports = self.exports.len();
        if self.enhanced_graph {
            if node.has_error() || kids.iter().any(|c| c.kind() == "ERROR") {
                self.exports_complete = false;
            }
            self.collect_reexports(&kids);
        }
        let declares = |c: &Node<'_>| {
            matches!(c.kind(), "function_declaration" | "class_declaration")
                || (self.enhanced_graph && c.kind() == "generator_function_declaration")
        };
        for child in kids.iter().filter(|c| declares(c)) {
            if let Some(name_node) = find_child(*child, &["identifier"]) {
                let name = self.text(name_node).to_owned();
                self.exports.push(ExportEntry {
                    name: if is_default {
                        DEFAULT_EXPORT.to_owned()
                    } else {
                        name.clone()
                    },
                    internal_symbol: name,
                    is_default,
                });
            }
        }
        for clause in kids.iter().filter(|c| c.kind() == "export_clause") {
            for spec in children(*clause) {
                if spec.kind() != "export_specifier" {
                    continue;
                }
                let names: Vec<String> = if self.enhanced_graph {
                    children(spec)
                        .into_iter()
                        .filter(|c| matches!(c.kind(), "identifier" | "default" | "string"))
                        .map(|c| {
                            if c.kind() == "string" {
                                strip_quotes(self.text(c)).to_owned()
                            } else {
                                self.text(c).to_owned()
                            }
                        })
                        .filter(|s| !s.is_empty())
                        .collect()
                } else {
                    children(spec)
                        .into_iter()
                        .filter(|c| c.kind() == "identifier")
                        .map(|c| self.text(c).to_owned())
                        .collect()
                };
                if let (Some(original), Some(last)) = (names.first(), names.last()) {
                    let original = original.clone();
                    let exported = if names.len() > 1 {
                        last.clone()
                    } else {
                        original.clone()
                    };
                    let entry_default = self.enhanced_graph && exported == "default";
                    self.exports.push(ExportEntry {
                        name: if entry_default {
                            DEFAULT_EXPORT.to_owned()
                        } else {
                            exported
                        },
                        internal_symbol: original,
                        is_default: entry_default,
                    });
                }
            }
        }
        if is_default
            && !kids.iter().any(declares)
            && let Some(ident) = kids.iter().find(|c| c.kind() == "identifier")
        {
            self.exports.push(ExportEntry {
                name: DEFAULT_EXPORT.to_owned(),
                internal_symbol: self.text(*ident).to_owned(),
                is_default: true,
            });
        } else if self.enhanced_graph
            && is_default
            && !kids.iter().any(declares)
            && !kids.iter().any(|c| c.kind() == "export_clause")
            && !kids.iter().any(|c| c.kind() == "namespace_export")
        {
            let val_node = kids
                .iter()
                .find(|c| c.is_named() && c.kind() != "comment")
                .copied();
            let ident_name = val_node
                .and_then(|expr| self.extract_default_export_ident(expr, 0))
                .unwrap_or_default();
            if ident_name.is_empty()
                && let Some(val) = val_node
                && let Some(fn_node) = self.unwrap_js_callable(val)
            {
                self.emit_js_default_callable(val, fn_node);
            } else if ident_name.is_empty()
                && let Some(val) = val_node
                && matches!(val.kind(), "class" | "class_declaration")
            {
                self.exports.push(ExportEntry {
                    name: DEFAULT_EXPORT.to_owned(),
                    internal_symbol: "default".to_owned(),
                    is_default: true,
                });
            } else {
                if ident_name.is_empty()
                    && let Some(val) = val_node
                    && let Some(obj_node) = Self::unwrap_object_expr(val)
                {
                    self.claimed_object_names
                        .insert(obj_node.id(), "default".to_owned());
                }
                self.exports.push(ExportEntry {
                    name: DEFAULT_EXPORT.to_owned(),
                    internal_symbol: ident_name,
                    is_default: true,
                });
            }
        } else if self.enhanced_graph
            && is_default
            && let Some(val) = kids
                .iter()
                .find(|c| declares(c) && find_child(**c, &["identifier"]).is_none())
                .copied()
        {
            if val.kind() == "class_declaration" {
                self.exports.push(ExportEntry {
                    name: DEFAULT_EXPORT.to_owned(),
                    internal_symbol: "default".to_owned(),
                    is_default: true,
                });
            } else {
                self.emit_js_default_callable(val, val);
            }
        }
        let has_var_export = kids
            .iter()
            .any(|c| matches!(c.kind(), "lexical_declaration" | "variable_declaration"));
        self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
        let prev_default = std::mem::replace(&mut self.in_default_export, is_default);
        let mut prev_named = self.current_prev_named.take();
        for child in kids {
            self.current_prev_named = prev_named;
            self.visit(child);
            if child.is_named() {
                prev_named = Some(child);
            }
        }
        self.current_prev_named = None;
        self.in_default_export = prev_default;
        self.parent_kinds.pop();
        if self.enhanced_graph
            && !is_default
            && !has_var_export
            && self.reexports.len() == before_reexports
            && self.exports.len() == before_exports
        {
            self.exports_complete = false;
        }
    }

    fn emit_js_default_callable(&mut self, span_node: Node<'t>, fn_node: Node<'t>) {
        let full_name = self.qualify("default");
        let doc = self.preceding_jsdoc(span_node).map(JsDoc::parse);
        let mut symbol = Symbol::new(
            "default".to_owned(),
            SymbolType::Function,
            Scope::Function,
            self.range(span_node),
            self.file_path,
        );
        symbol.parent_symbol = Some(self.scope_or_module());
        symbol.full_name = Some(full_name.clone());
        symbol.source_text = limits::kept_str(self.text(span_node));
        if let Some(doc) = &doc {
            symbol.metadata = doc.callable_metadata();
        }
        symbol
            .metadata
            .insert("is_exported".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("synthetic".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("is_default_export".to_owned(), Value::Bool(true));
        let range = symbol.range;
        self.declared_containers.insert(full_name.clone(), true);
        self.symbols.push(symbol);
        if let Some(doc) = &doc {
            self.emit_jsdoc_references(doc, &full_name, range);
        }
        self.exports.push(ExportEntry {
            name: DEFAULT_EXPORT.to_owned(),
            internal_symbol: "default".to_owned(),
            is_default: true,
        });
        self.bodies.push((full_name, fn_node));
        self.claimed_callables.insert(fn_node.id(), true);
        self.walk_js_callable_with_scope(fn_node, Some("default"));
    }

    fn walk_js_callable_with_scope(&mut self, fn_node: Node<'t>, push_name: Option<&str>) {
        self.local_binding_scopes.push(HashMap::new());
        self.seed_js_fn_params(fn_node);
        self.seed_js_hoisted_fn_locals(fn_node);
        if let Some(n) = push_name {
            self.scope.push(n.to_owned());
        }
        self.fn_depth += 1;
        self.visit_children(fn_node);
        self.fn_depth -= 1;
        if push_name.is_some() {
            self.scope.pop();
        }
        self.local_binding_scopes.pop();
    }

    fn visit_js_unclaimed_callable(&mut self, node: Node<'t>) {
        if matches!(
            node.kind(),
            "function_expression" | "function" | "generator_function"
        ) && let Some(id) = find_child(node, &["identifier"])
        {
            let name = self.text(id).to_owned();
            let doc = self.preceding_jsdoc(node).map(JsDoc::parse);
            let mut symbol = Symbol::new(
                name.clone(),
                SymbolType::Function,
                Scope::Function,
                self.range(node),
                self.file_path,
            );
            symbol.parent_symbol = Some(self.scope_or_module());
            let full_name = self.qualify(&name);
            symbol.full_name = Some(full_name.clone());
            symbol.source_text = limits::kept_str(self.text(node));
            if let Some(doc) = &doc {
                symbol.metadata = doc.callable_metadata();
            }
            let range = symbol.range;
            self.declared_containers.insert(full_name.clone(), true);
            self.symbols.push(symbol);
            if let Some(doc) = &doc {
                self.emit_jsdoc_references(doc, &full_name, range);
            }
            self.bodies.push((full_name, node));
            if self.scope.len() > 1
                && let Some(outer_scope) = self.local_binding_scopes.last_mut()
            {
                outer_scope.insert(name.clone(), JsLocalKind::CallableOrClass);
            }
            self.walk_js_callable_with_scope(node, Some(&name));
        } else if self.anon_cbs_with_decls.contains_key(&node.id()) {
            let r = self.range(node);
            let seg = self.anon_callback_segment_name(node);
            let full_name = self.qualify(&seg);
            let mut symbol = Symbol::new(
                seg.clone(),
                SymbolType::Function,
                Scope::Function,
                r,
                self.file_path,
            );
            symbol.parent_symbol = Some(self.scope_or_module());
            symbol.full_name = Some(full_name.clone());
            symbol
                .metadata
                .insert("synthetic".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("anonymous_callback".to_owned(), Value::Bool(true));
            symbol.metadata.insert(
                "source_location".to_owned(),
                Value::String(format!("{}:{}", r.start.line, r.start.column)),
            );
            self.symbols.push(symbol);
            self.bodies.push((full_name, node));
            self.walk_js_callable_with_scope(node, Some(&seg));
        } else {
            self.walk_js_callable_with_scope(node, None);
        }
    }

    /// `_handle_function_declaration`. Python quirk: only
    /// `function_declaration` — a generator declaration (`function*`), a
    /// function expression or an arrow function is no symbol; its body is
    /// visited in the enclosing scope.
    fn function_declaration(&mut self, node: Node<'t>) {
        let Some(name_node) = find_child(node, &["identifier"]) else {
            return;
        };
        let name = self.text(name_node).to_owned();
        let doc = self.preceding_jsdoc(node).map(JsDoc::parse);
        let mut symbol = Symbol::new(
            name.clone(),
            SymbolType::Function,
            Scope::Function,
            self.range(node),
            self.file_path,
        );
        symbol.parent_symbol = Some(self.scope_or_module());
        let full_name = self.qualify(&name);
        symbol.full_name = Some(full_name.clone());
        symbol.source_text = limits::kept_str(self.text(node));
        if let Some(doc) = &doc {
            symbol.metadata = doc.callable_metadata();
        }
        let range = symbol.range;
        if self.enhanced_graph {
            self.declared_containers.insert(full_name.clone(), true);
        }
        self.symbols.push(symbol);
        if let Some(doc) = &doc {
            self.emit_jsdoc_references(doc, &full_name, range);
        }
        self.bodies.push((full_name, node));
        if self.enhanced_graph
            && self.scope.len() > 1
            && let Some(outer_scope) = self.local_binding_scopes.last_mut()
        {
            outer_scope.insert(name.clone(), JsLocalKind::CallableOrClass);
        }
        if self.enhanced_graph {
            self.local_binding_scopes.push(HashMap::new());
            self.seed_js_fn_params(node);
            self.seed_js_hoisted_fn_locals(node);
            self.fn_depth += 1;
        }
        self.scope.push(name);
        self.visit_children(node);
        self.scope.pop();
        if self.enhanced_graph {
            self.fn_depth -= 1;
            self.local_binding_scopes.pop();
        }
    }

    /// `_handle_class_declaration`. Python quirk: only a bare identifier
    /// after `extends` is an `inheritance` (`extends React.Component` and
    /// `extends mixin(A)` are not), and its source is the BARE class name.
    fn class_declaration(&mut self, node: Node<'t>) {
        let name_node = find_child(node, &["identifier"]);
        let is_anon_default = self.enhanced_graph
            && name_node.is_none()
            && self.parent_kinds.last().copied() == Some(JsParentKind::ExportStatement)
            && self.in_default_export;
        let name = if let Some(n) = name_node {
            self.text(n).to_owned()
        } else if is_anon_default {
            "default".to_owned()
        } else {
            if self.enhanced_graph && node.kind() == "class" {
                self.visit_children(node);
            }
            return;
        };
        let mut symbol = Symbol::new(
            name.clone(),
            SymbolType::Class,
            Scope::Class,
            self.range(node),
            self.file_path,
        );
        symbol.parent_symbol = Some(self.scope_or_module());
        let full_name = self.qualify(&name);
        symbol.full_name = Some(full_name.clone());
        symbol.source_text = limits::kept_str(self.text(node));
        if is_anon_default {
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("synthetic".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("is_default_export".to_owned(), Value::Bool(true));
        }
        if self.enhanced_graph {
            if self.scope.len() > 1
                && let Some(outer_scope) = self.local_binding_scopes.last_mut()
            {
                outer_scope.insert(name.clone(), JsLocalKind::CallableOrClass);
            }
            self.declared_containers.insert(full_name, true);
        }
        self.symbols.push(symbol);
        let kids = children(node);
        let base = if let Some(heritage) = find_child(node, &["class_heritage"]) {
            find_child(heritage, &["identifier"])
        } else {
            // Python's textual fallback for a tree without `class_heritage`.
            kids.iter()
                .position(|c| self.text(*c) == "extends")
                .and_then(|i| kids.get(i + 1))
                .filter(|n| n.kind() == "identifier")
                .copied()
        };
        if let Some(base) = base {
            let rel = self.relationship(
                name.clone(),
                self.text(base).to_owned(),
                RelationshipType::Inheritance,
            );
            self.relationships.push(rel);
        }
        self.scope.push(name.clone());
        self.class_scope.push(name);
        self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
        let prev_default = std::mem::replace(&mut self.in_default_export, false);
        for child in kids {
            self.current_prev_named = None;
            self.visit(child);
        }
        self.in_default_export = prev_default;
        self.parent_kinds.pop();
        self.class_scope.pop();
        self.scope.pop();
    }

    /// `_handle_method_definition`, for class AND object-literal methods.
    /// Python quirk: a `#private`, computed or string-named method has no
    /// `property_identifier` name, so it is skipped with its whole body.
    #[allow(clippy::too_many_lines)]
    fn method_definition(&mut self, node: Node<'t>) {
        let is_obj_method =
            self.enhanced_graph && self.parent_kinds.last().copied() == Some(JsParentKind::Object);
        let saved_prev_named = self.current_prev_named.take();
        if self.enhanced_graph {
            self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
            let prev_default = std::mem::replace(&mut self.in_default_export, false);
            for child in children(node) {
                if matches!(child.kind(), "decorator" | "computed_property_name") {
                    self.current_prev_named = None;
                    self.visit(child);
                }
            }
            self.in_default_export = prev_default;
            self.parent_kinds.pop();
        }
        let Some(name_node) = find_child(node, &["property_identifier", "identifier"]) else {
            if self.enhanced_graph {
                self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
                let prev_default = std::mem::replace(&mut self.in_default_export, false);
                self.local_binding_scopes.push(HashMap::new());
                self.seed_js_fn_params(node);
                self.seed_js_hoisted_fn_locals(node);
                self.fn_depth += 1;
                for child in children(node) {
                    if !matches!(child.kind(), "decorator" | "computed_property_name") {
                        self.current_prev_named = None;
                        self.visit(child);
                    }
                }
                self.fn_depth -= 1;
                self.local_binding_scopes.pop();
                self.in_default_export = prev_default;
                self.parent_kinds.pop();
            }
            return;
        };
        let name = self.text(name_node).to_owned();
        let parent_symbol = if is_obj_method {
            self.enclosing_object_parent()
        } else {
            self.scope_or_module()
        };
        let full_name = if is_obj_method {
            format!("{parent_symbol}.{name}")
        } else {
            self.qualify(&name)
        };
        self.current_prev_named = saved_prev_named;
        let doc = self.preceding_jsdoc(node).map(JsDoc::parse);
        self.current_prev_named = None;
        let obj_loc = is_obj_method
            .then(|| self.active_anon_object_location())
            .flatten();
        let symbol_type = if name == "constructor" && !is_obj_method {
            SymbolType::Constructor
        } else {
            SymbolType::Method
        };
        let mut symbol = Symbol::new(
            name.clone(),
            symbol_type,
            Scope::Function,
            self.range(node),
            self.file_path,
        );
        symbol.parent_symbol = Some(parent_symbol);
        symbol.full_name = Some(full_name.clone());
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.is_static = has_child(node, "static");
        if let Some(doc) = &doc {
            symbol.metadata = doc.callable_metadata();
        }
        if let Some(loc) = obj_loc {
            symbol
                .metadata
                .insert("source_location".to_owned(), Value::String(loc));
        }
        let range = symbol.range;
        self.symbols.push(symbol);
        if let Some(doc) = &doc {
            self.emit_jsdoc_references(doc, &full_name, range);
        }
        self.bodies.push((full_name, node));
        if self.enhanced_graph {
            self.local_binding_scopes.push(HashMap::new());
            self.seed_js_fn_params(node);
            self.seed_js_hoisted_fn_locals(node);
            self.fn_depth += 1;
        }
        let saved_scope_len = self.scope.len();
        if is_obj_method {
            self.push_active_object_segments();
        }
        self.scope.push(name);
        self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
        let prev_default = std::mem::replace(&mut self.in_default_export, false);
        for child in children(node) {
            if !self.enhanced_graph
                || !matches!(child.kind(), "decorator" | "computed_property_name")
            {
                self.current_prev_named = None;
                self.visit(child);
            }
        }
        self.in_default_export = prev_default;
        self.parent_kinds.pop();
        self.scope.truncate(saved_scope_len);
        if self.enhanced_graph {
            self.fn_depth -= 1;
            self.local_binding_scopes.pop();
        }
    }

    /// `_handle_field_definition`: a class field (`x = 1`, `static y`,
    /// `#secret`). A computed field name is skipped with its initializer.
    fn field_definition(&mut self, node: Node<'t>) {
        let is_static = has_child(node, "static");
        let val_id = node.child_by_field_name("value").map(|v| v.id());
        let Some(name_node) = find_child(
            node,
            &["property_identifier", "private_property_identifier"],
        ) else {
            if self.enhanced_graph {
                for child in children(node) {
                    if !matches!(child.kind(), "static" | "=" | ";") {
                        if !is_static && Some(child.id()) == val_id {
                            self.fn_depth += 1;
                            self.visit(child);
                            self.fn_depth -= 1;
                        } else {
                            self.visit(child);
                        }
                    }
                }
            }
            return;
        };
        let name = self.text(name_node).to_owned();
        let is_private = name_node.kind() == "private_property_identifier";
        let full_name = self.qualify(&name);
        let doc = self.preceding_jsdoc(node).map(JsDoc::parse);
        let mut metadata = Map::new();
        metadata.insert("is_private".to_owned(), Value::Bool(is_private));
        metadata.insert(
            "has_initializer".to_owned(),
            Value::Bool(has_child(node, "=")),
        );
        if let Some(ty) = doc
            .as_ref()
            .and_then(|d| d.type_.as_ref())
            .filter(|t| !t.is_empty())
        {
            metadata.insert("jsdoc_type".to_owned(), Value::String(ty.clone()));
        }
        let mut symbol = Symbol::new(
            name,
            SymbolType::Field,
            Scope::Class,
            self.range(node),
            self.file_path,
        );
        // Python: the scope path itself, no module fallback here.
        symbol.parent_symbol = Some(self.scope_path());
        symbol.full_name = Some(full_name.clone());
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.is_static = is_static;
        symbol.visibility = Some(if is_private { "private" } else { "public" }.to_owned());
        symbol.metadata = metadata;
        let range = symbol.range;
        self.symbols.push(symbol);
        if let Some(doc) = &doc {
            self.emit_jsdoc_references(doc, &full_name, range);
        }
        for child in children(node) {
            if !matches!(
                child.kind(),
                "property_identifier" | "private_property_identifier" | "static" | "=" | ";"
            ) {
                if self.enhanced_graph && !is_static && Some(child.id()) == val_id {
                    self.fn_depth += 1;
                    self.visit(child);
                    self.fn_depth -= 1;
                } else {
                    self.visit(child);
                }
            }
        }
    }

    /// `_handle_lexical_declaration` (and `var`): one `constant` per
    /// declarator, whatever the keyword and however deep the scope.
    ///
    /// Python quirks: the name is the declarator's FIRST `identifier`
    /// child, so `const {a} = obj` declares a constant `obj` (the value),
    /// and `const {a} = f()` none; the parent is always the module while
    /// the full name follows the scope (`mod.fn.x`).
    fn unwrap_js_callable<'n>(&self, mut init: Node<'n>) -> Option<Node<'n>> {
        if self.enhanced_graph {
            let mut steps = 0usize;
            while steps < 8 && init.kind() == "parenthesized_expression" {
                let mut next = None;
                for c in children(init) {
                    if c.is_named() {
                        next = Some(c);
                        break;
                    }
                }
                let Some(n) = next else { break };
                init = n;
                steps += 1;
            }
        }
        if matches!(
            init.kind(),
            "arrow_function" | "function_expression" | "function" | "generator_function"
        ) {
            return Some(init);
        }
        if !self.enhanced_graph || init.kind() != "call_expression" {
            return None;
        }
        let callee = children(init).into_iter().next()?;
        let callee_txt = self.text(callee);
        let base = callee_txt.rsplit('.').next().unwrap_or(callee_txt);
        if !matches!(base, "memo" | "forwardRef" | "useCallback") {
            return None;
        }
        let args = find_child(init, &["arguments"])?;
        for c in children(args) {
            if matches!(
                c.kind(),
                "arrow_function" | "function_expression" | "function" | "generator_function"
            ) {
                return Some(c);
            }
        }
        None
    }

    #[allow(clippy::too_many_lines)]
    fn lexical_declaration(&mut self, node: Node<'t>) {
        let is_export = self.parent_kinds.last().copied() == Some(JsParentKind::ExportStatement);
        let in_call_cb = self.call_expr_depth > 0;
        let is_module_top = self.scope.len() <= 1 && !in_call_cb;
        let kids = children(node);
        let mut arrow_scopes: Vec<(Node<'t>, Node<'t>, Node<'t>, String)> = Vec::new();
        for child in kids.iter().filter(|c| c.kind() == "variable_declarator") {
            if self.enhanced_graph {
                let Some(lhs) = child.child_by_field_name("name") else {
                    continue;
                };
                if lhs.kind() == "identifier" {
                    let name = self.text(lhs).to_owned();
                    let val_node = child.child_by_field_name("value");
                    let callable_node = val_node.and_then(|v| self.unwrap_js_callable(v));
                    let is_callable = callable_node.is_some();
                    if !is_module_top && let Some(scope) = self.local_binding_scopes.last_mut() {
                        let local_kind = if is_callable {
                            JsLocalKind::CallableOrClass
                        } else if val_node.and_then(Self::unwrap_object_expr).is_some() {
                            JsLocalKind::ObjectLiteral
                        } else {
                            JsLocalKind::OpaqueLocal
                        };
                        scope.insert(name.clone(), local_kind);
                    }
                    let (sym_type, sym_scope, parent) = if is_callable {
                        (
                            SymbolType::Function,
                            Scope::Function,
                            Some(self.scope_or_module()),
                        )
                    } else if !is_module_top {
                        (
                            SymbolType::Variable,
                            Scope::Function,
                            Some(self.scope_or_module()),
                        )
                    } else {
                        (
                            SymbolType::Constant,
                            Scope::Global,
                            Some(self.module.clone()),
                        )
                    };
                    let full_name = self.qualify(&name);
                    let mut symbol = Symbol::new(
                        name.clone(),
                        sym_type,
                        sym_scope,
                        self.range(*child),
                        self.file_path,
                    );
                    symbol.parent_symbol = parent;
                    symbol.full_name = Some(full_name.clone());
                    symbol.source_text = limits::kept_str(self.text(*child));
                    if is_callable {
                        self.declared_containers.insert(full_name.clone(), true);
                    }
                    self.symbols.push(symbol);
                    if let (Some(val), Some(fn_node)) = (val_node, callable_node) {
                        self.bodies.push((full_name, fn_node));
                        self.claimed_callables.insert(fn_node.id(), true);
                        arrow_scopes.push((*child, val, fn_node, name.clone()));
                    } else if let Some(val) = val_node
                        && let Some(obj_node) = Self::unwrap_object_expr(val)
                        && !name.is_empty()
                    {
                        self.claimed_object_names
                            .insert(obj_node.id(), name.clone());
                    }
                    if is_export {
                        self.exports.push(ExportEntry {
                            name: name.clone(),
                            internal_symbol: name,
                            is_default: false,
                        });
                    }
                } else {
                    self.register_require_bindings(*child);
                    let is_require = find_child(*child, &["object_pattern"]).is_some()
                        && find_child(*child, &["call_expression"])
                            .and_then(|c| find_child(c, &["identifier"]))
                            .is_some_and(|id| self.text(id) == "require");
                    let mut names = Vec::new();
                    self.collect_js_pattern_idents(lhs, &mut names);
                    for name in names {
                        if !is_require {
                            if let Some(scope) = self.local_binding_scopes.last_mut() {
                                scope.insert(name.clone(), JsLocalKind::OpaqueLocal);
                            }
                            let (sym_type, sym_scope, parent) = if is_module_top {
                                (
                                    SymbolType::Constant,
                                    Scope::Global,
                                    Some(self.module.clone()),
                                )
                            } else {
                                (
                                    SymbolType::Variable,
                                    Scope::Function,
                                    Some(self.scope_or_module()),
                                )
                            };
                            let full_name = self.qualify(&name);
                            let mut symbol = Symbol::new(
                                name.clone(),
                                sym_type,
                                sym_scope,
                                self.range(*child),
                                self.file_path,
                            );
                            symbol.parent_symbol = parent;
                            symbol.full_name = Some(full_name);
                            symbol.source_text = limits::kept_str(self.text(*child));
                            self.symbols.push(symbol);
                        }
                        if is_export {
                            self.exports.push(ExportEntry {
                                name: name.clone(),
                                internal_symbol: name,
                                is_default: false,
                            });
                        }
                    }
                }
            } else if let Some(ident) = find_child(*child, &["identifier"]) {
                let name = self.text(ident).to_owned();
                let full_name = self.qualify(&name);
                let mut symbol = Symbol::new(
                    name.clone(),
                    SymbolType::Constant,
                    Scope::Global,
                    self.range(*child),
                    self.file_path,
                );
                symbol.parent_symbol = Some(self.module.clone());
                symbol.full_name = Some(full_name);
                symbol.source_text = limits::kept_str(self.text(*child));
                self.symbols.push(symbol);
                if is_export {
                    self.exports.push(ExportEntry {
                        name: name.clone(),
                        internal_symbol: name,
                        is_default: false,
                    });
                }
            } else {
                self.register_require_bindings(*child);
            }
        }
        self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
        let prev_default = std::mem::replace(&mut self.in_default_export, false);
        for child in kids {
            let mut matched = None;
            for entry in &arrow_scopes {
                if entry.0 == child {
                    matched = Some((entry.1, entry.2, entry.3.clone()));
                    break;
                }
            }
            if let Some((val, fn_node, fn_name)) = matched {
                self.walk_js_callable_with_scope(fn_node, Some(&fn_name));
                if val.id() != fn_node.id() {
                    self.current_prev_named = None;
                    self.visit(val);
                }
            } else {
                self.current_prev_named = None;
                self.visit(child);
            }
        }
        self.in_default_export = prev_default;
        self.parent_kinds.pop();
    }

    /// `_try_register_require_bindings`: `const { X, Y: Z } = require("./m")`
    /// binds `X` and `Z` as named imports — without an `imports`
    /// relationship. A plain `const m = require(…)` binds nothing.
    fn register_require_bindings(&mut self, declarator: Node<'_>) {
        let (Some(pattern), Some(call)) = (
            find_child(declarator, &["object_pattern"]),
            find_child(declarator, &["call_expression"]),
        ) else {
            return;
        };
        let Some(callee) = find_child(call, &["identifier"]) else {
            return;
        };
        if self.text(callee) != "require" {
            return;
        }
        let Some(string) =
            find_child(call, &["arguments"]).and_then(|a| find_child(a, &["string"]))
        else {
            return;
        };
        let source_path = strip_quotes(self.text(string)).to_owned();
        for part in children(pattern) {
            match part.kind() {
                "shorthand_property_identifier" | "shorthand_property_identifier_pattern" => {
                    let local = self.text(part).to_owned();
                    self.imports.insert(
                        local.clone(),
                        ImportBinding {
                            imported: Some(local.clone()),
                            local,
                            source_path: source_path.clone(),
                            is_namespace: false,
                            is_default: false,
                        },
                    );
                }
                "pair_pattern" => {
                    let pair = children(part);
                    let key = pair
                        .iter()
                        .find(|c| matches!(c.kind(), "property_identifier" | "identifier"))
                        .copied();
                    let value = pair
                        .iter()
                        .find(|c| {
                            c.kind() == "shorthand_property_identifier_pattern"
                                || (c.kind() == "identifier" && Some(**c) != key)
                        })
                        .copied();
                    if let (Some(key), Some(value)) = (key, value) {
                        let local = self.text(value).to_owned();
                        self.imports.insert(
                            local.clone(),
                            ImportBinding {
                                local,
                                source_path: source_path.clone(),
                                imported: Some(self.text(key).to_owned()),
                                is_namespace: false,
                                is_default: false,
                            },
                        );
                    }
                }
                _ => {}
            }
        }
    }

    fn is_cjs_exports_target(&self, mut node: Node<'_>) -> bool {
        loop {
            match node.kind() {
                "identifier" => return self.text(node) == "exports",
                "member_expression" => {
                    let obj = node.child_by_field_name("object");
                    let prop = node.child_by_field_name("property");
                    if obj.is_some_and(|o| o.kind() == "identifier" && self.text(o) == "module")
                        && prop.is_some_and(|p| {
                            matches!(p.kind(), "property_identifier" | "identifier")
                                && self.text(p) == "exports"
                        })
                    {
                        return true;
                    }
                    let Some(obj) = obj else {
                        return false;
                    };
                    node = obj;
                }
                "subscript_expression" => {
                    let Some(obj) = node
                        .child_by_field_name("object")
                        .or_else(|| children(node).into_iter().next())
                    else {
                        return false;
                    };
                    node = obj;
                }
                _ => return false,
            }
        }
    }

    fn is_js_cjs_root(&self, node: Node<'_>) -> bool {
        match node.kind() {
            "identifier" => self.text(node) == "exports",
            "member_expression" => {
                let obj = node.child_by_field_name("object");
                let prop = node.child_by_field_name("property");
                obj.is_some_and(|o| o.kind() == "identifier" && self.text(o) == "module")
                    && prop.is_some_and(|p| {
                        matches!(p.kind(), "property_identifier" | "identifier")
                            && self.text(p) == "exports"
                    })
            }
            _ => false,
        }
    }

    fn js_pair_key_name(&self, key: Node<'_>) -> Option<String> {
        match key.kind() {
            "property_identifier" | "identifier" | "number" => {
                let s = self.text(key);
                is_clean_member_key(s).then(|| s.to_owned())
            }
            "string" => single_unquoted_string_fragment(key).and_then(|frag| {
                let s = self.text(frag);
                is_clean_member_key(s).then(|| s.to_owned())
            }),
            _ => None,
        }
    }

    fn pair_property(&mut self, node: Node<'t>) {
        if self.parent_kinds.last().copied() == Some(JsParentKind::Object)
            && let (Some(key), Some(val)) = (
                node.child_by_field_name("key"),
                node.child_by_field_name("value"),
            )
        {
            let doc = self.preceding_jsdoc(node).map(JsDoc::parse);
            self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
            let prev_default = std::mem::replace(&mut self.in_default_export, false);
            if key.kind() == "computed_property_name" {
                self.current_prev_named = None;
                self.visit(key);
            }
            if let Some(name) = self.js_pair_key_name(key) {
                if let Some(fn_node) = self.unwrap_js_callable(val) {
                    let parent_sym = self.enclosing_object_parent();
                    let obj_loc = self.active_anon_object_location();
                    let full_name = format!("{parent_sym}.{name}");
                    let mut symbol = Symbol::new(
                        name.clone(),
                        SymbolType::Method,
                        Scope::Function,
                        self.range(node),
                        self.file_path,
                    );
                    symbol.parent_symbol = Some(parent_sym);
                    symbol.full_name = Some(full_name.clone());
                    symbol.source_text = limits::kept_str(self.text(node));
                    if let Some(doc) = &doc {
                        symbol.metadata = doc.callable_metadata();
                    }
                    if let Some(loc) = obj_loc {
                        symbol
                            .metadata
                            .insert("source_location".to_owned(), Value::String(loc));
                    }
                    let range = symbol.range;
                    self.symbols.push(symbol);
                    if let Some(doc) = &doc {
                        self.emit_jsdoc_references(doc, &full_name, range);
                    }
                    self.bodies.push((full_name, fn_node));
                    self.claimed_callables.insert(fn_node.id(), true);
                    let saved_scope_len = self.scope.len();
                    self.push_active_object_segments();
                    self.walk_js_callable_with_scope(fn_node, Some(&name));
                    self.scope.truncate(saved_scope_len);
                    if val.id() != fn_node.id() {
                        self.current_prev_named = None;
                        self.visit(val);
                    }
                    self.in_default_export = prev_default;
                    self.parent_kinds.pop();
                    return;
                }
                if let Some(obj_node) = Self::unwrap_object_expr(val) {
                    self.claimed_object_names.insert(obj_node.id(), name);
                }
            }
            self.current_prev_named = None;
            self.visit(val);
            self.in_default_export = prev_default;
            self.parent_kinds.pop();
            return;
        }
        self.visit_children(node);
    }

    fn resolve_js_assignment_callable_target(
        &self,
        lhs: Node<'_>,
        fn_node: Node<'_>,
    ) -> Option<JsRawAssignTarget> {
        let member_result =
            |name: String, recv_opt: Option<String>, fallback_node: Node<'_>| match recv_opt {
                Some(recv) => JsRawAssignTarget::method(name, Some(self.qualify(&recv)), None),
                None => JsRawAssignTarget::method(name, None, Some(self.range(fallback_node))),
            };
        if self.is_js_cjs_root(lhs) {
            if let Some(id) = find_child(fn_node, &["identifier"]) {
                let s = self.text(id);
                if !s.is_empty() {
                    return Some(JsRawAssignTarget::func(s.to_owned(), false));
                }
            }
            return Some(JsRawAssignTarget::func("default".to_owned(), true));
        }
        if lhs.kind() == "member_expression" {
            let (o, p) = (
                lhs.child_by_field_name("object")?,
                lhs.child_by_field_name("property")?,
            );
            if !matches!(p.kind(), "property_identifier" | "identifier") {
                return None;
            }
            let prop_name = self.text(p);
            if prop_name.is_empty() {
                return None;
            }
            if o.kind() == "this" {
                let custom_parent = (self.scope.len() <= 1).then(|| self.qualify("this"));
                return Some(JsRawAssignTarget::method(
                    prop_name.to_owned(),
                    custom_parent,
                    None,
                ));
            }
            if o.kind() == "member_expression"
                && let (Some(inner_obj), Some(inner_prop)) = (
                    o.child_by_field_name("object"),
                    o.child_by_field_name("property"),
                )
                && matches!(inner_prop.kind(), "property_identifier" | "identifier")
                && self.text(inner_prop) == "prototype"
            {
                return Some(member_result(
                    prop_name.to_owned(),
                    self.js_receiver_chain(inner_obj),
                    inner_obj,
                ));
            }
            let recv_opt = if self.is_js_cjs_root(o) {
                Some("exports".to_owned())
            } else {
                self.js_receiver_chain(o)
            };
            return Some(member_result(prop_name.to_owned(), recv_opt, o));
        }
        if lhs.kind() == "subscript_expression"
            && let Some(idx) = lhs.child_by_field_name("index")
            && idx.kind() == "string"
            && let Some(frag) = single_unquoted_string_fragment(idx)
        {
            let s = self.text(frag);
            if !is_clean_member_key(s) {
                return None;
            }
            let obj_node = lhs.child_by_field_name("object");
            let recv_opt = match obj_node {
                None => Some("exports".to_owned()),
                Some(o) if self.is_js_cjs_root(o) => Some("exports".to_owned()),
                Some(o) => self.js_receiver_chain(o),
            };
            return Some(member_result(
                s.to_owned(),
                recv_opt,
                obj_node.unwrap_or(lhs),
            ));
        }
        if lhs.kind() == "identifier" {
            let s = self.text(lhs);
            return (!s.is_empty()).then(|| JsRawAssignTarget::func(s.to_owned(), false));
        }
        None
    }

    fn has_js_assignment_callable_target(&self, lhs: Node<'_>, fn_node: Node<'_>) -> bool {
        self.resolve_js_assignment_callable_target(lhs, fn_node)
            .is_some()
    }

    fn js_assignment_callable_target(
        &mut self,
        lhs: Node<'_>,
        fn_node: Node<'_>,
    ) -> Option<JsAssignTarget> {
        let raw = self.resolve_js_assignment_callable_target(lhs, fn_node)?;
        let (parent, recv_loc) = if let Some(r) = raw.recv_range {
            let enclosing = self.scope_or_module();
            let recv = next_scope_ordinal(&mut self.scope_ordinals, enclosing.clone(), "recv");
            let qual = self.qualify(&recv);
            self.anon_scope_parents.insert(qual.clone(), enclosing);
            (
                Some(qual),
                Some(format!("{}:{}", r.start.line, r.start.column)),
            )
        } else {
            (raw.parent, None)
        };
        Some(JsAssignTarget {
            name: raw.name,
            parent,
            sym_type: raw.sym_type,
            is_syn: raw.is_syn,
            recv_loc,
        })
    }

    fn record_assigned_rhs_state(&mut self, l: Node<'t>, rhs: Node<'t>) {
        if let Some(obj_node) = Self::unwrap_object_expr(rhs) {
            let obj_name = if self.is_js_cjs_root(l) {
                Some("exports".to_owned())
            } else {
                self.js_receiver_chain(l)
            };
            if let Some(oname) = obj_name {
                self.claimed_object_names.insert(obj_node.id(), oname);
            }
        }
        if self.enhanced_graph && l.kind() == "identifier" {
            let lhs_name = self.text(l);
            let new_kind = if Self::unwrap_object_expr(rhs).is_some() {
                JsLocalKind::ObjectLiteral
            } else {
                JsLocalKind::OpaqueLocal
            };
            for scope in self.local_binding_scopes.iter_mut().rev() {
                if let Some(slot) = scope.get_mut(lhs_name) {
                    *slot = new_kind;
                    break;
                }
            }
        }
    }

    fn assignment_expression(&mut self, node: Node<'t>) {
        let lhs = node
            .child_by_field_name("left")
            .or_else(|| children(node).into_iter().next());
        if let Some(l) = lhs
            && self.is_cjs_exports_target(l)
        {
            self.exports_complete = false;
        }
        if let (Some(l), Some(rhs)) = (lhs, node.child_by_field_name("right")) {
            if let Some(fn_node) = self.unwrap_js_callable(rhs)
                && let Some(JsAssignTarget {
                    name,
                    parent: custom_parent,
                    sym_type,
                    is_syn,
                    recv_loc,
                }) = self.js_assignment_callable_target(l, fn_node)
            {
                let doc = self.preceding_jsdoc(node).map(JsDoc::parse);
                self.parent_kinds.push(JsParentKind::from_kind(node.kind()));
                let prev_default = std::mem::replace(&mut self.in_default_export, false);
                self.current_prev_named = None;
                self.visit(l);
                self.in_default_export = prev_default;
                self.parent_kinds.pop();
                let parent = custom_parent
                    .clone()
                    .unwrap_or_else(|| self.scope_or_module());
                let full_name = if parent.is_empty() {
                    name.clone()
                } else {
                    format!("{parent}.{name}")
                };
                let mut symbol = Symbol::new(
                    name.clone(),
                    sym_type,
                    Scope::Function,
                    self.range(node),
                    self.file_path,
                );
                symbol.parent_symbol = Some(parent);
                symbol.full_name = Some(full_name.clone());
                symbol.source_text = limits::kept_str(self.text(node));
                if let Some(doc) = &doc {
                    symbol.metadata = doc.callable_metadata();
                }
                if is_syn {
                    symbol
                        .metadata
                        .insert("synthetic".to_owned(), Value::Bool(true));
                    symbol
                        .metadata
                        .insert("is_cjs_export".to_owned(), Value::Bool(true));
                }
                if let Some(loc) = recv_loc {
                    symbol
                        .metadata
                        .insert("source_location".to_owned(), Value::String(loc));
                }
                let range = symbol.range;
                if sym_type == SymbolType::Function {
                    if let Some(scope) = self.local_binding_scopes.last_mut()
                        && l.kind() == "identifier"
                    {
                        scope.insert(name.clone(), JsLocalKind::CallableOrClass);
                    }
                    self.declared_containers.insert(full_name.clone(), true);
                }
                self.symbols.push(symbol);
                if let Some(doc) = &doc {
                    self.emit_jsdoc_references(doc, &full_name, range);
                }
                self.bodies.push((full_name, fn_node));
                self.claimed_callables.insert(fn_node.id(), true);
                if let Some(cp) = custom_parent {
                    let saved = std::mem::replace(&mut self.scope, vec![cp, name]);
                    self.walk_js_callable_with_scope(fn_node, None);
                    self.scope = saved;
                } else {
                    self.walk_js_callable_with_scope(fn_node, Some(&name));
                }
                if rhs.id() != fn_node.id() {
                    self.visit(rhs);
                }
                return;
            }
            self.record_assigned_rhs_state(l, rhs);
        }
        self.visit_children(node);
    }

    /// `_handle_call_expression`: a `calls` from the current scope to the
    /// callee's dotted name, then every child.
    fn call_expression(&mut self, node: Node<'t>) {
        if self.enhanced_graph
            && let Some(callee) = node
                .child_by_field_name("function")
                .or_else(|| find_child(node, &["member_expression"]))
            && callee.kind() == "member_expression"
            && let (Some(obj), Some(prop)) = (
                callee.child_by_field_name("object"),
                callee.child_by_field_name("property"),
            )
            && obj.kind() == "identifier"
            && self.text(obj) == "Object"
            && matches!(prop.kind(), "property_identifier" | "identifier")
            && matches!(
                self.text(prop),
                "defineProperty" | "defineProperties" | "assign"
            )
            && let Some(args) = find_child(node, &["arguments"])
            && let Some(first_arg) = children(args).into_iter().find(Node::is_named)
            && self.is_cjs_exports_target(first_arg)
        {
            self.exports_complete = false;
        }
        if let Some(callee) = find_child(node, &["identifier", "member_expression"])
            && let Some(mut target) = self.callee_name(callee).filter(|t| !t.is_empty())
        {
            let mut recv_cls: Option<String> = None;
            let mut is_local = false;
            let mut shadowed_root = false;
            if self.enhanced_graph {
                if callee.kind() == "member_expression"
                    && let (Some(obj), Some(prop)) = (
                        callee.child_by_field_name("object"),
                        callee.child_by_field_name("property"),
                    )
                    && obj.kind() == "this"
                    && prop.kind() == "property_identifier"
                    && let Some(cls) = self.class_scope.last()
                {
                    recv_cls = Some(cls.clone());
                    target = format!("{cls}.{}", self.text(prop));
                } else if callee.kind() == "identifier" && !target.contains('.') {
                    if self.is_opaque_local(&target) {
                        is_local = true;
                    } else if self.is_shadowed_by_local(&target) {
                        shadowed_root = true;
                    }
                } else if callee.kind() == "member_expression"
                    && let Some(root_id) = member_root_ident(callee)
                {
                    let root_name = self.text(root_id);
                    if self.is_opaque_member_root(root_name) {
                        is_local = true;
                    } else if self.is_shadowed_by_local(root_name) {
                        shadowed_root = true;
                    }
                }
            }
            let mut rel =
                self.relationship(self.scope_or_module(), target, RelationshipType::Calls);
            if let Some(cls) = recv_cls {
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(cls));
            }
            if is_local {
                rel.annotations
                    .insert("local".to_owned(), Value::Bool(true));
            }
            if shadowed_root {
                rel.annotations
                    .insert("_shadowed_root".to_owned(), Value::Bool(true));
            }
            if self.enhanced_graph {
                rel.source_range = Some(self.range(node));
                rel.annotations
                    .insert("inside_function".to_owned(), Value::Bool(self.fn_depth > 0));
            }
            self.relationships.push(rel);
        }
        self.call_expr_depth += 1;
        self.visit_children(node);
        self.call_expr_depth -= 1;
    }

    /// `_extract_callee_name`: `a.b.c`, `this.m`, `super.m`. Python quirk: a
    /// link that is a call or a subscript ends the chain on that side, so
    /// `a().b` reads `b` and `x[0].y` reads `y`; a `#private` property is
    /// dropped (`this.#p` reads `this`).
    fn callee_name(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "identifier" | "this" | "super" | "property_identifier" => {
                Some(self.text(node).to_owned())
            }
            "member_expression" => {
                let kids = children(node);
                let first = kids.first()?;
                let left = self.callee_name(*first).filter(|l| !l.is_empty());
                let prop = kids[1..]
                    .iter()
                    .rev()
                    .find(|c| matches!(c.kind(), "property_identifier" | "identifier"))
                    .map(|c| self.text(*c).to_owned())
                    .filter(|p| !p.is_empty());
                match (left, prop) {
                    (Some(left), Some(prop)) => Some(format!("{left}.{prop}")),
                    (left, prop) => left.or(prop),
                }
            }
            _ => None,
        }
    }

    /// `_handle_new_expression`: `new Foo()` creates `Foo` (confidence
    /// 0.95); inside a `constructor` it is also a `composition`. Python
    /// quirk: `new ns.Foo()` is neither.
    fn new_expression(&mut self, node: Node<'t>) {
        let name = find_child(node, &["identifier"])
            .map(|i| self.text(i).to_owned())
            .or_else(|| {
                if self.enhanced_graph {
                    find_child(node, &["member_expression"]).and_then(|m| self.callee_name(m))
                } else {
                    None
                }
            });
        if let Some(name) = name.filter(|n| !n.is_empty()) {
            let source = self.scope_or_module();
            let mut rel =
                self.relationship(source.clone(), name.clone(), RelationshipType::Creates);
            rel.confidence = 0.95;
            if self.enhanced_graph {
                rel.source_range = Some(self.range(node));
                rel.annotations
                    .insert("inside_function".to_owned(), Value::Bool(self.fn_depth > 0));
                if !name.contains('.') {
                    if self.is_opaque_local(&name) {
                        rel.annotations
                            .insert("local".to_owned(), Value::Bool(true));
                    } else if self.is_shadowed_by_local(&name) {
                        rel.annotations
                            .insert("_shadowed_root".to_owned(), Value::Bool(true));
                    }
                } else if find_child(node, &["identifier"]).is_none()
                    && let Some(mem) = find_child(node, &["member_expression"])
                    && let Some(root_id) = member_root_ident(mem)
                    && self.is_shadowed_by_local(self.text(root_id))
                {
                    rel.annotations
                        .insert("_shadowed_root".to_owned(), Value::Bool(true));
                }
            }
            rel.annotations
                .insert("creation_type".to_owned(), Value::from("new"));
            self.relationships.push(rel);
            if self
                .scope
                .last()
                .is_some_and(|s| s == "constructor" || s == "<init>")
                && (!self.enhanced_graph || !self.class_scope.is_empty())
            {
                let mut rel = self.relationship(source, name, RelationshipType::Composition);
                if self.enhanced_graph {
                    rel.source_range = Some(self.range(node));
                }
                self.relationships.push(rel);
            }
        }
        self.visit_children(node);
    }

    /// `_handle_jsx_element`: remember a capitalised tag. Python quirk: the
    /// element's attributes are NOT visited, so calls inside them are lost.
    fn jsx_element(&mut self, node: Node<'t>) {
        let Some(name_node) = find_child(
            node,
            &[
                "identifier",
                "jsx_identifier",
                "jsx_member_expression",
                "member_expression",
            ],
        ) else {
            return;
        };
        let raw = self.text(name_node).to_owned();
        let first = raw.split('.').next().unwrap_or_default();
        if !first.chars().next().is_some_and(char::is_uppercase) || first.contains('-') {
            return;
        }
        let enclosing = self.scope_or_module();
        let range = self.range(name_node);
        let (is_local, shadowed_root) = if self.enhanced_graph {
            if raw.contains('.') {
                (false, self.is_shadowed_by_local(first))
            } else {
                let loc = self.is_opaque_local(&raw);
                (loc, !loc && self.is_shadowed_by_local(&raw))
            }
        } else {
            (false, false)
        };
        self.jsx_usages
            .push((raw, range, enclosing, is_local, shadowed_root));
    }

    /// `_flush_jsx_usages`: one `references` per (scope, tag), the first
    /// occurrence's range.
    fn flush_jsx_usages(&mut self) {
        let mut seen = HashSet::new();
        for (raw, range, enclosing, is_local, shadowed_root) in std::mem::take(&mut self.jsx_usages)
        {
            if !seen.insert((enclosing.clone(), raw.clone())) {
                continue;
            }
            let mut rel = self.relationship(enclosing, raw, RelationshipType::References);
            rel.source_range = Some(range);
            if is_local {
                rel.annotations
                    .insert("local".to_owned(), Value::Bool(true));
            }
            if shadowed_root {
                rel.annotations
                    .insert("_shadowed_root".to_owned(), Value::Bool(true));
            }
            self.relationships.push(rel);
        }
    }

    /// `_extract_defines_relationships`: class → method, constructor and
    /// field, from the BARE class name to the member's full name.
    ///
    /// Python quirk: members are looked up under the bare class name AND
    /// the full name, so in `User.js` a `class User` also defines every
    /// object-literal method at module level (their parent is `User`, the
    /// module), and two classes of one name each define both's members.
    fn extract_defines(&mut self) {
        let mut by_parent: IndexMap<&str, Vec<usize>> = IndexMap::new();
        for (index, symbol) in self.symbols.iter().enumerate() {
            if let Some(parent) = symbol.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
                by_parent.entry(parent).or_default().push(index);
            }
        }
        let mut defines = Vec::new();
        for class in self
            .symbols
            .iter()
            .filter(|s| s.symbol_type == SymbolType::Class)
        {
            let full = class.full_name.as_deref().unwrap_or_default();
            let members = by_parent
                .get(class.name.as_str())
                .into_iter()
                .chain(by_parent.get(full))
                .flatten();
            for &member in members {
                let member = &self.symbols[member];
                let member_type = match member.symbol_type {
                    SymbolType::Field => "field",
                    SymbolType::Method | SymbolType::Constructor
                        if member.name == "constructor" =>
                    {
                        "constructor"
                    }
                    SymbolType::Method | SymbolType::Constructor => "method",
                    _ => continue,
                };
                let mut rel = self.relationship(
                    class.name.clone(),
                    member.full_name.clone().unwrap_or_default(),
                    RelationshipType::Defines,
                );
                rel.source_range = Some(member.range);
                rel.annotations
                    .insert("member_type".to_owned(), Value::from(member_type));
                rel.annotations
                    .insert("is_static".to_owned(), Value::Bool(member.is_static));
                defines.push(rel);
            }
        }
        self.relationships.extend(defines);
    }

    /// `_scan_all_body_references`: in every function and method body, the
    /// first use of each known name — a top-level constant, function or
    /// class of this file, or an import binding — that is not a parameter,
    /// a top-level local, a keyword or the function's own name.
    ///
    /// Python quirk: the walk is an explicit stack (last child first), so
    /// the order of the edges and which occurrence's range is kept follow
    /// that order, not the source order. Nested functions are scanned with
    /// their parent's body too.
    fn scan_body_references(&mut self) {
        /// What one edge costs against the output budget, over its names.
        const RELATIONSHIP_BYTES: usize = 128;
        let module_prefix = format!("{}.", self.module);
        let mut known: HashSet<&str> = self
            .symbols
            .iter()
            .filter(|s| {
                matches!(
                    s.symbol_type,
                    SymbolType::Constant | SymbolType::Function | SymbolType::Class
                ) && s
                    .metadata
                    .get("anonymous_callback")
                    .and_then(Value::as_bool)
                    != Some(true)
                    && s.full_name
                        .as_deref()
                        .and_then(|f| f.strip_prefix(&module_prefix))
                        == Some(s.name.as_str())
            })
            .map(|s| s.name.as_str())
            .collect();
        known.extend(self.imports.keys().map(String::as_str));
        if known.is_empty() {
            return;
        }
        let mut found = Vec::new();
        'bodies: for (full_name, decl) in &self.bodies {
            let mut body = None;
            let mut params = None;
            for child in children(*decl) {
                match child.kind() {
                    "statement_block" => body = Some(child),
                    "formal_parameters" => params = Some(child),
                    _ => {}
                }
            }
            let Some(body) = body else { continue };
            let mut exclude: HashSet<&str> =
                params.map(|p| self.param_names(p)).unwrap_or_default();
            exclude.extend(self.local_var_names(body));
            exclude.insert(full_name.rsplit('.').next().unwrap_or_default());
            let mut seen: HashSet<&str> = HashSet::new();
            let mut stack: Vec<(Node<'t>, bool)> =
                children(body).into_iter().map(|c| (c, false)).collect();
            while let Some((node, is_var_decl_first)) = stack.pop() {
                if node.kind() == "identifier" {
                    let name = self.text(node);
                    if known.contains(name)
                        && !exclude.contains(name)
                        && !JS_KEYWORDS.contains(&name)
                        && !seen.contains(name)
                    {
                        if is_var_decl_first {
                            continue;
                        }
                        seen.insert(name);
                        // Each nested body repeats its parent's edges: the
                        // count can grow with the square of the file.
                        if !limits::charge(full_name.len() + name.len() + RELATIONSHIP_BYTES) {
                            break 'bodies;
                        }
                        let mut rel = self.relationship(
                            full_name.clone(),
                            name.to_owned(),
                            RelationshipType::References,
                        );
                        rel.source_range = Some(self.range(node));
                        found.push(rel);
                    }
                }
                let is_var_decl = node.kind() == "variable_declarator";
                for (idx, child) in children(node).into_iter().enumerate() {
                    stack.push((child, is_var_decl && idx == 0));
                }
            }
        }
        self.relationships.extend(found);
    }

    /// `_extract_param_names`.
    fn param_names(&self, params: Node<'_>) -> HashSet<&'s str> {
        let mut names = HashSet::new();
        for child in children(params) {
            match child.kind() {
                "identifier" => {
                    names.insert(self.text(child));
                }
                "assignment_pattern" | "rest_pattern" => {
                    if let Some(ident) = find_child(child, &["identifier"]) {
                        names.insert(self.text(ident));
                    }
                }
                "object_pattern" | "array_pattern" => names.extend(self.destructured_names(child)),
                _ => {}
            }
        }
        names
    }

    /// `_extract_destructured_names`.
    fn destructured_names(&self, node: Node<'_>) -> HashSet<&'s str> {
        let mut names = HashSet::new();
        let mut stack = children(node);
        while let Some(child) = stack.pop() {
            match child.kind() {
                "identifier" | "shorthand_property_identifier_pattern" => {
                    names.insert(self.text(child));
                }
                "object_pattern" | "array_pattern" | "assignment_pattern" | "rest_pattern"
                | "pair_pattern" => stack.extend(children(child)),
                _ => {}
            }
        }
        names
    }

    /// `_extract_local_var_names`: the body's own top-level declarations.
    fn local_var_names(&self, body: Node<'_>) -> HashSet<&'s str> {
        let mut names = HashSet::new();
        for statement in children(body) {
            if matches!(
                statement.kind(),
                "lexical_declaration" | "variable_declaration"
            ) {
                for child in children(statement) {
                    if child.kind() == "variable_declarator"
                        && let Some(ident) = find_child(child, &["identifier"])
                    {
                        names.insert(self.text(ident));
                    }
                }
            }
        }
        names
    }
}
