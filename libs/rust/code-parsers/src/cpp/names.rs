//! Helpers both C++ visitors share: tree navigation, the Python parser's
//! name tables and its type-string decomposition.

use super::preproc::parse_cpp_ast;
use super::source::Source;
use elitea_engine_core::pystr::strip;
use tree_sitter::{Node, Tree};

/// `node.children`: every child, named or not, in order.
pub(super) fn children(node: Node<'_>) -> Vec<Node<'_>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).collect()
}

/// `_find_child_by_type(node, kind)`: the first child of that kind.
pub(super) fn find<'t>(node: Node<'t>, kind: &str) -> Option<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).find(|c| c.kind() == kind)
}

/// The first child whose kind is one of `kinds`.
pub(super) fn find_any<'t>(node: Node<'t>, kinds: &[&str]) -> Option<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor)
        .find(|c| kinds.contains(&c.kind()))
}

/// The type kinds a return, constant or parameter type is read from.
pub(super) const TYPE_KINDS: &[&str] = &[
    "primitive_type",
    "type_identifier",
    "qualified_identifier",
    "template_type",
    "sized_type_specifier",
    "placeholder_type_specifier",
];

/// `PRIMITIVE_TYPES` of `_extract_user_defined_types_from_field`.
const PRIMITIVE_TYPES: &[&str] = &[
    "int",
    "float",
    "double",
    "char",
    "bool",
    "void",
    "short",
    "long",
    "unsigned",
    "signed",
    "unsigned char",
    "unsigned int",
    "unsigned short",
    "unsigned long",
    "unsigned long long",
    "signed char",
    "signed int",
    "long long",
    "long int",
    "long double",
    "short int",
    "int8_t",
    "int16_t",
    "int32_t",
    "int64_t",
    "uint8_t",
    "uint16_t",
    "uint32_t",
    "uint64_t",
    "size_t",
    "ptrdiff_t",
    "ssize_t",
    "string",
    "wstring",
    "auto",
    "decltype",
    "char16_t",
    "char32_t",
    "wchar_t",
];

/// `RelationshipExtractor.cpp_keywords`: never a `references` target.
const CPP_KEYWORDS: &[&str] = &[
    "auto",
    "break",
    "case",
    "char",
    "const",
    "continue",
    "default",
    "do",
    "double",
    "else",
    "enum",
    "extern",
    "float",
    "for",
    "goto",
    "if",
    "inline",
    "int",
    "long",
    "register",
    "return",
    "short",
    "signed",
    "sizeof",
    "static",
    "struct",
    "switch",
    "typedef",
    "union",
    "unsigned",
    "void",
    "volatile",
    "while",
    "class",
    "namespace",
    "template",
    "typename",
    "this",
    "public",
    "private",
    "protected",
    "virtual",
    "constexpr",
    "nullptr",
    "true",
    "false",
    "operator",
    "new",
    "delete",
    "throw",
    "try",
    "catch",
    "bool",
    "explicit",
    "friend",
    "mutable",
    "using",
    "static_cast",
    "dynamic_cast",
    "reinterpret_cast",
    "const_cast",
];

pub(super) fn is_keyword(name: &str) -> bool {
    CPP_KEYWORDS.contains(&name)
}

pub(super) fn is_primitive_or_keyword(name: &str) -> bool {
    PRIMITIVE_TYPES.contains(&name) || CPP_KEYWORDS.contains(&name)
}

fn trim_type_ws(raw: &str) -> &str {
    // text: A-ident trim leading/trailing ASCII whitespace on type text before wrapping in synthetic decl
    raw.trim_matches(|c: char| c.is_ascii_whitespace())
}

fn strip_leading_scope_colons(s: &str) -> &str {
    // text: A-ident strip leading global-namespace "::" emitted by AST qualified_identifier
    s.strip_prefix("::").unwrap_or(s)
}

