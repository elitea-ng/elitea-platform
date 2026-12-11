//! One Java file: the Python `JavaVisitorParser.parse_file`.
//!
//! Every rule here is the Python visitor's, quirks included, because the
//! graph gate compares this output with the Python output field by field.
//! Each quirk the port keeps on purpose is marked "Python quirk". Node kinds
//! are the `tree-sitter-java` 0.23.5 grammar's, which is the grammar
//! `tree_sitter_language_pack` 1.16.1 ships (same ABI 14, 1385 parse
//! states, 40 fields, 321 node kinds).
//!
//! What the Python parser never fills, this one does not either: no
//! `visibility`, `docstring`, `signature`, `comments`, `imports` or
//! `exports`, and no relationship has a `source_range`.

use super::source::Source;
use crate::limits;
use crate::model::{ParseResult, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{HashMap, HashSet};
use tree_sitter::Node;

/// The type kinds a field, local variable or parameter type is read from.
/// Python quirk: `scoped_type_identifier` (`Map.Entry`) and the primitive
/// kinds are not in it, so such declarations have no type.
const TYPE_KINDS: &[&str] = &["type_identifier", "generic_type", "array_type"];

/// What a method's return type may be.
const RETURN_TYPE_KINDS: &[&str] = &["type_identifier", "generic_type", "array_type", "void_type"];

/// What a parameter type for `parameter_types` may be (primitives count).
const PARAMETER_TYPE_KINDS: &[&str] = &[
    "type_identifier",
    "generic_type",
    "array_type",
    "boolean_type",
    "integral_type",
    "floating_point_type",
    "void_type",
];

/// Fully qualified prefixes `_is_builtin_type` treats as the standard
/// library.
const STD_PACKAGES: &[&str] = &[
    "java.lang",
    "java.util",
    "java.io",
    "java.nio",
    "java.time",
    "java.math",
    "java.net",
    "java.text",
    "java.util.regex",
    "java.util.concurrent",
    "java.util.function",
    "java.util.stream",
    "java.security",
    "java.awt",
    "javax.swing",
    "javax.annotation",
];

/// Simple names `_is_builtin_type` treats as built in.
const BUILTIN_TYPES: &[&str] = &[
    "byte",
    "short",
    "int",
    "long",
    "float",
    "double",
    "char",
    "boolean",
    "void",
    "Byte",
    "Short",
    "Integer",
    "Long",
    "Float",
    "Double",
    "Character",
    "Boolean",
    "Void",
    "String",
    "Object",
    "Class",
    "Number",
    "Enum",
    "List",
    "ArrayList",
    "LinkedList",
    "Set",
    "HashSet",
    "LinkedHashSet",
    "TreeSet",
    "Map",
    "HashMap",
    "LinkedHashMap",
    "TreeMap",
    "Queue",
    "Deque",
    "ArrayDeque",
    "Collection",
    "Iterator",
    "Iterable",
    "Optional",
    "Objects",
    "Exception",
    "RuntimeException",
    "Error",
    "Throwable",
    "IllegalArgumentException",
    "IllegalStateException",
    "NullPointerException",
    "File",
    "Path",
    "URI",
    "URL",
    "Date",
    "Calendar",
    "LocalDate",
    "LocalDateTime",
    "BigInteger",
    "BigDecimal",
    "UUID",
    "Random",
    "Thread",
    "Runnable",
    "Pattern",
    "Matcher",
    "Serializable",
    "Override",
    "Deprecated",
    "SuppressWarnings",
    "FunctionalInterface",
];

/// `_is_builtin_type`. An empty name counts as built in.
pub(super) fn is_builtin_type(name: &str) -> bool {
    if name.is_empty() {
        return true;
    }
    if name.contains('.')
        && STD_PACKAGES.iter().any(|package| {
            name.strip_prefix(package)
                .is_some_and(|rest| rest.starts_with('.'))
        })
    {
        return true;
    }
    BUILTIN_TYPES.contains(&name)
}

/// Parse one decoded Java source into the per-file result. Cross-file
/// resolution happens later, in `super`.
#[cfg(test)]
pub(super) fn parse_source(file_path: &str, source: &Source) -> ParseResult {
    parse_source_with_options(file_path, source, false, false)
}

/// [`parse_source`] with `call_receivers` (test helper).
#[cfg(test)]
pub(super) fn parse_source_with(
    file_path: &str,
    source: &Source,
    call_receivers: bool,
) -> ParseResult {
    parse_source_with_options(file_path, source, call_receivers, false)
}

/// Typed per-call receiver hints emitted under `enhanced_graph` so `java::mod`
/// resolves `this.field`, `super.field`, `obj.field`, chained calls, and
/// qualified `super` without encoding prefixes in `Relationship.annotations`.
#[derive(Clone, Debug, Default)]
pub(super) struct JavaCallHint {
    pub(super) inner_call_span: Option<(u32, u32, u32, u32)>,
    pub(super) field_recv: Option<JavaFieldRecvHint>,
    pub(super) qualified_super: Option<String>,
}

#[derive(Clone, Debug)]
pub(super) enum JavaFieldRecvHint {
    This(String),
    Super(String),
    TypedObj { base_type: String, field: String },
    IdentObj { base_ident: String, field: String },
}

/// Per-file Java parse result plus AST return-type facts for `enhanced_graph`.
pub(super) struct ParsedJavaFile {
    pub result: ParseResult,
    pub method_returns: Vec<(String, String, Option<String>)>,
    pub class_fields: Vec<(String, String, String)>,
    pub call_hints: HashMap<usize, JavaCallHint>,
}

/// [`parse_source`] with `call_receivers` and opt-in `enhanced_graph`
/// (`source_range`s on calls and creations, plus generic/qualified `new` targets).
#[cfg(test)]
pub(super) fn parse_source_with_options(
    file_path: &str,
    source: &Source,
    call_receivers: bool,
    enhanced_graph: bool,
) -> ParseResult {
    parse_source_with_facts(file_path, source, call_receivers, enhanced_graph).result
}

pub(super) fn parse_source_with_facts(
    file_path: &str,
    source: &Source,
    call_receivers: bool,
    enhanced_graph: bool,
) -> ParsedJavaFile {
    let mut parser = tree_sitter::Parser::new();
    let language: tree_sitter::Language = tree_sitter_java::LANGUAGE.into();
    if parser.set_language(&language).is_err() {
        return ParsedJavaFile {
            result: failed(file_path, "Tree-sitter Java parser not available"),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
            call_hints: HashMap::new(),
        };
    }
    let Some(tree) = parser.parse(source.bytes(), None) else {
        return ParsedJavaFile {
            result: failed(file_path, "Tree-sitter Java parser returned no tree"),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
            call_hints: HashMap::new(),
        };
    };
    let root = tree.root_node();
    if limits::too_deep(root) {
        return ParsedJavaFile {
            result: failed(file_path, limits::RECURSION_ERROR),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
            call_hints: HashMap::new(),
        };
    }
    let mut visitor = Visitor::new(file_path, source);
    visitor.call_receivers = call_receivers;
    visitor.enhanced_graph = enhanced_graph;
    // A file without a package declaration (among the ROOT's children)
    // scopes its symbols under the file stem instead.
    let mut cursor = root.walk();
    if !root
        .children(&mut cursor)
        .any(|c| c.kind() == "package_declaration")
    {
        visitor.scope.push(file_stem(file_path));
    }
    visitor.visit(root);
    let defines = defines_relationships(
        &visitor.symbols,
        &visitor.symbol_modifiers,
        enhanced_graph,
        file_path,
    );
    visitor.relationships.extend(defines);
    ParsedJavaFile {
        result: ParseResult {
            symbols: visitor.symbols,
            relationships: visitor.relationships,
            ..ParseResult::new(file_path, "java")
        },
        method_returns: visitor.method_returns,
        class_fields: visitor.class_fields,
        call_hints: visitor.call_hints,
    }
}

/// A result that carries only an error, as every Python failure path builds.
pub(super) fn failed(file_path: &str, error: impl Into<String>) -> ParseResult {
    let mut result = ParseResult::new(file_path, "java");
    result.errors.push(error.into());
    result
}

/// `Path(file).stem`.
pub(super) fn file_stem(file_path: &str) -> String {
    std::path::Path::new(file_path)
        .file_stem()
        .map(|s| s.to_string_lossy().into_owned())
        .unwrap_or_default()
}

/// The first direct child of `node` whose kind is `kind`.
fn child_of_kind<'t>(node: Node<'t>, kind: &str) -> Option<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).find(|c| c.kind() == kind)
}

/// The direct children of `node`, collected (tree-sitter's iterator borrows
/// a cursor, which the recursive walks cannot hold across calls).
fn children(node: Node<'_>) -> Vec<Node<'_>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).collect()
}

