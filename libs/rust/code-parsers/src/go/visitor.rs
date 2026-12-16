//! One Go file: the Python `GoVisitorParser.parse_file`.
//!
//! Every rule here is the Python visitor's, quirks included, because the
//! graph gate compares this output with the Python output field by field.
//! Each quirk the port keeps on purpose is marked "Python quirk". Node kinds
//! are the `tree-sitter-go` 0.25 grammar's, which is the grammar
//! `tree_sitter_language_pack` 1.16.1 ships (`dot`, `var_spec_list`,
//! `statement_list`, `method_elem` and `type_elem` all exist in both).

use super::{BUILTIN_FUNCTIONS, BUILTIN_TYPES};
use crate::limits;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use indexmap::{IndexMap, IndexSet};
use serde_json::{Map, Value};
use std::collections::{HashMap, HashSet};
use std::fmt::Write as _;
use tree_sitter::Node;

/// Type node kinds a parameter or result declaration may hold.
const PARAM_TYPE_KINDS: &[&str] = &[
    "type_identifier",
    "pointer_type",
    "qualified_type",
    "slice_type",
    "map_type",
    "channel_type",
    "array_type",
    "function_type",
    "interface_type",
    "struct_type",
];

/// What a method's simple (unparenthesised) result may be. Python quirk:
/// `function_type`, `interface_type`, `struct_type` and `generic_type` are
/// not in the list, so such results give no return type.
const SIMPLE_RESULT_KINDS: &[&str] = &[
    "type_identifier",
    "pointer_type",
    "qualified_type",
    "slice_type",
    "map_type",
    "channel_type",
    "array_type",
];

/// What an interface method's simple result may be.
const METHOD_ELEM_RESULT_KINDS: &[&str] = &[
    "type_identifier",
    "pointer_type",
    "qualified_type",
    "slice_type",
    "map_type",
    "channel_type",
    "array_type",
    "function_type",
];

/// The underlying type of a type alias (`type A = B`).
const ALIAS_TARGET_KINDS: &[&str] = &[
    "type_identifier",
    "qualified_type",
    "pointer_type",
    "slice_type",
    "map_type",
];

/// The underlying type of a named type (`type A B`) after its name.
const NAMED_UNDERLYING_KINDS: &[&str] = &[
    "qualified_type",
    "pointer_type",
    "slice_type",
    "map_type",
    "struct_type",
    "interface_type",
    "function_type",
    "channel_type",
    "array_type",
];

/// A `(name, type)` pair, as Python's parameter tuples.
type Pair = (String, String);

/// Parse one Go source into the per-file result (test helper).
#[cfg(test)]
pub(super) fn parse_source(file_path: &str, source: &str) -> ParseResult {
    parse_source_with(file_path, source, false)
}

/// Per-file Go parse output together with AST-extracted type tables so
/// `mod.rs` links without re-parsing type strings.
pub(super) struct ParsedGoFile {
    pub result: ParseResult,
    pub package_name: Option<String>,
    pub build_ignored: bool,
    pub func_returns: HashMap<String, String>,
    pub method_returns: HashMap<(String, String), String>,
    pub struct_fields: HashMap<(String, String), String>,
    pub fn_sig_types: HashMap<String, Vec<String>>,
}

/// Parse one Go source (already decoded as Python decodes it) into the
/// per-file result with opt-in `enhanced_graph` (test helper).
#[cfg(test)]
pub(super) fn parse_source_with(
    file_path: &str,
    source: &str,
    enhanced_graph: bool,
) -> ParseResult {
    parse_source_with_facts(file_path, source, enhanced_graph).result
}

pub(super) fn parse_source_with_facts(
    file_path: &str,
    source: &str,
    enhanced_graph: bool,
) -> ParsedGoFile {
    let mut parser = tree_sitter::Parser::new();
    let language: tree_sitter::Language = tree_sitter_go::LANGUAGE.into();
    if parser.set_language(&language).is_err() {
        return ParsedGoFile {
            result: failed(file_path, "Tree-sitter Go parser not available"),
            package_name: None,
            build_ignored: super::is_go_ignored_filename(file_path),
            func_returns: HashMap::new(),
            method_returns: HashMap::new(),
            struct_fields: HashMap::new(),
            fn_sig_types: HashMap::new(),
        };
    }
    let Some(tree) = parser.parse(source, None) else {
        return ParsedGoFile {
            result: failed(file_path, "Tree-sitter Go parser returned no tree"),
            package_name: None,
            build_ignored: super::is_go_ignored_filename(file_path),
            func_returns: HashMap::new(),
            method_returns: HashMap::new(),
            struct_fields: HashMap::new(),
            fn_sig_types: HashMap::new(),
        };
    };
    if limits::too_deep(tree.root_node()) {
        return ParsedGoFile {
            result: failed(file_path, limits::RECURSION_ERROR),
            package_name: None,
            build_ignored: super::is_go_ignored_filename(file_path),
            func_returns: HashMap::new(),
            method_returns: HashMap::new(),
            struct_fields: HashMap::new(),
            fn_sig_types: HashMap::new(),
        };
    }
    let mut visitor = Visitor::new(file_path, source);
    visitor.enhanced_graph = enhanced_graph;
    visitor.visit_top_level(tree.root_node());
    visitor.link_same_file_methods();
    ParsedGoFile {
        result: ParseResult {
            imports: visitor.imports.values().cloned().collect(),
            symbols: visitor.symbols,
            relationships: visitor.relationships,
            ..ParseResult::new(file_path, "go")
        },
        package_name: visitor.package_name,
        build_ignored: visitor.build_ignored,
        func_returns: visitor.func_returns,
        method_returns: visitor.method_returns,
        struct_fields: visitor.field_types_by_owner.into_iter().collect(),
        fn_sig_types: visitor.fn_sig_types,
    }
}

/// A result that carries only an error, as every Python failure path builds.
pub(super) fn failed(file_path: &str, error: impl Into<String>) -> ParseResult {
    let mut result = ParseResult::new(file_path, "go");
    result.errors.push(error.into());
    result
}

/// Per-file visitor state (the Python parser's `_current_*` / `_file_*`).
struct Visitor<'s> {
    file: &'s str,
    source: &'s str,
    /// `Path(file).stem`: the source of every `imports` edge.
    stem: String,
    symbols: Vec<Symbol>,
    relationships: Vec<Relationship>,
    /// Short name → import path. A later import with the same short name
    /// replaces the value in place, as a Python dict assignment does.
    imports: IndexMap<String, String>,
    /// Receiver type → method names, in first-seen order.
    method_receivers: IndexMap<String, IndexSet<String>>,
    /// Types (struct, interface, enum group, alias) this file defines.
    type_names: HashSet<String>,
    init_counter: u32,
    enhanced_graph: bool,
    local_var_types: IndexMap<String, String>,
    local_iterable_elems: IndexMap<String, String>,
    local_var_call_sources: IndexMap<String, String>,
    field_types_by_owner: IndexMap<(String, String), String>,
    field_iterable_elems: IndexMap<(String, String), String>,
    func_returns: HashMap<String, String>,
    method_returns: HashMap<(String, String), String>,
    fn_sig_types: HashMap<String, Vec<String>>,
    current_struct_type_params: HashSet<String>,
    local_bound_names: HashSet<String>,
    package_name: Option<String>,
    build_ignored: bool,
}

impl<'s> Visitor<'s> {
    fn new(file: &'s str, source: &'s str) -> Self {
        let stem = std::path::Path::new(file)
            .file_stem()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_default();
        Self {
            file,
            source,
            stem,
            symbols: Vec::new(),
            relationships: Vec::new(),
            imports: IndexMap::new(),
            method_receivers: IndexMap::new(),
            type_names: HashSet::new(),
            init_counter: 0,
            enhanced_graph: false,
            local_var_types: IndexMap::new(),
            local_iterable_elems: IndexMap::new(),
            local_var_call_sources: IndexMap::new(),
            field_types_by_owner: IndexMap::new(),
            field_iterable_elems: IndexMap::new(),
            func_returns: HashMap::new(),
            method_returns: HashMap::new(),
            fn_sig_types: HashMap::new(),
            current_struct_type_params: HashSet::new(),
            local_bound_names: HashSet::new(),
            package_name: None,
            build_ignored: super::is_go_ignored_filename(file),
        }
    }