fn normalize_internal_dot_scopes(raw: &str) -> String {
    let b = raw.as_bytes();
    let mut out = String::with_capacity(raw.len() + 8);
    let mut i = 0_usize;
    while i < b.len() {
        if b[i] == b'.'
            && b.get(i + 1) != Some(&b'.')
            && i > 0
            && b.get(i - 1) != Some(&b'.')
            && matches!(b[i - 1], b'a'..=b'z' | b'A'..=b'Z' | b'0'..=b'9' | b'_' | b'>')
            && b.get(i + 1)
                .is_some_and(|&n| n.is_ascii_alphabetic() || n == b'_')
        {
            out.push_str("::");
            i += 1;
            continue;
        }
        // text: A-ident copy next UTF-8 codepoint verbatim while replacing dot qualifiers
        if let Some(ch) = raw.get(i..).and_then(|s| s.chars().next()) {
            out.push(ch);
            i += ch.len_utf8();
        } else {
            break;
        }
    }
    out
}

fn parse_cpp_type_tree_once(trimmed: &str) -> Option<(String, Tree)> {
    let wrapped = format!("using _T = {trimmed};");
    if let Some(tree) = parse_cpp_ast(&wrapped, None)
        && !tree.root_node().has_error()
        && find_parsed_type_descriptor(&tree).is_some()
    {
        return Some((wrapped, tree));
    }
    let wrapped_param = format!("void _f({trimmed} _p);");
    let tree = parse_cpp_ast(&wrapped_param, None)?;
    (!tree.root_node().has_error() && find_parsed_type_descriptor(&tree).is_some())
        .then_some((wrapped_param, tree))
}

fn parse_cpp_type_tree(raw: &str) -> Option<(String, Tree)> {
    let trimmed = trim_type_ws(raw);
    if trimmed.is_empty() {
        return None;
    }
    if let Some(res) = parse_cpp_type_tree_once(trimmed) {
        return Some(res);
    }
    let colons = normalize_internal_dot_scopes(trimmed);
    if colons != trimmed {
        return parse_cpp_type_tree_once(&colons);
    }
    None
}

fn find_parsed_type_descriptor(tree: &Tree) -> Option<Node<'_>> {
    let root = tree.root_node();
    let mut cur = root.walk();
    let decl = root.named_children(&mut cur).next()?;
    match decl.kind() {
        "alias_declaration" => decl
            .child_by_field_name("type")
            .filter(|t| t.kind() == "type_descriptor"),
        "declaration" => decl
            .child_by_field_name("declarator")
            .and_then(|d| d.child_by_field_name("parameters"))
            .and_then(|pl| {
                let mut pc = pl.walk();
                pl.named_children(&mut pc).next()
            }),
        _ => None,
    }
}