/// Per-file visitor state (the Python parser's `_current_*` fields).
struct Visitor<'s> {
    file: &'s str,
    source: &'s Source,
    symbols: Vec<Symbol>,
    relationships: Vec<Relationship>,
    /// Scope names: the package (or file stem), then each class, method
    /// and `<init>`. Never popped for the package.
    scope: Vec<String>,
    /// Field name → type; file-wide, so a field of one class resolves a
    /// call in another class of the same file (Python quirk).
    field_types: HashMap<String, String>,
    /// Local variable name → type; file-wide too, never cleared between
    /// methods (Python quirk).
    variable_types: HashMap<String, String>,
    /// Add each call's receiver ([`Visitor::receiver`]).
    call_receivers: bool,
    enhanced_graph: bool,
    /// With `call_receivers`: `(scope path, local name)` → type, so a
    /// receiver's type is its own method's local, never another method's.
    scoped_locals: HashMap<(String, String), String>,
    /// Enclosing `(type_name, superclass_simple_name)` stack for `this(...)` / `super(...)`.
    type_hierarchy_stack: Vec<(String, Option<String>)>,
    /// Under `enhanced_graph`: lexical stack of local variable & parameter types (innermost last).
    lexical_var_scopes: Vec<HashMap<String, String>>,
    /// Under `enhanced_graph`: enclosing class/interface/enum/record field types (innermost last).
    class_field_scopes: Vec<HashMap<String, String>>,
    /// Under `enhanced_graph`: in-scope type parameters `<T>` (innermost last).
    type_param_scopes: Vec<HashSet<String>>,
    /// Under `enhanced_graph`: `(enclosing_type_name, method_name, single_return_type)` facts.
    method_returns: Vec<(String, String, Option<String>)>,
    /// Under `enhanced_graph`: `(owner_type_in_pkg, field_name, single_field_type)` facts.
    class_fields: Vec<(String, String, String)>,
    /// Under `enhanced_graph`: typed hints keyed by index into `relationships`.
    call_hints: HashMap<usize, JavaCallHint>,
    /// Under `enhanced_graph`: declaration AST modifiers keyed by symbol index.
    symbol_modifiers: HashMap<usize, Vec<&'static str>>,
}

impl<'s> Visitor<'s> {
    fn new(file: &'s str, source: &'s Source) -> Self {
        Self {
            file,
            source,
            symbols: Vec::new(),
            relationships: Vec::new(),
            scope: Vec::new(),
            field_types: HashMap::new(),
            variable_types: HashMap::new(),
            call_receivers: false,
            enhanced_graph: false,
            scoped_locals: HashMap::new(),
            type_hierarchy_stack: Vec::new(),
            lexical_var_scopes: Vec::new(),
            class_field_scopes: Vec::new(),
            type_param_scopes: Vec::new(),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
            call_hints: HashMap::new(),
            symbol_modifiers: HashMap::new(),
        }
    }

    fn ast_modifiers(node: Node<'_>) -> Vec<&'static str> {
        const KEYWORDS: &[&str] = &[
            "public",
            "private",
            "protected",
            "static",
            "final",
            "abstract",
            "synchronized",
            "native",
            "transient",
            "volatile",
        ];
        let Some(mods) = child_of_kind(node, "modifiers") else {
            return Vec::new();
        };
        let mut out = Vec::new();
        for child in children(mods) {
            if !child.is_named()
                && let Some(&kw) = KEYWORDS.iter().find(|&&k| k == child.kind())
            {
                out.push(kw);
            }
        }
        out
    }

    fn push_symbol(&mut self, node: Node<'_>, symbol: Symbol) {
        if self.enhanced_graph {
            let mods = Self::ast_modifiers(node);
            self.symbol_modifiers.insert(self.symbols.len(), mods);
        }
        self.symbols.push(symbol);
    }

    fn enclosing_type_in_pkg(&self) -> Option<String> {
        if self.type_hierarchy_stack.is_empty() {
            return None;
        }
        Some(
            self.type_hierarchy_stack
                .iter()
                .map(|(n, _)| n.as_str())
                .collect::<Vec<_>>()
                .join("."),
        )
    }

    fn is_type_parameter(&self, name: &str) -> bool {
        self.type_param_scopes
            .iter()
            .rev()
            .any(|s| s.contains(name))
    }

    fn push_type_params(&mut self, node: Node<'_>) {
        if !self.enhanced_graph {
            return;
        }
        let mut params = HashSet::new();
        if let Some(list) = child_of_kind(node, "type_parameters") {
            for tp in children(list) {
                if tp.kind() == "type_parameter"
                    && let Some(id) = child_of_kind(tp, "type_identifier")
                {
                    let name = self.text(id);
                    if !name.is_empty() {
                        params.insert(name);
                    }
                }
            }
        }
        self.type_param_scopes.push(params);
    }

    fn pop_type_params(&mut self) {
        if self.enhanced_graph {
            self.type_param_scopes.pop();
        }
    }

    fn bind_lexical_var(&mut self, name: String, ty: String) {
        if let Some(scope) = self.lexical_var_scopes.last_mut() {
            scope.insert(name, ty);
        }
    }

    fn lookup_lexical_var(&self, name: &str) -> Option<&String> {
        self.lexical_var_scopes
            .iter()
            .rev()
            .find_map(|s| s.get(name))
    }

    fn lookup_class_field(&self, name: &str) -> Option<&String> {
        self.class_field_scopes
            .iter()
            .rev()
            .find_map(|s| s.get(name))
    }

    fn collect_scoped_type_parts(&self, node: Node<'_>, parts: &mut Vec<String>) {
        match node.kind() {
            "scoped_type_identifier" => {
                for ch in children(node) {
                    match ch.kind() {
                        "scoped_type_identifier" | "generic_type" => {
                            self.collect_scoped_type_parts(ch, parts);
                        }
                        "type_identifier" | "identifier" => {
                            let t = self.text(ch);
                            if !t.is_empty() {
                                parts.push(t);
                            }
                        }
                        _ => {}
                    }
                }
            }
            "generic_type" => {
                if let Some(base) = children(node)
                    .into_iter()
                    .find(|c| matches!(c.kind(), "type_identifier" | "scoped_type_identifier"))
                {
                    self.collect_scoped_type_parts(base, parts);
                }
            }
            "type_identifier" | "identifier" => {
                let t = self.text(node);
                if !t.is_empty() {
                    parts.push(t);
                }
            }
            _ => {}
        }
    }

    fn java_single_receiver_type(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "type_identifier" | "identifier" => {
                let name = self.text(node);
                if name.is_empty()
                    || matches!(name.as_str(), "void" | "var")
                    || self.is_type_parameter(&name)
                {
                    None
                } else {
                    Some(name)
                }
            }
            "scoped_type_identifier" => {
                let mut parts = Vec::new();
                self.collect_scoped_type_parts(node, &mut parts);
                if parts.is_empty() {
                    return None;
                }
                let joined = parts.join(".");
                if parts.len() == 1 && self.is_type_parameter(&joined) {
                    None
                } else {
                    Some(joined)
                }
            }
            "generic_type" => children(node)
                .into_iter()
                .find(|c| matches!(c.kind(), "type_identifier" | "scoped_type_identifier"))
                .and_then(|c| self.java_single_receiver_type(c)),
            _ => None,
        }
    }