    fn text(&self, node: Node<'_>) -> &'s str {
        crate::visit_support::raw_node_text(self.source, node)
    }

    fn ident(&self, node: Node<'_>) -> Option<&'s str> {
        crate::visit_support::ident(self.source, node)
    }

    fn kept_display(&self, node: Node<'_>) -> Option<String> {
        crate::visit_support::display_text(self.source, node).into_kept()
    }

    fn text_of(&self, node: Option<Node<'_>>) -> &'s str {
        node.map_or("", |n| self.text(n))
    }

    fn symbol(&self, name: &str, symbol_type: SymbolType, scope: Scope, node: Node<'_>) -> Symbol {
        Symbol::new(name, symbol_type, scope, range_of(node), self.file)
    }

    /// `_make_relationship`: the target file is always this file, and a
    /// relationship without a node sits at `1:0-1:0`.
    fn relate(
        &mut self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        node: Option<Node<'_>>,
        annotations: Map<String, Value>,
    ) {
        let mut relationship = Relationship::new(source, target, rel_type, self.file);
        relationship.target_file = if self.enhanced_graph
            && annotations.get("local").and_then(Value::as_bool) == Some(true)
        {
            None
        } else {
            Some(self.file.to_owned())
        };
        relationship.source_range = Some(node.map_or(Range::new(1, 0, 1, 0), range_of));
        relationship.annotations = annotations;
        self.relationships.push(relationship);
    }

    fn comments_require_ignore_tag(
        comments: &[(&str, usize, usize)],
        pkg_row: Option<usize>,
    ) -> bool {
        let plus_build_limit = match pkg_row {
            Some(prow) => {
                let mut cutoff = prow;
                let mut limit = comments.len();
                for &(_, start_row, end_row) in comments.iter().rev() {
                    if end_row + 1 >= cutoff {
                        cutoff = start_row;
                        limit -= 1;
                    } else {
                        break;
                    }
                }
                limit
            }
            None => comments.len(),
        };

        let mut has_go_build = false;
        let mut go_build_val = BuildTruth::True;
        let mut has_plus_build = false;
        let mut plus_build_val = BuildTruth::True;

        for (idx, &(text, _, _)) in comments.iter().enumerate() {
            let Some(after_slashes) = text.strip_prefix("//") else {
                continue;
            };
            if let Some(rest) = after_slashes.strip_prefix("go:build")
                && (rest.is_empty() || rest.starts_with([' ', '\t']))
            {
                has_go_build = true;
                let line_val = eval_go_build_expr(rest).unwrap_or(BuildTruth::Unknown);
                go_build_val = go_build_val.and(line_val);
                continue;
            }
            if idx < plus_build_limit {
                let trimmed = after_slashes.trim_start_matches([' ', '\t']);
                if let Some(rest) = trimmed.strip_prefix("+build")
                    && rest.starts_with([' ', '\t'])
                {
                    has_plus_build = true;
                    plus_build_val = plus_build_val.and(eval_plus_build_line(rest));
                }
            }
        }

        if has_go_build {
            go_build_val == BuildTruth::False
        } else if has_plus_build {
            plus_build_val == BuildTruth::False
        } else {
            false
        }
    }

    fn visit_top_level(&mut self, root: Node<'_>) {
        let mut saw_package = false;
        let mut pkg_row = None;
        let mut pre_pkg_comments = Vec::new();
        for child in children(root) {
            match child.kind() {
                "comment" if !saw_package => {
                    pre_pkg_comments.push((
                        self.text(child),
                        child.start_position().row,
                        child.end_position().row,
                    ));
                }
                "package_clause" => {
                    saw_package = true;
                    pkg_row = Some(child.start_position().row);
                    if let Some(id) = child_of_kind(child, "package_identifier") {
                        self.package_name = Some(self.text(id).to_owned());
                    }
                }
                "import_declaration" => self.import_declaration(child),
                "type_declaration" => self.type_declaration(child),
                "function_declaration" => self.function_declaration(child),
                "method_declaration" => self.method_declaration(child),
                "const_declaration" => self.const_declaration(child),
                "var_declaration" => self.var_declaration(child),
                _ => {}
            }
        }
        if !self.build_ignored && Self::comments_require_ignore_tag(&pre_pkg_comments, pkg_row) {
            self.build_ignored = true;
        }
    }

    /// `_get_preceding_comment`: the previous named sibling, if a comment.
    fn preceding_comment(&self, node: Node<'_>) -> Option<String> {
        let previous = node.prev_named_sibling()?;
        if previous.kind() != "comment" {
            return None;
        }
        let text = self.text(previous);
        if let Some(rest) = text.strip_prefix("//") {
            return Some(py_strip(rest).to_owned());
        }
        if text.starts_with("/*") && text.ends_with("*/") && text.len() >= 4 {
            return Some(py_strip(&text[2..text.len() - 2]).to_owned());
        }
        None
    }

    // ---- imports -----------------------------------------------------

    fn import_declaration(&mut self, node: Node<'_>) {
        if let Some(list) = child_of_kind(node, "import_spec_list") {
            for spec in children_of_kind(list, "import_spec") {
                self.import_spec(spec);
            }
        } else if let Some(spec) = child_of_kind(node, "import_spec") {
            self.import_spec(spec);
        }
    }

    fn import_spec(&mut self, node: Node<'_>) {
        // Python quirk: a raw-string import path (`import \`fmt\``) is skipped.
        let Some(path_node) = child_of_kind(node, "interpreted_string_literal") else {
            return;
        };
        let import_path = self.text(path_node).trim_matches('"').to_owned();
        let alias = child_of_kind(node, "package_identifier");
        // Python quirk: the grammar wraps `.` in a `dot` node, so this never
        // matches and a dot import is recorded under its last path segment.
        let dot = child_of_kind(node, ".");
        let blank = child_of_kind(node, "blank_identifier");
        let short_name = if let Some(alias) = alias {
            self.text(alias).to_owned()
        } else if dot.is_some() {
            ".".to_owned()
        } else if blank.is_some() {
            "_".to_owned()
        } else {
            import_path
                .rsplit_once('/')
                .map_or(import_path.as_str(), |(_, last)| last)
                .to_owned()
        };
        self.imports.insert(short_name.clone(), import_path.clone());
        let mut annotations = Map::new();
        annotations.insert(
            "alias".to_owned(),
            if alias.is_some() {
                Value::String(short_name)
            } else {
                Value::Null
            },
        );
        annotations.insert("is_dot".to_owned(), Value::Bool(dot.is_some()));
        annotations.insert("is_blank".to_owned(), Value::Bool(blank.is_some()));
        let stem = self.stem.clone();
        self.relate(
            &stem,
            &import_path,
            RelationshipType::Imports,
            Some(node),
            annotations,
        );
    }

    // ---- type declarations ------------------------------------------

    fn type_declaration(&mut self, node: Node<'_>) {
        for child in children(node) {
            match child.kind() {
                "type_spec" => self.type_spec(child, node),
                "type_alias" => self.type_alias(child, node),
                _ => {}
            }
        }
    }

    fn type_spec(&mut self, spec: Node<'_>, decl: Node<'_>) {
        let Some(name_node) = child_of_kind(spec, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        if let Some(struct_node) = child_of_kind(spec, "struct_type") {
            self.struct_type(name, spec, struct_node, decl);
        } else if let Some(iface_node) = child_of_kind(spec, "interface_type") {
            self.interface_type(name, spec, iface_node, decl);
        } else {
            self.named_type(name, spec, decl);
        }
    }

    /// The STRUCT / INTERFACE symbol both share. Python quirk: the range,
    /// source text and docstring are the whole `type_declaration`'s, so every
    /// spec of a grouped `type ( … )` carries the group's.
    fn type_symbol(
        &mut self,
        name: &str,
        symbol_type: SymbolType,
        keyword: &str,
        spec: Node<'_>,
        decl: Node<'_>,
    ) {
        let type_params = self.type_parameters(spec);
        let mut signature = format!("type {name}");
        if !type_params.is_empty() {
            let _ = write!(signature, "[{}]", join_pairs(&type_params));
        }
        signature.push(' ');
        signature.push_str(keyword);
        let mut symbol = self.symbol(name, symbol_type, Scope::Global, decl);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(visibility(name).to_owned());
        symbol.docstring = self.preceding_comment(decl);
        symbol.source_text = limits::kept_str(self.text(decl));
        symbol.signature = Some(signature);
        if !type_params.is_empty() {
            symbol
                .metadata
                .insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        self.symbols.push(symbol);
        self.type_names.insert(name.to_owned());
    }

    fn struct_type(&mut self, name: &str, spec: Node<'_>, struct_node: Node<'_>, decl: Node<'_>) {
        self.type_symbol(name, SymbolType::Struct, "struct", spec, decl);
        let saved_tparams = std::mem::take(&mut self.current_struct_type_params);
        if self.enhanced_graph {
            self.current_struct_type_params = self
                .type_parameters(spec)
                .into_iter()
                .map(|(n, _)| n)
                .collect();
        }
        if let Some(list) = child_of_kind(struct_node, "field_declaration_list") {
            for field in children_of_kind(list, "field_declaration") {
                self.struct_field(name, field);
            }
        }
        self.current_struct_type_params = saved_tparams;
    }

    fn collect_named_field_types(
        &self,
        node: Node<'_>,
        under_ptr: bool,
        out: &mut Vec<(String, bool)>,
    ) {
        match node.kind() {
            "type_identifier" => {
                let t = self.text(node);
                if !t.is_empty()
                    && !BUILTIN_TYPES.contains(&t)
                    && !self.current_struct_type_params.contains(t)
                {
                    out.push((t.to_owned(), under_ptr));
                }
            }
            "qualified_type" => {
                let pkg = child_of_kind(node, "package_identifier").map_or("", |n| self.text(n));
                let name = child_of_kind(node, "type_identifier").map_or("", |n| self.text(n));
                if !pkg.is_empty() && !name.is_empty() && !BUILTIN_TYPES.contains(&name) {
                    out.push((format!("{pkg}.{name}"), under_ptr));
                }
            }
            "pointer_type" => {
                for ch in children(node) {
                    self.collect_named_field_types(ch, true, out);
                }
            }
            "slice_type" | "channel_type" | "generic_type" | "type_arguments" => {
                for ch in children(node) {
                    self.collect_named_field_types(ch, under_ptr, out);
                }
            }
            "array_type" | "map_type" => {
                for ch in children(node) {
                    if PARAM_TYPE_KINDS.contains(&ch.kind()) || ch.kind() == "generic_type" {
                        self.collect_named_field_types(ch, under_ptr, out);
                    }
                }
            }
            _ => {}
        }
    }

    fn emit_struct_field_types(
        &mut self,
        struct_name: &str,
        field: Node<'_>,
        field_type: &str,
        field_type_node: Option<Node<'_>>,
        is_pointer: bool,
    ) {
        if self.enhanced_graph {
            if let Some(ty_node) = field_type_node {
                let mut targets = Vec::new();
                self.collect_named_field_types(ty_node, false, &mut targets);
                let mut seen = HashSet::new();
                for (target_name, under_ptr) in targets {
                    let rel_type = if under_ptr || is_pointer {
                        RelationshipType::Aggregation
                    } else {
                        RelationshipType::Composition
                    };
                    if seen.insert((target_name.clone(), rel_type)) {
                        self.relate(struct_name, &target_name, rel_type, Some(field), Map::new());
                    }
                }
            }
        } else {
            let base = strip_pointer_slice(field_type);
            if !base.is_empty() && !BUILTIN_TYPES.contains(&base) {
                let rel_type = if is_pointer {
                    RelationshipType::Aggregation
                } else {
                    RelationshipType::Composition
                };
                self.relate(struct_name, base, rel_type, Some(field), Map::new());
            }
        }
    }

    fn struct_field(&mut self, struct_name: &str, field: Node<'_>) {
        // Python quirk: `a, b int` records only `a`.
        if let Some(field_id) = child_of_kind(field, "field_identifier") {
            let field_name = self.text(field_id);
            let field_type_node = children(field)
                .into_iter()
                .find(|c| PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type");
            let field_type = if self.enhanced_graph {
                field_type_node.map_or("", |c| self.text(c))
            } else {
                children(field)
                    .into_iter()
                    .find(|c| PARAM_TYPE_KINDS.contains(&c.kind()))
                    .map_or("", |c| self.text(c))
            };
            let is_pointer = child_of_kind(field, "pointer_type").is_some();
            let tag = child_of_kind(field, "raw_string_literal")
                .or_else(|| child_of_kind(field, "interpreted_string_literal"))
                .map(|t| self.text(t).trim_matches(['`', '"']).to_owned());
            let full_name = format!("{struct_name}.{field_name}");
            let mut symbol = self.symbol(field_name, SymbolType::Field, Scope::Class, field);
            symbol.parent_symbol = Some(struct_name.to_owned());
            symbol.full_name = Some(full_name.clone());
            symbol.visibility = Some(visibility(field_name).to_owned());
            symbol.source_text = limits::kept_str(self.text(field));
            symbol.metadata.insert(
                "field_type".to_owned(),
                Value::String(field_type.to_owned()),
            );
            symbol
                .metadata
                .insert("is_pointer".to_owned(), Value::Bool(is_pointer));
            symbol.metadata.insert(
                "struct_tag".to_owned(),
                tag.map_or(Value::Null, Value::String),
            );
            self.symbols.push(symbol);
            if self.enhanced_graph
                && let Some(ty_node) = field_type_node
            {
                if let Some(clean_ft) = self.go_receiver_type_node(ty_node) {
                    self.field_types_by_owner
                        .insert((struct_name.to_owned(), field_name.to_owned()), clean_ft);
                }
                if let Some(elem_ft) = self.go_iterable_elem_type_node(ty_node) {
                    self.field_iterable_elems
                        .insert((struct_name.to_owned(), field_name.to_owned()), elem_ft);
                }
            }
            self.relate(
                struct_name,
                &full_name,
                RelationshipType::Defines,
                Some(field),
                member_type("field"),
            );
            self.emit_struct_field_types(
                struct_name,
                field,
                field_type,
                field_type_node,
                is_pointer,
            );
            return;
        }
        let type_node = child_of_kind(field, "type_identifier")
            .or_else(|| child_of_kind(field, "qualified_type"))
            .or_else(|| child_of_kind(field, "pointer_type"));
        let Some(embed) = type_node.and_then(|t| self.embedded_name(t)) else {
            return;
        };
        let full_name = format!("{struct_name}.{embed}");
        let mut symbol = self.symbol(embed, SymbolType::Field, Scope::Class, field);
        symbol.parent_symbol = Some(struct_name.to_owned());
        symbol.full_name = Some(full_name.clone());
        symbol.visibility = Some(visibility(embed).to_owned());
        symbol.source_text = limits::kept_str(self.text(field));
        symbol
            .metadata
            .insert("is_embedded".to_owned(), Value::Bool(true));
        self.symbols.push(symbol);
        let mut embedding = Map::new();
        embedding.insert("is_embedding".to_owned(), Value::Bool(true));
        self.relate(
            struct_name,
            embed,
            RelationshipType::Composition,
            Some(field),
            embedding,
        );
        self.relate(
            struct_name,
            &full_name,
            RelationshipType::Defines,
            Some(field),
            member_type("embedded_field"),
        );
    }

    /// `_extract_embedded_name`: `io.Reader` and `*Base` embed as `Reader`
    /// and `Base`.
    fn embedded_name(&self, type_node: Node<'_>) -> Option<&'s str> {
        match type_node.kind() {
            "type_identifier" => Some(self.text(type_node)),
            "qualified_type" | "pointer_type" => {
                child_of_kind(type_node, "type_identifier").map(|t| self.text(t))
            }
            _ => None,
        }
    }

    fn interface_type(&mut self, name: &str, spec: Node<'_>, iface: Node<'_>, decl: Node<'_>) {
        self.type_symbol(name, SymbolType::Interface, "interface", spec, decl);
        for child in children(iface) {
            match child.kind() {
                "method_elem" => self.interface_method(name, child),
                "type_elem" => {
                    let qualified = child_of_kind(child, "qualified_type");
                    let type_id = child_of_kind(child, "type_identifier");
                    let Some(embedded) = qualified.or(type_id).map(|n| self.text(n)) else {
                        continue;
                    };
                    let mut annotations = Map::new();
                    annotations.insert("is_interface_embedding".to_owned(), Value::Bool(true));
                    self.relate(
                        name,
                        embedded,
                        RelationshipType::Inheritance,
                        Some(child),
                        annotations,
                    );
                }
                _ => {}
            }
        }
    }

    fn interface_method(&mut self, iface_name: &str, elem: Node<'_>) {
        let Some(name_node) = child_of_kind(elem, "field_identifier") else {
            return;
        };
        let method_name = self.text(name_node);
        let params = self.parameters(child_of_kind(elem, "parameter_list"));
        // Python quirk: a parenthesised result list is skipped, so only a
        // simple result type is recorded.
        let mut past_params = false;
        let mut return_types = Vec::new();
        for child in children(elem) {
            if child.kind() == "parameter_list" {
                past_params = true;
            } else if past_params && METHOD_ELEM_RESULT_KINDS.contains(&child.kind()) {
                return_types.push(self.text(child).to_owned());
            }
        }
        let mut signature = format!("{method_name}({})", join_pairs(&params));
        if !return_types.is_empty() {
            signature.push(' ');
            signature.push_str(&return_types.join(" "));
        }
        let full_name = format!("{iface_name}.{method_name}");
        let mut symbol = self.symbol(method_name, SymbolType::Method, Scope::Function, elem);
        symbol.parent_symbol = Some(iface_name.to_owned());
        symbol.full_name = Some(full_name.clone());
        symbol.visibility = Some(visibility(method_name).to_owned());
        symbol.is_abstract = true;
        symbol.source_text = self.kept_display(elem);
        symbol.signature = Some(signature);
        symbol.parameter_types = params.into_iter().map(|(_, t)| t).collect();
        symbol.return_type = joined_returns(&return_types);
        symbol
            .metadata
            .insert("is_abstract".to_owned(), Value::Bool(true));
        self.symbols.push(symbol);
        self.relate(
            iface_name,
            &full_name,
            RelationshipType::Defines,
            Some(elem),
            member_type("interface_method"),
        );
        if self.enhanced_graph {
            self.record_fn_sig_types(elem, &full_name, 0);
        }
    }

    fn type_alias(&mut self, alias: Node<'_>, decl: Node<'_>) {
        let Some(name_node) = child_of_kind(alias, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let mut found_eq = false;
        let mut target = None;
        let mut target_node = None;
        for child in children(alias) {
            if child.kind() == "=" {
                found_eq = true;
            } else if found_eq
                && (ALIAS_TARGET_KINDS.contains(&child.kind())
                    || (self.enhanced_graph
                        && matches!(
                            child.kind(),
                            "generic_type" | "channel_type" | "array_type" | "function_type"
                        )))
            {
                target = Some(self.text(child));
                target_node = Some(child);
                break;
            }
        }
        let mut symbol = self.symbol(name, SymbolType::TypeAlias, Scope::Global, decl);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(visibility(name).to_owned());
        symbol.docstring = self.preceding_comment(decl);
        symbol.source_text = limits::kept_str(self.text(decl));
        symbol.signature = Some(format!("type {name} = {}", target.unwrap_or("?")));
        symbol.metadata.insert(
            "target_type".to_owned(),
            target.map_or(Value::Null, |t| Value::String(t.to_owned())),
        );
        symbol
            .metadata
            .insert("is_true_alias".to_owned(), Value::Bool(true));
        self.symbols.push(symbol);
        self.type_names.insert(name.to_owned());
        if self.enhanced_graph {
            if let Some(ty_node) = target_node {
                self.emit_go_type_def_edges(name, ty_node, alias);
            }
        } else if let Some(target) = target.filter(|t| !BUILTIN_TYPES.contains(t)) {
            self.relate(
                name,
                target,
                RelationshipType::AliasOf,
                Some(alias),
                Map::new(),
            );
        }
    }

    fn named_type(&mut self, name: &str, spec: Node<'_>, decl: Node<'_>) {
        let mut underlying = None;
        let mut underlying_node = None;
        let mut name_found = false;
        for child in children(spec) {
            if child.kind() == "type_identifier" {
                if name_found {
                    underlying = Some(self.text(child));
                    underlying_node = Some(child);
                    break;
                }
                name_found = true;
            } else if name_found
                && (NAMED_UNDERLYING_KINDS.contains(&child.kind())
                    || (self.enhanced_graph && child.kind() == "generic_type"))
            {
                underlying = Some(self.text(child));
                underlying_node = Some(child);
                break;
            }
        }
        let mut symbol = self.symbol(name, SymbolType::TypeAlias, Scope::Global, decl);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(visibility(name).to_owned());
        symbol.docstring = self.preceding_comment(decl);
        symbol.source_text = limits::kept_str(self.text(decl));
        symbol.signature = Some(format!("type {name} {}", underlying.unwrap_or("?")));
        symbol.metadata.insert(
            "target_type".to_owned(),
            underlying.map_or(Value::Null, |t| Value::String(t.to_owned())),
        );
        symbol
            .metadata
            .insert("is_true_alias".to_owned(), Value::Bool(false));
        self.symbols.push(symbol);
        self.type_names.insert(name.to_owned());
        if self.enhanced_graph {
            if let Some(ty_node) = underlying_node {
                self.emit_go_type_def_edges(name, ty_node, spec);
            }
        } else if let Some(underlying) = underlying.filter(|t| !BUILTIN_TYPES.contains(t)) {
            self.relate(
                name,
                underlying,
                RelationshipType::AliasOf,
                Some(spec),
                Map::new(),
            );
        }
    }

    fn emit_go_type_def_edges(&mut self, name: &str, ty_node: Node<'_>, site_node: Node<'_>) {
        let own_tparams = self.type_parameters(site_node);
        let is_own_tparam = |s: &str| own_tparams.iter().any(|(tp, _)| tp == s);
        let mut raw_refs = Vec::new();
        match ty_node.kind() {
            "type_identifier" | "qualified_type" => {
                if let Some(target_name) = self
                    .go_receiver_type_node(ty_node)
                    .filter(|t| t != name && !is_own_tparam(t))
                {
                    self.relate(
                        name,
                        &target_name,
                        RelationshipType::AliasOf,
                        Some(site_node),
                        Map::new(),
                    );
                }
            }
            "generic_type" => {
                let head = children(ty_node)
                    .into_iter()
                    .find(|c| matches!(c.kind(), "type_identifier" | "qualified_type"));
                if let Some(target_name) = head
                    .and_then(|h| self.go_receiver_type_node(h))
                    .filter(|t| t != name && !is_own_tparam(t))
                {
                    self.relate(
                        name,
                        &target_name,
                        RelationshipType::AliasOf,
                        Some(site_node),
                        Map::new(),
                    );
                }
                for ch in children(ty_node) {
                    if head.is_none_or(|h| h.id() != ch.id()) {
                        self.collect_sig_type_refs(ch, &mut raw_refs);
                    }
                }
            }
            _ => {
                self.collect_sig_type_refs(ty_node, &mut raw_refs);
            }
        }
        let mut seen = HashSet::new();
        for target_name in raw_refs {
            if target_name != name
                && !is_own_tparam(&target_name)
                && !self
                    .current_struct_type_params
                    .iter()
                    .any(|tp| tp == &target_name)
                && seen.insert(target_name.clone())
            {
                self.relate(
                    name,
                    &target_name,
                    RelationshipType::References,
                    Some(site_node),
                    Map::new(),
                );
            }
        }
    }

    // ---- functions and methods --------------------------------------

    fn function_declaration(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let mut name = self.text(name_node).to_owned();
        if name == "init" {
            self.init_counter += 1;
            if self.init_counter > 1 {
                name = format!("init_L{}", node.start_position().row + 1);
            }
        }
        let type_params = self.type_parameters(node);
        let param_lists = children_of_kind(node, "parameter_list");
        let params = self.parameters(param_lists.first().copied());
        // Python quirk: only a parenthesised result list is read; `func f()
        // error` has no return type. Under `enhanced_graph`, also inspect
        // single bare return types after the parameter list.
        let mut return_types = self.result_types(&param_lists, 1);
        if self.enhanced_graph && return_types.is_empty() {
            let mut seen_params = false;
            for child in children(node) {
                if child.kind() == "parameter_list" {
                    seen_params = true;
                } else if seen_params && SIMPLE_RESULT_KINDS.contains(&child.kind()) {
                    return_types.push(self.text(child).to_owned());
                    break;
                } else if child.kind() == "block" {
                    break;
                }
            }
        }
        let mut signature = format!("func {name}");
        if !type_params.is_empty() {
            let _ = write!(signature, "[{}]", join_pairs(&type_params));
        }
        let _ = write!(signature, "({})", join_pairs(&params));
        push_results(&mut signature, &return_types);
        let mut symbol = self.symbol(&name, SymbolType::Function, Scope::Global, node);
        symbol.full_name = Some(name.clone());
        symbol.visibility = Some(visibility(&name).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(signature);
        let return_type_node = if self.enhanced_graph {
            Self::first_result_type_node(node, &param_lists, 1)
        } else {
            None
        };
        if let Some(ret_ty) = return_type_node.and_then(|t| self.go_receiver_type_node(t)) {
            let short = ret_ty.rsplit_once('.').map_or(ret_ty.as_str(), |(_, r)| r);
            self.func_returns.insert(name.clone(), short.to_owned());
        }
        symbol.parameter_types = params.into_iter().map(|(_, t)| t).collect();
        symbol.return_type = joined_returns(&return_types);
        if !type_params.is_empty() {
            symbol
                .metadata
                .insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        if self.enhanced_graph {
            self.record_fn_sig_types(node, &name, 0);
        }
        self.symbols.push(symbol);
        if let Some(body) = child_of_kind(node, "block") {
            let saved = std::mem::take(&mut self.local_var_types);
            let saved_iter = std::mem::take(&mut self.local_iterable_elems);
            let saved_calls = std::mem::take(&mut self.local_var_call_sources);
            let saved_bound = std::mem::take(&mut self.local_bound_names);
            if self.enhanced_graph {
                for (tp, _) in &type_params {
                    if !tp.is_empty() {
                        self.local_bound_names.insert(tp.clone());
                    }
                }
                self.seed_param_list_types(param_lists.first().copied());
                self.seed_param_list_types(param_lists.get(1).copied());
            }
            self.walk_body(body, &name);
            self.local_var_types = saved;
            self.local_iterable_elems = saved_iter;
            self.local_var_call_sources = saved_calls;
            self.local_bound_names = saved_bound;
        }
    }

    fn record_fn_sig_types(&mut self, fn_node: Node<'_>, sym_key: &str, skip_param_lists: usize) {
        let mut refs = Vec::new();
        let mut param_list_idx = 0usize;
        let mut seen_params = false;
        for child in children(fn_node) {
            if child.kind() == "parameter_list" {
                if param_list_idx >= skip_param_lists {
                    seen_params = true;
                    self.collect_sig_type_refs(child, &mut refs);
                }
                param_list_idx += 1;
            } else if seen_params && child.kind() != "block" {
                self.collect_sig_type_refs(child, &mut refs);
            }
        }
        if !refs.is_empty() {
            self.fn_sig_types.insert(sym_key.to_owned(), refs);
        }
    }

    fn collect_sig_type_refs(&self, node: Node<'_>, out: &mut Vec<String>) {
        match node.kind() {
            "type_identifier" => {
                let t = self.ident(node).unwrap_or("");
                if !t.is_empty() && !BUILTIN_TYPES.contains(&t) {
                    out.push(t.to_owned());
                }
            }
            "qualified_type" => {
                if let Some(pkg) = node
                    .child_by_field_name("package")
                    .and_then(|p| self.ident(p))
                    && let Some(nm) = node.child_by_field_name("name").and_then(|n| self.ident(n))
                    && !pkg.is_empty()
                    && !nm.is_empty()
                {
                    out.push(format!("{pkg}.{nm}"));
                }
            }
            _ => {
                for child in children(node) {
                    self.collect_sig_type_refs(child, out);
                }
            }
        }
    }

    fn method_declaration(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "field_identifier") else {
            return;
        };
        let method_name = self.text(name_node);
        // Python quirk: a generic receiver (`*Stack[T]`) has no bare
        // `type_identifier`, so the whole method is dropped.
        let Some((receiver, is_pointer)) = self.receiver(node) else {
            return;
        };
        let param_lists = children_of_kind(node, "parameter_list");
        let params = self.parameters(param_lists.get(1).copied());
        let mut return_types = self.result_types(&param_lists, 2);
        if return_types.is_empty()
            && let Some(simple) = children(node)
                .into_iter()
                .find(|c| SIMPLE_RESULT_KINDS.contains(&c.kind()))
        {
            return_types.push(self.text(simple).to_owned());
        }
        let full_name = format!("{receiver}.{method_name}");
        let mut signature = format!("func ({receiver}) {method_name}({})", join_pairs(&params));
        push_results(&mut signature, &return_types);
        let mut symbol = self.symbol(method_name, SymbolType::Method, Scope::Function, node);
        symbol.parent_symbol = Some(receiver.to_owned());
        symbol.full_name = Some(full_name.clone());
        symbol.visibility = Some(visibility(method_name).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(signature);
        let recv_name = if self.enhanced_graph {
            child_of_kind(node, "parameter_list")
                .and_then(|list| child_of_kind(list, "parameter_declaration"))
                .and_then(|decl| child_of_kind(decl, "identifier"))
                .map(|id| self.text(id).to_owned())
        } else {
            None
        };
        let return_type_node = if self.enhanced_graph {
            Self::first_result_type_node(node, &param_lists, 2)
        } else {
            None
        };
        if let Some(ret_ty) = return_type_node.and_then(|t| self.go_receiver_type_node(t)) {
            let short = ret_ty.rsplit_once('.').map_or(ret_ty.as_str(), |(_, r)| r);
            self.method_returns.insert(
                (receiver.to_owned(), method_name.to_owned()),
                short.to_owned(),
            );
        }
        symbol.parameter_types = params.into_iter().map(|(_, t)| t).collect();
        symbol.return_type = joined_returns(&return_types);
        symbol
            .metadata
            .insert("is_pointer_receiver".to_owned(), Value::Bool(is_pointer));
        symbol.metadata.insert(
            "receiver_type".to_owned(),
            Value::String(receiver.to_owned()),
        );
        if self.enhanced_graph {
            self.record_fn_sig_types(node, &full_name, 1);
        }
        self.symbols.push(symbol);
        self.method_receivers
            .entry(receiver.to_owned())
            .or_default()
            .insert(method_name.to_owned());
        if let Some(body) = child_of_kind(node, "block") {
            let saved = std::mem::take(&mut self.local_var_types);
            let saved_iter = std::mem::take(&mut self.local_iterable_elems);
            let saved_calls = std::mem::take(&mut self.local_var_call_sources);
            let saved_bound = std::mem::take(&mut self.local_bound_names);
            if self.enhanced_graph {
                if let Some(rname) = recv_name.filter(|n| !n.is_empty()) {
                    self.local_bound_names.insert(rname.clone());
                    self.local_var_types.insert(rname, receiver.to_owned());
                }
                self.seed_param_list_types(param_lists.get(1).copied());
                self.seed_param_list_types(param_lists.get(2).copied());
            }
            self.walk_body(body, &full_name);
            self.local_var_types = saved;
            self.local_iterable_elems = saved_iter;
            self.local_var_call_sources = saved_calls;
            self.local_bound_names = saved_bound;
        }
    }

    /// `_extract_receiver_info`: the receiver's type name and whether it is
    /// a pointer.
    fn receiver(&self, method: Node<'_>) -> Option<(&'s str, bool)> {
        let list = child_of_kind(method, "parameter_list")?;
        let decl = child_of_kind(list, "parameter_declaration")?;
        if let Some(pointer) = child_of_kind(decl, "pointer_type") {
            return child_of_kind(pointer, "type_identifier").map(|t| (self.text(t), true));
        }
        child_of_kind(decl, "type_identifier").map(|t| (self.text(t), false))
    }

    /// `_extract_parameters_from_list`. Python quirks kept: an unnamed
    /// parameter has the empty name (so the signature shows `" int"`), a
    /// parameter whose type kind is not listed (e.g. `generic_type`) has the
    /// empty type, and variadic parameters come after all the others.
    fn parameters(&self, list: Option<Node<'_>>) -> Vec<Pair> {
        let Some(list) = list else {
            return Vec::new();
        };
        let mut params = Vec::new();
        for decl in children_of_kind(list, "parameter_declaration") {
            let mut names = Vec::new();
            let mut type_str: Option<&str> = None;
            for child in children(decl) {
                let kind = child.kind();
                if kind == "identifier" {
                    names.push(self.text(child));
                } else if PARAM_TYPE_KINDS.contains(&kind)
                    || kind == "variadic_parameter_declaration"
                    || kind == "variadic_argument"
                {
                    type_str = Some(self.text(child));
                }
            }
            match (names.is_empty(), type_str.filter(|t| !t.is_empty())) {
                (false, Some(t)) => {
                    params.extend(names.iter().map(|n| ((*n).to_owned(), t.to_owned())));
                }
                (true, Some(t)) => params.push((String::new(), t.to_owned())),
                (false, None) => {
                    params.extend(names.iter().map(|n| ((*n).to_owned(), String::new())));
                }
                (true, None) => {}
            }
        }
        for variadic in children_of_kind(list, "variadic_parameter_declaration") {
            let name = self.text_of(child_of_kind(variadic, "identifier"));
            params.push((name.to_owned(), self.text(variadic).to_owned()));
        }
        params
    }

    /// `_extract_return_types_from_param_lists`: the type of every
    /// declaration in the parameter list at `skip`.
    fn result_types(&self, lists: &[Node<'_>], skip: usize) -> Vec<String> {
        let Some(list) = lists.get(skip) else {
            return Vec::new();
        };
        let mut types = Vec::new();
        for decl in children_of_kind(*list, "parameter_declaration") {
            for child in children(decl) {
                if PARAM_TYPE_KINDS.contains(&child.kind()) {
                    types.push(self.text(child).to_owned());
                }
            }
        }
        types
    }

    /// `_extract_type_parameters`. Python quirk: `[K, V any]` records only
    /// `K`.
    fn type_parameters(&self, node: Node<'_>) -> Vec<Pair> {
        let Some(list) = child_of_kind(node, "type_parameter_list") else {
            return Vec::new();
        };
        children_of_kind(list, "type_parameter_declaration")
            .into_iter()
            .map(|decl| {
                let name = self.text_of(child_of_kind(decl, "identifier"));
                let constraint = child_of_kind(decl, "type_constraint").map_or("", |c| {
                    child_of_kind(c, "type_identifier")
                        .map_or_else(|| self.text(c), |t| self.text(t))
                });
                (name.to_owned(), constraint.to_owned())
            })
            .collect()
    }

    // ---- const and var ----------------------------------------------

    fn const_declaration(&mut self, node: Node<'_>) {
        let specs = children_of_kind(node, "const_spec");
        let Some(first) = specs.first().copied() else {
            return;
        };
        // Python quirk: only a bare `iota` in the FIRST spec counts;
        // `iota + 1` or `1 << iota` does not.
        let has_iota = child_of_kind(first, "expression_list")
            .is_some_and(|list| children(list).iter().any(|c| c.kind() == "iota"));
        let iota_type = if has_iota {
            child_of_kind(first, "type_identifier").map(|t| self.text(t))
        } else {
            None
        };
        let is_group = has_iota && specs.len() > 1;
        let mut enum_name = String::new();
        if is_group {
            enum_name = iota_type.map_or_else(
                || format!("{}_group", self.text_of(child_of_kind(first, "identifier"))),
                str::to_owned,
            );
            let mut symbol = self.symbol(&enum_name, SymbolType::Enum, Scope::Global, node);
            symbol.full_name = Some(enum_name.clone());
            symbol.visibility = Some(visibility(&enum_name).to_owned());
            symbol.docstring = self.preceding_comment(node);
            symbol.source_text = limits::kept_str(self.text(node));
            symbol.signature = Some(format!("const ({enum_name} = iota ...)"));
            symbol
                .metadata
                .insert("is_iota_group".to_owned(), Value::Bool(true));
            self.symbols.push(symbol);
            self.type_names.insert(enum_name.clone());
        }
        for spec in specs {
            let Some(id) = child_of_kind(spec, "identifier") else {
                continue;
            };
            let name = self.text(id);
            let mut symbol = self.symbol(name, SymbolType::Constant, Scope::Global, spec);
            symbol.full_name = Some(name.to_owned());
            symbol.visibility = Some(visibility(name).to_owned());
            symbol.source_text = limits::kept_str(self.text(spec));
            symbol.metadata.insert(
                "iota_type".to_owned(),
                iota_type.map_or(Value::Null, |t| Value::String(t.to_owned())),
            );
            symbol
                .metadata
                .insert("is_iota".to_owned(), Value::Bool(has_iota));
            self.symbols.push(symbol);
            if is_group {
                self.relate(
                    &enum_name,
                    name,
                    RelationshipType::Defines,
                    Some(spec),
                    member_type("enum_value"),
                );
            }
        }
    }

    /// Python quirk: only `var_spec` children directly under the declaration
    /// are read, so a grouped `var ( … )` (a `var_spec_list`) yields nothing,
    /// and `var a, b int` yields only `a`.
    fn var_declaration(&mut self, node: Node<'_>) {
        for spec in children_of_kind(node, "var_spec") {
            let Some(id) = child_of_kind(spec, "identifier") else {
                continue;
            };
            let name = self.text(id);
            let mut symbol = self.symbol(name, SymbolType::Variable, Scope::Global, spec);
            symbol.full_name = Some(name.to_owned());
            symbol.visibility = Some(visibility(name).to_owned());
            symbol.source_text = limits::kept_str(self.text(spec));
            self.symbols.push(symbol);
        }
    }

    // ---- bodies -------------------------------------------------------

    /// `_walk_body`, iterative so a deeply nested body cannot overflow the
    /// stack; the visiting order is Python's pre-order.
    ///
    /// Python quirk: the call directly under `go` / `defer` is recorded but
    /// not descended into, so `defer f(g())` records `f` and not `g`.
    #[allow(clippy::too_many_lines)]
    fn walk_body(&mut self, body: Node<'_>, source: &str) {
        struct SavedLocals {
            var_types: IndexMap<String, String>,
            iter_elems: IndexMap<String, String>,
            call_sources: IndexMap<String, String>,
            bound_names: HashSet<String>,
        }
        enum Step<'t> {
            Walk(Node<'t>),
            Call(Node<'t>, &'static str),
            RestoreLocals(Box<SavedLocals>),
        }
        let mut stack = vec![Step::Walk(body)];
        while let Some(step) = stack.pop() {
            let node = match step {
                Step::RestoreLocals(saved) => {
                    self.local_var_types = saved.var_types;
                    self.local_iterable_elems = saved.iter_elems;
                    self.local_var_call_sources = saved.call_sources;
                    self.local_bound_names = saved.bound_names;
                    continue;
                }
                Step::Call(node, flag) => {
                    let mut annotations = Map::new();
                    annotations.insert(flag.to_owned(), Value::Bool(true));
                    self.call_expression(node, source, annotations);
                    continue;
                }
                Step::Walk(node) => node,
            };
            if self.enhanced_graph
                && matches!(
                    node.kind(),
                    "block"
                        | "for_statement"
                        | "if_statement"
                        | "type_switch_statement"
                        | "func_literal"
                )
            {
                stack.push(Step::RestoreLocals(Box::new(SavedLocals {
                    var_types: self.local_var_types.clone(),
                    iter_elems: self.local_iterable_elems.clone(),
                    call_sources: self.local_var_call_sources.clone(),
                    bound_names: self.local_bound_names.clone(),
                })));
                if node.kind() == "func_literal" {
                    let lists = children_of_kind(node, "parameter_list");
                    self.seed_param_list_types(lists.first().copied());
                    self.seed_param_list_types(lists.get(1).copied());
                } else if node.kind() == "type_switch_statement"
                    && let Some(guard) = child_of_kind(node, "type_switch_guard")
                    && let Some(id) = child_of_kind(guard, "identifier")
                {
                    let nm = self.text(id);
                    if !nm.is_empty() && nm != "_" {
                        self.local_bound_names.insert(nm.to_owned());
                    }
                }
            }
            let flag = match node.kind() {
                "short_var_declaration" | "var_spec" if self.enhanced_graph => {
                    self.record_local_var(node);
                    None
                }
                "range_clause" if self.enhanced_graph => {
                    self.record_range_var(node);
                    None
                }
                "type_declaration" if self.enhanced_graph => {
                    for spec in children(node) {
                        if matches!(spec.kind(), "type_spec" | "type_alias")
                            && let Some(id) = child_of_kind(spec, "type_identifier")
                        {
                            let nm = self.text(id);
                            if !nm.is_empty() && nm != "_" {
                                self.local_bound_names.insert(nm.to_owned());
                            }
                        }
                    }
                    None
                }
                "call_expression" => {
                    self.call_expression(node, source, Map::new());
                    None
                }
                "composite_literal" => {
                    self.composite_literal(node, source);
                    None
                }
                "type_assertion_expression" => {
                    self.type_assertion(node, source);
                    None
                }
                "go_statement" => Some("is_goroutine"),
                "defer_statement" => Some("is_deferred"),
                _ => None,
            };
            for child in children(node).into_iter().rev() {
                stack.push(match flag {
                    Some(flag) if child.kind() == "call_expression" => Step::Call(child, flag),
                    _ => Step::Walk(child),
                });
            }
        }
    }

    fn selector_chain(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "identifier" => Some(self.text(node).to_owned()),
            "parenthesized_expression" => children(node)
                .into_iter()
                .find(Node::is_named)
                .and_then(|c| self.selector_chain(c)),
            "selector_expression" => {
                let base = self.selector_chain(children(node).into_iter().next()?)?;
                let field = self.text(child_of_kind(node, "field_identifier")?);
                (!base.is_empty() && !field.is_empty()).then(|| format!("{base}.{field}"))
            }
            _ => None,
        }
    }

    fn enhanced_selector_call_target(
        &self,
        left_node: Node<'_>,
        right_text: &str,
        annotations: &mut Map<String, Value>,
    ) -> String {
        if let Some(left_chain) = self.selector_chain(left_node) {
            let left = left_chain.as_str();
            let flag = if self.imports.contains_key(left) {
                "is_package_call"
            } else {
                "is_method_call"
            };
            annotations.insert(flag.to_owned(), Value::Bool(true));
            if !self.imports.contains_key(left)
                && let Some(recv_type) = self.local_var_types.get(left)
            {
                annotations.insert("receiver_type".to_owned(), Value::String(recv_type.clone()));
                annotations.insert("receiver_name".to_owned(), Value::String(left.to_owned()));
                format!("{recv_type}.{right_text}")
            } else if !self.imports.contains_key(left)
                && let Some(call_src) = self.local_var_call_sources.get(left)
            {
                annotations.insert(
                    "receiver_from_call".to_owned(),
                    Value::String(call_src.clone()),
                );
                annotations.insert("receiver_name".to_owned(), Value::String(left.to_owned()));
                format!("{left}.{right_text}")
            } else {
                format!("{left}.{right_text}")
            }
        } else {
            annotations.insert("is_method_call".to_owned(), Value::Bool(true));
            let mut inner = left_node;
            while inner.kind() == "parenthesized_expression" {
                if let Some(child) = children(inner).into_iter().find(Node::is_named) {
                    inner = child;
                } else {
                    break;
                }
            }
            if inner.kind() == "type_conversion_expression" {
                annotations.insert("receiver".to_owned(), Value::String("call".to_owned()));
                if let Some(ty_node) = inner.child_by_field_name("type")
                    && let Some(ty) = self.go_receiver_type_node(ty_node)
                {
                    let short = ty
                        .rsplit_once('.')
                        .map_or(ty.as_str(), |(_, r)| r)
                        .to_owned();
                    if self.type_names.contains(&short) || self.type_names.contains(&ty) {
                        annotations.insert("receiver_type".to_owned(), Value::String(ty.clone()));
                        format!("{ty}.{right_text}")
                    } else {
                        annotations.insert("receiver_from_call".to_owned(), Value::String(ty));
                        right_text.to_owned()
                    }
                } else {
                    right_text.to_owned()
                }
            } else if inner.kind() == "call_expression" {
                annotations.insert("receiver".to_owned(), Value::String("call".to_owned()));
                let func_node = inner
                    .child_by_field_name("function")
                    .or_else(|| children(inner).into_iter().next());
                let callee_chain = func_node.and_then(|c| {
                    self.selector_chain(c)
                        .or_else(|| self.go_deref_type_conv_name(c))
                });
                if let Some(cc) = callee_chain {
                    if self.type_names.contains(&cc) {
                        annotations.insert("receiver_type".to_owned(), Value::String(cc.clone()));
                        format!("{cc}.{right_text}")
                    } else {
                        annotations.insert("receiver_from_call".to_owned(), Value::String(cc));
                        right_text.to_owned()
                    }
                } else {
                    right_text.to_owned()
                }
            } else {
                annotations.insert("receiver".to_owned(), Value::String("other".to_owned()));
                right_text.to_owned()
            }
        }
    }

    fn call_expression(
        &mut self,
        node: Node<'_>,
        source: &str,
        mut annotations: Map<String, Value>,
    ) {
        let Some(func) = children(node).into_iter().next() else {
            return;
        };
        let target = match func.kind() {
            "identifier" => {
                let id = self.text(func).to_owned();
                if self.enhanced_graph
                    && (self.local_bound_names.contains(&id)
                        || self.current_struct_type_params.contains(&id))
                {
                    annotations.insert("local".to_owned(), Value::Bool(true));
                }
                id
            }
            "selector_expression" => {
                let left = children(func).into_iter().next();
                let right = child_of_kind(func, "field_identifier");
                let (Some(left_node), Some(right)) = (left, right) else {
                    return;
                };
                let right_text = self.text(right);
                if self.enhanced_graph {
                    self.enhanced_selector_call_target(left_node, right_text, &mut annotations)
                } else {
                    let left = self.text(left_node);
                    let flag = if self.imports.contains_key(left) {
                        "is_package_call"
                    } else {
                        "is_method_call"
                    };
                    annotations.insert(flag.to_owned(), Value::Bool(true));
                    format!("{left}.{right_text}")
                }
            }
            _ => return,
        };
        let base = target.rsplit('.').next().unwrap_or(&target);
        if target.is_empty()
            || BUILTIN_FUNCTIONS.contains(&target.as_str())
            || BUILTIN_FUNCTIONS.contains(&base)
        {
            return;
        }
        self.relate(
            source,
            &target,
            RelationshipType::Calls,
            Some(node),
            annotations,
        );
    }

    fn composite_literal(&mut self, node: Node<'_>, source: &str) {
        let Some(type_node) = children(node).into_iter().next() else {
            return;
        };
        if !matches!(type_node.kind(), "type_identifier" | "qualified_type") {
            return;
        }
        let target = self.text(type_node);
        if !target.is_empty() && !BUILTIN_TYPES.contains(&target) {
            let mut annotations = Map::new();
            if self.enhanced_graph
                && type_node.kind() == "type_identifier"
                && (self.local_bound_names.contains(target)
                    || self.current_struct_type_params.contains(target))
            {
                annotations.insert("local".to_owned(), Value::Bool(true));
            }
            self.relate(
                source,
                target,
                RelationshipType::Creates,
                Some(node),
                annotations,
            );
        }
    }

    fn type_assertion(&mut self, node: Node<'_>, source: &str) {
        let Some(type_id) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let target = self.text(type_id);
        if !target.is_empty() && !BUILTIN_TYPES.contains(&target) {
            let mut annotations = Map::new();
            if self.enhanced_graph
                && (self.local_bound_names.contains(target)
                    || self.current_struct_type_params.contains(target))
            {
                annotations.insert("local".to_owned(), Value::Bool(true));
            }
            self.relate(
                source,
                target,
                RelationshipType::References,
                Some(node),
                annotations,
            );
        }
    }

    /// `_link_same_file_methods`: a `defines` edge from a type to each of
    /// its methods declared in this file. These have no node, so they sit at
    /// `1:0`.
    fn link_same_file_methods(&mut self) {
        let receivers = std::mem::take(&mut self.method_receivers);
        for (receiver, methods) in &receivers {
            if !self.type_names.contains(receiver) {
                continue;
            }
            for method in methods {
                let mut annotations = member_type("method");
                annotations.insert("cross_file".to_owned(), Value::Bool(false));
                self.relate(
                    receiver,
                    &format!("{receiver}.{method}"),
                    RelationshipType::Defines,
                    None,
                    annotations,
                );
            }
        }
        self.method_receivers = receivers;
    }

    fn go_receiver_type_node(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "type_identifier" => {
                let t = self.text(node);
                (!t.is_empty()
                    && !BUILTIN_TYPES.contains(&t)
                    && !self.current_struct_type_params.contains(t))
                .then(|| t.to_owned())
            }
            "qualified_type" => {
                let pkg = child_of_kind(node, "package_identifier").map_or("", |n| self.text(n));
                let name = child_of_kind(node, "type_identifier").map_or("", |n| self.text(n));
                (!pkg.is_empty() && !name.is_empty() && !BUILTIN_TYPES.contains(&name))
                    .then(|| format!("{pkg}.{name}"))
            }
            "pointer_type" | "parenthesized_type" => children(node)
                .into_iter()
                .find(|c| {
                    Node::is_named(c)
                        && (PARAM_TYPE_KINDS.contains(&c.kind())
                            || matches!(c.kind(), "generic_type" | "parenthesized_type"))
                })
                .and_then(|c| self.go_receiver_type_node(c)),
            "generic_type" => children(node)
                .into_iter()
                .find(|c| matches!(c.kind(), "type_identifier" | "qualified_type"))
                .and_then(|c| self.go_receiver_type_node(c)),
            _ => None,
        }
    }

    fn go_iterable_elem_type_node(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "pointer_type" | "parenthesized_type" => children(node)
                .into_iter()
                .find(|c| {
                    Node::is_named(c)
                        && (PARAM_TYPE_KINDS.contains(&c.kind())
                            || matches!(c.kind(), "generic_type" | "parenthesized_type"))
                })
                .and_then(|c| self.go_iterable_elem_type_node(c)),
            "slice_type" | "channel_type" => children(node)
                .into_iter()
                .find(|c| PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type")
                .and_then(|c| self.go_receiver_type_node(c)),
            "array_type" => node
                .child_by_field_name("element")
                .or_else(|| {
                    children(node).into_iter().rfind(|c| {
                        PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type"
                    })
                })
                .and_then(|c| self.go_receiver_type_node(c)),
            "map_type" => node
                .child_by_field_name("value")
                .or_else(|| {
                    children(node).into_iter().rfind(|c| {
                        PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type"
                    })
                })
                .and_then(|c| self.go_receiver_type_node(c)),
            "variadic_parameter_declaration" => children(node)
                .into_iter()
                .find(|c| PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type")
                .and_then(|c| self.go_receiver_type_node(c)),
            _ => None,
        }
    }

    fn go_deref_type_conv_name(&self, mut node: Node<'_>) -> Option<String> {
        if node.kind() != "parenthesized_expression" {
            return None;
        }
        node = children(node).into_iter().find(Node::is_named)?;
        match node.kind() {
            "unary_expression" | "pointer_type" => {
                let inner = children(node).into_iter().rfind(Node::is_named)?;
                self.go_receiver_type_node(inner)
                    .or_else(|| self.selector_chain(inner))
            }
            _ => self.go_receiver_type_node(node),
        }
    }

    fn first_result_type_node<'t>(
        node: Node<'t>,
        param_lists: &[Node<'t>],
        skip: usize,
    ) -> Option<Node<'t>> {
        if let Some(list) = param_lists.get(skip) {
            for decl in children_of_kind(*list, "parameter_declaration") {
                if let Some(ty) = children(decl)
                    .into_iter()
                    .find(|c| PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type")
                {
                    return Some(ty);
                }
            }
            None
        } else {
            let mut seen = 0usize;
            for ch in children(node) {
                if ch.kind() == "parameter_list" {
                    seen += 1;
                } else if seen >= skip
                    && (SIMPLE_RESULT_KINDS.contains(&ch.kind()) || ch.kind() == "generic_type")
                {
                    return Some(ch);
                } else if ch.kind() == "block" {
                    break;
                }
            }
            None
        }
    }

    fn seed_param_list_types(&mut self, list: Option<Node<'_>>) {
        let Some(list) = list else {
            return;
        };
        for decl in children_of_kind(list, "parameter_declaration") {
            let mut ty_node = None;
            let mut names = Vec::new();
            for ch in children(decl) {
                if ch.kind() == "identifier" {
                    let nm = self.text(ch);
                    if !nm.is_empty() && nm != "_" {
                        self.local_bound_names.insert(nm.to_owned());
                    }
                    names.push(nm);
                } else if PARAM_TYPE_KINDS.contains(&ch.kind()) || ch.kind() == "generic_type" {
                    ty_node = Some(ch);
                }
            }
            if let Some(ty) = ty_node {
                let direct = self.go_receiver_type_node(ty);
                let elem = self.go_iterable_elem_type_node(ty);
                for n in names {
                    if !n.is_empty() {
                        if let Some(ref d) = direct {
                            self.local_var_types.insert(n.to_owned(), d.clone());
                        }
                        if let Some(ref e) = elem {
                            self.local_iterable_elems.insert(n.to_owned(), e.clone());
                        }
                    }
                }
            }
        }
        for variadic in children_of_kind(list, "variadic_parameter_declaration") {
            if let Some(id) = child_of_kind(variadic, "identifier") {
                let name = self.text(id);
                if !name.is_empty() && name != "_" {
                    self.local_bound_names.insert(name.to_owned());
                }
                if !name.is_empty()
                    && let Some(elem) = self.go_iterable_elem_type_node(variadic)
                {
                    self.local_iterable_elems.insert(name.to_owned(), elem);
                }
            }
        }
    }

    fn record_local_var(&mut self, node: Node<'_>) {
        if node.kind() == "var_spec" {
            let mut cursor = node.walk();
            for n in node.children_by_field_name("name", &mut cursor) {
                let nm = self.text(n);
                if !nm.is_empty() && nm != "_" {
                    self.local_bound_names.insert(nm.to_owned());
                }
            }
            let Some(name_node) = child_of_kind(node, "identifier") else {
                return;
            };
            let var_name = self.text(name_node).to_owned();
            if !var_name.is_empty() && var_name != "_" {
                self.local_bound_names.insert(var_name.clone());
            }
            for c in children(node) {
                if PARAM_TYPE_KINDS.contains(&c.kind()) || c.kind() == "generic_type" {
                    if let Some(clean) = self.go_receiver_type_node(c) {
                        self.local_var_types.insert(var_name.clone(), clean);
                    }
                    if let Some(elem) = self.go_iterable_elem_type_node(c) {
                        self.local_iterable_elems.insert(var_name, elem);
                    }
                    break;
                }
            }
            return;
        }
        // `short_var_declaration`: `x := &Server{}` or `x := Server{}` or `x := NewServer()`
        let Some(lhs) = node
            .child_by_field_name("left")
            .or_else(|| children(node).first().copied())
        else {
            return;
        };
        let Some(rhs) = node
            .child_by_field_name("right")
            .or_else(|| children(node).last().copied())
        else {
            return;
        };
        let lhs_names: Vec<&str> = children(lhs)
            .into_iter()
            .filter(|c| c.kind() == "identifier")
            .map(|c| self.text(c))
            .collect();
        for &nm in &lhs_names {
            if !nm.is_empty() && nm != "_" {
                self.local_bound_names.insert(nm.to_owned());
            }
        }
        let Some(var_name) = lhs_names.first().filter(|n| !n.is_empty() && **n != "_") else {
            return;
        };
        let rhs_exprs: Vec<Node<'_>> = if rhs.kind() == "expression_list" {
            children(rhs)
        } else {
            vec![rhs]
        };
        let Some(mut expr) = rhs_exprs.first().copied() else {
            return;
        };
        while expr.kind() == "unary_expression" {
            let Some(inner) = children(expr).into_iter().last() else {
                break;
            };
            expr = inner;
        }
        if expr.kind() == "composite_literal"
            && let Some(ty) = children(expr).into_iter().next()
        {
            if let Some(clean) = self.go_receiver_type_node(ty) {
                self.local_var_types.insert((*var_name).to_owned(), clean);
            }
            if let Some(elem) = self.go_iterable_elem_type_node(ty) {
                self.local_iterable_elems
                    .insert((*var_name).to_owned(), elem);
            }
        } else if expr.kind() == "call_expression"
            && let Some(callee) = children(expr).into_iter().next()
        {
            self.record_short_var_call(var_name, callee);
        }
    }

    fn record_short_var_call(&mut self, var_name: &str, callee: Node<'_>) {
        match callee.kind() {
            "identifier" => {
                let fn_name = self.text(callee);
                self.local_var_call_sources
                    .insert(var_name.to_owned(), fn_name.to_owned());
            }
            "selector_expression" => {
                let parts: Vec<Node<'_>> = children(callee);
                if let (Some(base), Some(meth)) =
                    (parts.first(), child_of_kind(callee, "field_identifier"))
                {
                    let Some(base_chain) = self.selector_chain(*base) else {
                        return;
                    };
                    let meth_txt = self.text(meth);
                    if let Some(recv_ty) = self.local_var_types.get(&base_chain) {
                        self.local_var_call_sources
                            .insert(var_name.to_owned(), format!("{recv_ty}.{meth_txt}"));
                    } else {
                        self.local_var_call_sources
                            .insert(var_name.to_owned(), format!("{base_chain}.{meth_txt}"));
                    }
                }
            }
            _ => {}
        }
    }

    fn record_range_var(&mut self, node: Node<'_>) {
        let Some(lhs) = node.child_by_field_name("left") else {
            return;
        };
        let Some(rhs) = node.child_by_field_name("right") else {
            return;
        };
        let idents: Vec<&str> = children(lhs)
            .into_iter()
            .filter(|c| c.kind() == "identifier")
            .map(|c| self.text(c))
            .collect();
        for &id in &idents {
            if !id.is_empty() && id != "_" {
                self.local_bound_names.insert(id.to_owned());
            }
        }
        let Some(val_name) = idents.get(1).or_else(|| idents.first()).copied() else {
            return;
        };
        if val_name.is_empty() || val_name == "_" {
            return;
        }
        let resolved_elem = match rhs.kind() {
            "identifier" => {
                let nm = self.text(rhs);
                self.local_iterable_elems
                    .get(nm)
                    .or_else(|| self.local_var_types.get(nm))
                    .cloned()
            }
            "selector_expression" => {
                let op = children(rhs).into_iter().next();
                let fld = child_of_kind(rhs, "field_identifier");
                if let (Some(op), Some(fld)) = (op, fld)
                    && let Some(op_chain) = self.selector_chain(op)
                    && let Some(owner) = self.local_var_types.get(&op_chain)
                {
                    let fld_name = self.text(fld);
                    self.field_iterable_elems
                        .get(&(owner.clone(), fld_name.to_owned()))
                        .or_else(|| {
                            self.field_types_by_owner
                                .get(&(owner.clone(), fld_name.to_owned()))
                        })
                        .cloned()
                } else {
                    None
                }
            }
            _ => None,
        };
        if let Some(elem) = resolved_elem {
            self.local_var_types.insert(val_name.to_owned(), elem);
        } else if let Some(chain) = self.selector_chain(rhs) {
            self.local_var_call_sources
                .insert(val_name.to_owned(), chain);
        }
    }
}

// ---- free helpers -------------------------------------------------------

fn children(node: Node<'_>) -> Vec<Node<'_>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).collect()
}

fn child_of_kind<'t>(node: Node<'t>, kind: &str) -> Option<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).find(|c| c.kind() == kind)
}

fn children_of_kind<'t>(node: Node<'t>, kind: &str) -> Vec<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor)
        .filter(|c| c.kind() == kind)
        .collect()
}

/// `_make_range`: 1-based lines, 0-based byte columns.
fn range_of(node: Node<'_>) -> Range {
    let (start, end) = (node.start_position(), node.end_position());
    Range::new(
        to_u32(start.row + 1),
        to_u32(start.column),
        to_u32(end.row + 1),
        to_u32(end.column),
    )
}

fn to_u32(value: usize) -> u32 {
    u32::try_from(value).unwrap_or(u32::MAX)
}

/// `_get_visibility`: exported iff the first character is upper case
/// (Python's `str.isupper` on one character is Unicode `Uppercase`).
pub(super) fn visibility(name: &str) -> &'static str {
    if name.chars().next().is_some_and(char::is_uppercase) {
        "public"
    } else {
        "private"
    }
}

fn member_type(kind: &str) -> Map<String, Value> {
    let mut annotations = Map::new();
    annotations.insert("member_type".to_owned(), Value::String(kind.to_owned()));
    annotations
}

/// `', '.join(f'{n} {t}' for n, t in pairs)`.
fn join_pairs(pairs: &[Pair]) -> String {
    pairs
        .iter()
        .map(|(n, t)| format!("{n} {t}"))
        .collect::<Vec<_>>()
        .join(", ")
}

/// Pairs as Python's JSON writes a list of tuples.
fn pairs_value(pairs: &[Pair]) -> Value {
    Value::Array(
        pairs
            .iter()
            .map(|(n, t)| Value::Array(vec![Value::String(n.clone()), Value::String(t.clone())]))
            .collect(),
    )
}

fn push_results(signature: &mut String, results: &[String]) {
    match results {
        [] => {}
        [one] => {
            signature.push(' ');
            signature.push_str(one);
        }
        many => {
            let _ = write!(signature, " ({})", many.join(", "));
        }
    }
}

fn joined_returns(results: &[String]) -> Option<String> {
    (!results.is_empty()).then(|| results.join(", "))
}

/// Python's `str.strip()` with no argument: Unicode whitespace plus the
/// ASCII separators `\x1c`–`\x1f`, which `str.isspace` also counts.
pub(super) fn py_strip(text: &str) -> &str {
    text.trim_matches(|c: char| c.is_whitespace() || ('\x1c'..='\x1f').contains(&c))
}

/// `_strip_pointer_slice`: drop leading `*`, `[]` and `[N]`, then a `map[K]`
/// prefix. Python quirk: `chan T`, `func(…)` and `interface{}` are left as
/// they are and so become relationship targets.
pub(super) fn strip_pointer_slice(type_str: &str) -> &str {
    let mut s = py_strip(type_str);
    while s.starts_with('*') || s.starts_with('[') {
        if let Some(rest) = s.strip_prefix('*') {
            s = rest;
        } else if let Some(rest) = s.strip_prefix("[]") {
            s = rest;
        } else if let Some(end) = s.find(']') {
            s = &s[end + 1..];
        } else {
            break;
        }
    }
    if s.starts_with("map[") {
        let mut depth = 0i32;
        for (index, ch) in s.char_indices() {
            if ch == '[' {
                depth += 1;
            } else if ch == ']' {
                depth -= 1;
                if depth == 0 {
                    s = &s[index + 1..];
                    break;
                }
            }
        }
    }
    py_strip(s)
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum BuildTruth {
    False,
    True,
    Unknown,
}

impl BuildTruth {
    fn not(self) -> Self {
        match self {
            Self::False => Self::True,
            Self::True => Self::False,
            Self::Unknown => Self::Unknown,
        }
    }

    fn and(self, rhs: Self) -> Self {
        match (self, rhs) {
            (Self::False, _) | (_, Self::False) => Self::False,
            (Self::True, other) | (other, Self::True) => other,
            (Self::Unknown, Self::Unknown) => Self::Unknown,
        }
    }

    fn or(self, rhs: Self) -> Self {
        match (self, rhs) {
            (Self::True, _) | (_, Self::True) => Self::True,
            (Self::False, other) | (other, Self::False) => other,
            (Self::Unknown, Self::Unknown) => Self::Unknown,
        }
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum BuildTok {
    LParen,
    RParen,
    Not,
    And,
    Or,
    Tag(bool),
}

fn eval_go_build_expr(expr: &str) -> Option<BuildTruth> {
    let mut toks = Vec::new();
    let mut chars = expr.chars().peekable();
    while let Some(&c) = chars.peek() {
        match c {
            ' ' | '\t' | '\r' | '\n' => {
                chars.next();
            }
            '(' => {
                chars.next();
                toks.push(BuildTok::LParen);
            }
            ')' => {
                chars.next();
                toks.push(BuildTok::RParen);
            }
            '!' => {
                chars.next();
                toks.push(BuildTok::Not);
            }
            '&' => {
                chars.next();
                if chars.next() != Some('&') {
                    return None;
                }
                toks.push(BuildTok::And);
            }
            '|' => {
                chars.next();
                if chars.next() != Some('|') {
                    return None;
                }
                toks.push(BuildTok::Or);
            }
            c if c.is_alphanumeric() || c == '_' || c == '.' => {
                let mut tag = String::new();
                while let Some(&tc) = chars.peek() {
                    if tc.is_alphanumeric() || tc == '_' || tc == '.' {
                        tag.push(tc);
                        chars.next();
                    } else {
                        break;
                    }
                }
                toks.push(BuildTok::Tag(tag == "ignore"));
            }
            _ => return None,
        }
    }
    let mut pos = 0usize;
    let val = parse_build_or(&toks, &mut pos, 0)?;
    (pos == toks.len()).then_some(val)
}

fn parse_build_or(toks: &[BuildTok], pos: &mut usize, depth: usize) -> Option<BuildTruth> {
    let mut lhs = parse_build_and(toks, pos, depth)?;
    while toks.get(*pos) == Some(&BuildTok::Or) {
        *pos += 1;
        lhs = lhs.or(parse_build_and(toks, pos, depth)?);
    }
    Some(lhs)
}

fn parse_build_and(toks: &[BuildTok], pos: &mut usize, depth: usize) -> Option<BuildTruth> {
    let mut lhs = parse_build_unary(toks, pos, depth)?;
    while toks.get(*pos) == Some(&BuildTok::And) {
        *pos += 1;
        lhs = lhs.and(parse_build_unary(toks, pos, depth)?);
    }
    Some(lhs)
}

fn parse_build_unary(toks: &[BuildTok], pos: &mut usize, depth: usize) -> Option<BuildTruth> {
    if depth >= 64 {
        return None;
    }
    match toks.get(*pos).copied()? {
        BuildTok::Not => {
            *pos += 1;
            Some(parse_build_unary(toks, pos, depth + 1)?.not())
        }
        BuildTok::LParen => {
            *pos += 1;
            let inner = parse_build_or(toks, pos, depth + 1)?;
            if toks.get(*pos) != Some(&BuildTok::RParen) {
                return None;
            }
            *pos += 1;
            Some(inner)
        }
        BuildTok::Tag(is_ignore) => {
            *pos += 1;
            Some(if is_ignore {
                BuildTruth::False
            } else {
                BuildTruth::Unknown
            })
        }
        _ => None,
    }
}

fn eval_plus_build_line(rest: &str) -> BuildTruth {
    let mut any_clause = false;
    let mut line_val = BuildTruth::False;
    for clause in rest.split_whitespace() {
        any_clause = true;
        let mut clause_val = BuildTruth::True;
        let mut any_term = false;
        for term in clause.split(',') {
            if term.is_empty() {
                clause_val = clause_val.and(BuildTruth::Unknown);
                continue;
            }
            any_term = true;
            let term_val = if let Some(inner) = term.strip_prefix('!') {
                if inner.is_empty() || inner.starts_with('!') {
                    BuildTruth::Unknown
                } else if inner == "ignore" {
                    BuildTruth::True
                } else {
                    BuildTruth::Unknown
                }
            } else if term == "ignore" {
                BuildTruth::False
            } else {
                BuildTruth::Unknown
            };
            clause_val = clause_val.and(term_val);
        }
        if !any_term {
            clause_val = BuildTruth::Unknown;
        }
        line_val = line_val.or(clause_val);
    }
    if any_clause {
        line_val
    } else {
        BuildTruth::Unknown
    }
}