fn with_parsed_type_node<R>(raw: &str, f: impl FnOnce(Node<'_>, &str) -> R) -> Option<R> {
    let (wrapped, tree) = parse_cpp_type_tree(raw)?;
    let node = find_parsed_type_descriptor(&tree)?;
    Some(f(node, &wrapped))
}

fn slice_str<'a>(node: Node<'_>, text: &'a str) -> &'a str {
    text.get(node.byte_range()).unwrap_or("")
}

fn collect_clean_ast_node(node: Node<'_>, text: &str, parts: &mut Vec<String>) {
    match node.kind() {
        "type_descriptor" => {
            if let Some(ty) = node.child_by_field_name("type") {
                collect_clean_ast_node(ty, text, parts);
            } else {
                for c in children(node) {
                    if c.is_named() && !matches!(c.kind(), "type_qualifier" | "attribute_specifier")
                    {
                        collect_clean_ast_node(c, text, parts);
                    }
                }
            }
        }
        "parameter_declaration" | "optional_parameter_declaration" => {
            if let Some(ty) = node.child_by_field_name("type") {
                collect_clean_ast_node(ty, text, parts);
            }
        }
        "qualified_identifier" => {
            if let Some(scope) = node.child_by_field_name("scope") {
                collect_clean_ast_node(scope, text, parts);
            }
            let mut cur = node.walk();
            for name_node in node.children_by_field_name("name", &mut cur) {
                collect_clean_ast_node(name_node, text, parts);
            }
        }
        "template_type" | "template_function" | "template_method" => {
            if let Some(name_node) = node.child_by_field_name("name") {
                collect_clean_ast_node(name_node, text, parts);
            } else if let Some(base) = find_any(
                node,
                &[
                    "type_identifier",
                    "identifier",
                    "field_identifier",
                    "operator_name",
                    "destructor_name",
                ],
            ) {
                collect_clean_ast_node(base, text, parts);
            }
        }
        "dependent_name" => {
            if let Some(inner) = children(node).into_iter().find(|c| {
                matches!(
                    c.kind(),
                    "type_identifier"
                        | "identifier"
                        | "qualified_identifier"
                        | "template_type"
                        | "dependent_name"
                )
            }) {
                collect_clean_ast_node(inner, text, parts);
            }
        }
        "struct_specifier" | "class_specifier" | "enum_specifier" | "union_specifier" => {
            if let Some(name_node) = node.child_by_field_name("name") {
                collect_clean_ast_node(name_node, text, parts);
            }
        }
        "type_identifier" | "identifier" | "namespace_identifier" | "field_identifier" => {
            let s = slice_str(node, text);
            if !s.is_empty() {
                parts.push(s.to_owned());
            }
        }
        "primitive_type" | "sized_type_specifier" => {
            let mut sub = Vec::new();
            let mut cur = node.walk();
            for child in node.children(&mut cur) {
                let tok = slice_str(child, text);
                if !tok.is_empty() {
                    sub.push(tok);
                }
            }
            let joined = if sub.is_empty() {
                slice_str(node, text).to_owned()
            } else {
                sub.join(" ")
            };
            if !joined.is_empty() {
                parts.push(joined);
            }
        }
        _ => {}
    }
}

fn clean_cpp_type_ast_node(node: Node<'_>, text: &str) -> String {
    let mut parts = Vec::new();
    collect_clean_ast_node(node, text, &mut parts);
    let joined = parts.join("::");
    strip_leading_scope_colons(&joined).to_owned()
}

fn declarator_has_ptr_or_array(mut decl: Option<Node<'_>>) -> (bool, bool) {
    let mut is_ptr_or_array = false;
    let mut is_ptr_or_ref = false;
    while let Some(d) = decl {
        match d.kind() {
            "abstract_pointer_declarator" | "pointer_declarator" => {
                is_ptr_or_array = true;
                is_ptr_or_ref = true;
            }
            "abstract_array_declarator" | "array_declarator" => {
                is_ptr_or_array = true;
            }
            "abstract_reference_declarator" | "reference_declarator" => {
                is_ptr_or_ref = true;
            }
            _ => {}
        }
        decl = d.child_by_field_name("declarator");
    }
    (is_ptr_or_array, is_ptr_or_ref)
}

fn declarator_is_raw_pointer(mut decl: Option<Node<'_>>) -> bool {
    while let Some(d) = decl {
        if matches!(
            d.kind(),
            "abstract_pointer_declarator" | "pointer_declarator"
        ) {
            return true;
        }
        decl = d.child_by_field_name("declarator");
    }
    false
}

fn find_outer_template(node: Node<'_>) -> Option<Node<'_>> {
    match node.kind() {
        "type_descriptor" | "parameter_declaration" | "optional_parameter_declaration" => node
            .child_by_field_name("type")
            .and_then(find_outer_template),
        "template_type" => Some(node),
        "qualified_identifier" => {
            let mut cur = node.walk();
            let last_name = node.children_by_field_name("name", &mut cur).last()?;
            find_outer_template(last_name)
        }
        _ => None,
    }
}

/// True if a raw C++ type annotation describes a pointer (`T*`, `const char*`)
/// or C array (`T[]`, `T[N]`) outside `<...>` template argument lists.
pub(super) fn is_raw_pointer_or_array_type(raw: &str) -> bool {
    with_parsed_type_node(raw, |td, _| {
        declarator_has_ptr_or_array(td.child_by_field_name("declarator")).0
    })
    .unwrap_or(false)
}

/// True if a raw C++ type annotation has a pointer, reference, or array declarator.
pub(super) fn is_pointer_ref_or_array_type(raw: &str) -> bool {
    with_parsed_type_node(raw, |td, _| {
        let (ptr_or_arr, ptr_or_ref) =
            declarator_has_ptr_or_array(td.child_by_field_name("declarator"));
        ptr_or_arr || ptr_or_ref
    })
    .unwrap_or(false)
}

/// The 17 qualified standard containers a qualified TEMPLATE field or
/// return type is filtered against.
const STD_QUALIFIED_TEMPLATES: &[&str] = &[
    "std::string",
    "std::wstring",
    "std::vector",
    "std::list",
    "std::map",
    "std::set",
    "std::unordered_map",
    "std::unordered_set",
    "std::shared_ptr",
    "std::unique_ptr",
    "std::weak_ptr",
    "std::optional",
    "std::variant",
    "std::tuple",
    "std::pair",
    "std::function",
    "std::array",
];

/// The four the longer qualified list adds.
const STD_QUALIFIED_EXTRA: &[&str] = &[
    "std::deque",
    "std::queue",
    "std::stack",
    "std::priority_queue",
];

/// The unqualified standard containers.
const STD_UNQUALIFIED: &[&str] = &[
    "string",
    "wstring",
    "vector",
    "list",
    "map",
    "set",
    "unordered_map",
    "unordered_set",
    "shared_ptr",
    "unique_ptr",
    "weak_ptr",
    "optional",
    "variant",
    "tuple",
    "pair",
    "function",
    "array",
    "deque",
    "queue",
    "stack",
    "priority_queue",
];

/// The short std set (`visit_field_declaration`, a qualified template
/// return type).
pub(super) fn is_std_short(name: &str) -> bool {
    STD_QUALIFIED_TEMPLATES.contains(&name)
}

/// The 21 qualified names (a plain qualified return type).
pub(super) fn is_std_qualified(name: &str) -> bool {
    STD_QUALIFIED_TEMPLATES.contains(&name) || STD_QUALIFIED_EXTRA.contains(&name)
}

/// The 21 unqualified names (an unqualified template return type).
pub(super) fn is_std_unqualified(name: &str) -> bool {
    STD_UNQUALIFIED.contains(&name)
}

/// Both lists (a template argument).
pub(super) fn is_std_any(name: &str) -> bool {
    is_std_unqualified(name) || is_std_qualified(name)
}

/// `_collect_qualified_parts_from_node`: the parts of a (nested)
/// `qualified_identifier`, from the EXACT node text.
pub(super) fn qualified_parts_from_node(node: Node<'_>, source: &Source) -> Vec<String> {
    let mut parts = Vec::new();
    collect_parts(node, source, &mut parts);
    parts
}

fn collect_parts(node: Node<'_>, source: &Source, parts: &mut Vec<String>) {
    for child in children(node) {
        match child.kind() {
            "namespace_identifier"
            | "identifier"
            | "type_identifier"
            | "operator_name"
            | "template_type" => parts.push(source.raw(child).to_owned()),
            "template_function" => {
                if let Some(name) = find(child, "identifier") {
                    parts.push(source.raw(name).to_owned());
                }
            }
            "qualified_identifier" => collect_parts(child, source, parts),
            _ => {}
        }
    }
}

/// `_split_template_args`: split on top-level commas, `<>`-aware.
pub(super) fn split_template_args(args: &str) -> Vec<String> {
    let mut result = Vec::new();
    let mut depth = 0_i64;
    let mut current = String::new();
    for c in args.chars() {
        match c {
            '<' => {
                depth += 1;
                current.push(c);
            }
            '>' => {
                depth -= 1;
                current.push(c);
            }
            ',' if depth == 0 => {
                result.push(strip(&current).to_owned());
                current.clear();
            }
            _ => current.push(c),
        }
    }
    let tail = strip(&current);
    if !tail.is_empty() {
        result.push(tail.to_owned());
    }
    result
}

fn collect_template_args_ast(
    node: Node<'_>,
    text: &str,
    template_params: &[String],
    depth: usize,
    out: &mut Vec<(String, bool)>,
) {
    match node.kind() {
        "template_type" => {
            if let Some(args) = node.child_by_field_name("arguments") {
                for arg in children(args) {
                    if arg.kind() == "type_descriptor" {
                        collect_udt_ast(arg, text, template_params, true, depth + 1, out);
                    }
                }
            }
        }
        "qualified_identifier" => {
            if let Some(scope) = node.child_by_field_name("scope") {
                collect_template_args_ast(scope, text, template_params, depth, out);
            }
            let mut cur = node.walk();
            for name_node in node.children_by_field_name("name", &mut cur) {
                collect_template_args_ast(name_node, text, template_params, depth, out);
            }
        }
        _ => {}
    }
}

fn collect_udt_ast(
    node: Node<'_>,
    text: &str,
    template_params: &[String],
    by_ptr_or_ref: bool,
    depth: usize,
    out: &mut Vec<(String, bool)>,
) {
    if depth > 10 {
        return;
    }
    let excluded =
        |name: &str| PRIMITIVE_TYPES.contains(&name) || template_params.iter().any(|p| p == name);
    match node.kind() {
        "type_descriptor" => {
            let (_, decl_ptr_ref) =
                declarator_has_ptr_or_array(node.child_by_field_name("declarator"));
            let effective_ptr = by_ptr_or_ref || decl_ptr_ref;
            if let Some(ty) = node.child_by_field_name("type") {
                collect_udt_ast(ty, text, template_params, effective_ptr, depth, out);
            }
        }
        "qualified_identifier" => {
            let clean = clean_cpp_type_ast_node(node, text);
            let mut had_template = find_outer_template(node).is_some();
            if !had_template && let Some(scope) = node.child_by_field_name("scope") {
                had_template =
                    scope.kind() == "template_type" || find_outer_template(scope).is_some();
            }
            if !clean.is_empty() && !excluded(&clean) {
                out.push((clean, if had_template { false } else { by_ptr_or_ref }));
            }
            collect_template_args_ast(node, text, template_params, depth, out);
        }
        "template_type" => {
            let clean = clean_cpp_type_ast_node(node, text);
            if !clean.is_empty() && !excluded(&clean) {
                out.push((clean, false));
            }
            collect_template_args_ast(node, text, template_params, depth, out);
        }
        "type_identifier" => {
            let name = slice_str(node, text);
            if !name.is_empty() && !excluded(name) && !is_keyword(name) {
                out.push((name.to_owned(), by_ptr_or_ref));
            }
        }
        "struct_specifier" | "class_specifier" | "enum_specifier" | "union_specifier" => {
            if let Some(name_node) = node.child_by_field_name("name") {
                collect_udt_ast(name_node, text, template_params, by_ptr_or_ref, depth, out);
            }
        }
        "dependent_name" => {
            for child in children(node) {
                if matches!(
                    child.kind(),
                    "type_identifier" | "qualified_identifier" | "template_type"
                ) {
                    collect_udt_ast(child, text, template_params, by_ptr_or_ref, depth, out);
                }
            }
        }
        _ => {}
    }
}

/// Extract user-defined types directly from a `tree-sitter-cpp` AST node (`type_descriptor`
/// or `declaration` / `field_declaration` type subtree) under `enhanced_graph`.
pub(super) fn user_defined_types_from_node(
    decl_or_type: Node<'_>,
    source: &Source,
    template_params: &[String],
) -> Vec<(String, bool)> {
    let mut out = Vec::new();
    if decl_or_type.kind() == "type_descriptor" {
        collect_udt_ast(
            decl_or_type,
            source.as_str(),
            template_params,
            false,
            0,
            &mut out,
        );
        return out;
    }
    let ptr_ref = decl_or_type
        .child_by_field_name("declarator")
        .is_some_and(|d| declarator_has_ptr_or_array(Some(d)).1);
    let ty_node = decl_or_type
        .child_by_field_name("type")
        .unwrap_or(decl_or_type);
    collect_udt_ast(
        ty_node,
        source.as_str(),
        template_params,
        ptr_ref,
        0,
        &mut out,
    );
    out
}

/// Extract user-defined types from a stored C++ type string by parsing it as a
/// `tree-sitter-cpp` `type_descriptor` under `enhanced_graph`.
pub(super) fn user_defined_types_from_str_ast(
    ty_str: &str,
    template_params: &[String],
) -> Vec<(String, bool)> {
    with_parsed_type_node(ty_str, |td, wrapped| {
        let mut out = Vec::new();
        collect_udt_ast(td, wrapped, template_params, false, 0, &mut out);
        out
    })
    .unwrap_or_default()
}

/// `_extract_user_defined_types_from_field`: the user-defined types a type
/// string names, each with whether it is held by pointer or reference.
///
/// Python quirks kept: `const` / `volatile` are removed as SUBSTRINGS
/// (`constexpr_t` loses its `const`), a template argument is always
/// "pointer or reference", and the template name is not namespace-stripped.
pub(super) fn user_defined_types(
    field_type: &str,
    template_params: &[String],
    depth: usize,
) -> Vec<(String, bool)> {
    if depth > 10 {
        return Vec::new();
    }
    let excluded =
        |name: &str| PRIMITIVE_TYPES.contains(&name) || template_params.iter().any(|p| p == name);
    let mut results = Vec::new();
    let is_pointer_or_ref = field_type.contains('*') || field_type.contains('&');
    let stripped = field_type
        .replace("const", "")
        .replace("volatile", "")
        .replace(['*', '&'], "");
    let mut base = strip(&stripped).to_owned();
    for prefix in ["enum ", "struct ", "class ", "union "] {
        if let Some(rest) = base.strip_prefix(prefix) {
            let rest = strip(rest).to_owned();
            base = rest;
            break;
        }
    }
    if let (Some(open), Some(close)) = (base.find('<'), base.rfind('>')) {
        let template_base = strip(&base[..open]);
        if !template_base.is_empty() && !excluded(template_base) {
            results.push((template_base.to_owned(), false));
        }
        // Python's `base[start+1:end]` is empty when `>` precedes `<`.
        let args = base.get(open + 1..close).unwrap_or("");
        for arg in split_template_args(args) {
            let cleaned = arg.replace("const", "").replace(['*', '&'], "");
            let clean = strip(&cleaned);
            if clean.is_empty() || excluded(clean) {
                continue;
            }
            if clean.contains('<') && clean.contains('>') {
                results.extend(user_defined_types(clean, template_params, depth + 1));
            } else {
                results.push((clean.to_owned(), true));
            }
        }
    } else if !base.is_empty() && !excluded(&base) {
        results.push((base, is_pointer_or_ref));
    }
    results
}

/// `name[0].isupper()` for a non-empty name.
pub(super) fn starts_upper(name: &str) -> bool {
    name.chars().next().is_some_and(char::is_uppercase)
}

/// Standard C++ template metafunction names that wrap or select another type
/// rather than acting as direct target classes for `AliasOf` / `receiver_type`.
pub(super) fn is_cpp_type_trait_metafunction(name: &str) -> bool {
    let short = name.rsplit("::").next().unwrap_or(name);
    let short = short.rsplit('.').next().unwrap_or(short);
    matches!(
        short,
        "conditional_t"
            | "conditional"
            | "enable_if_t"
            | "enable_if"
            | "decay_t"
            | "decay"
            | "remove_cvref_t"
            | "remove_cvref"
            | "remove_cv_t"
            | "remove_cv"
            | "remove_const_t"
            | "remove_const"
            | "remove_volatile_t"
            | "remove_volatile"
            | "remove_reference_t"
            | "remove_reference"
            | "add_pointer_t"
            | "add_pointer"
            | "type_identity_t"
            | "type_identity"
            | "underlying_type_t"
            | "underlying_type"
            | "common_type_t"
            | "common_type"
            | "invoke_result_t"
            | "invoke_result"
            | "result_of_t"
            | "result_of"
            | "void_t"
    )
}

fn deref_td_node(td: Node<'_>, text: &str, depth: usize) -> String {
    if depth >= 4 {
        return clean_cpp_type_ast_node(td, text);
    }
    if declarator_is_raw_pointer(td.child_by_field_name("declarator")) {
        return clean_cpp_type_ast_node(td, text);
    }
    if let Some(tmpl) = find_outer_template(td)
        && let Some(name_node) = tmpl.child_by_field_name("name")
    {
        let outer_short = slice_str(name_node, text);
        if matches!(
            outer_short,
            "unique_ptr"
                | "shared_ptr"
                | "weak_ptr"
                | "optional"
                | "expected"
                | "reference_wrapper"
        ) && let Some(args) = tmpl.child_by_field_name("arguments")
            && let Some(first) = children(args)
                .into_iter()
                .find(|c| c.kind() == "type_descriptor")
        {
            let unwrapped = deref_td_node(first, text, depth + 1);
            if !unwrapped.is_empty() {
                return unwrapped;
            }
        }
    }
    clean_cpp_type_ast_node(td, text)
}

fn clean_dot_td_node(td: Node<'_>, text: &str, depth: usize) -> String {
    if depth >= 4 {
        return clean_cpp_type_ast_node(td, text);
    }
    if !declarator_is_raw_pointer(td.child_by_field_name("declarator"))
        && let Some(tmpl) = find_outer_template(td)
        && let Some(name_node) = tmpl.child_by_field_name("name")
        && slice_str(name_node, text) == "reference_wrapper"
        && let Some(args) = tmpl.child_by_field_name("arguments")
        && let Some(first) = children(args)
            .into_iter()
            .find(|c| c.kind() == "type_descriptor")
    {
        let unwrapped = clean_dot_td_node(first, text, depth + 1);
        if !unwrapped.is_empty() {
            return unwrapped;
        }
    }
    clean_cpp_type_ast_node(td, text)
}

/// Recursively unwrap raw pointers and standard C++ smart pointers/optionals
/// for `->` (`operator->`) dereferences (bounded to 4 hops) before stripping
/// templates via the `tree-sitter-cpp` `type_descriptor` AST.
pub(super) fn deref_cpp_arrow_type(raw: &str) -> String {
    with_parsed_type_node(raw, |td, wrapped| deref_td_node(td, wrapped, 0)).unwrap_or_default()
}

/// Clean a C++ receiver type for `.` member access WITHOUT dereferencing smart
/// pointers or optionals (except `std::reference_wrapper<T>`), so
/// `p.release()` / `opt.reset()` stays on `unique_ptr` / `optional`.
pub(super) fn clean_cpp_dot_type(raw: &str) -> String {
    with_parsed_type_node(raw, |td, wrapped| clean_dot_td_node(td, wrapped, 0)).unwrap_or_default()
}

/// Extract the first element type `Elem` from a templated sequence/span
/// container `Container<Elem, ...>` via the `tree-sitter-cpp` AST (excluding
/// maps, pairs, tuples, variants, and smart-pointer/optional wrappers).
pub(super) fn extract_cpp_sequence_element_type(raw: &str) -> Option<String> {
    with_parsed_type_node(raw, |td, wrapped| {
        let tmpl = find_outer_template(td)?;
        let name_node = tmpl.child_by_field_name("name")?;
        let outer_short = slice_str(name_node, wrapped);
        if matches!(
            outer_short,
            "map"
                | "multimap"
                | "unordered_map"
                | "unordered_multimap"
                | "flat_map"
                | "flat_multimap"
                | "flat_hash_map"
                | "node_hash_map"
                | "btree_map"
                | "dense_hash_map"
                | "sparse_hash_map"
                | "concurrent_hash_map"
                | "hash_map"
                | "pair"
                | "tuple"
                | "variant"
                | "unique_ptr"
                | "shared_ptr"
                | "weak_ptr"
                | "optional"
                | "expected"
        ) {
            return None;
        }
        let args = tmpl.child_by_field_name("arguments")?;
        let first = children(args)
            .into_iter()
            .find(|c| c.kind() == "type_descriptor")?;
        let first_txt = trim_type_ws(slice_str(first, wrapped));
        (!first_txt.is_empty()).then(|| first_txt.to_owned())
    })
    .flatten()
}

/// Normalize C++ operator function/method names under `enhanced_graph`
/// (e.g. `"operator +"` -> `"operator+"`, `"operator ()"` -> `"operator()"`),
/// preserving the separating space for named operators like `"operator new"`
/// or conversion operators like `"operator bool"`.
pub(super) fn normalize_cpp_operator_name(raw: &str) -> String {
    let Some(rest) = raw.strip_prefix("operator") else {
        return raw.to_owned();
    };
    let trimmed = rest.trim();
    if trimmed.is_empty() {
        return "operator".to_owned();
    }
    if trimmed
        .chars()
        .next()
        .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
    {
        let mut collapsed = String::with_capacity(trimmed.len());
        let mut prev_ws = false;
        for ch in trimmed.chars() {
            if ch.is_ascii_whitespace() {
                if !collapsed.is_empty() && !prev_ws {
                    collapsed.push(' ');
                }
                prev_ws = true;
            } else {
                if (ch == '[' || ch == ']') && collapsed.ends_with(' ') {
                    collapsed.pop();
                }
                collapsed.push(ch);
                prev_ws = false;
            }
        }
        let collapsed = collapsed.trim_end();
        format!("operator {collapsed}")
    } else {
        let compact: String = trimmed
            .chars()
            .filter(|c| !c.is_ascii_whitespace())
            .collect();
        format!("operator{compact}")
    }
}

/// Collect qualified identifier segments cleanly for `enhanced_graph` mode,
/// including `template_type`, `template_function`, `destructor_name`, and
/// `operator_name` while stripping `<...>` template argument lists from
/// qualifier segments (`Foo<T>::bar` -> `["Foo", "bar"]`).
pub(super) fn collect_qualified_clean(node: Node<'_>, source: &Source, parts: &mut Vec<String>) {
    for child in children(node) {
        match child.kind() {
            "namespace_identifier"
            | "identifier"
            | "type_identifier"
            | "field_identifier"
            | "operator_name"
            | "operator_cast"
            | "destructor_name" => {
                let txt = source.text(child);
                if !txt.is_empty() {
                    if matches!(child.kind(), "operator_name" | "operator_cast")
                        || txt.starts_with("operator")
                    {
                        parts.push(normalize_cpp_operator_name(txt));
                    } else {
                        parts.push(txt.to_owned());
                    }
                }
            }
            "template_type" | "template_function" | "template_method" => {
                if let Some(base) = find_any(
                    child,
                    &[
                        "type_identifier",
                        "identifier",
                        "field_identifier",
                        "operator_name",
                        "destructor_name",
                    ],
                ) {
                    let txt = source.text(base);
                    if !txt.is_empty() {
                        if base.kind() == "operator_name" || txt.starts_with("operator") {
                            parts.push(normalize_cpp_operator_name(txt));
                        } else {
                            parts.push(txt.to_owned());
                        }
                    }
                }
            }
            "qualified_identifier" => collect_qualified_clean(child, source, parts),
            _ => {}
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn udt(t: &str) -> Vec<(String, bool)> {
        user_defined_types(t, &["T".to_owned()], 0)
    }

    fn pair(n: &str, p: bool) -> (String, bool) {
        (n.to_owned(), p)
    }

    #[test]
    fn type_strings_decompose_as_python_does() {
        assert_eq!(udt("Point"), [pair("Point", false)]);
        assert_eq!(udt("const Point&"), [pair("Point", true)]);
        assert_eq!(udt("int"), []);
        assert_eq!(udt("T*"), []);
        assert_eq!(
            udt("std::map<string, std::vector<Foo*>>"),
            [
                pair("std::map", false),
                pair("std::vector", false),
                pair("Foo", true)
            ]
        );
        assert_eq!(udt("enum Color"), [pair("Color", false)]);
        assert_eq!(udt("constexpr_t"), [pair("expr_t", false)]);
        assert_eq!(udt("a>b<c"), [pair("a>b", false)]);
    }

    #[test]
    fn template_arguments_split_at_top_level_commas() {
        assert_eq!(
            split_template_args(" a, b<c, d> ,e "),
            ["a", "b<c, d>", "e"]
        );
        assert_eq!(split_template_args("a,"), ["a"]);
        assert_eq!(split_template_args(",a"), ["", "a"]);
    }
}