    fn unwrap_parens(mut node: Node<'_>) -> Node<'_> {
        while node.kind() == "parenthesized_expression" {
            let Some(inner) = children(node).into_iter().find(Node::is_named) else {
                break;
            };
            node = inner;
        }
        node
    }

    fn collect_positive_instanceof(
        &self,
        node: Node<'_>,
        pattern_vars: &mut Vec<(String, String)>,
        narrowed_vars: &mut Vec<(String, String)>,
    ) {
        let node = Self::unwrap_parens(node);
        match node.kind() {
            "binary_expression" => {
                let is_and = node
                    .child_by_field_name("operator")
                    .is_some_and(|op| op.kind() == "&&" || self.source.text(op) == "&&");
                if is_and {
                    if let Some(left) = node.child_by_field_name("left") {
                        self.collect_positive_instanceof(left, pattern_vars, narrowed_vars);
                    }
                    if let Some(right) = node.child_by_field_name("right") {
                        self.collect_positive_instanceof(right, pattern_vars, narrowed_vars);
                    }
                }
            }
            "instanceof_expression" => {
                let right_ty = node
                    .child_by_field_name("right")
                    .or_else(|| {
                        children(node).into_iter().find(|c| {
                            TYPE_KINDS.contains(&c.kind()) || c.kind() == "scoped_type_identifier"
                        })
                    })
                    .and_then(|t| self.java_single_receiver_type(t));
                let Some(ty) = right_ty else {
                    return;
                };
                if let Some(left) = node.child_by_field_name("left").map(Self::unwrap_parens)
                    && left.kind() == "identifier"
                {
                    let name = self.text(left);
                    if !name.is_empty() {
                        narrowed_vars.push((name, ty.clone()));
                    }
                }
                if let Some(pat) = node.child_by_field_name("name")
                    && pat.kind() == "identifier"
                {
                    let name = self.text(pat);
                    if !name.is_empty() {
                        pattern_vars.push((name, ty));
                    }
                }
            }
            _ => {}
        }
    }

    fn text(&self, node: Node<'_>) -> String {
        self.source.text(node).to_owned()
    }

    /// `_get_current_scope_path`.
    fn scope_path(&self) -> String {
        self.scope.join(".")
    }

    /// `parent_symbol = scope path if the stack is non-empty else None`.
    fn parent(&self) -> Option<String> {
        (!self.scope.is_empty()).then(|| self.scope_path())
    }

    /// `_build_qualified_name`.
    fn qualified(&self, name: &str) -> String {
        if self.scope.is_empty() {
            name.to_owned()
        } else {
            format!("{}.{name}", self.scope_path())
        }
    }

    /// The source of a call or creation: the scope path, or the file path
    /// when the stack is empty (only for an empty package name).
    fn scope_or_file(&self) -> String {
        if self.scope.is_empty() {
            self.file.to_owned()
        } else {
            self.scope_path()
        }
    }

    /// A relationship whose `target_file` is this file, as every Python
    /// constructor call here passes ("will be resolved later").
    fn relationship(
        &self,
        source: String,
        target: String,
        rel_type: RelationshipType,
    ) -> Relationship {
        let mut relationship = Relationship::new(source, target, rel_type, self.file);
        relationship.target_file = Some(self.file.to_owned());
        relationship
    }

    fn symbol(&self, name: &str, symbol_type: SymbolType, scope: Scope, node: Node<'_>) -> Symbol {
        Symbol::new(name, symbol_type, scope, self.source.range(node), self.file)
    }

    /// `visit_node`: dispatch by kind; `superclass` and `super_interfaces`
    /// are not descended into.
    #[allow(clippy::too_many_lines)]
    fn visit(&mut self, node: Node<'_>) {
        match node.kind() {
            "package_declaration" => self.package(node),
            "import_declaration" => self.import(node),
            "class_declaration" => self.type_declaration(node, SymbolType::Class, true),
            "interface_declaration" => self.type_declaration(node, SymbolType::Interface, true),
            "enum_declaration" => {
                self.type_declaration(node, SymbolType::Enum, self.enhanced_graph);
            }
            "enum_constant" if self.enhanced_graph => {
                if let Some(cname) = node
                    .child_by_field_name("name")
                    .or_else(|| child_of_kind(node, "identifier"))
                    .map(|n| self.text(n))
                    .filter(|s| !s.is_empty())
                    && let Some(enum_ty) = self.enclosing_type_in_pkg()
                {
                    if let Some(scope) = self.class_field_scopes.last_mut() {
                        scope.insert(cname.clone(), enum_ty.clone());
                    }
                    self.class_fields.push((enum_ty.clone(), cname, enum_ty));
                }
                self.visit_children(node);
            }
            "annotation_type_declaration" => self.annotation_declaration(node),
            "record_declaration" => self.record_declaration(node),
            "method_declaration" => self.method(node),
            "constructor_declaration" => self.constructor(node),
            "compact_constructor_declaration" => self.compact_constructor(node),
            "field_declaration" => self.field(node),
            "local_variable_declaration" => self.local_variable(node),
            "method_invocation" => self.method_invocation(node),
            "object_creation_expression" => self.object_creation(node),
            "explicit_constructor_invocation" if self.enhanced_graph => {
                self.explicit_constructor_invocation(node);
            }
            "enhanced_for_statement" if self.enhanced_graph => {
                self.lexical_var_scopes.push(HashMap::new());
                let ty_node = node.child_by_field_name("type").or_else(|| {
                    children(node).into_iter().find(|c| {
                        TYPE_KINDS.contains(&c.kind()) || c.kind() == "scoped_type_identifier"
                    })
                });
                let name_node = node
                    .child_by_field_name("name")
                    .or_else(|| child_of_kind(node, "identifier"));
                if child_of_kind(node, "dimensions").is_none()
                    && let (Some(ty), Some(nm)) = (ty_node, name_node)
                    && let Some(resolved) = self.java_single_receiver_type(ty)
                {
                    let var_name = self.text(nm);
                    if !var_name.is_empty() {
                        self.bind_lexical_var(var_name, resolved);
                    }
                }
                self.visit_children(node);
                self.lexical_var_scopes.pop();
            }
            "try_with_resources_statement" if self.enhanced_graph => {
                self.lexical_var_scopes.push(HashMap::new());
                if let Some(spec) = child_of_kind(node, "resource_specification") {
                    for res in children(spec) {
                        if res.kind() == "resource"
                            && child_of_kind(res, "dimensions").is_none()
                            && let Some(ty) = res.child_by_field_name("type").or_else(|| {
                                children(res).into_iter().find(|c| {
                                    TYPE_KINDS.contains(&c.kind())
                                        || c.kind() == "scoped_type_identifier"
                                })
                            })
                            && let Some(nm) = res
                                .child_by_field_name("name")
                                .or_else(|| child_of_kind(res, "identifier"))
                            && let Some(resolved) = self.java_single_receiver_type(ty)
                        {
                            let var_name = self.text(nm);
                            if !var_name.is_empty() {
                                self.bind_lexical_var(var_name, resolved);
                            }
                        }
                    }
                }
                self.visit_children(node);
                self.lexical_var_scopes.pop();
            }
            "catch_clause" if self.enhanced_graph => {
                self.lexical_var_scopes.push(HashMap::new());
                if let Some(param) = child_of_kind(node, "catch_formal_parameter")
                    && let Some(ct) = child_of_kind(param, "catch_type")
                {
                    let catch_types: Vec<Node<'_>> = children(ct)
                        .into_iter()
                        .filter(|c| {
                            TYPE_KINDS.contains(&c.kind()) || c.kind() == "scoped_type_identifier"
                        })
                        .collect();
                    if let [only] = catch_types[..]
                        && let Some(nm) = param
                            .child_by_field_name("name")
                            .or_else(|| child_of_kind(param, "identifier"))
                        && let Some(resolved) = self.java_single_receiver_type(only)
                    {
                        let var_name = self.text(nm);
                        if !var_name.is_empty() {
                            self.bind_lexical_var(var_name, resolved);
                        }
                    }
                }
                self.visit_children(node);
                self.lexical_var_scopes.pop();
            }
            "if_statement" if self.enhanced_graph => {
                let cond_node = node.child_by_field_name("condition");
                let then_branch = node.child_by_field_name("consequence");
                let alt = node.child_by_field_name("alternative");
                let mut pattern_vars = Vec::new();
                let mut narrowed_vars = Vec::new();
                if let Some(c) = cond_node {
                    self.collect_positive_instanceof(c, &mut pattern_vars, &mut narrowed_vars);
                    self.lexical_var_scopes.push(HashMap::new());
                    for (k, v) in &pattern_vars {
                        self.bind_lexical_var(k.clone(), v.clone());
                    }
                    self.visit(c);
                    self.lexical_var_scopes.pop();
                }
                if let Some(then_node) = then_branch {
                    self.lexical_var_scopes.push(HashMap::new());
                    for (k, v) in narrowed_vars.into_iter().chain(pattern_vars) {
                        self.bind_lexical_var(k, v);
                    }
                    self.visit(then_node);
                    self.lexical_var_scopes.pop();
                }
                if let Some(else_node) = alt {
                    self.visit(else_node);
                }
            }
            "lambda_expression" if self.enhanced_graph => {
                self.lexical_var_scopes.push(HashMap::new());
                if let Some(params) = node
                    .child_by_field_name("parameters")
                    .filter(|p| p.kind() == "formal_parameters")
                {
                    self.seed_lexical_formal_params(params);
                }
                self.visit_children(node);
                self.lexical_var_scopes.pop();
            }
            "block"
            | "for_statement"
            | "try_statement"
            | "switch_block_statement_group"
            | "switch_rule"
                if self.enhanced_graph =>
            {
                self.lexical_var_scopes.push(HashMap::new());
                self.visit_children(node);
                self.lexical_var_scopes.pop();
            }
            "super_interfaces" | "superclass" | "extends_interfaces" => {}
            _ => self.visit_children(node),
        }
    }

    fn visit_children(&mut self, node: Node<'_>) {
        for child in children(node) {
            self.visit(child);
        }
    }

    /// Visit `node`'s children inside the scope `name`.
    fn visit_in_scope(&mut self, node: Node<'_>, name: String) {
        self.scope.push(name);
        self.visit_children(node);
        self.scope.pop();
    }

    /// `_handle_package_declaration`: push the package name as a scope (no
    /// symbol). Python quirk: never popped, so a second declaration (in an
    /// ERROR recovery) nests under the first.
    fn package(&mut self, node: Node<'_>) {
        if let Some(name) = children(node)
            .into_iter()
            .find(|c| matches!(c.kind(), "scoped_identifier" | "identifier"))
        {
            let name = self.text(name);
            if !name.is_empty() {
                self.scope.push(name);
            }
        }
    }

    /// `_handle_import_declaration`: one `imports` edge from the scope path
    /// (the package) or the file stem to the dotted path. A wildcard import
    /// names its package (`java.util.*` → `java.util`); a static import
    /// names the member.
    fn import(&mut self, node: Node<'_>) {
        let Some(path) = children(node)
            .into_iter()
            .find(|c| matches!(c.kind(), "scoped_identifier" | "identifier"))
        else {
            return;
        };
        let path = self.text(path);
        if path.is_empty() {
            return;
        }
        let source = if self.scope.is_empty() {
            file_stem(self.file)
        } else {
            self.scope_path()
        };
        let mut relationship = self.relationship(source, path, RelationshipType::Imports);
        if self.enhanced_graph {
            let is_static = children(node)
                .into_iter()
                .any(|c| !c.is_named() && c.kind() == "static");
            let is_wildcard = child_of_kind(node, "asterisk").is_some();
            if is_static {
                relationship
                    .annotations
                    .insert("is_static".to_owned(), Value::Bool(true));
            }
            if is_wildcard {
                relationship
                    .annotations
                    .insert("is_wildcard".to_owned(), Value::Bool(true));
            }
        }
        self.relationships.push(relationship);
    }

    /// The name of a type declaration: its first direct `identifier`.
    fn declared_name(&self, node: Node<'_>) -> Option<String> {
        child_of_kind(node, "identifier")
            .map(|n| self.text(n))
            .filter(|n| !n.is_empty())
    }

    fn extract_superclass_simple_name(&self, node: Node<'_>) -> Option<String> {
        let superclass = child_of_kind(node, "superclass")?;
        let ty_node = children(superclass).into_iter().find(|c| {
            matches!(
                c.kind(),
                "type_identifier" | "identifier" | "generic_type" | "scoped_type_identifier"
            )
        })?;
        let simple_node = match ty_node.kind() {
            "generic_type" => children(ty_node)
                .into_iter()
                .find(|c| {
                    matches!(
                        c.kind(),
                        "type_identifier" | "identifier" | "scoped_type_identifier"
                    )
                })
                .and_then(|c| {
                    if c.kind() == "scoped_type_identifier" {
                        children(c)
                            .into_iter()
                            .rfind(|p| matches!(p.kind(), "type_identifier" | "identifier"))
                    } else {
                        Some(c)
                    }
                }),
            "scoped_type_identifier" => children(ty_node)
                .into_iter()
                .rfind(|c| matches!(c.kind(), "type_identifier" | "identifier")),
            _ => Some(ty_node),
        }?;
        let text = self.text(simple_node);
        (!text.is_empty()).then_some(text)
    }

    /// `_handle_class_declaration`, `_handle_interface_declaration` and
    /// `_handle_enum_declaration`: one symbol, then (classes and interfaces
    /// only) the `extends` / `implements` edges, then the body in scope.
    fn type_declaration(&mut self, node: Node<'_>, symbol_type: SymbolType, inheritance: bool) {
        let Some(name) = self.declared_name(node) else {
            return;
        };
        let mut symbol = self.symbol(&name, symbol_type, Scope::Class, node);
        symbol.parent_symbol = self.parent();
        symbol.full_name = Some(self.qualified(&name));
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        let source = symbol.qualified_name();
        self.push_symbol(node, symbol);
        if inheritance {
            self.inheritance(node, &source);
        }
        let super_name = if symbol_type == SymbolType::Class {
            self.extract_superclass_simple_name(node)
        } else {
            None
        };
        self.push_type_params(node);
        if self.enhanced_graph {
            self.class_field_scopes.push(HashMap::new());
        }
        self.type_hierarchy_stack.push((name.clone(), super_name));
        self.visit_in_scope(node, name);
        self.type_hierarchy_stack.pop();
        if self.enhanced_graph {
            self.class_field_scopes.pop();
        }
        self.pop_type_params();
    }

    /// `_extract_inheritance_from_class`. Python quirk: only a bare
    /// `type_identifier` counts — `extends Base<T>`, `implements
    /// Comparable<T>` and `extends a.B` give no edge — and an interface's
    /// `extends` (an `extends_interfaces` node) is not read at all.
    fn inheritance(&mut self, node: Node<'_>, source: &str) {
        let is_iface = node.kind() == "interface_declaration";
        for child in children(node) {
            match child.kind() {
                "superclass" => {
                    let parent_node = children(child).into_iter().find(|g| {
                        matches!(g.kind(), "type_identifier" | "identifier")
                            || (self.enhanced_graph
                                && matches!(g.kind(), "generic_type" | "scoped_type_identifier"))
                    });
                    if let Some(parent_node) = parent_node {
                        let parent = if self.enhanced_graph {
                            self.java_single_receiver_type(parent_node)
                                .unwrap_or_default()
                        } else {
                            self.text(parent_node)
                        };
                        if !parent.is_empty() {
                            let relationship = self.relationship(
                                source.to_owned(),
                                parent,
                                RelationshipType::Inheritance,
                            );
                            self.relationships.push(relationship);
                        }
                    }
                }
                "super_interfaces" => {
                    for list in children(child) {
                        if list.kind() != "type_list" {
                            continue;
                        }
                        for interface in children(list) {
                            let ok = matches!(interface.kind(), "type_identifier" | "identifier")
                                || (self.enhanced_graph
                                    && matches!(
                                        interface.kind(),
                                        "generic_type" | "scoped_type_identifier"
                                    ));
                            if !ok {
                                continue;
                            }
                            let iface_name = if self.enhanced_graph {
                                self.java_single_receiver_type(interface)
                                    .unwrap_or_default()
                            } else {
                                self.text(interface)
                            };
                            if !iface_name.is_empty() {
                                let relationship = self.relationship(
                                    source.to_owned(),
                                    iface_name,
                                    if is_iface {
                                        RelationshipType::Inheritance
                                    } else {
                                        RelationshipType::Implementation
                                    },
                                );
                                self.relationships.push(relationship);
                            }
                        }
                    }
                }
                "extends_interfaces" if self.enhanced_graph => {
                    for list in children(child) {
                        if list.kind() != "type_list" {
                            continue;
                        }
                        for base_iface in children(list) {
                            if let Some(base_name) = self
                                .java_single_receiver_type(base_iface)
                                .filter(|s| !s.is_empty())
                            {
                                let relationship = self.relationship(
                                    source.to_owned(),
                                    base_name,
                                    RelationshipType::Inheritance,
                                );
                                self.relationships.push(relationship);
                            }
                        }
                    }
                }
                _ => {}
            }
        }
    }

    /// `_handle_annotation_declaration`. Python quirk: the symbol has no
    /// parent, full name or source text.
    fn annotation_declaration(&mut self, node: Node<'_>) {
        let Some(name) = self.declared_name(node) else {
            return;
        };
        let symbol = self.symbol(&name, SymbolType::Annotation, Scope::Class, node);
        self.push_symbol(node, symbol);
        if self.enhanced_graph {
            self.class_field_scopes.push(HashMap::new());
        }
        self.type_hierarchy_stack.push((name.clone(), None));
        self.visit_in_scope(node, name);
        self.type_hierarchy_stack.pop();
        if self.enhanced_graph {
            self.class_field_scopes.pop();
        }
    }

    /// `_handle_record_declaration`: a class marked `is_record`, without
    /// inheritance edges (its `implements` is skipped).
    fn record_declaration(&mut self, node: Node<'_>) {
        let Some(name) = self.declared_name(node) else {
            return;
        };
        let mut symbol = self.symbol(&name, SymbolType::Class, Scope::Class, node);
        symbol.parent_symbol = self.parent();
        symbol.full_name = Some(self.qualified(&name));
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        symbol
            .metadata
            .insert("is_record".to_owned(), Value::Bool(true));
        self.push_symbol(node, symbol);
        self.push_type_params(node);
        if self.enhanced_graph {
            let mut fields = HashMap::new();
            if let Some(params) = child_of_kind(node, "formal_parameters") {
                for param in children(params) {
                    if param.kind() == "formal_parameter"
                        && child_of_kind(param, "dimensions").is_none()
                        && let Some(ty) = children(param).into_iter().find(|c| {
                            TYPE_KINDS.contains(&c.kind()) || c.kind() == "scoped_type_identifier"
                        })
                        && let Some(nm) = param
                            .child_by_field_name("name")
                            .or_else(|| child_of_kind(param, "identifier"))
                        && let Some(resolved) = self.java_single_receiver_type(ty)
                    {
                        let var_name = self.text(nm);
                        if !var_name.is_empty() {
                            fields.insert(var_name.clone(), resolved.clone());
                            self.class_fields.push((
                                self.enclosing_type_in_pkg().unwrap_or_else(|| name.clone()),
                                var_name,
                                resolved,
                            ));
                        }
                    }
                }
            }
            self.class_field_scopes.push(fields);
        }
        self.type_hierarchy_stack.push((name.clone(), None));
        self.visit_in_scope(node, name);
        self.type_hierarchy_stack.pop();
        if self.enhanced_graph {
            self.class_field_scopes.pop();
        }
        self.pop_type_params();
    }

    /// `_extract_type_name`: the base name of a type node, or `None`.
    fn type_name(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "type_identifier"
            | "identifier"
            | "boolean_type"
            | "integral_type"
            | "floating_point_type"
            | "void_type" => Some(self.text(node)),
            "generic_type" => child_of_kind(node, "type_identifier").map(|c| self.text(c)),
            "array_type" | "wildcard" => children(node)
                .into_iter()
                .find(|c| matches!(c.kind(), "type_identifier" | "generic_type"))
                .and_then(|c| self.type_name(c)),
            _ => None,
        }
    }

    /// `_extract_generic_type_parameters`: the user types inside the first
    /// `type_arguments` of a `generic_type`, depth first.
    fn generic_parameters(&self, node: Node<'_>) -> Vec<String> {
        let mut out = Vec::new();
        if node.kind() != "generic_type" {
            return out;
        }
        if let Some(arguments) = child_of_kind(node, "type_arguments") {
            for argument in children(arguments) {
                self.collect_user_types(argument, &mut out);
            }
        }
        out
    }

    /// `_collect_user_types_from_type_node`.
    fn collect_user_types(&self, node: Node<'_>, out: &mut Vec<String>) {
        match node.kind() {
            "type_identifier" => {
                let name = self.text(node);
                if !is_builtin_type(&name) {
                    out.push(name);
                }
            }
            "generic_type" => {
                if let Some(base) = self.type_name(node).filter(|b| !is_builtin_type(b)) {
                    out.push(base);
                }
                if let Some(arguments) = child_of_kind(node, "type_arguments") {
                    for argument in children(arguments) {
                        self.collect_user_types(argument, out);
                    }
                }
            }
            "array_type" | "wildcard" => {
                for child in children(node) {
                    if matches!(
                        child.kind(),
                        "type_identifier" | "generic_type" | "array_type"
                    ) {
                        self.collect_user_types(child, out);
                    }
                }
            }
            _ => {}
        }
    }

    /// `_extract_parameter_types`: per `formal_parameter`, the first child
    /// of a type kind, when it yields a name. Python quirk: a varargs
    /// parameter (`spread_parameter`) is not a `formal_parameter`, and a
    /// `scoped_type_identifier` type is skipped past.
    fn parameter_types(&self, parameters: Node<'_>) -> Vec<String> {
        let mut types = Vec::new();
        for parameter in children(parameters) {
            if parameter.kind() != "formal_parameter" {
                continue;
            }
            if let Some(type_node) = children(parameter)
                .into_iter()
                .find(|c| PARAMETER_TYPE_KINDS.contains(&c.kind()))
                && let Some(name) = self.type_name(type_node).filter(|n| !n.is_empty())
            {
                types.push(name);
            }
        }
        types
    }

    fn seed_lexical_formal_params(&mut self, parameters: Node<'_>) {
        for parameter in children(parameters) {
            if parameter.kind() != "formal_parameter"
                || child_of_kind(parameter, "dimensions").is_some()
            {
                continue;
            }
            let ty_node = children(parameter)
                .into_iter()
                .find(|c| TYPE_KINDS.contains(&c.kind()) || c.kind() == "scoped_type_identifier");
            let name_node = parameter
                .child_by_field_name("name")
                .or_else(|| child_of_kind(parameter, "identifier"));
            if let (Some(ty), Some(nm)) = (ty_node, name_node)
                && let Some(resolved) = self.java_single_receiver_type(ty)
            {
                let var_name = self.text(nm);
                if !var_name.is_empty() {
                    self.bind_lexical_var(var_name, resolved);
                }
            }
        }
    }

    fn mark_local_if_type_param(&self, rel: &mut Relationship) {
        if self.enhanced_graph && self.is_type_parameter(&rel.target_symbol) {
            rel.annotations
                .insert("local".to_owned(), Value::Bool(true));
        }
    }

    /// `_handle_method_declaration`.
    #[allow(clippy::too_many_lines)]
    fn method(&mut self, node: Node<'_>) {
        let mut name = None;
        let mut return_type = None;
        let mut return_type_node = None;
        let mut enhanced_ret_node = None;
        let mut is_override = false;
        for child in children(node) {
            match child.kind() {
                "identifier" => name = Some(self.text(child)),
                kind if RETURN_TYPE_KINDS.contains(&kind) => {
                    return_type = self.type_name(child);
                    return_type_node = Some(child);
                    enhanced_ret_node = Some(child);
                }
                "scoped_type_identifier" if self.enhanced_graph => {
                    enhanced_ret_node = Some(child);
                }
                "modifiers" => {
                    for modifier in children(child) {
                        if modifier.kind() == "marker_annotation"
                            && child_of_kind(modifier, "identifier")
                                .is_some_and(|i| self.source.text(i) == "Override")
                        {
                            is_override = true;
                        }
                    }
                }
                _ => {}
            }
        }
        let Some(name) = name.filter(|n| !n.is_empty()) else {
            return;
        };
        let formal_parameters = child_of_kind(node, "formal_parameters");
        let parent = self.parent();
        let qualified = self.qualified(&name);

        let mut symbol = self.symbol(&name, SymbolType::Method, Scope::Function, node);
        symbol.parent_symbol.clone_from(&parent);
        symbol.full_name = Some(qualified.clone());
        symbol.return_type.clone_from(&return_type);
        symbol.parameter_types = formal_parameters
            .map(|p| self.parameter_types(p))
            .unwrap_or_default();
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        if is_override {
            symbol
                .metadata
                .insert("is_override".to_owned(), Value::Bool(true));
        }
        self.push_symbol(node, symbol);

        self.push_type_params(node);
        if self.enhanced_graph
            && let Some(owner_cls) = self.enclosing_type_in_pkg()
        {
            let has_ret_dims = child_of_kind(node, "dimensions").is_some();
            let ret_ty = if has_ret_dims {
                None
            } else {
                enhanced_ret_node.and_then(|n| self.java_single_receiver_type(n))
            };
            self.method_returns.push((owner_cls, name.clone(), ret_ty));
        }

        // `@Override` against the first `inheritance` edge (so far in this
        // file) out of the enclosing scope path. Python quirk: an override
        // of an interface method finds none.
        if is_override
            && let Some(parent) = parent.as_deref().filter(|p| !p.is_empty())
            && let Some(superclass) = self
                .relationships
                .iter()
                .find(|r| {
                    r.relationship_type == RelationshipType::Inheritance
                        && r.source_symbol == parent
                })
                .map(|r| r.target_symbol.clone())
        {
            let mut relationship = self.relationship(
                qualified.clone(),
                format!("{superclass}.{name}"),
                RelationshipType::Overrides,
            );
            relationship.annotations.insert(
                "override_annotation".to_owned(),
                Value::String("@Override".to_owned()),
            );
            self.relationships.push(relationship);
        }

        if let Some(return_type) = return_type
            .as_deref()
            .filter(|t| !t.is_empty() && *t != "void" && !is_builtin_type(t))
        {
            let mut relationship = self.relationship(
                qualified.clone(),
                return_type.to_owned(),
                RelationshipType::References,
            );
            if self.enhanced_graph
                && let Some(rt_node) = return_type_node
            {
                relationship.source_range = Some(self.source.range(rt_node));
            }
            self.mark_local_if_type_param(&mut relationship);
            self.relationships.push(relationship);
        }
        // Python quirk: emitted even when the return type itself is built in
        // (`List<Owner>` references `Owner`).
        if let Some(generic) = child_of_kind(node, "generic_type") {
            for parameter in self.generic_parameters(generic) {
                let mut relationship =
                    self.relationship(qualified.clone(), parameter, RelationshipType::References);
                if self.enhanced_graph {
                    relationship.source_range = Some(self.source.range(generic));
                }
                self.mark_local_if_type_param(&mut relationship);
                self.relationships.push(relationship);
            }
        }
        if self.enhanced_graph {
            self.lexical_var_scopes.push(HashMap::new());
            if let Some(parameters) = formal_parameters {
                self.seed_lexical_formal_params(parameters);
            }
        }
        if let Some(parameters) = formal_parameters {
            self.method_parameters(parameters, &qualified);
        }
        self.visit_in_scope(node, name);
        if self.enhanced_graph {
            self.lexical_var_scopes.pop();
        }
        self.pop_type_params();
    }

    /// `_handle_method_parameters`: a `references` edge per typed formal
    /// parameter — built-in types included, unlike every other edge — and
    /// one per user type in its first generic type.
    fn method_parameters(&mut self, parameters: Node<'_>, method: &str) {
        for parameter in children(parameters) {
            if parameter.kind() != "formal_parameter" {
                continue;
            }
            let mut param_type = None;
            let mut param_name = None;
            for child in children(parameter) {
                if TYPE_KINDS.contains(&child.kind()) {
                    param_type = self.type_name(child);
                } else if child.kind() == "identifier" {
                    param_name = Some(self.text(child));
                }
            }
            if let Some(param_type) = param_type.filter(|t| !t.is_empty()) {
                let mut relationship =
                    self.relationship(method.to_owned(), param_type, RelationshipType::References);
                if self.enhanced_graph {
                    relationship.source_range = Some(self.source.range(parameter));
                }
                relationship
                    .annotations
                    .insert("context".to_owned(), Value::String("parameter".to_owned()));
                relationship.annotations.insert(
                    "param_name".to_owned(),
                    Value::String(
                        param_name
                            .filter(|n| !n.is_empty())
                            .unwrap_or_else(|| "unknown".to_owned()),
                    ),
                );
                self.mark_local_if_type_param(&mut relationship);
                self.relationships.push(relationship);
            }
            if let Some(generic) = child_of_kind(parameter, "generic_type") {
                for generic_type in self.generic_parameters(generic) {
                    let mut relationship = self.relationship(
                        method.to_owned(),
                        generic_type,
                        RelationshipType::References,
                    );
                    if self.enhanced_graph {
                        relationship.source_range = Some(self.source.range(generic));
                    }
                    relationship.annotations.insert(
                        "context".to_owned(),
                        Value::String("generic_parameter".to_owned()),
                    );
                    self.mark_local_if_type_param(&mut relationship);
                    self.relationships.push(relationship);
                }
            }
        }
    }

    /// `_handle_constructor_declaration`: a constructor named after the
    /// innermost scope (the enclosing type), qualified as `Type.Type`; its
    /// body is visited in the scope `<init>` (or `Type` under `enhanced_graph`).
    fn constructor(&mut self, node: Node<'_>) {
        let Some(name) = self.scope.last().cloned() else {
            return;
        };
        let qualified = self.qualified(&name);
        let formal_parameters = child_of_kind(node, "formal_parameters");
        let mut symbol = self.symbol(&name, SymbolType::Constructor, Scope::Function, node);
        symbol.parent_symbol = self.parent();
        symbol.full_name = Some(qualified.clone());
        symbol.parameter_types = formal_parameters
            .map(|p| self.parameter_types(p))
            .unwrap_or_default();
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        self.push_symbol(node, symbol);
        self.push_type_params(node);
        if self.enhanced_graph {
            self.lexical_var_scopes.push(HashMap::new());
            if let Some(parameters) = formal_parameters {
                self.seed_lexical_formal_params(parameters);
                self.method_parameters(parameters, &qualified);
            }
        }
        let body_scope = if self.enhanced_graph {
            name
        } else {
            "<init>".to_owned()
        };
        self.visit_in_scope(node, body_scope);
        if self.enhanced_graph {
            self.lexical_var_scopes.pop();
        }
        self.pop_type_params();
    }

    /// `_handle_compact_constructor_declaration`. Python quirk: no parent,
    /// full name, parameter types or source text (populated under `enhanced_graph`).
    fn compact_constructor(&mut self, node: Node<'_>) {
        let Some(name) = self.scope.last().cloned() else {
            return;
        };
        let mut symbol = self.symbol(&name, SymbolType::Constructor, Scope::Function, node);
        if self.enhanced_graph {
            symbol.parent_symbol = self.parent();
            symbol.full_name = Some(self.qualified(&name));
            symbol.source_text =
                limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        }
        self.push_symbol(node, symbol);
        if self.enhanced_graph {
            self.lexical_var_scopes.push(HashMap::new());
        }
        let body_scope = if self.enhanced_graph {
            name
        } else {
            "<init>".to_owned()
        };
        self.visit_in_scope(node, body_scope);
        if self.enhanced_graph {
            self.lexical_var_scopes.pop();
        }
    }

    /// `_handle_field_declaration`. Python quirk: `int a, b;` is ONE field
    /// named after the LAST declarator.
    fn field(&mut self, node: Node<'_>) {
        let mut field_type = None;
        let mut field_name = None;
        let mut enhanced_field_type_node = None;
        for child in children(node) {
            if TYPE_KINDS.contains(&child.kind()) {
                field_type = self.type_name(child);
                enhanced_field_type_node = Some(child);
            } else if child.kind() == "scoped_type_identifier" && self.enhanced_graph {
                enhanced_field_type_node = Some(child);
            } else if child.kind() == "variable_declarator"
                && let Some(identifier) = child_of_kind(child, "identifier")
            {
                field_name = Some(self.text(identifier));
            }
        }
        if self.enhanced_graph
            && let Some(ty_node) = enhanced_field_type_node
            && let Some(resolved_ft) = self.java_single_receiver_type(ty_node)
            && !self.class_field_scopes.is_empty()
        {
            let mut field_names = Vec::new();
            for child in children(node) {
                if child.kind() == "variable_declarator"
                    && child_of_kind(child, "dimensions").is_none()
                    && let Some(identifier) = child_of_kind(child, "identifier")
                {
                    let fname = self.text(identifier);
                    if !fname.is_empty() {
                        field_names.push(fname);
                    }
                }
            }
            let owner_cls = self.enclosing_type_in_pkg().unwrap_or_default();
            if let Some(fields_scope) = self.class_field_scopes.last_mut() {
                for fname in &field_names {
                    fields_scope.insert(fname.clone(), resolved_ft.clone());
                }
            }
            if !owner_cls.is_empty() {
                for fname in field_names {
                    self.class_fields
                        .push((owner_cls.clone(), fname, resolved_ft.clone()));
                }
            }
        }
        if let Some(field_name) = field_name.filter(|n| !n.is_empty()) {
            let qualified = self.qualified(&field_name);
            let mut symbol = self.symbol(&field_name, SymbolType::Field, Scope::Class, node);
            symbol.parent_symbol = self.parent();
            symbol.full_name = Some(qualified.clone());
            symbol.source_text =
                limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
            self.push_symbol(node, symbol);
            if let Some(field_type) = field_type.filter(|t| !t.is_empty()) {
                self.field_types
                    .insert(field_name.clone(), field_type.clone());
                if !is_builtin_type(&field_type) {
                    let rel_type = self.field_relationship_type(&field_type, node);
                    let mut relationship =
                        self.relationship(qualified.clone(), field_type.clone(), rel_type);
                    self.mark_local_if_type_param(&mut relationship);
                    self.relationships.push(relationship);
                }
                let optional = field_type == "Optional";
                if let Some(type_node) = children(node)
                    .into_iter()
                    .find(|c| TYPE_KINDS.contains(&c.kind()))
                    && type_node.kind() == "generic_type"
                {
                    for parameter in self.generic_parameters(type_node) {
                        let rel_type = if is_builtin_type(&parameter) {
                            RelationshipType::References
                        } else if optional {
                            RelationshipType::Aggregation
                        } else {
                            RelationshipType::Composition
                        };
                        let mut relationship =
                            self.relationship(qualified.clone(), parameter, rel_type);
                        self.mark_local_if_type_param(&mut relationship);
                        self.relationships.push(relationship);
                    }
                }
            }
        }
        self.visit_children(node);
    }

    /// `_determine_field_relationship_type` for a (non-built-in) field type.
    /// The type is already a bare base name, so the generic unwrapping the
    /// Python method starts with never applies.
    fn field_relationship_type(&self, field_type: &str, node: Node<'_>) -> RelationshipType {
        const INTERFACE_HINTS: &[&str] = &[
            "Interface",
            "Service",
            "Repository",
            "Controller",
            "Validator",
        ];
        const BASIC: &[&str] = &[
            "String",
            "Integer",
            "Long",
            "Double",
            "Float",
            "Boolean",
            "Date",
            "LocalDateTime",
            "LocalDate",
            "UUID",
        ];
        if INTERFACE_HINTS.iter().any(|h| field_type.contains(h)) || BASIC.contains(&field_type) {
            return RelationshipType::References;
        }
        // Only the FIRST `modifiers` child is read.
        let nullable = child_of_kind(node, "modifiers").is_some_and(|modifiers| {
            children(modifiers).into_iter().any(|m| {
                m.kind() == "marker_annotation"
                    && child_of_kind(m, "identifier")
                        .is_some_and(|i| self.source.text(i) == "Nullable")
            })
        });
        if field_type.starts_with("Optional") || nullable {
            RelationshipType::Aggregation
        } else {
            RelationshipType::Composition
        }
    }

    /// `_handle_local_variable_declaration`: track each declarator's type,
    /// and a `references` edge per user type.
    fn local_variable(&mut self, node: Node<'_>) {
        if let Some(type_node) = children(node)
            .into_iter()
            .find(|c| TYPE_KINDS.contains(&c.kind()))
            && let Some(variable_type) = self.type_name(type_node).filter(|t| !t.is_empty())
        {
            for declarator in children(node) {
                if declarator.kind() == "variable_declarator" {
                    self.declarator(declarator, &variable_type, type_node);
                }
            }
        } else if self.enhanced_graph {
            let scoped_ty = child_of_kind(node, "scoped_type_identifier")
                .and_then(|t| self.java_single_receiver_type(t));
            let is_var_decl = child_of_kind(node, "type_identifier")
                .is_some_and(|t| self.source.text(t) == "var");
            for declarator in children(node) {
                if declarator.kind() != "variable_declarator"
                    || child_of_kind(declarator, "dimensions").is_some()
                {
                    continue;
                }
                let Some(id) = child_of_kind(declarator, "identifier") else {
                    continue;
                };
                let name = self.text(id);
                if name.is_empty() {
                    continue;
                }
                let inferred = scoped_ty.clone().or_else(|| {
                    is_var_decl.then(|| {
                        declarator
                            .child_by_field_name("value")
                            .map(Self::unwrap_parens)
                            .filter(|v| v.kind() == "object_creation_expression")
                            .and_then(|oc| {
                                oc.child_by_field_name("type")
                                    .and_then(|t| self.java_single_receiver_type(t))
                            })
                    })?
                });
                if let Some(ty) = inferred {
                    self.bind_lexical_var(name, ty);
                }
            }
        }
        self.visit_children(node);
    }

    /// `_handle_variable_declarator_with_type`. Python quirk: the edge's
    /// source is `_get_current_method()`, which qualifies the innermost
    /// scope name AGAIN (`pkg.A.run.run`).
    fn declarator(&mut self, node: Node<'_>, variable_type: &str, type_node: Node<'_>) {
        let Some(identifier) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.text(identifier);
        if name.is_empty() {
            return;
        }
        self.variable_types
            .insert(name.clone(), variable_type.to_owned());
        if self.call_receivers {
            self.scoped_locals
                .insert((self.scope_path(), name.clone()), variable_type.to_owned());
        }
        if self.enhanced_graph && child_of_kind(node, "dimensions").is_none() {
            if let Some(resolved) = self.java_single_receiver_type(type_node) {
                self.bind_lexical_var(name.clone(), resolved);
            } else if variable_type == "var"
                && let Some(oc) = node
                    .child_by_field_name("value")
                    .map(Self::unwrap_parens)
                    .filter(|v| v.kind() == "object_creation_expression")
                && let Some(ty_node) = oc.child_by_field_name("type")
                && let Some(resolved) = self.java_single_receiver_type(ty_node)
            {
                self.bind_lexical_var(name.clone(), resolved);
            }
        }
        let source = if self.enhanced_graph {
            self.scope_or_file()
        } else {
            match self.scope.last() {
                Some(innermost) => self.qualified(innermost),
                None => self.qualified(&name),
            }
        };
        if !is_builtin_type(variable_type) {
            let mut relationship = self.relationship(
                source.clone(),
                variable_type.to_owned(),
                RelationshipType::References,
            );
            if self.enhanced_graph {
                relationship.source_range = Some(self.source.range(type_node));
            }
            self.mark_local_if_type_param(&mut relationship);
            self.relationships.push(relationship);
        }
        if type_node.kind() == "generic_type" {
            for parameter in self.generic_parameters(type_node) {
                let mut relationship =
                    self.relationship(source.clone(), parameter, RelationshipType::References);
                if self.enhanced_graph {
                    relationship.source_range = Some(self.source.range(type_node));
                }
                self.mark_local_if_type_param(&mut relationship);
                self.relationships.push(relationship);
            }
        }
    }

    fn method_invocation(&mut self, node: Node<'_>) {
        if self.enhanced_graph {
            self.method_invocation_enhanced(node);
            return;
        }
        let identifiers: Vec<Node<'_>> = children(node)
            .into_iter()
            .filter(|c| c.kind() == "identifier")
            .collect();
        let (object, method) = match identifiers.as_slice() {
            [] => (None, None),
            [method] => (None, Some(self.text(*method))),
            [object, method, ..] => (Some(self.text(*object)), Some(self.text(*method))),
        };
        if let Some(method) = method.filter(|m| !m.is_empty()) {
            let target = match object.and_then(|o| self.object_type(&o)) {
                Some(object_type) => format!("{object_type}.{method}"),
                None => method,
            };
            let mut relationship =
                self.relationship(self.scope_or_file(), target, RelationshipType::Calls);
            if self.call_receivers {
                for (key, value) in self.receiver(node) {
                    relationship
                        .annotations
                        .insert(key.to_owned(), Value::String(value));
                }
            }
            self.relationships.push(relationship);
        }
        self.visit_children(node);
    }

    #[allow(clippy::too_many_lines)]
    fn method_invocation_enhanced(&mut self, node: Node<'_>) {
        let method_node = node.child_by_field_name("name").or_else(|| {
            children(node)
                .into_iter()
                .rfind(|c| c.kind() == "identifier")
        });
        let Some(method) = method_node.map(|n| self.text(n)).filter(|m| !m.is_empty()) else {
            self.visit_children(node);
            return;
        };
        let mut resolved_ty: Option<String> = None;
        let mut anns: Vec<(&'static str, String)> = Vec::new();
        let mut hint = JavaCallHint::default();
        let raw_obj = node.child_by_field_name("object");
        let target = match raw_obj.map(Self::unwrap_parens) {
            None => {
                anns.push(("receiver", "none".to_owned()));
                method
            }
            Some(obj) => match obj.kind() {
                "this" => {
                    anns.push(("receiver", "this".to_owned()));
                    method
                }
                "super" => {
                    anns.push(("receiver", "super".to_owned()));
                    method
                }
                "identifier" => {
                    let name = self.text(obj);
                    anns.push(("receiver", "name".to_owned()));
                    anns.push(("receiver_name", name.clone()));
                    if let Some(ty) = self
                        .lookup_lexical_var(&name)
                        .or_else(|| self.lookup_class_field(&name))
                        .cloned()
                    {
                        resolved_ty = Some(ty.clone());
                        anns.push(("receiver_type", ty.clone()));
                        format!("{ty}.{method}")
                    } else {
                        format!("{name}.{method}")
                    }
                }
                "field_access" => {
                    let base_obj = obj.child_by_field_name("object").map(Self::unwrap_parens);
                    let field_child = obj.child_by_field_name("field");
                    if field_child.is_some_and(|f| f.kind() == "this") {
                        anns.push(("receiver", "this".to_owned()));
                        if let Some(qual) = base_obj
                            .and_then(|b| self.collect_java_access_chain(b))
                            .filter(|q| !q.is_empty())
                        {
                            resolved_ty = Some(qual.clone());
                            anns.push(("receiver_type", qual.clone()));
                            format!("{qual}.{method}")
                        } else {
                            method
                        }
                    } else if field_child.is_some_and(|f| f.kind() == "super")
                        || children(obj).into_iter().any(|c| c.kind() == "super")
                    {
                        anns.push(("receiver", "super".to_owned()));
                        hint.qualified_super =
                            base_obj.and_then(|b| self.collect_java_access_chain(b));
                        method
                    } else {
                        let path = self.text(obj);
                        anns.push(("receiver", "attribute".to_owned()));
                        anns.push(("receiver_path", path));
                        let fname_opt = field_child
                            .filter(|f| f.kind() == "identifier")
                            .map(|f| self.text(f))
                            .filter(|s| !s.is_empty());
                        if let Some(fname) = fname_opt {
                            match base_obj.map(|b| b.kind()) {
                                Some("this") => {
                                    if let Some(ty) = self.lookup_class_field(&fname).cloned() {
                                        resolved_ty = Some(ty.clone());
                                        anns.push(("receiver_type", ty.clone()));
                                        format!("{ty}.{method}")
                                    } else {
                                        hint.field_recv = Some(JavaFieldRecvHint::This(fname));
                                        method
                                    }
                                }
                                Some("super") => {
                                    hint.field_recv = Some(JavaFieldRecvHint::Super(fname));
                                    method
                                }
                                Some("identifier") => {
                                    let base_name =
                                        base_obj.map(|b| self.text(b)).unwrap_or_default();
                                    if let Some(base_ty) = self
                                        .lookup_lexical_var(&base_name)
                                        .or_else(|| self.lookup_class_field(&base_name))
                                        .cloned()
                                    {
                                        hint.field_recv = Some(JavaFieldRecvHint::TypedObj {
                                            base_type: base_ty,
                                            field: fname,
                                        });
                                    } else if !base_name.is_empty() {
                                        hint.field_recv = Some(JavaFieldRecvHint::IdentObj {
                                            base_ident: base_name,
                                            field: fname,
                                        });
                                    }
                                    method
                                }
                                _ => method,
                            }
                        } else {
                            method
                        }
                    }
                }
                "cast_expression" => {
                    anns.push(("receiver", "cast".to_owned()));
                    let cast_ty = obj
                        .child_by_field_name("type")
                        .or_else(|| {
                            children(obj).into_iter().find(|c| {
                                TYPE_KINDS.contains(&c.kind())
                                    || c.kind() == "scoped_type_identifier"
                            })
                        })
                        .and_then(|t| self.java_single_receiver_type(t));
                    if let Some(ty) = cast_ty {
                        resolved_ty = Some(ty.clone());
                        anns.push(("receiver_type", ty.clone()));
                        format!("{ty}.{method}")
                    } else {
                        method
                    }
                }
                "object_creation_expression" => {
                    anns.push(("receiver", "call".to_owned()));
                    let created_ty = obj
                        .child_by_field_name("type")
                        .or_else(|| {
                            children(obj).into_iter().find(|c| {
                                TYPE_KINDS.contains(&c.kind())
                                    || c.kind() == "scoped_type_identifier"
                            })
                        })
                        .and_then(|t| self.java_single_receiver_type(t));
                    if let Some(ty) = created_ty {
                        resolved_ty = Some(ty.clone());
                        anns.push(("receiver_type", ty.clone()));
                        format!("{ty}.{method}")
                    } else {
                        method
                    }
                }
                "method_invocation" => {
                    anns.push(("receiver", "call".to_owned()));
                    let rng = self.source.range(obj);
                    hint.inner_call_span = Some((
                        rng.start.line,
                        rng.start.column,
                        rng.end.line,
                        rng.end.column,
                    ));
                    method
                }
                "array_access" => {
                    anns.push(("receiver", "subscript".to_owned()));
                    method
                }
                _ => {
                    anns.push(("receiver", "other".to_owned()));
                    method
                }
            },
        };
        let _ = resolved_ty;
        let mut relationship =
            self.relationship(self.scope_or_file(), target, RelationshipType::Calls);
        relationship.source_range = Some(self.source.range(node));
        if self.call_receivers {
            for (key, value) in anns {
                relationship
                    .annotations
                    .insert(key.to_owned(), Value::String(value));
            }
        } else {
            for (key, value) in anns {
                if key == "receiver_type" {
                    relationship
                        .annotations
                        .insert(key.to_owned(), Value::String(value));
                }
            }
        }
        let hint_idx = self.relationships.len();
        if hint.inner_call_span.is_some()
            || hint.field_recv.is_some()
            || hint.qualified_super.is_some()
        {
            self.call_hints.insert(hint_idx, hint);
        }
        self.relationships.push(relationship);
        self.visit_children(node);
    }

    fn collect_java_access_chain(&self, node: Node<'_>) -> Option<String> {
        let unwrapped = Self::unwrap_parens(node);
        match unwrapped.kind() {
            "identifier" | "type_identifier" => {
                let s = self.text(unwrapped);
                (!s.is_empty()).then_some(s)
            }
            "scoped_type_identifier" => {
                let mut parts = Vec::new();
                self.collect_scoped_type_parts(unwrapped, &mut parts);
                (!parts.is_empty()).then(|| parts.join("."))
            }
            "field_access" => {
                let mut parts = Vec::new();
                if let Some(obj) = unwrapped
                    .child_by_field_name("object")
                    .and_then(|o| self.collect_java_access_chain(o))
                {
                    parts.push(obj);
                }
                if let Some(fld) = unwrapped.child_by_field_name("field")
                    && matches!(fld.kind(), "identifier" | "type_identifier")
                {
                    let f = self.text(fld);
                    if !f.is_empty() {
                        parts.push(f);
                    }
                }
                (!parts.is_empty()).then(|| parts.join("."))
            }
            _ => None,
        }
    }

    /// A call's receiver, as annotations: `receiver` is `none` (`m()`),
    /// `this`, `super`, `name` (`x.m()`, with `receiver_name`), `attribute`
    /// (`this.repo.m()`, with `receiver_path`), `call`, `subscript` or
    /// `other`; and `receiver_type` where the receiver is a local of the
    /// enclosing scopes (innermost first) or a field (`x` or `this.x`).
    fn receiver(&self, node: Node<'_>) -> Vec<(&'static str, String)> {
        let Some(object) = node.child_by_field_name("object") else {
            return vec![("receiver", "none".to_owned())];
        };
        let short = |t: &String| t.rsplit('.').next().unwrap_or(t).to_owned();
        match object.kind() {
            "this" => vec![("receiver", "this".to_owned())],
            "super" => vec![("receiver", "super".to_owned())],
            "identifier" => {
                let name = self.text(object);
                let mut out = vec![("receiver", "name".to_owned())];
                if let Some(t) = self
                    .local_type(&name)
                    .or_else(|| self.field_types.get(&name))
                {
                    out.push(("receiver_type", short(t)));
                }
                out.push(("receiver_name", name));
                out
            }
            "field_access" => {
                let path = self.text(object);
                let mut out = vec![("receiver", "attribute".to_owned())];
                if let Some(field) = path.strip_prefix("this.").filter(|f| !f.contains('.'))
                    && let Some(t) = self.field_types.get(field)
                {
                    out.push(("receiver_type", short(t)));
                }
                out.push(("receiver_path", path));
                out
            }
            "method_invocation" | "object_creation_expression" => {
                vec![("receiver", "call".to_owned())]
            }
            "array_access" => vec![("receiver", "subscript".to_owned())],
            _ => vec![("receiver", "other".to_owned())],
        }
    }

    /// The type of the local `name` of the enclosing scopes, innermost first.
    fn local_type(&self, name: &str) -> Option<&String> {
        (0..=self.scope.len()).rev().find_map(|depth| {
            self.scoped_locals
                .get(&(self.scope[..depth].join("."), name.to_owned()))
        })
    }

    /// `_resolve_object_type`: a field's type, else a local's (the
    /// parameter table Python consults third is never filled).
    fn object_type(&self, object: &str) -> Option<String> {
        self.field_types
            .get(object)
            .or_else(|| self.variable_types.get(object))
            .map(|t| t.rsplit('.').next().unwrap_or(t).to_owned())
    }

    /// `_handle_object_creation`: a `creates` edge (confidence 0.95) to the
    /// instantiated type. Python quirk: only a bare `type_identifier` —
    /// `new ArrayList<>()` and `new a.B()` create nothing.
    fn object_creation(&mut self, node: Node<'_>) {
        let mut type_name: Option<String> = None;
        if let Some(type_node) = children(node)
            .into_iter()
            .find(|c| matches!(c.kind(), "type_identifier" | "identifier"))
        {
            type_name = Some(self.text(type_node));
        } else if self.enhanced_graph
            && let Some(type_node) = children(node)
                .into_iter()
                .find(|c| matches!(c.kind(), "generic_type" | "scoped_type_identifier"))
        {
            let mut parts = Vec::new();
            self.collect_scoped_type_parts(type_node, &mut parts);
            if !parts.is_empty() {
                type_name = Some(parts.join("."));
            }
        }
        if let Some(type_name) = type_name.filter(|t| !t.is_empty()) {
            let mut relationship =
                self.relationship(self.scope_or_file(), type_name, RelationshipType::Creates);
            relationship.confidence = 0.95;
            if self.enhanced_graph {
                relationship.source_range = Some(self.source.range(node));
            }
            relationship
                .annotations
                .insert("creation_type".to_owned(), Value::String("new".to_owned()));
            self.relationships.push(relationship);
        }
        let has_anon_body = self.enhanced_graph && child_of_kind(node, "class_body").is_some();
        if has_anon_body {
            self.class_field_scopes.push(HashMap::new());
        }
        self.visit_children(node);
        if has_anon_body {
            self.class_field_scopes.pop();
        }
    }

    fn explicit_constructor_invocation(&mut self, node: Node<'_>) {
        let ctor_node = node.child_by_field_name("constructor").or_else(|| {
            children(node)
                .into_iter()
                .find(|c| matches!(c.kind(), "this" | "super"))
        });
        let Some(ctor_node) = ctor_node else {
            self.visit_children(node);
            return;
        };
        let kind = ctor_node.kind();
        let target = match kind {
            "this" => self
                .type_hierarchy_stack
                .last()
                .map(|(cls, _)| format!("{cls}.{cls}")),
            "super" => self.type_hierarchy_stack.last().map(|(_, sup)| {
                let base = sup.as_deref().unwrap_or("Object");
                format!("{base}.{base}")
            }),
            _ => None,
        };
        if let Some(target) = target {
            let mut relationship =
                self.relationship(self.scope_or_file(), target, RelationshipType::Calls);
            relationship.source_range = Some(self.source.range(node));
            if self.call_receivers {
                relationship
                    .annotations
                    .insert("receiver".to_owned(), Value::String(kind.to_owned()));
            }
            self.relationships.push(relationship);
        }
        self.visit_children(node);
    }
}

/// `_extract_defines_relationships`: a `defines` edge from each class or
/// interface to every METHOD and FIELD whose parent is its full name (or,
/// when that finds none, its bare name). Constructors are `constructor`
/// symbols and get none; enums, records-as-enums and annotations define
/// nothing.
fn defines_relationships(
    symbols: &[Symbol],
    symbol_modifiers: &HashMap<usize, Vec<&'static str>>,
    enhanced_graph: bool,
    file_path: &str,
) -> Vec<Relationship> {
    let mut by_parent: HashMap<&str, Vec<(usize, &Symbol)>> = HashMap::new();
    for (idx, symbol) in symbols.iter().enumerate() {
        if let Some(parent) = symbol.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
            by_parent.entry(parent).or_default().push((idx, symbol));
        }
    }
    let mut relationships = Vec::new();
    for container in symbols {
        if !matches!(
            container.symbol_type,
            SymbolType::Class | SymbolType::Interface
        ) {
            continue;
        }
        let full_name = container.full_name.as_deref().unwrap_or_default();
        let members = by_parent
            .get(full_name)
            .filter(|m| !m.is_empty())
            .or_else(|| by_parent.get(container.name.as_str()))
            .map(Vec::as_slice)
            .unwrap_or_default();
        for &(member_idx, member) in members {
            if !matches!(member.symbol_type, SymbolType::Method | SymbolType::Field) {
                continue;
            }
            let is_method = member.symbol_type == SymbolType::Method;
            let member_type = member_type(member);
            let params = if is_method {
                member.parameter_types.join(", ")
            } else {
                String::new()
            };
            let member_full = member.full_name.clone().unwrap_or_default();
            let target = if member_type == "constructor" {
                format!("{full_name}.<init>({params})")
            } else if members
                .iter()
                .filter(|(_, m)| m.symbol_type == SymbolType::Method && m.name == member.name)
                .count()
                > 1
            {
                // Python quirk: a FIELD sharing its name with two methods is
                // "overloaded" too, and gets `name()`.
                format!("{member_full}({params})")
            } else {
                member_full
            };
            let mods = if enhanced_graph {
                symbol_modifiers
                    .get(&member_idx)
                    .cloned()
                    .unwrap_or_default()
            } else {
                modifiers(member)
            };
            let has = |m: &str| mods.contains(&m);
            let visibility = if has("public") {
                "public"
            } else if has("private") {
                "private"
            } else if has("protected") {
                "protected"
            } else {
                "package"
            };
            let mut annotations = Map::new();
            annotations.insert(
                "member_type".to_owned(),
                Value::String(member_type.to_owned()),
            );
            annotations.insert("is_static".to_owned(), Value::Bool(has("static")));
            annotations.insert("is_abstract".to_owned(), Value::Bool(has("abstract")));
            annotations.insert(
                "visibility".to_owned(),
                Value::String(visibility.to_owned()),
            );
            if is_method {
                annotations.insert(
                    "parameter_types".to_owned(),
                    Value::Array(
                        member
                            .parameter_types
                            .iter()
                            .cloned()
                            .map(Value::String)
                            .collect(),
                    ),
                );
                annotations.insert(
                    "signature".to_owned(),
                    Value::String(format!("{}({params})", member.name)),
                );
            }
            let mut relationship =
                Relationship::new(full_name, target, RelationshipType::Defines, file_path);
            relationship.target_file = Some(file_path.to_owned());
            relationship.annotations = annotations;
            relationships.push(relationship);
        }
    }
    relationships
}

/// `_get_member_type`. Python quirk: a METHOD is a "constructor" when its
/// name equals its parent or its full name contains `<init>` — a method of
/// a local class declared inside a constructor.
fn member_type(symbol: &Symbol) -> &'static str {
    match symbol.symbol_type {
        SymbolType::Field => "field",
        SymbolType::Method => {
            if symbol.parent_symbol.as_deref() == Some(symbol.name.as_str())
                || symbol
                    .full_name
                    .as_deref()
                    .is_some_and(|f| f.contains("<init>"))
            {
                "constructor"
            } else {
                "method"
            }
        }
        _ => "unknown",
    }
}

/// `_extract_modifiers`: the modifier keywords found as SUBSTRINGS of the
/// lower-cased first line of the source text. Python quirk: a member whose
/// first line is an annotation has none; `publicKey` reads as `public`.
fn modifiers(symbol: &Symbol) -> Vec<&'static str> {
    const KEYWORDS: &[&str] = &[
        "public",
        "private",
        "protected",
        "static",
        "final",
        "abstract",
        "synchronized",
        "native",
        "transient",
        "volatile",
    ];
    let Some(text) = symbol.source_text.as_deref().filter(|t| !t.is_empty()) else {
        return Vec::new();
    };
    let first = text.split('\n').next().unwrap_or_default().to_lowercase();
    KEYWORDS
        .iter()
        .copied()
        .filter(|k| first.contains(k))
        .collect()
}
