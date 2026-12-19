//! Function signatures and bodies: `calls`, `creates` and `references`.
//!
//! The Python body walk (`_walk_body`) handles a node and then STILL walks
//! all its children, except for `await`, closure and `return` expressions.
//! Python quirk: a struct literal walks its field values itself and then
//! again through that generic recursion, so a call or literal inside a
//! field value is recorded twice. The port keeps the duplicates; the
//! Python parser does not de-duplicate (`validate_result` is not called).

use super::visitor::{Visitor, child_of_kind, children, children_of_kind, object};
use super::{is_builtin_macro, is_builtin_type};
use crate::model::RelationshipType;
use serde_json::{Map, Value};
use std::collections::{HashMap, HashSet};
use tree_sitter::Node;

type RawAliasEntry = (
    Vec<String>,
    String,
    Option<(super::ScopedTypeRef, String)>,
    Option<String>,
);
type TypeItemAliasEntry = (
    String,
    Option<(super::ScopedTypeRef, String)>,
    Option<String>,
);
type AliasErrUpdate = ((Vec<String>, String), (super::ScopedTypeRef, String));

const WRAPPER_UNWRAP_TYPES: &[&str] = &[
    "Box",
    "Arc",
    "Rc",
    "Cell",
    "RefCell",
    "Mutex",
    "RwLock",
    "MutexGuard",
    "RwLockReadGuard",
    "RwLockWriteGuard",
    "Ref",
    "RefMut",
    "Option",
    "Result",
    "Pin",
    "Cow",
    "ManuallyDrop",
];

const ITER_UNWRAP_TYPES: &[&str] = &[
    "Vec",
    "VecDeque",
    "HashSet",
    "BTreeSet",
    "LinkedList",
    "Iter",
    "IterMut",
    "IntoIter",
    "Drain",
    "Slice",
];

const MAX_MACRO_TT_BYTES: usize = 16_384;
const MAX_MACRO_REPARSE_DEPTH: usize = 3;
const MAX_ALIAS_HOPS: usize = 3;

struct SavedLocalEnv {
    bindings: HashSet<String>,
    vars: HashMap<String, String>,
    inits: HashMap<String, String>,
    var_refs: HashMap<String, super::ScopedTypeRef>,
    var_raw_types: HashMap<String, (super::LexicalScope, super::RawTypeArg)>,
    surface_forms: HashMap<String, super::SurfaceRefForm>,
    init_facts: HashMap<String, super::MethodReceiverFact>,
    macro_defs: HashMap<String, bool>,
    unqual_macros: HashMap<String, Vec<String>>,
    block_unqual_macros: Vec<String>,
}

fn slice_of<'a>(src: &'a str, node: Node<'_>) -> &'a str {
    crate::visit_support::raw_node_text(src, node)
}

fn type_short_name<'a>(src: &'a str, node: Node<'_>) -> &'a str {
    match node.kind() {
        "type_identifier" | "primitive_type" | "identifier" | "self" => slice_of(src, node),
        "scoped_type_identifier" | "scoped_identifier" => node
            .child_by_field_name("name")
            .map_or("", |n| type_short_name(src, n)),
        "generic_type" => node
            .child_by_field_name("type")
            .map_or("", |t| type_short_name(src, t)),
        "qualified_type" => node
            .child_by_field_name("type")
            .map_or("", |t| type_short_name(src, t)),
        "bracketed_type" => children(node)
            .into_iter()
            .find(Node::is_named)
            .map_or("", |t| type_short_name(src, t)),
        _ => "",
    }
}

fn is_non_type_arg_kind(kind: &str) -> bool {
    matches!(kind, "lifetime" | "use_bounds")
}

fn classify_surface_wrapper(short: &str) -> Option<super::SurfaceLayer> {
    match short {
        "Box" | "ManuallyDrop" => Some(super::SurfaceLayer::Box),
        "Rc" => Some(super::SurfaceLayer::Rc),
        "Arc" => Some(super::SurfaceLayer::Arc),
        "Cow" => Some(super::SurfaceLayer::Cow),
        "Pin" => Some(super::SurfaceLayer::Pin),
        "Option" => Some(super::SurfaceLayer::Option),
        "Result" => Some(super::SurfaceLayer::Result),
        "Mutex" | "RwLock" => Some(super::SurfaceLayer::Lock),
        "Cell" | "RefCell" => Some(super::SurfaceLayer::Cell),
        "LockResult" => Some(super::SurfaceLayer::LockResult),
        "MutexGuard" | "RwLockWriteGuard" | "RefMut" => Some(super::SurfaceLayer::MutGuard),
        "RwLockReadGuard" | "Ref" => Some(super::SurfaceLayer::SharedGuard),
        _ => None,
    }
}

pub(super) fn non_lifetime_type_arg_nodes(args_node: Node<'_>) -> Vec<Node<'_>> {
    children(args_node)
        .into_iter()
        .filter(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
        .map(|c| {
            if c.kind() == "type_binding" {
                c.child_by_field_name("type").unwrap_or(c)
            } else {
                c
            }
        })
        .collect()
}

fn first_type_arg(args_node: Node<'_>) -> Option<Node<'_>> {
    children(args_node)
        .into_iter()
        .filter(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
        .find_map(|c| {
            if c.kind() == "type_binding" {
                c.child_by_field_name("type")
            } else {
                Some(c)
            }
        })
}

fn classify_wrapper_type(short: &str) -> Option<super::WrapperKind> {
    match short {
        "Option" => Some(super::WrapperKind::Option),
        "Result" => Some(super::WrapperKind::Result),
        "Mutex" | "RwLock" => Some(super::WrapperKind::Lock),
        "Cell" | "RefCell" => Some(super::WrapperKind::Cell),
        "MutexGuard" | "RwLockReadGuard" | "RwLockWriteGuard" | "Ref" | "RefMut" => {
            Some(super::WrapperKind::Guard)
        }
        "Box" | "Arc" | "Rc" | "Pin" | "Cow" | "ManuallyDrop" => Some(super::WrapperKind::SmartPtr),
        _ => None,
    }
}

fn unwrap_rust_core_type_node_with_wrappers<'a>(
    src: &str,
    mut node: Node<'a>,
) -> Option<(Node<'a>, Vec<super::WrapperKind>)> {
    let mut wrappers = Vec::new();
    for _ in 0..8 {
        match node.kind() {
            "reference_type" | "pointer_type" | "qualified_type" => {
                node = node.child_by_field_name("type")?;
            }
            "dynamic_type" | "abstract_type" => {
                node = node.child_by_field_name("trait")?;
            }
            "bounded_type" => {
                node = children(node)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?;
            }
            "tuple_type" => {
                let elems: Vec<Node<'_>> =
                    children(node).into_iter().filter(Node::is_named).collect();
                if elems.len() == 1 {
                    node = elems[0];
                } else {
                    return None;
                }
            }
            "generic_type" => {
                let outer_short = node
                    .child_by_field_name("type")
                    .map_or("", |t| type_short_name(src, t));
                if let Some(wk) = classify_wrapper_type(outer_short)
                    && let Some(args) = node.child_by_field_name("type_arguments")
                    && let Some(arg) = first_type_arg(args)
                {
                    wrappers.push(wk);
                    node = arg;
                } else {
                    return Some((node, wrappers));
                }
            }
            "bracketed_type" => {
                node = children(node).into_iter().find(Node::is_named)?;
            }
            "scoped_type_identifier"
            | "type_identifier"
            | "primitive_type"
            | "scoped_identifier"
            | "identifier"
            | "self" => return Some((node, wrappers)),
            _ => return None,
        }
    }
    Some((node, wrappers))
}

fn unwrap_rust_iter_elem_node_with_wrappers<'a>(
    src: &str,
    mut node: Node<'a>,
) -> Option<(Node<'a>, Vec<super::WrapperKind>)> {
    for _ in 0..8 {
        match node.kind() {
            "reference_type" | "pointer_type" | "qualified_type" => {
                node = node.child_by_field_name("type")?;
            }
            "array_type" => {
                return unwrap_rust_core_type_node_with_wrappers(
                    src,
                    node.child_by_field_name("element")?,
                );
            }
            "generic_type" => {
                let outer_short = node
                    .child_by_field_name("type")
                    .map_or("", |t| type_short_name(src, t));
                if let Some(args) = node.child_by_field_name("type_arguments")
                    && let Some(arg) = first_type_arg(args)
                {
                    if ITER_UNWRAP_TYPES.contains(&outer_short) {
                        return unwrap_rust_core_type_node_with_wrappers(src, arg);
                    }
                    if classify_wrapper_type(outer_short).is_some() {
                        node = arg;
                        continue;
                    }
                }
                return unwrap_rust_core_type_node_with_wrappers(src, node);
            }
            _ => return unwrap_rust_core_type_node_with_wrappers(src, node),
        }
    }
    unwrap_rust_core_type_node_with_wrappers(src, node)
}

fn unwrap_rust_result_err_arg_node<'a>(src: &str, mut ty: Node<'a>) -> Option<Node<'a>> {
    while matches!(
        ty.kind(),
        "reference_type" | "pointer_type" | "bounded_type" | "bracketed_type"
    ) {
        ty = match ty.kind() {
            "reference_type" | "pointer_type" => ty.child_by_field_name("type")?,
            _ => children(ty)
                .into_iter()
                .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?,
        };
    }
    if ty.kind() != "generic_type" {
        return None;
    }
    let outer_short = ty
        .child_by_field_name("type")
        .map_or("", |t| type_short_name(src, t));
    if outer_short != "Result" {
        return None;
    }
    let args_node = ty.child_by_field_name("type_arguments")?;
    let mut type_args = children(args_node)
        .into_iter()
        .filter(|c| c.is_named() && !is_non_type_arg_kind(c.kind()));
    let _first = type_args.next()?;
    type_args.next()
}

fn fn_item_is_async(node: Node<'_>) -> bool {
    children(node).into_iter().any(|c| {
        c.kind() == "async"
            || (c.kind() == "function_modifiers"
                && children(c).into_iter().any(|m| m.kind() == "async"))
    })
}

fn block_can_mutate_current_locals(node: Node<'_>) -> bool {
    let mut stack = vec![node];
    let mut visited = 0usize;
    while let Some(cur) = stack.pop() {
        visited += 1;
        if visited > 128 {
            return true;
        }
        for child in children(cur) {
            match child.kind() {
                "let_declaration" | "macro_invocation" | "let_condition" => return true,
                "block" | "unsafe_block" | "async_block" | "try_block" | "const_block"
                | "gen_block" | "if_expression" | "while_expression" | "match_expression"
                | "for_expression" | "loop_expression" | "closure_expression" | "function_item" => {
                }
                _ => {
                    if child.named_child_count() > 0 {
                        stack.push(child);
                    }
                }
            }
        }
    }
    false
}

fn clean_rust_type_node(src: &str, node: Node<'_>, impl_target: Option<&str>) -> String {
    match node.kind() {
        "reference_type" | "pointer_type" => node
            .child_by_field_name("type")
            .map(|inner| clean_rust_type_node(src, inner, impl_target))
            .unwrap_or_default(),
        "dynamic_type" | "abstract_type" => node
            .child_by_field_name("trait")
            .map(|inner| clean_rust_type_node(src, inner, impl_target))
            .unwrap_or_default(),
        "bounded_type" => children(node)
            .into_iter()
            .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
            .map(|inner| clean_rust_type_node(src, inner, impl_target))
            .unwrap_or_default(),
        "tuple_type" => {
            let elems: Vec<Node<'_>> = children(node).into_iter().filter(Node::is_named).collect();
            if elems.len() == 1 {
                clean_rust_type_node(src, elems[0], impl_target)
            } else {
                String::new()
            }
        }
        "generic_type" => {
            let outer_short = node
                .child_by_field_name("type")
                .map_or("", |t| type_short_name(src, t));
            if WRAPPER_UNWRAP_TYPES.contains(&outer_short)
                && let Some(args) = node.child_by_field_name("type_arguments")
                && let Some(arg) = first_type_arg(args)
            {
                let inner_clean = clean_rust_type_node(src, arg, impl_target);
                if !inner_clean.is_empty() {
                    return inner_clean;
                }
            }
            if outer_short == "Self"
                && let Some(target) = impl_target
            {
                target.to_owned()
            } else {
                outer_short.to_owned()
            }
        }
        "scoped_type_identifier"
        | "type_identifier"
        | "primitive_type"
        | "scoped_identifier"
        | "identifier"
        | "self" => {
            let short = type_short_name(src, node);
            if short == "Self"
                && let Some(target) = impl_target
            {
                target.to_owned()
            } else {
                short.to_owned()
            }
        }
        "bracketed_type" => children(node)
            .into_iter()
            .find(Node::is_named)
            .map(|inner| clean_rust_type_node(src, inner, impl_target))
            .unwrap_or_default(),
        "qualified_type" => node
            .child_by_field_name("type")
            .map(|inner| clean_rust_type_node(src, inner, impl_target))
            .unwrap_or_default(),
        _ => String::new(),
    }
}

fn unqualified_type_head_ident<'a>(src: &'a str, mut node: Node<'_>) -> Option<&'a str> {
    for _ in 0..8 {
        match node.kind() {
            "reference_type" | "pointer_type" | "bracketed_type" => {
                node = node.child_by_field_name("type")?;
            }
            "bounded_type" => {
                node = children(node)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?;
            }
            _ => break,
        }
    }
    match node.kind() {
        "type_identifier" => Some(super::strip_raw_ident(slice_of(src, node))),
        "generic_type" => node
            .child_by_field_name("type")
            .filter(|h| h.kind() == "type_identifier")
            .map(|h| super::strip_raw_ident(slice_of(src, h))),
        _ => None,
    }
}

pub(super) fn collect_use_bound_names_ast(node: Node<'_>, src: &str, out: &mut Vec<String>) {
    match node.kind() {
        "identifier" | "type_identifier" => {
            let raw = crate::visit_support::ident(src, node).unwrap_or_else(|| slice_of(src, node));
            let clean = super::strip_raw_ident(raw);
            if !clean.is_empty() && !matches!(clean, "_" | "self" | "super" | "crate") {
                out.push(clean.to_owned());
            }
        }
        "scoped_identifier" => {
            if let Some(name_n) = node.child_by_field_name("name") {
                collect_use_bound_names_ast(name_n, src, out);
            }
        }
        "use_as_clause" => {
            if let Some(alias_n) = node.child_by_field_name("alias") {
                collect_use_bound_names_ast(alias_n, src, out);
            }
        }
        "scoped_use_list" => {
            if let Some(list_n) = node.child_by_field_name("list") {
                collect_use_bound_names_ast(list_n, src, out);
            }
        }
        "use_declaration" | "use_list" => {
            for child in children(node) {
                if child.is_named() {
                    collect_use_bound_names_ast(child, src, out);
                }
            }
        }
        _ => {}
    }
}

fn collect_tt_all_idents(node: Node<'_>, src: &str, out: &mut Vec<String>) {
    if node.kind() == "identifier" {
        let raw = crate::visit_support::ident(src, node).unwrap_or_else(|| slice_of(src, node));
        let clean = super::strip_raw_ident(raw);
        if !clean.is_empty() && !is_builtin_type(clean) {
            out.push(clean.to_owned());
        }
        return;
    }
    for child in children(node) {
        collect_tt_all_idents(child, src, out);
    }
}

fn is_select_arm_assign_tok(kids: &[Node<'_>], idx: usize) -> bool {
    let tok = kids[idx];
    if tok.kind() != "=" {
        return false;
    }
    if let Some(prev) = idx.checked_sub(1).and_then(|i| kids.get(i))
        && prev.end_position() == tok.start_position()
        && matches!(prev.kind(), "=" | "!" | "<" | ">")
    {
        return false;
    }
    if let Some(next) = kids.get(idx + 1)
        && tok.end_position() == next.start_position()
        && matches!(next.kind(), "=" | ">")
    {
        return false;
    }
    true
}

fn collect_select_arm_idents(tt: Node<'_>, src: &str) -> Vec<String> {
    let kids = children(tt);
    let mut out = Vec::new();
    let mut arm_start = 0usize;
    let mut in_rhs = false;
    for (idx, child) in kids.iter().enumerate() {
        if !in_rhs && is_select_arm_assign_tok(&kids, idx) {
            for pat_node in kids.iter().take(idx).skip(arm_start) {
                collect_tt_all_idents(*pat_node, src, &mut out);
            }
            in_rhs = true;
            continue;
        }
        if matches!(child.kind(), "," | ";")
            || (in_rhs
                && child.kind() == "token_tree"
                && children(*child).first().is_some_and(|c| c.kind() == "{"))
        {
            in_rhs = false;
            arm_start = idx + 1;
        }
    }
    out
}

fn use_decl_has_wildcard(node: Node<'_>) -> bool {
    if node.kind() == "use_wildcard" {
        return true;
    }
    children(node).into_iter().any(use_decl_has_wildcard)
}

fn collect_lhs_pattern_idents_slice(kids: &[Node<'_>], src: &str, out: &mut Vec<String>) {
    for (idx, node) in kids.iter().enumerate() {
        match node.kind() {
            "token_tree" => {
                let inner = children(*node);
                collect_lhs_pattern_idents_slice(&inner, src, out);
            }
            "identifier" => {
                let raw =
                    crate::visit_support::ident(src, *node).unwrap_or_else(|| slice_of(src, *node));
                let clean = super::strip_raw_ident(raw);
                if clean.is_empty()
                    || matches!(
                        clean,
                        "_" | "let"
                            | "mut"
                            | "ref"
                            | "box"
                            | "true"
                            | "false"
                            | "None"
                            | "self"
                            | "Self"
                            | "crate"
                            | "super"
                    )
                {
                    continue;
                }
                let followed_by_path_or_call = kids.get(idx + 1).is_some_and(|next| {
                    matches!(next.kind(), "(" | "{" | "::" | "!")
                        || (next.kind() == "token_tree"
                            && children(*next)
                                .first()
                                .is_some_and(|c| matches!(c.kind(), "(" | "{")))
                });
                if !followed_by_path_or_call {
                    out.push(clean.to_owned());
                }
            }
            _ => {}
        }
    }
}

fn collect_macro_lhs_bindings(tt: Node<'_>, src: &str) -> Vec<String> {
    let kids = children(tt);
    let mut out = Vec::new();
    let mut stmt_start = 0usize;
    let mut in_rhs = false;
    for (idx, child) in kids.iter().enumerate() {
        if !in_rhs && is_select_arm_assign_tok(&kids, idx) {
            let lhs_kids: Vec<Node<'_>> = kids
                .iter()
                .skip(stmt_start)
                .take(idx.saturating_sub(stmt_start))
                .copied()
                .collect();
            collect_lhs_pattern_idents_slice(&lhs_kids, src, &mut out);
            in_rhs = true;
            continue;
        }
        if matches!(child.kind(), "," | ";") {
            in_rhs = false;
            stmt_start = idx + 1;
        }
    }
    out
}

fn root_ident_of_expr<'a>(src: &'a str, mut node: Node<'_>) -> Option<&'a str> {
    for _ in 0..8 {
        match node.kind() {
            "identifier" => {
                let raw =
                    crate::visit_support::ident(src, node).unwrap_or_else(|| slice_of(src, node));
                let clean = super::strip_raw_ident(raw);
                return (!clean.is_empty()).then_some(clean);
            }
            "field_expression" => {
                node = node.child(0)?;
            }
            "reference_expression"
            | "parenthesized_expression"
            | "try_expression"
            | "await_expression"
            | "unary_expression" => {
                node = node
                    .child_by_field_name("value")
                    .or_else(|| node.child_by_field_name("argument"))
                    .or_else(|| node.named_child(0))?;
            }
            _ => return None,
        }
    }
    None
}

fn macro_def_node_has_item_or_tt_spec(node: Node<'_>, src: &str) -> bool {
    if node.kind() == "fragment_specifier" && matches!(slice_of(src, node), "item" | "tt" | "stmt")
    {
        return true;
    }
    if node.child_count() == 0 && matches!(slice_of(src, node), "item" | "tt" | "stmt") {
        return true;
    }
    children(node)
        .into_iter()
        .any(|c| macro_def_node_has_item_or_tt_spec(c, src))
}

fn macro_def_rhs_may_emit_item(node: Node<'_>, src: &str, unsafe_metavar: bool) -> bool {
    if matches!(node.kind(), "metavariable" | "$") {
        return unsafe_metavar;
    }
    if node.child_count() == 0 {
        let tok = slice_of(src, node);
        return matches!(
            tok,
            "struct"
                | "enum"
                | "trait"
                | "type"
                | "union"
                | "fn"
                | "mod"
                | "use"
                | "const"
                | "static"
                | "extern"
                | "macro_rules"
                | "macro"
                | "impl"
                | "!"
        ) || (unsafe_metavar && tok == "$");
    }
    children(node)
        .into_iter()
        .any(|c| macro_def_rhs_may_emit_item(c, src, unsafe_metavar))
}

pub(super) fn macro_def_is_provably_item_free(node: Node<'_>, src: &str) -> bool {
    let mut saw_rule = false;
    for child in children(node) {
        if child.kind() != "macro_rule" {
            continue;
        }
        saw_rule = true;
        let kids = children(child);
        let Some(arrow_pos) = kids.iter().position(|c| c.kind() == "=>") else {
            return false;
        };
        let unsafe_mv = kids
            .iter()
            .take(arrow_pos)
            .any(|n| macro_def_node_has_item_or_tt_spec(*n, src));
        let rhs: Vec<Node<'_>> = kids.into_iter().skip(arrow_pos + 1).collect();
        if rhs.is_empty()
            || rhs
                .iter()
                .any(|n| macro_def_rhs_may_emit_item(*n, src, unsafe_mv))
        {
            return false;
        }
    }
    saw_rule
}

fn macro_def_node_has_unsafe_frag(node: Node<'_>, src: &str) -> bool {
    let mut stack = vec![node];
    while let Some(cur) = stack.pop() {
        if cur.kind() == "fragment_specifier"
            && matches!(slice_of(src, cur), "item" | "tt" | "stmt" | "block")
        {
            return true;
        }
        if cur.child_count() == 0 && matches!(slice_of(src, cur), "item" | "tt" | "stmt" | "block")
        {
            return true;
        }
        for c in children(cur).into_iter().rev() {
            stack.push(c);
        }
    }
    false
}

fn macro_rule_rhs_is_impl_free(rhs: &[Node<'_>], src: &str, unsafe_mv: bool) -> bool {
    let mut prev_tok: Option<&str> = None;
    let mut stack: Vec<Node<'_>> = rhs.iter().rev().copied().collect();
    while let Some(cur) = stack.pop() {
        let ck = cur.kind();
        if matches!(ck, "line_comment" | "block_comment") {
            continue;
        }
        if matches!(ck, "metavariable" | "$") && unsafe_mv {
            return false;
        }
        if cur.child_count() == 0 {
            let tok = super::strip_raw_ident(slice_of(src, cur));
            if matches!(tok, "impl" | "macro_rules" | "macro") {
                return false;
            }
            if unsafe_mv && tok == "$" {
                return false;
            }
            if tok == "!"
                && !prev_tok.is_some_and(|p| {
                    is_builtin_macro(p)
                        || matches!(
                            p,
                            "dbg" | "info" | "debug" | "warn" | "error" | "trace" | "format_args"
                        )
                })
            {
                return false;
            }
            if !tok.is_empty() {
                prev_tok = Some(tok);
            }
        } else {
            for c in children(cur).into_iter().rev() {
                stack.push(c);
            }
        }
    }
    true
}

fn macro_def_is_provably_impl_free(node: Node<'_>, src: &str) -> bool {
    let mut saw_rule = false;
    for child in children(node) {
        if child.kind() != "macro_rule" {
            continue;
        }
        saw_rule = true;
        let kids = children(child);
        let Some(arrow_pos) = kids.iter().position(|c| c.kind() == "=>") else {
            return false;
        };
        let unsafe_mv = kids
            .iter()
            .take(arrow_pos)
            .any(|n| macro_def_node_has_unsafe_frag(*n, src));
        let rhs: Vec<Node<'_>> = kids.into_iter().skip(arrow_pos + 1).collect();
        if rhs.is_empty() || !macro_rule_rhs_is_impl_free(&rhs, src, unsafe_mv) {
            return false;
        }
    }
    saw_rule
}

fn collect_macro_rule_rhs_idents(node: Node<'_>, src: &str) -> (Vec<String>, bool) {
    let mut out = Vec::new();
    let mut seen: HashSet<String> = HashSet::new();
    let mut may_synth_any_type = false;
    for child in children(node) {
        if child.kind() != "macro_rule" {
            continue;
        }
        let kids = children(child);
        let Some(arrow_pos) = kids.iter().position(|c| c.kind() == "=>") else {
            continue;
        };
        let mut stack: Vec<Node<'_>> = kids.into_iter().skip(arrow_pos + 1).rev().collect();
        while let Some(cur) = stack.pop() {
            let ck = cur.kind();
            if matches!(ck, "line_comment" | "block_comment") {
                continue;
            }
            if matches!(ck, "identifier" | "type_identifier") {
                let raw =
                    crate::visit_support::ident(src, cur).unwrap_or_else(|| slice_of(src, cur));
                let clean = super::strip_raw_ident(raw);
                if matches!(clean, "paste" | "concat_idents" | "include") {
                    may_synth_any_type = true;
                }
                if !clean.is_empty()
                    && !matches!(clean, "Self" | "self" | "super" | "crate" | "_")
                    && seen.insert(clean.to_owned())
                {
                    out.push(clean.to_owned());
                }
            }
            for c in children(cur).into_iter().rev() {
                stack.push(c);
            }
        }
    }
    (out, may_synth_any_type)
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum MacroCallSiteKind {
    Item,
    BlockStmt,
}

fn classify_macro_invocation_site(mac: Node<'_>) -> Option<MacroCallSiteKind> {
    let parent = mac.parent()?;
    match parent.kind() {
        "source_file" => Some(MacroCallSiteKind::Item),
        "declaration_list" if parent.parent().is_some_and(|gp| gp.kind() == "mod_item") => {
            Some(MacroCallSiteKind::Item)
        }
        "block" => Some(MacroCallSiteKind::BlockStmt),
        "expression_statement" => {
            let gp = parent.parent()?;
            if gp.kind() == "source_file"
                || (gp.kind() == "declaration_list"
                    && gp.parent().is_some_and(|ggp| ggp.kind() == "mod_item"))
            {
                Some(MacroCallSiteKind::Item)
            } else if gp.kind() == "block" {
                Some(MacroCallSiteKind::BlockStmt)
            } else {
                None
            }
        }
        _ => None,
    }
}

fn token_tree_has_arg_token(tt: Node<'_>) -> bool {
    children(tt).into_iter().any(|c| {
        !matches!(
            c.kind(),
            "(" | ")" | "[" | "]" | "{" | "}" | "line_comment" | "block_comment"
        )
    })
}

fn token_tree_has_out_dir_env(tt: Node<'_>, source: &str) -> bool {
    let mut stack = vec![tt];
    while let Some(cur) = stack.pop() {
        let ck = cur.kind();
        if (ck == "string_content" && slice_of(source, cur) == "OUT_DIR")
            || (ck == "string_literal" && slice_of(source, cur) == "\"OUT_DIR\"")
        {
            return true;
        }
        for c in children(cur).into_iter().rev() {
            stack.push(c);
        }
    }
    false
}

fn token_tree_has_impl_token(tt: Node<'_>, source: &str) -> bool {
    let mut stack = vec![tt];
    while let Some(cur) = stack.pop() {
        let ck = cur.kind();
        if matches!(ck, "line_comment" | "block_comment") {
            continue;
        }
        if cur.child_count() == 0 && super::strip_raw_ident(slice_of(source, cur)) == "impl" {
            return true;
        }
        for c in children(cur).into_iter().rev() {
            stack.push(c);
        }
    }
    false
}

fn classify_opaque_macro_flags(
    short: &str,
    site: MacroCallSiteKind,
    tt: Option<Node<'_>>,
    source: &str,
    facts: &mut super::MacroInherentFileFacts,
) {
    if short == "include" {
        if !tt.is_some_and(|n| token_tree_has_out_dir_env(n, source)) {
            facts.has_file_opaque_impl_macro = true;
        }
    } else if matches!(short, "paste" | "concat_idents")
        && (site == MacroCallSiteKind::Item
            || tt.is_some_and(|n| token_tree_has_impl_token(n, source)))
    {
        facts.has_opaque_impl_macro = true;
    }
}

fn record_macro_invocation_inherent_facts(
    mac: Node<'_>,
    site: MacroCallSiteKind,
    source: &str,
    local_impl_free: &HashMap<String, bool>,
    facts: &mut super::MacroInherentFileFacts,
) {
    let Some(name_node) = mac
        .child_by_field_name("macro")
        .or_else(|| child_of_kind(mac, "identifier"))
        .or_else(|| child_of_kind(mac, "scoped_identifier"))
    else {
        return;
    };
    let short_node = if name_node.kind() == "scoped_identifier" {
        name_node.child_by_field_name("name").unwrap_or(name_node)
    } else {
        name_node
    };
    let short = super::strip_raw_ident(
        crate::visit_support::ident(source, short_node)
            .unwrap_or_else(|| slice_of(source, short_node)),
    );
    if short.is_empty() {
        return;
    }
    let is_known_stmt = is_builtin_macro(short)
        || matches!(
            short,
            "dbg" | "info" | "debug" | "warn" | "error" | "trace" | "format_args"
        );
    let exempt = match site {
        MacroCallSiteKind::Item => {
            matches!(short, "thread_local" | "task_local" | "compile_error")
                || (name_node.kind() == "identifier" && local_impl_free.get(short) == Some(&true))
        }
        MacroCallSiteKind::BlockStmt => {
            if matches!(short, "thread_local" | "task_local" | "compile_error") {
                true
            } else if name_node.kind() == "scoped_identifier" {
                (is_known_stmt && is_scoped_macro_known_root(name_node, source))
                    || (short == "select"
                        && matches!(
                            name_node
                                .child_by_field_name("path")
                                .map(|p| super::strip_raw_ident(slice_of(source, p))),
                            Some("tokio" | "futures" | "crossbeam")
                        ))
            } else {
                (is_known_stmt && !local_impl_free.contains_key(short))
                    || local_impl_free.get(short) == Some(&true)
            }
        }
    };
    if exempt {
        return;
    }
    facts
        .invoked_item_macro_names
        .insert(short.to_owned(), true);
    let tt = child_of_kind(mac, "token_tree");
    classify_opaque_macro_flags(short, site, tt, source, facts);
    if let Some(tt) = tt {
        let mut tt_stack = vec![tt];
        while let Some(cur) = tt_stack.pop() {
            let ck = cur.kind();
            if matches!(ck, "line_comment" | "block_comment") {
                continue;
            }
            if matches!(ck, "identifier" | "type_identifier") {
                let clean = super::strip_raw_ident(
                    crate::visit_support::ident(source, cur)
                        .unwrap_or_else(|| slice_of(source, cur)),
                );
                if !clean.is_empty() && !matches!(clean, "Self" | "self" | "super" | "crate" | "_")
                {
                    facts.macro_invoked_idents.insert(clean.to_owned(), true);
                }
            }
            for c in children(cur).into_iter().rev() {
                tt_stack.push(c);
            }
        }
    }
    if site == MacroCallSiteKind::Item && !tt.is_some_and(token_tree_has_arg_token) {
        facts.zero_arg_item_macros.push(short.to_owned());
    }
}

pub(super) fn collect_macro_inherent_facts(
    root: Node<'_>,
    source: &str,
) -> super::MacroInherentFileFacts {
    let mut facts = super::MacroInherentFileFacts::default();
    let mut local_impl_free: HashMap<String, bool> = HashMap::new();
    let mut candidates: Vec<(Node<'_>, MacroCallSiteKind)> = Vec::new();
    let mut stack = vec![root];

    while let Some(node) = stack.pop() {
        match node.kind() {
            "macro_definition" => {
                if let Some(name_n) = child_of_kind(node, "identifier") {
                    let mname = super::strip_raw_ident(
                        crate::visit_support::ident(source, name_n)
                            .unwrap_or_else(|| slice_of(source, name_n)),
                    );
                    if !mname.is_empty() {
                        let impl_free = macro_def_is_provably_impl_free(node, source);
                        local_impl_free
                            .entry(mname.to_owned())
                            .and_modify(|v| *v = *v && impl_free)
                            .or_insert(impl_free);
                        if !impl_free {
                            let (rhs_idents, may_synth_any_type) =
                                collect_macro_rule_rhs_idents(node, source);
                            facts.macro_impl_defs.push(super::MacroImplDefInfo {
                                name: mname.to_owned(),
                                rhs_idents,
                                may_synth_any_type,
                            });
                        }
                    }
                }
            }
            "macro_invocation" => {
                if let Some(site) = classify_macro_invocation_site(node) {
                    candidates.push((node, site));
                }
            }
            _ => {}
        }
        for c in children(node).into_iter().rev() {
            stack.push(c);
        }
    }

    for (mac, site) in candidates {
        record_macro_invocation_inherent_facts(mac, site, source, &local_impl_free, &mut facts);
    }

    facts
}

fn is_scoped_macro_known_root(name_node: Node<'_>, src: &str) -> bool {
    let mut cur = name_node;
    while cur.kind() == "scoped_identifier" {
        if let Some(path) = cur.child_by_field_name("path") {
            cur = path;
        } else {
            let root = cur
                .child_by_field_name("name")
                .map(|n| super::strip_raw_ident(slice_of(src, n)));
            return root.is_some_and(|r| matches!(r, "std" | "core" | "alloc" | "tracing" | "log"));
        }
    }
    cur.kind() == "identifier"
        && matches!(
            super::strip_raw_ident(slice_of(src, cur)),
            "std" | "core" | "alloc" | "tracing" | "log"
        )
}

fn collect_sig_type_idents_node(src: &str, node: Node<'_>, out: &mut Vec<String>) {
    if matches!(
        node.kind(),
        "lifetime"
            | "use_bounds"
            | "integer_literal"
            | "float_literal"
            | "string_literal"
            | "char_literal"
            | "boolean_literal"
            | "macro_invocation"
    ) {
        return;
    }
    if node.kind() == "type_identifier" {
        let ident = slice_of(src, node);
        if !ident.is_empty()
            && ident.as_bytes()[0].is_ascii_uppercase()
            && !matches!(
                ident,
                "Self"
                    | "Option"
                    | "Result"
                    | "Vec"
                    | "Box"
                    | "Arc"
                    | "Rc"
                    | "String"
                    | "Ok"
                    | "Err"
            )
        {
            out.push(ident.to_owned());
        }
        return;
    }
    for child in children(node) {
        collect_sig_type_idents_node(src, child, out);
    }
}

/// Parameter type kinds (`_extract_parameter_types`).
const PARAMETER_TYPE_KINDS: &[&str] = &[
    "type_identifier",
    "generic_type",
    "reference_type",
    "scoped_type_identifier",
    "primitive_type",
    "dynamic_type",
    "abstract_type",
    "tuple_type",
    "array_type",
    "function_type",
];

/// What ends the search for a return type after `->`.
fn ends_return_search(kind: &str) -> bool {
    matches!(kind, "block" | "where_clause" | ";")
}

fn ascii_suffix_eq(text: &str, suffix: &[u8]) -> bool {
    let raw = AsRef::<[u8]>::as_ref(text);
    raw.len() > suffix.len()
        && raw
            .iter()
            .skip(raw.len() - suffix.len())
            .copied()
            .eq(suffix.iter().copied())
}

fn int_literal_type_suffix(text: &str) -> Option<&'static str> {
    const SUFFIXES: &[(&[u8], &str)] = &[
        (b"usize", "usize"),
        (b"isize", "isize"),
        (b"u128", "u128"),
        (b"i128", "i128"),
        (b"u64", "u64"),
        (b"i64", "i64"),
        (b"u32", "u32"),
        (b"i32", "i32"),
        (b"u16", "u16"),
        (b"i16", "i16"),
        (b"u8", "u8"),
        (b"i8", "i8"),
    ];
    for &(sfx, name) in SUFFIXES {
        if ascii_suffix_eq(text, sfx) {
            return Some(name);
        }
    }
    None
}

fn float_literal_type_suffix(text: &str) -> Option<&'static str> {
    const SUFFIXES: &[(&[u8], &str)] = &[(b"f64", "f64"), (b"f32", "f32")];
    for &(sfx, name) in SUFFIXES {
        if ascii_suffix_eq(text, sfx) {
            return Some(name);
        }
    }
    None
}

impl Visitor<'_> {
    pub(super) fn is_allowlisted_impl_target_node(&self, mut node: Node<'_>) -> bool {
        for _ in 0..4 {
            if node.kind() == "parenthesized_type"
                && let Some(inner) = children(node)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
            {
                node = inner;
            } else {
                break;
            }
        }
        if matches!(node.kind(), "reference_type" | "pointer_type") {
            return false;
        }
        self.unwrap_allowlisted_type_node(node, false, false, false)
            .is_some_and(|(_, wrappers, _)| wrappers.is_empty())
    }

    pub(super) fn is_valid_nominal_core_type_node(
        &self,
        node: Node<'_>,
        allow_leading_self_ident: bool,
        has_allowlisted_owner: bool,
    ) -> bool {
        let src = self.source_text();
        match node.kind() {
            "type_identifier" | "identifier" | "self" => {
                let raw =
                    crate::visit_support::ident(src, node).unwrap_or_else(|| slice_of(src, node));
                let id = super::strip_raw_ident(raw);
                if id == "Self" {
                    return allow_leading_self_ident && has_allowlisted_owner;
                }
                if id.is_empty() || is_builtin_type(id) {
                    return false;
                }
                !self.type_param_names.contains_key(id)
            }
            "scoped_type_identifier" | "scoped_identifier" => {
                let Some(name_n) = node.child_by_field_name("name") else {
                    return false;
                };
                let name_raw = crate::visit_support::ident(src, name_n)
                    .unwrap_or_else(|| slice_of(src, name_n));
                let last_id = super::strip_raw_ident(name_raw);
                if !matches!(name_n.kind(), "type_identifier" | "identifier")
                    || last_id.is_empty()
                    || is_builtin_type(last_id)
                {
                    return false;
                }
                let mut cur = node;
                for _ in 0..super::MAX_RUST_PATH_SEGMENTS {
                    match cur.kind() {
                        "scoped_type_identifier" | "scoped_identifier" => {
                            let Some(p) = cur.child_by_field_name("path") else {
                                return cur.child_by_field_name("name").is_some_and(|n| {
                                    matches!(n.kind(), "type_identifier" | "identifier")
                                });
                            };
                            cur = p;
                        }
                        "crate" | "self" | "super" => return true,
                        "type_identifier" | "identifier" => {
                            let raw = crate::visit_support::ident(src, cur)
                                .unwrap_or_else(|| slice_of(src, cur));
                            let id = super::strip_raw_ident(raw);
                            if id.is_empty() || id == "Self" || is_builtin_type(id) {
                                return false;
                            }
                            return !self.type_param_names.contains_key(id);
                        }
                        _ => return false,
                    }
                }
                false
            }
            "generic_type" | "generic_type_with_turbofish" => {
                node.child_by_field_name("type").is_some_and(|head| {
                    self.is_valid_nominal_core_type_node(
                        head,
                        allow_leading_self_ident,
                        has_allowlisted_owner,
                    )
                })
            }
            _ => false,
        }
    }

    fn is_valid_wrapper_type_head(&self, node: Node<'_>) -> bool {
        let src = self.source_text();
        match node.kind() {
            "type_identifier" | "identifier" => {
                let raw =
                    crate::visit_support::ident(src, node).unwrap_or_else(|| slice_of(src, node));
                let id = super::strip_raw_ident(raw);
                !id.is_empty() && id != "Self" && !self.type_param_names.contains_key(id)
            }
            "scoped_type_identifier" | "scoped_identifier" => {
                let Some(name_n) = node.child_by_field_name("name") else {
                    return false;
                };
                let name_raw = crate::visit_support::ident(src, name_n)
                    .unwrap_or_else(|| slice_of(src, name_n));
                let last_id = super::strip_raw_ident(name_raw);
                if !matches!(name_n.kind(), "type_identifier" | "identifier") || last_id.is_empty()
                {
                    return false;
                }
                let mut cur = node;
                for _ in 0..super::MAX_RUST_PATH_SEGMENTS {
                    match cur.kind() {
                        "scoped_type_identifier" | "scoped_identifier" => {
                            let Some(p) = cur.child_by_field_name("path") else {
                                return cur.child_by_field_name("name").is_some_and(|n| {
                                    matches!(n.kind(), "type_identifier" | "identifier")
                                });
                            };
                            cur = p;
                        }
                        "crate" | "self" | "super" => return true,
                        "type_identifier" | "identifier" => {
                            let raw = crate::visit_support::ident(src, cur)
                                .unwrap_or_else(|| slice_of(src, cur));
                            let id = super::strip_raw_ident(raw);
                            return !id.is_empty()
                                && id != "Self"
                                && !self.type_param_names.contains_key(id);
                        }
                        _ => return false,
                    }
                }
                false
            }
            _ => false,
        }
    }

    pub(super) fn unwrap_allowlisted_type_node<'a>(
        &self,
        mut node: Node<'a>,
        allow_trait_object: bool,
        unwrap_result: bool,
        has_allowlisted_owner: bool,
    ) -> Option<(Node<'a>, Vec<super::WrapperKind>, bool)> {
        let src = self.source_text();
        let mut wrappers = Vec::new();
        let mut must_be_trait = false;
        for _ in 0..8 {
            match node.kind() {
                "reference_type" | "pointer_type" => {
                    node = node.child_by_field_name("type")?;
                }
                "parenthesized_type" => {
                    node = children(node)
                        .into_iter()
                        .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?;
                }
                "tuple_type" => {
                    let has_comma = children(node).iter().any(|c| c.kind() == ",");
                    let elems: Vec<Node<'_>> =
                        children(node).into_iter().filter(Node::is_named).collect();
                    if !has_comma && elems.len() == 1 {
                        node = elems[0];
                    } else {
                        return None;
                    }
                }
                "dynamic_type" | "abstract_type" => {
                    if !allow_trait_object {
                        return None;
                    }
                    let trait_node = node
                        .child_by_field_name("trait")
                        .or_else(|| child_of_kind(node, "type_identifier"))
                        .or_else(|| child_of_kind(node, "scoped_type_identifier"))?;
                    let primary = if trait_node.kind() == "bounded_type" {
                        children(trait_node)
                            .into_iter()
                            .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?
                    } else {
                        trait_node
                    };
                    must_be_trait = true;
                    node = primary;
                    break;
                }
                "generic_type" => {
                    let head = node.child_by_field_name("type")?;
                    let short = type_short_name(src, head);
                    if self.is_valid_wrapper_type_head(head)
                        && let Some(wk) = classify_wrapper_type(short)
                        && (unwrap_result || wk != super::WrapperKind::Result)
                        && let Some(args) = node.child_by_field_name("type_arguments")
                        && let Some(arg) = first_type_arg(args)
                    {
                        wrappers.push(wk);
                        node = arg;
                        continue;
                    }
                    if !self.is_valid_nominal_core_type_node(
                        head,
                        has_allowlisted_owner,
                        has_allowlisted_owner,
                    ) {
                        return None;
                    }
                    break;
                }
                _ => break,
            }
        }
        self.is_valid_nominal_core_type_node(
            node,
            !must_be_trait && has_allowlisted_owner,
            has_allowlisted_owner,
        )
        .then_some((node, wrappers, must_be_trait))
    }

    fn unwrap_type_param_ident_with_wrappers(
        &self,
        mut node: Node<'_>,
    ) -> Option<(String, Vec<super::WrapperKind>)> {
        let src = self.source_text();
        let mut wrappers = Vec::new();
        for _ in 0..8 {
            match node.kind() {
                "reference_type" | "pointer_type" => {
                    node = node.child_by_field_name("type")?;
                }
                "parenthesized_type" => {
                    node = children(node)
                        .into_iter()
                        .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?;
                }
                "tuple_type" => {
                    let has_comma = children(node).iter().any(|c| c.kind() == ",");
                    let elems: Vec<Node<'_>> =
                        children(node).into_iter().filter(Node::is_named).collect();
                    if !has_comma && elems.len() == 1 {
                        node = elems[0];
                    } else {
                        return None;
                    }
                }
                "generic_type" => {
                    let head = node.child_by_field_name("type")?;
                    let short = type_short_name(src, head);
                    if self.is_valid_wrapper_type_head(head)
                        && let Some(wk) = classify_wrapper_type(short)
                        && wk != super::WrapperKind::Result
                        && let Some(args) = node.child_by_field_name("type_arguments")
                        && let Some(arg) = first_type_arg(args)
                    {
                        wrappers.push(wk);
                        node = arg;
                        continue;
                    }
                    return None;
                }
                _ => break,
            }
        }
        if node.kind() != "type_identifier" {
            return None;
        }
        let raw = crate::visit_support::ident(src, node).unwrap_or_else(|| slice_of(src, node));
        let tp = super::strip_raw_ident(raw);
        (!tp.is_empty() && tp != "Self" && self.type_param_names.contains_key(tp))
            .then(|| (tp.to_owned(), wrappers))
    }

    fn block_child_non_exempt_item_macro_with<'a>(
        &self,
        child: Node<'a>,
        macro_defs: &HashMap<String, bool>,
    ) -> Option<Node<'a>> {
        let mac = if child.kind() == "macro_invocation" {
            child
        } else if child.kind() == "expression_statement" {
            children(child)
                .into_iter()
                .find(|c| c.kind() == "macro_invocation")?
        } else {
            return None;
        };
        let name_node =
            child_of_kind(mac, "identifier").or_else(|| child_of_kind(mac, "scoped_identifier"))?;
        let short_node = if name_node.kind() == "scoped_identifier" {
            name_node.child_by_field_name("name").unwrap_or(name_node)
        } else {
            name_node
        };
        let short = super::strip_raw_ident(
            crate::visit_support::ident(self.source_text(), short_node)
                .unwrap_or_else(|| self.text(short_node)),
        );
        let is_known_name = is_builtin_macro(short)
            || matches!(
                short,
                "dbg" | "info" | "debug" | "warn" | "error" | "trace" | "format_args"
            );
        let exempt = if name_node.kind() == "scoped_identifier" {
            (is_known_name && is_scoped_macro_known_root(name_node, self.source_text()))
                || (short == "select"
                    && matches!(
                        name_node
                            .child_by_field_name("path")
                            .map(|p| super::strip_raw_ident(self.text(p))),
                        Some("tokio" | "futures" | "crossbeam")
                    ))
        } else {
            (is_known_name && !macro_defs.contains_key(short))
                || macro_defs.get(short).copied() == Some(true)
        };
        (!exempt).then_some(mac)
    }

    fn block_has_non_exempt_item_macro_in_order(&self, node: Node<'_>) -> bool {
        let mut active = self.local_macro_defs.clone();
        let mut bound_names = Vec::new();
        for child in children(node) {
            match child.kind() {
                "macro_definition" => {
                    if let Some(name_n) = child_of_kind(child, "identifier") {
                        let mname = super::strip_raw_ident(self.text(name_n));
                        if !mname.is_empty() {
                            let item_free =
                                macro_def_is_provably_item_free(child, self.source_text());
                            active.insert(mname.to_owned(), item_free);
                        }
                    }
                }
                "use_declaration" => {
                    bound_names.clear();
                    collect_use_bound_names_ast(child, self.source_text(), &mut bound_names);
                    for bn in &bound_names {
                        active.remove(bn);
                    }
                }
                _ => {
                    if self
                        .block_child_non_exempt_item_macro_with(child, &active)
                        .is_some()
                    {
                        return true;
                    }
                }
            }
        }
        false
    }

    fn extract_result_err_type_node(
        &self,
        ret_node: Node<'_>,
        impl_target: Option<&str>,
    ) -> Option<String> {
        let has_owner = impl_target.is_some() || self.impl_target_is_allowlisted;
        if let Some(err_node) = unwrap_rust_result_err_arg_node(self.source_text(), ret_node) {
            let (core_node, _, _) =
                self.unwrap_allowlisted_type_node(err_node, false, false, has_owner)?;
            let err_clean = clean_rust_type_node(self.source_text(), core_node, impl_target);
            return (!err_clean.is_empty() && !is_builtin_type(&err_clean)).then_some(err_clean);
        }
        self.lookup_local_alias_err(ret_node)
            .map(|(_, disp)| disp.clone())
    }

    fn lookup_alias_err_by_head(&self, head: &str) -> Option<&(super::ScopedTypeRef, String)> {
        if head.is_empty() || self.type_param_names.contains_key(head) {
            return None;
        }
        for frame in self.block_alias_stack.iter().rev() {
            if frame.use_names.contains_key(head) {
                return None;
            }
            if let Some(entry) = frame.type_alias_errs.get(head) {
                return entry.as_ref();
            }
            if frame.opaque {
                return None;
            }
        }
        if self
            .module_opaque_scopes
            .contains_key(&self.inline_mod_stack)
        {
            return None;
        }
        let key = (self.inline_mod_stack.clone(), head.to_owned());
        if self.module_use_names.contains_key(&key) {
            return None;
        }
        self.module_type_alias_errs.get(&key)?.as_ref()
    }

    fn lookup_local_alias_err(&self, ty_node: Node<'_>) -> Option<&(super::ScopedTypeRef, String)> {
        let head = unqualified_type_head_ident(self.source_text(), ty_node)?;
        self.lookup_alias_err_by_head(head)
    }

    /// `_has_self_parameter`: a `self_parameter`, or a parameter whose text
    /// starts with `self` (Python quirk: `selfish: u8` counts).
    pub(super) fn has_self_parameter(&self, node: Node<'_>) -> bool {
        let Some(params) = child_of_kind(node, "parameters") else {
            return false;
        };
        children(params).into_iter().any(|child| {
            matches!(child.kind(), "self_parameter" | "self")
                || (!self.enhanced_graph
                    && child.kind() == "parameter"
                    && super::visitor::py_strip(self.text(child)).starts_with("self"))
        })
    }

    /// The first child after `->` that is not the body, a where clause or
    /// `;`.
    pub(super) fn return_type_node(node: Node<'_>) -> Option<Node<'_>> {
        let mut found_arrow = false;
        for child in children(node) {
            if child.kind() == "->" {
                found_arrow = true;
            } else if found_arrow && !ends_return_search(child.kind()) {
                return Some(child);
            }
        }
        None
    }

    /// `_extract_return_type`: the return type's text.
    pub(super) fn return_type(&self, node: Node<'_>) -> Option<&str> {
        Self::return_type_node(node).map(|n| self.text(n))
    }

    /// `_extract_parameter_types`: each parameter's last type-kind child
    /// (a parameter of another type kind — `!`, `()`, `*const T` — is
    /// skipped), `self` for a `self` parameter.
    pub(super) fn parameter_types(&self, node: Node<'_>) -> Vec<String> {
        let mut types = Vec::new();
        let Some(params) = child_of_kind(node, "parameters") else {
            return types;
        };
        for child in children(params) {
            match child.kind() {
                "parameter" => {
                    if let Some(found) = children(child)
                        .into_iter()
                        .rev()
                        .find(|s| PARAMETER_TYPE_KINDS.contains(&s.kind()))
                    {
                        types.push(self.text(found).to_owned());
                    }
                }
                "self_parameter" => types.push("self".to_owned()),
                _ => {}
            }
        }
        types
    }

    /// `_build_function_signature`: `[async] [unsafe] fn name<T…> (params)
    /// [-> ret]`, parts joined by one space (so `fn f (x: u8)`).
    pub(super) fn function_signature(
        &self,
        name: &str,
        node: Node<'_>,
        return_type: Option<&str>,
    ) -> String {
        let modifiers = self.function_modifiers(node);
        let mut parts: Vec<String> = Vec::new();
        if modifiers.contains_key("is_async") {
            parts.push("async".to_owned());
        }
        if modifiers.contains_key("is_unsafe") {
            parts.push("unsafe".to_owned());
        }
        parts.push("fn".to_owned());
        let mut head = name.to_owned();
        if let Some(type_params) = child_of_kind(node, "type_parameters") {
            head.push_str(self.text(type_params));
        }
        parts.push(head);
        parts.push(
            child_of_kind(node, "parameters")
                .map_or_else(|| "()".to_owned(), |p| self.text(p).to_owned()),
        );
        if let Some(ret) = return_type.filter(|r| !r.is_empty()) {
            parts.push(format!("-> {ret}"));
        }
        parts.join(" ")
    }

    // ------------------------------------------------------------------
    // Signature references
    // ------------------------------------------------------------------

    /// `_extract_signature_type_references`: `dyn` / `impl` traits in the
    /// parameters and return type, then generic bounds, then where bounds.
    pub(super) fn signature_type_references(&mut self, source: &str, node: Node<'_>) {
        if crate::limits::is_exceeded() {
            return;
        }
        if let Some(params) = child_of_kind(node, "parameters") {
            self.trait_references(params, source);
        }
        if let Some(ret) = Self::return_type_node(node) {
            self.trait_references(ret, source);
        }
        if let Some(list) = child_of_kind(node, "type_parameters") {
            for child in children(list) {
                if crate::limits::is_exceeded() {
                    return;
                }
                if matches!(
                    child.kind(),
                    "constrained_type_parameter" | "type_parameter"
                ) {
                    self.bound_references(child, source, "generic_bound");
                }
            }
        }
        if let Some(clause) = child_of_kind(node, "where_clause") {
            for child in children(clause) {
                if crate::limits::is_exceeded() {
                    return;
                }
                if child.kind() == "where_predicate" {
                    self.bound_references(child, source, "where_bound");
                }
            }
        }
    }

    /// `_extract_trait_references_recursive`: `dyn T` (dispatch `dynamic`)
    /// and `impl T` (dispatch `static`; `impl Fn(…)` is cut at `(`), then
    /// every child.
    fn trait_references(&mut self, node: Node<'_>, source: &str) {
        if crate::limits::is_exceeded() {
            return;
        }
        match node.kind() {
            "dynamic_type" => {
                let trait_node = child_of_kind(node, "type_identifier")
                    .or_else(|| child_of_kind(node, "scoped_type_identifier"));
                if let Some(trait_node) = trait_node {
                    let text = self.text(trait_node);
                    if !is_builtin_type(text) {
                        let annotations = object([("dispatch", Value::String("dynamic".into()))]);
                        self.relate(
                            source,
                            text,
                            RelationshipType::References,
                            trait_node,
                            annotations,
                        );
                    }
                }
            }
            "abstract_type" => self.abstract_type_reference(node, source),
            _ => {}
        }
        for child in children(node) {
            if crate::limits::is_exceeded() {
                return;
            }
            self.trait_references(child, source);
        }
    }

    fn abstract_type_reference(&mut self, node: Node<'_>, source: &str) {
        if self.enhanced_graph {
            let trait_node = node
                .child_by_field_name("trait")
                .or_else(|| child_of_kind(node, "type_identifier"))
                .or_else(|| child_of_kind(node, "scoped_type_identifier"))
                .or_else(|| child_of_kind(node, "function_type"));
            if let Some(trait_node) = trait_node {
                let sym_node = if trait_node.kind() == "function_type" {
                    trait_node
                        .child_by_field_name("type")
                        .or_else(|| child_of_kind(trait_node, "type_identifier"))
                        .or_else(|| child_of_kind(trait_node, "scoped_type_identifier"))
                        .unwrap_or(trait_node)
                } else if trait_node.kind() == "bounded_type" {
                    children(trait_node)
                        .into_iter()
                        .find(|c| {
                            matches!(
                                c.kind(),
                                "type_identifier"
                                    | "scoped_type_identifier"
                                    | "generic_type"
                                    | "function_type"
                            )
                        })
                        .unwrap_or(trait_node)
                } else {
                    trait_node
                };
                let core =
                    clean_rust_type_node(self.source_text(), sym_node, self.impl_target.as_deref());
                let is_prelude_iter_or_conv = matches!(
                    core.as_str(),
                    "IntoIterator"
                        | "FromIterator"
                        | "ExactSizeIterator"
                        | "DoubleEndedIterator"
                        | "ToString"
                        | "ToOwned"
                        | "Borrow"
                        | "BorrowMut"
                );
                if !core.is_empty() && !is_builtin_type(&core) && !is_prelude_iter_or_conv {
                    let annotations = object([("dispatch", Value::String("static".into()))]);
                    self.relate(
                        source,
                        &core,
                        RelationshipType::References,
                        trait_node,
                        annotations,
                    );
                }
            }
        } else {
            let trait_node = child_of_kind(node, "type_identifier")
                .or_else(|| child_of_kind(node, "scoped_type_identifier"))
                .or_else(|| child_of_kind(node, "function_type"));
            if let Some(trait_node) = trait_node {
                let text = self.text(trait_node);
                let core = text.split('(').next().unwrap_or(text);
                if !is_builtin_type(core) {
                    let annotations = object([("dispatch", Value::String("static".into()))]);
                    self.relate(
                        source,
                        core,
                        RelationshipType::References,
                        trait_node,
                        annotations,
                    );
                }
            }
        }
    }

    /// `_extract_generic_bound_references` / `_extract_where_clause_references`
    /// for one parameter or predicate: the bounded name is its first
    /// `type_identifier` (empty when the left side is not one).
    fn bound_references(&mut self, node: Node<'_>, source: &str, dispatch: &str) {
        if crate::limits::is_exceeded() {
            return;
        }
        let type_param = child_of_kind(node, "type_identifier").map_or("", |n| self.text(n));
        let Some(bounds) = child_of_kind(node, "trait_bounds") else {
            return;
        };
        for child in children(bounds) {
            if crate::limits::is_exceeded() {
                return;
            }
            let trait_name = match child.kind() {
                "type_identifier" | "scoped_type_identifier" => Some(self.text(child)),
                // `Iterator<Item = T>`: the generic's own name, at the
                // generic's range; a scoped generic gives nothing.
                "generic_type" => child_of_kind(child, "type_identifier").map(|n| self.text(n)),
                _ => None,
            };
            if let Some(trait_name) = trait_name.filter(|t| !is_builtin_type(t)) {
                let annotations = object([
                    ("dispatch", Value::String(dispatch.to_owned())),
                    ("type_param", Value::String(type_param.to_owned())),
                ]);
                self.relate(
                    source,
                    trait_name,
                    RelationshipType::References,
                    child,
                    annotations,
                );
                if crate::limits::is_exceeded() {
                    return;
                }
            }
        }
    }

    // ------------------------------------------------------------------
    // Bodies
    // ------------------------------------------------------------------

    /// Pre-collect file-local type aliases, struct fields, and callable return types
    /// when `enhanced_graph` is enabled so local/chained inference sees definitions
    /// declared anywhere in the same file.
    pub(super) fn collect_fn_sig_type_idents(
        &mut self,
        full_name: &str,
        node: Node<'_>,
        range: crate::model::Range,
    ) {
        let mut idents = Vec::new();
        if let Some(params) = child_of_kind(node, "parameters") {
            for child in children(params) {
                if child.kind() == "parameter"
                    && let Some(ty_node) = children(child)
                        .into_iter()
                        .rev()
                        .find(|s| PARAMETER_TYPE_KINDS.contains(&s.kind()))
                {
                    collect_sig_type_idents_node(self.source_text(), ty_node, &mut idents);
                }
            }
        }
        if let Some(ret_node) = Self::return_type_node(node) {
            collect_sig_type_idents_node(self.source_text(), ret_node, &mut idents);
        }
        for ident in idents {
            self.fn_sig_types.push((full_name.to_owned(), ident, range));
        }
    }

    pub(super) fn precollect_file_signatures(&mut self, root: Node<'_>) {
        self.precollect_module_decls(root);
        self.precollect_scope(root, None, None, false);
    }

    fn precollect_module_decls(&mut self, root: Node<'_>) {
        let mut raw_aliases: Vec<RawAliasEntry> = Vec::new();
        self.precollect_module_decls_scope(root, &mut raw_aliases);
        let mut counts: HashMap<(Vec<String>, String), usize> = HashMap::new();
        for (mod_stack, alias, _, _) in &raw_aliases {
            *counts
                .entry((mod_stack.clone(), alias.clone()))
                .or_insert(0) += 1;
        }
        let mut chains: HashMap<(Vec<String>, String), String> = HashMap::new();
        for (mod_stack, alias, err_opt, chain_head) in raw_aliases {
            let key = (mod_stack, alias);
            if counts.get(&key).copied().unwrap_or(0) > 1 {
                self.module_type_alias_errs.insert(key, None);
                continue;
            }
            if let Some(err_pair) = err_opt {
                self.module_type_alias_errs.insert(key, Some(err_pair));
            } else {
                self.module_type_alias_errs.insert(key.clone(), None);
                if let Some(head) = chain_head {
                    chains.insert(key, head);
                }
            }
        }
        for _ in 0..MAX_ALIAS_HOPS {
            let mut updates: Vec<AliasErrUpdate> = Vec::new();
            for ((mod_stack, alias), next_head) in &chains {
                if self.module_opaque_scopes.contains_key(mod_stack) {
                    continue;
                }
                let key = (mod_stack.clone(), alias.clone());
                if self
                    .module_type_alias_errs
                    .get(&key)
                    .is_some_and(Option::is_some)
                {
                    continue;
                }
                let next_key = (mod_stack.clone(), next_head.clone());
                if !self.module_use_names.contains_key(&next_key)
                    && let Some(Some(resolved)) = self.module_type_alias_errs.get(&next_key)
                {
                    updates.push((key, resolved.clone()));
                }
            }
            if updates.is_empty() {
                break;
            }
            for (k, v) in updates {
                self.module_type_alias_errs.insert(k, Some(v));
            }
        }
    }

    fn precollect_module_decls_scope(
        &mut self,
        container: Node<'_>,
        raw_aliases: &mut Vec<RawAliasEntry>,
    ) {
        for child in children(container) {
            match child.kind() {
                "macro_definition" => {
                    if let Some(name_n) = child_of_kind(child, "identifier") {
                        let mname = super::strip_raw_ident(self.text(name_n));
                        if !mname.is_empty() {
                            let item_free =
                                macro_def_is_provably_item_free(child, self.source_text());
                            self.local_macro_defs
                                .entry(mname.to_owned())
                                .and_modify(|v| *v = *v && item_free)
                                .or_insert(item_free);
                        }
                    }
                }
                "macro_invocation" => {
                    let short_is_tl = child_of_kind(child, "identifier")
                        .or_else(|| {
                            child_of_kind(child, "scoped_identifier")
                                .and_then(|s| s.child_by_field_name("name"))
                        })
                        .is_some_and(|n| super::strip_raw_ident(self.text(n)) == "thread_local");
                    if !short_is_tl {
                        self.module_opaque_scopes
                            .insert(self.inline_mod_stack.clone(), true);
                        self.opaque_scopes.insert(
                            super::LexicalScope {
                                inline_mods: self.inline_mod_stack.clone(),
                                block_ids: Vec::new(),
                            },
                            true,
                        );
                    }
                }
                "use_declaration" => {
                    let mut names = Vec::new();
                    collect_use_bound_names_ast(child, self.source_text(), &mut names);
                    for nm in names {
                        self.module_use_names
                            .insert((self.inline_mod_stack.clone(), nm), true);
                    }
                }
                "type_item" => {
                    if let Some((alias, err_opt, chain_head)) = self.extract_type_item_alias(child)
                    {
                        raw_aliases.push((
                            self.inline_mod_stack.clone(),
                            alias,
                            err_opt,
                            chain_head,
                        ));
                    }
                }
                "mod_item" => {
                    if let (Some(mn), Some(list)) = (
                        child_of_kind(child, "identifier"),
                        child_of_kind(child, "declaration_list"),
                    ) {
                        let mname = super::strip_raw_ident(self.text(mn)).to_owned();
                        if !mname.is_empty() {
                            self.inline_mod_stack.push(mname);
                            self.precollect_module_decls_scope(list, raw_aliases);
                            self.inline_mod_stack.pop();
                        }
                    }
                }
                _ => {}
            }
        }
    }

    fn precollect_scope(
        &mut self,
        container: Node<'_>,
        owner: Option<&str>,
        owner_segs: Option<&[super::AstPathSeg]>,
        is_trait_impl: bool,
    ) {
        for child in children(container) {
            match child.kind() {
                "struct_item" => self.precollect_struct_item(child),
                "enum_item" => self.precollect_enum_item(child),
                "impl_item" => {
                    let saved_tps = self.push_type_param_scope(child);
                    let impl_is_trait = child.child_by_field_name("trait").is_some();
                    let ty_node_opt = child.child_by_field_name("type");
                    let impl_allowlisted =
                        ty_node_opt.is_some_and(|t| self.is_allowlisted_impl_target_node(t));
                    let target = if impl_allowlisted {
                        ty_node_opt
                            .map(|t| clean_rust_type_node(self.source_text(), t, None))
                            .filter(|t| !t.is_empty())
                    } else {
                        None
                    };
                    let mut segs = Vec::new();
                    if impl_allowlisted && let Some(ty_node) = ty_node_opt {
                        let mut dummy = false;
                        self.collect_ast_path_segs(ty_node, &mut segs, &mut dummy);
                    }
                    if let (Some(tgt), Some(list)) =
                        (target, child_of_kind(child, "declaration_list"))
                    {
                        self.precollect_scope(
                            list,
                            Some(&tgt),
                            (!segs.is_empty()).then_some(segs.as_slice()),
                            impl_is_trait,
                        );
                    }
                    self.type_param_names = saved_tps;
                }
                "trait_item" => {
                    let tname = child_of_kind(child, "type_identifier")
                        .map(|t| self.text(t).to_owned())
                        .filter(|t| !t.is_empty());
                    if let (Some(tgt), Some(list)) =
                        (tname, child_of_kind(child, "declaration_list"))
                    {
                        let clean_tgt = super::strip_raw_ident(&tgt).to_owned();
                        let t_segs = [super::AstPathSeg::simple_ident(clean_tgt)];
                        let saved_tps = self.push_type_param_scope(child);
                        self.precollect_scope(list, Some(&tgt), Some(&t_segs), true);
                        self.type_param_names = saved_tps;
                    }
                }
                "function_item" | "function_signature_item" => {
                    self.precollect_fn_signature(child, owner, owner_segs, is_trait_impl);
                }
                "mod_item" => {
                    if let (Some(mn), Some(list)) = (
                        child_of_kind(child, "identifier"),
                        child_of_kind(child, "declaration_list"),
                    ) {
                        let mname = super::strip_raw_ident(self.text(mn)).to_owned();
                        if !mname.is_empty() {
                            self.inline_mod_stack.push(mname);
                            self.precollect_scope(list, owner, owner_segs, is_trait_impl);
                            self.inline_mod_stack.pop();
                        }
                    }
                }
                _ => {}
            }
        }
    }

    fn precollect_fn_signature(
        &mut self,
        child: Node<'_>,
        owner: Option<&str>,
        owner_segs: Option<&[super::AstPathSeg]>,
        is_trait_impl: bool,
    ) {
        let Some(name_n) = child_of_kind(child, "identifier") else {
            return;
        };
        let saved_tps = self.push_type_param_scope(child);
        let fname = self.text(name_n);
        let clean_fname = super::strip_raw_ident(fname).to_owned();
        let key = owner.map_or_else(|| fname.to_owned(), |o| format!("{o}.{fname}"));
        let is_async = fn_item_is_async(child);
        if let Some(ret_node) = Self::return_type_node(child) {
            let owner_pair = owner.map(|o| (o, owner_segs));
            let val_ref = self.scoped_type_ref_from_node(ret_node, owner_pair);
            let val_surface_form = self.classify_type_node_surface_form(ret_node, true);
            let iter_ref = self.scoped_iter_ref_from_node(ret_node, owner_pair);
            let err_ref = self.scoped_err_ref_from_node(ret_node, owner_pair);
            let val_opt = val_ref
                .as_ref()
                .map(|r| r.display_name.clone())
                .filter(|v| !v.is_empty() && !is_builtin_type(v));
            let iter_opt = iter_ref
                .as_ref()
                .map(|r| r.display_name.clone())
                .filter(|v| !v.is_empty() && !is_builtin_type(v));
            let err_ty = self.extract_result_err_type_node(ret_node, owner);
            let ret_tuple = (val_opt, err_ty, iter_opt, is_async);
            if owner.is_none() {
                if !self.poisoned_fn_returns.contains_key(&key) {
                    if let Some(prev) = self.fn_return_types.get(&key) {
                        if *prev != ret_tuple {
                            self.poisoned_fn_returns.insert(key.clone(), true);
                            self.fn_return_types
                                .insert(key, (None, None, None, is_async));
                        }
                    } else {
                        self.fn_return_types.insert(key, ret_tuple);
                    }
                }
            } else {
                self.fn_return_types.entry(key).or_insert(ret_tuple);
            }
            if (val_ref.is_some() || iter_ref.is_some() || err_ref.is_some())
                && !clean_fname.is_empty()
            {
                self.typed_fn_returns.push(super::TypedFnReturn {
                    owner_segs: owner_segs.map(<[super::AstPathSeg]>::to_vec),
                    scope: self.current_lexical_scope(),
                    fn_name: clean_fname,
                    val_ty: val_ref,
                    val_surface_form,
                    iter_ty: iter_ref,
                    err_ty: err_ref,
                    is_async,
                    is_trait_impl,
                });
            }
        } else if owner.is_none() && self.fn_return_types.contains_key(&key) {
            self.poisoned_fn_returns.insert(key.clone(), true);
            self.fn_return_types
                .insert(key, (None, None, None, is_async));
            if !clean_fname.is_empty() {
                self.typed_fn_returns.push(super::TypedFnReturn {
                    owner_segs: None,
                    scope: self.current_lexical_scope(),
                    fn_name: clean_fname,
                    val_ty: None,
                    val_surface_form: super::SurfaceRefForm::Unknown { pat_is_mut: None },
                    iter_ty: None,
                    err_ty: None,
                    is_async,
                    is_trait_impl,
                });
            }
        }
        self.type_param_names = saved_tps;
    }

    fn precollect_struct_item(&mut self, node: Node<'_>) {
        let Some(name_n) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let sname = self.norm_ident(self.text(name_n)).to_owned();
        if child_of_kind(node, "ordered_field_declaration_list").is_some() && !sname.is_empty() {
            self.file_tuple_structs.insert(sname.clone(), true);
        }
        let Some(list) = child_of_kind(node, "field_declaration_list") else {
            return;
        };
        let saved_tps = self.push_type_param_scope(node);
        let clean_sname = super::strip_raw_ident(&sname).to_owned();
        let owner_segs = [super::AstPathSeg::simple_ident(clean_sname.clone())];
        for decl in children_of_kind(list, "field_declaration") {
            if let (Some(fn_n), Some(ft_n)) = (
                child_of_kind(decl, "field_identifier"),
                children(decl)
                    .into_iter()
                    .rev()
                    .find(|c| PARAMETER_TYPE_KINDS.contains(&c.kind())),
            ) && let Some(tref) =
                self.scoped_type_ref_from_node(ft_n, Some((&sname, Some(&owner_segs))))
            {
                let fname = super::strip_raw_ident(self.text(fn_n)).to_owned();
                if !clean_sname.is_empty() && !fname.is_empty() {
                    let fkey = (sname.clone(), fname.clone());
                    let raw_fname = self.norm_ident(self.text(fn_n)).to_owned();
                    if self.poisoned_struct_fields.contains_key(&fkey) {
                        // Conflicting field definitions already detected.
                    } else if let Some(prev) = self.same_file_struct_fields.get(&fkey) {
                        if prev.segs != tref.segs
                            || prev.wrappers != tref.wrappers
                            || prev.must_be_trait != tref.must_be_trait
                        {
                            self.poisoned_struct_fields.insert(fkey.clone(), true);
                            self.same_file_struct_fields.remove(&fkey);
                            self.file_struct_fields.remove(&(sname.clone(), raw_fname));
                        }
                    } else {
                        if !tref.display_name.is_empty() && !is_builtin_type(&tref.display_name) {
                            self.file_struct_fields
                                .insert((sname.clone(), raw_fname), tref.display_name.clone());
                        }
                        self.same_file_struct_fields.insert(fkey, tref.clone());
                    }
                    let field_surface_form = self.classify_type_node_surface_form(ft_n, true);
                    self.struct_typed_fields.push((
                        self.inline_mod_stack.clone(),
                        clean_sname.clone(),
                        fname,
                        tref,
                        field_surface_form,
                    ));
                }
            }
        }
        self.type_param_names = saved_tps;
    }

    fn precollect_enum_item(&mut self, node: Node<'_>) {
        let Some(name_n) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let ename = self.text(name_n).to_owned();
        let Some(list) = child_of_kind(node, "enum_variant_list") else {
            return;
        };
        for variant in children_of_kind(list, "enum_variant") {
            if let Some(v_n) = child_of_kind(variant, "identifier") {
                let vname = self.text(v_n).to_owned();
                if !ename.is_empty() && !vname.is_empty() {
                    self.file_enum_variants.insert((ename.clone(), vname), true);
                }
            }
        }
    }

    fn scoped_type_ref_from_core_node(
        &self,
        core_node: Node<'_>,
        display_name: String,
        owner_override: Option<(&str, Option<&[super::AstPathSeg]>)>,
        wrappers: Vec<super::WrapperKind>,
        must_be_trait: bool,
    ) -> Option<super::ScopedTypeRef> {
        if display_name.is_empty() || is_builtin_type(&display_name) {
            return None;
        }
        let mut segs = Vec::new();
        let mut dummy = false;
        self.collect_ast_path_segs(core_node, &mut segs, &mut dummy);
        let is_self_ty = matches!(
            segs.first(),
            Some(super::AstPathSeg::Ident { name, .. }) if name == "Self"
        );
        if is_self_ty {
            if let Some((_, Some(o_segs))) = owner_override
                && !o_segs.is_empty()
            {
                let mut expanded = o_segs.to_vec();
                expanded.extend(segs.iter().skip(1).cloned());
                segs = expanded;
            } else if owner_override.is_none() {
                if !self.impl_target_is_allowlisted {
                    return None;
                }
                let _ = self.expand_leading_self(&mut segs);
            }
        }
        if segs.is_empty() {
            return None;
        }
        let is_tp = segs.len() == 1
            && segs
                .first()
                .and_then(super::AstPathSeg::is_ident_without_generics)
                .is_some_and(|h| h != "Self" && self.type_param_names.contains_key(h));
        Some(super::ScopedTypeRef {
            display_name,
            segs,
            scope: self.current_lexical_scope(),
            is_type_param: is_tp,
            must_be_trait,
            wrappers,
            err_inner: None,
            surface_form: super::SurfaceRefForm::Unknown { pat_is_mut: None },
            unwrapped_surface_form: None,
            layers: Vec::new(),
            layers_proven: false,
        })
    }

    fn extract_surface_layers_from_type_node(
        &self,
        mut node: Node<'_>,
        allow_leading_self: bool,
        has_owner: bool,
        layers: &mut Vec<super::SurfaceLayer>,
    ) -> bool {
        let src = self.source_text();
        for _ in 0..8 {
            match node.kind() {
                "reference_type" => {
                    let is_mut = child_of_kind(node, "mutable_specifier").is_some();
                    layers.push(if is_mut {
                        super::SurfaceLayer::MutRef
                    } else {
                        super::SurfaceLayer::SharedRef
                    });
                    let Some(inner) = node.child_by_field_name("type") else {
                        return false;
                    };
                    node = inner;
                }
                "pointer_type" => {
                    layers.push(super::SurfaceLayer::RawPtr);
                    let Some(inner) = node.child_by_field_name("type") else {
                        return false;
                    };
                    node = inner;
                }
                "parenthesized_type" => {
                    let mut found = None;
                    for c in children(node) {
                        if c.is_named() && !is_non_type_arg_kind(c.kind()) {
                            found = Some(c);
                            break;
                        }
                    }
                    let Some(inner) = found else {
                        return false;
                    };
                    node = inner;
                }
                "tuple_type" => {
                    let has_comma = children(node).iter().any(|c| c.kind() == ",");
                    let elems: Vec<Node<'_>> =
                        children(node).into_iter().filter(Node::is_named).collect();
                    if !has_comma && elems.len() == 1 {
                        node = elems[0];
                    } else {
                        return false;
                    }
                }
                "generic_type" => {
                    let Some(head) = node.child_by_field_name("type") else {
                        return false;
                    };
                    let short = type_short_name(src, head);
                    if self.is_valid_wrapper_type_head(head)
                        && let Some(layer) = classify_surface_wrapper(short)
                        && let Some(args) = node.child_by_field_name("type_arguments")
                        && let Some(arg) = non_lifetime_type_arg_nodes(args).into_iter().next()
                    {
                        layers.push(layer);
                        node = arg;
                        continue;
                    }
                    return self.is_valid_nominal_core_type_node(
                        head,
                        allow_leading_self,
                        has_owner,
                    );
                }
                "type_identifier" | "scoped_type_identifier" => {
                    return self.is_valid_nominal_core_type_node(
                        node,
                        allow_leading_self,
                        has_owner,
                    );
                }
                _ => return false,
            }
        }
        false
    }

    fn extract_unwrapped_opt_res_surface_form(
        &self,
        mut node: Node<'_>,
    ) -> Option<super::SurfaceRefForm> {
        let src = self.source_text();
        let mut peeled_opt_res = false;
        for _ in 0..8 {
            match node.kind() {
                "reference_type" | "pointer_type" => {
                    if peeled_opt_res {
                        break;
                    }
                    return None;
                }
                "parenthesized_type" => {
                    node = children(node)
                        .into_iter()
                        .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))?;
                }
                "tuple_type" => {
                    let has_comma = children(node).iter().any(|c| c.kind() == ",");
                    let elems: Vec<Node<'_>> =
                        children(node).into_iter().filter(Node::is_named).collect();
                    if !has_comma && elems.len() == 1 {
                        node = elems[0];
                    } else {
                        return None;
                    }
                }
                "generic_type" => {
                    let head = node.child_by_field_name("type")?;
                    let short = type_short_name(src, head);
                    if self.is_valid_wrapper_type_head(head)
                        && matches!(
                            classify_wrapper_type(short),
                            Some(super::WrapperKind::Option | super::WrapperKind::Result)
                        )
                        && let Some(args) = node.child_by_field_name("type_arguments")
                        && let Some(arg) = first_type_arg(args)
                    {
                        peeled_opt_res = true;
                        node = arg;
                        continue;
                    }
                    break;
                }
                _ => break,
            }
        }
        if !peeled_opt_res {
            return None;
        }
        for _ in 0..4 {
            if node.kind() == "parenthesized_type"
                && let Some(inner) = children(node)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
            {
                node = inner;
            } else {
                break;
            }
        }
        match self.classify_type_node_surface_form(node, true) {
            super::SurfaceRefForm::Unknown { .. } => None,
            sf => Some(sf),
        }
    }

    fn extract_type_item_alias(&mut self, child: Node<'_>) -> Option<TypeItemAliasEntry> {
        let name_n = child_of_kind(child, "type_identifier")?;
        let alias = super::strip_raw_ident(self.text(name_n)).to_owned();
        if alias.is_empty() {
            return None;
        }
        let ty_node = child.child_by_field_name("type").or_else(|| {
            children(child).into_iter().rev().find(|c| {
                c.is_named()
                    && c.id() != name_n.id()
                    && !matches!(c.kind(), "where_clause" | "type_parameters")
            })
        })?;
        let saved_tps = self.push_type_param_scope(child);
        let mut err_opt = None;
        let mut chain_head = None;
        if let Some(err_arg) = unwrap_rust_result_err_arg_node(self.source_text(), ty_node) {
            if let Some((core_node, wrappers, false)) =
                self.unwrap_allowlisted_type_node(err_arg, false, false, false)
            {
                let disp = clean_rust_type_node(self.source_text(), core_node, None);
                if !disp.is_empty() && !is_builtin_type(&disp) {
                    err_opt = self
                        .scoped_type_ref_from_core_node(
                            core_node,
                            disp.clone(),
                            None,
                            wrappers,
                            false,
                        )
                        .filter(|t| !t.is_type_param)
                        .map(|t| (t, disp));
                }
            }
        } else if let Some(head) = unqualified_type_head_ident(self.source_text(), ty_node)
            && !head.is_empty()
            && head != alias
            && !self.type_param_names.contains_key(head)
        {
            chain_head = Some(head.to_owned());
        }
        self.type_param_names = saved_tps;
        Some((alias, err_opt, chain_head))
    }

    fn scoped_err_ref_from_node(
        &self,
        node: Node<'_>,
        owner_override: Option<(&str, Option<&[super::AstPathSeg]>)>,
    ) -> Option<super::ScopedTypeRef> {
        let has_owner = owner_override.is_some_and(|(_, segs)| segs.is_some())
            || self.impl_target_is_allowlisted;
        if let Some(err_arg) = unwrap_rust_result_err_arg_node(self.source_text(), node) {
            let mut err_layers = Vec::new();
            let err_layers_proven = self.extract_surface_layers_from_type_node(
                err_arg,
                false,
                has_owner,
                &mut err_layers,
            );
            let err_sf = self.classify_type_node_surface_form(err_arg, true);
            let Some((core_node, wrappers, false)) =
                self.unwrap_allowlisted_type_node(err_arg, false, false, has_owner)
            else {
                return None;
            };
            let impl_name = owner_override
                .map(|(o, _)| o)
                .or(self.impl_target.as_deref());
            let disp = clean_rust_type_node(self.source_text(), core_node, impl_name);
            let mut tref = self.scoped_type_ref_from_core_node(
                core_node,
                disp,
                owner_override,
                wrappers,
                false,
            )?;
            tref.layers = err_layers;
            tref.layers_proven = err_layers_proven;
            tref.surface_form = err_sf;
            return Some(tref);
        }
        self.lookup_local_alias_err(node)
            .map(|(tref, _)| tref.clone())
    }

    pub(super) fn scoped_type_ref_from_node(
        &self,
        node: Node<'_>,
        owner_override: Option<(&str, Option<&[super::AstPathSeg]>)>,
    ) -> Option<super::ScopedTypeRef> {
        let err_inner = self.scoped_err_ref_from_node(node, owner_override);
        let impl_name = owner_override
            .map(|(o, _)| o)
            .or(self.impl_target.as_deref());
        let has_owner = owner_override.is_some_and(|(_, segs)| segs.is_some())
            || self.impl_target_is_allowlisted;
        let mut parsed_layers = Vec::new();
        let parsed_layers_proven =
            self.extract_surface_layers_from_type_node(node, true, has_owner, &mut parsed_layers);
        if let Some((core_node, wrappers, must_be_trait)) =
            self.unwrap_allowlisted_type_node(node, true, true, has_owner)
        {
            let unwrapped_surface_form = self.extract_unwrapped_opt_res_surface_form(node);
            let display_name = clean_rust_type_node(self.source_text(), core_node, impl_name);
            if let Some(mut tref) = self.scoped_type_ref_from_core_node(
                core_node,
                display_name,
                owner_override,
                wrappers.clone(),
                must_be_trait,
            ) {
                tref.err_inner = err_inner.map(Box::new);
                tref.unwrapped_surface_form = unwrapped_surface_form;
                if !must_be_trait {
                    tref.layers = parsed_layers;
                    tref.layers_proven = parsed_layers_proven;
                }
                return Some(tref);
            }
            if wrappers.first() == Some(&super::WrapperKind::Result)
                && let Some(err_tref) = err_inner
            {
                return Some(super::ScopedTypeRef {
                    display_name: String::new(),
                    segs: Vec::new(),
                    scope: self.current_lexical_scope(),
                    is_type_param: false,
                    must_be_trait: false,
                    wrappers,
                    err_inner: Some(Box::new(err_tref)),
                    surface_form: super::SurfaceRefForm::Unknown { pat_is_mut: None },
                    unwrapped_surface_form,
                    layers: Vec::new(),
                    layers_proven: false,
                });
            }
            return None;
        }
        err_inner.map(|err_tref| super::ScopedTypeRef {
            display_name: String::new(),
            segs: Vec::new(),
            scope: self.current_lexical_scope(),
            is_type_param: false,
            must_be_trait: false,
            wrappers: vec![super::WrapperKind::Result],
            err_inner: Some(Box::new(err_tref)),
            surface_form: super::SurfaceRefForm::Unknown { pat_is_mut: None },
            unwrapped_surface_form: None,
            layers: Vec::new(),
            layers_proven: false,
        })
    }

    fn scoped_iter_ref_from_node(
        &self,
        node: Node<'_>,
        owner_override: Option<(&str, Option<&[super::AstPathSeg]>)>,
    ) -> Option<super::ScopedTypeRef> {
        let impl_name = owner_override
            .map(|(o, _)| o)
            .or(self.impl_target.as_deref());
        let has_owner = owner_override.is_some_and(|(_, segs)| segs.is_some())
            || self.impl_target_is_allowlisted;
        let (core_node, wrappers) =
            unwrap_rust_iter_elem_node_with_wrappers(self.source_text(), node)?;
        let (validated_core, inner_wrappers, must_be_trait) =
            self.unwrap_allowlisted_type_node(core_node, true, true, has_owner)?;
        let mut all_wrappers = wrappers;
        all_wrappers.extend(inner_wrappers);
        let display_name = clean_rust_type_node(self.source_text(), validated_core, impl_name);
        self.scoped_type_ref_from_core_node(
            validated_core,
            display_name,
            owner_override,
            all_wrappers,
            must_be_trait,
        )
    }

    fn collect_generic_trait_bounds(
        &self,
        node: Node<'_>,
    ) -> (
        HashMap<String, String>,
        HashMap<String, super::ScopedTypeRef>,
    ) {
        let mut bounds_map = HashMap::new();
        let mut bounds_refs = HashMap::new();
        let mut record_from_bounds = |tp: &str, bounds_node: Node<'_>| {
            if tp.is_empty() {
                return;
            }
            for child in children(bounds_node) {
                let ty_node = match child.kind() {
                    "type_identifier" | "scoped_type_identifier" => Some(child),
                    "generic_type" => child
                        .child_by_field_name("type")
                        .or_else(|| child_of_kind(child, "type_identifier")),
                    _ => None,
                };
                if let Some(tn) = ty_node {
                    let clean =
                        clean_rust_type_node(self.source_text(), tn, self.impl_target.as_deref());
                    if !clean.is_empty() && !is_builtin_type(&clean) {
                        bounds_map
                            .entry(tp.to_owned())
                            .or_insert_with(|| clean.clone());
                        if let Some(mut trait_ref) = self.scoped_type_ref_from_node(tn, None) {
                            trait_ref.is_type_param = false;
                            trait_ref.must_be_trait = true;
                            bounds_refs.entry(tp.to_owned()).or_insert(trait_ref);
                        }
                        break;
                    }
                }
            }
        };
        if let Some(list) = child_of_kind(node, "type_parameters") {
            for child in children(list) {
                if matches!(
                    child.kind(),
                    "constrained_type_parameter" | "type_parameter"
                ) && let Some(tp) = child_of_kind(child, "type_identifier").map(|n| self.text(n))
                    && let Some(tb) = child_of_kind(child, "trait_bounds")
                {
                    record_from_bounds(tp, tb);
                }
            }
        }
        if let Some(clause) = child_of_kind(node, "where_clause") {
            for pred in children_of_kind(clause, "where_predicate") {
                if let (Some(tp), Some(tb)) = (
                    child_of_kind(pred, "type_identifier").map(|n| self.text(n)),
                    child_of_kind(pred, "trait_bounds"),
                ) {
                    record_from_bounds(tp, tb);
                }
            }
        }
        (bounds_map, bounds_refs)
    }

    pub(super) fn collect_pattern_idents(node: Node<'_>, source: &str, out: &mut Vec<String>) {
        if matches!(node.kind(), "identifier" | "shorthand_field_identifier") {
            let raw =
                crate::visit_support::ident(source, node).unwrap_or_else(|| slice_of(source, node));
            let name = super::strip_raw_ident(raw);
            if !name.is_empty() && name != "_" {
                out.push(name.to_owned());
            }
            return;
        }
        if matches!(
            node.kind(),
            "type_identifier"
                | "scoped_type_identifier"
                | "scoped_identifier"
                | "const_block"
                | "range_pattern"
        ) {
            return;
        }
        let skip_type = matches!(node.kind(), "tuple_struct_pattern" | "struct_pattern")
            .then(|| node.child_by_field_name("type"))
            .flatten();
        let skip_cond = (node.kind() == "match_pattern")
            .then(|| node.child_by_field_name("condition"))
            .flatten();
        for child in children(node) {
            if skip_type.is_some_and(|t| t.id() == child.id())
                || skip_cond.is_some_and(|c| c.id() == child.id())
            {
                continue;
            }
            Self::collect_pattern_idents(child, source, out);
        }
    }

    pub(super) fn record_pattern_bindings(&mut self, pat: Node<'_>) {
        let mut idents = Vec::new();
        Self::collect_pattern_idents(pat, self.source_text(), &mut idents);
        self.local_bindings.extend(idents);
    }

    fn clear_local_binding(&mut self, name: &str) {
        self.clear_macro_local_type(name);
        self.local_bindings.insert(name.to_owned());
    }

    fn clear_macro_local_type(&mut self, name: &str) {
        self.local_vars.remove(name);
        self.local_inits.remove(name);
        self.local_var_refs.remove(name);
        self.local_var_raw_types.remove(name);
        self.local_surface_forms.remove(name);
        self.local_init_facts.remove(name);
        self.local_var_unqual_macros.remove(name);
    }

    fn clear_all_macro_local_types(&mut self) {
        self.local_vars.clear();
        self.local_inits.clear();
        self.local_var_refs.clear();
        self.local_var_raw_types.clear();
        self.local_surface_forms.clear();
        self.local_init_facts.clear();
        self.local_var_unqual_macros.clear();
        self.block_unqual_macros.clear();
    }

    fn clear_pattern_bindings(&mut self, pat: Node<'_>) {
        let mut idents = Vec::new();
        Self::collect_pattern_idents(pat, self.source_text(), &mut idents);
        for name in idents {
            self.clear_local_binding(&name);
        }
    }

    fn save_local_env(&self) -> SavedLocalEnv {
        SavedLocalEnv {
            bindings: self.local_bindings.clone(),
            vars: self.local_vars.clone(),
            inits: self.local_inits.clone(),
            var_refs: self.local_var_refs.clone(),
            var_raw_types: self.local_var_raw_types.clone(),
            surface_forms: self.local_surface_forms.clone(),
            init_facts: self.local_init_facts.clone(),
            macro_defs: self.local_macro_defs.clone(),
            unqual_macros: self.local_var_unqual_macros.clone(),
            block_unqual_macros: self.block_unqual_macros.clone(),
        }
    }

    fn restore_local_env(&mut self, saved: SavedLocalEnv) {
        self.local_bindings = saved.bindings;
        self.local_vars = saved.vars;
        self.local_inits = saved.inits;
        self.local_var_refs = saved.var_refs;
        self.local_var_raw_types = saved.var_raw_types;
        self.local_surface_forms = saved.surface_forms;
        self.local_init_facts = saved.init_facts;
        self.local_macro_defs = saved.macro_defs;
        self.local_var_unqual_macros = saved.unqual_macros;
        self.block_unqual_macros = saved.block_unqual_macros;
    }

    fn classify_type_node_surface_form(
        &self,
        mut ty_node: Node<'_>,
        pat_is_mut: bool,
    ) -> super::SurfaceRefForm {
        for _ in 0..4 {
            if ty_node.kind() == "parenthesized_type"
                && let Some(inner) = children(ty_node)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
            {
                ty_node = inner;
            } else {
                break;
            }
        }
        match ty_node.kind() {
            "reference_type" => {
                if child_of_kind(ty_node, "mutable_specifier").is_some() {
                    super::SurfaceRefForm::MutRef
                } else {
                    super::SurfaceRefForm::SharedRef
                }
            }
            "generic_type" => {
                let short = ty_node
                    .child_by_field_name("type")
                    .map_or("", |h| type_short_name(self.source_text(), h));
                if matches!(short, "Arc" | "Rc" | "Ref" | "RwLockReadGuard") {
                    super::SurfaceRefForm::SharedRef
                } else if classify_wrapper_type(short).is_some() {
                    super::SurfaceRefForm::Unknown { pat_is_mut: None }
                } else {
                    super::SurfaceRefForm::Value {
                        can_mut_borrow: pat_is_mut,
                    }
                }
            }
            "type_identifier" | "scoped_type_identifier" => super::SurfaceRefForm::Value {
                can_mut_borrow: pat_is_mut,
            },
            _ => super::SurfaceRefForm::Unknown { pat_is_mut: None },
        }
    }

    fn infer_expr_surface_form(&self, mut expr: Node<'_>) -> super::SurfaceRefForm {
        for _ in 0..4 {
            if expr.kind() == "parenthesized_expression"
                && let Some(inner) = expr.named_child(0)
            {
                expr = inner;
            } else {
                break;
            }
        }
        match expr.kind() {
            "reference_expression" => {
                if child_of_kind(expr, "mutable_specifier").is_some() {
                    super::SurfaceRefForm::MutRef
                } else {
                    super::SurfaceRefForm::SharedRef
                }
            }
            "struct_expression" => super::SurfaceRefForm::Value {
                can_mut_borrow: true,
            },
            "self" => self
                .local_surface_forms
                .get("self")
                .copied()
                .unwrap_or(super::SurfaceRefForm::Unknown { pat_is_mut: None }),
            "identifier" => {
                let name = self.norm_ident(self.text(expr));
                if let Some(&sf) = self.local_surface_forms.get(name) {
                    sf
                } else if self.local_bindings.iter().all(|b| b != name)
                    && !self.local_vars.contains_key(name)
                    && !self.local_inits.contains_key(name)
                {
                    super::SurfaceRefForm::Value {
                        can_mut_borrow: true,
                    }
                } else {
                    super::SurfaceRefForm::Unknown { pat_is_mut: None }
                }
            }
            _ => super::SurfaceRefForm::Unknown { pat_is_mut: None },
        }
    }

    fn seed_self_param_type(&mut self, node: Node<'_>) {
        let self_kind = self.extract_self_param_kind(node);
        if self.impl_target_is_allowlisted
            && let Some(impl_ty) = self.impl_target.clone()
        {
            self.local_vars.insert("self".to_owned(), impl_ty.clone());
            let impl_segs = self
                .impl_target_segs
                .clone()
                .unwrap_or_else(|| vec![super::AstPathSeg::simple_ident(impl_ty.clone())]);
            let self_surface = match self_kind {
                super::SelfParamKind::SharedRef
                | super::SelfParamKind::RefArc
                | super::SelfParamKind::RefRc
                | super::SelfParamKind::RefBox => super::SurfaceRefForm::SharedRef,
                super::SelfParamKind::MutRef => super::SurfaceRefForm::MutRef,
                super::SelfParamKind::ByValue => {
                    let has_mut = child_of_kind(node, "parameters")
                        .and_then(|p| {
                            child_of_kind(p, "self_parameter")
                                .or_else(|| Self::typed_self_param_node(p))
                        })
                        .is_some_and(|sp| child_of_kind(sp, "mutable_specifier").is_some());
                    super::SurfaceRefForm::Value {
                        can_mut_borrow: has_mut,
                    }
                }
                super::SelfParamKind::Arc
                | super::SelfParamKind::Rc
                | super::SelfParamKind::Box => super::SurfaceRefForm::Value {
                    can_mut_borrow: false,
                },
                super::SelfParamKind::Arbitrary | super::SelfParamKind::None => {
                    super::SurfaceRefForm::Unknown { pat_is_mut: None }
                }
            };
            let (self_layers, self_layers_proven) = match self_kind {
                super::SelfParamKind::ByValue => (Vec::new(), true),
                super::SelfParamKind::SharedRef => (vec![super::SurfaceLayer::SharedRef], true),
                super::SelfParamKind::MutRef => (vec![super::SurfaceLayer::MutRef], true),
                super::SelfParamKind::Arc => (vec![super::SurfaceLayer::Arc], true),
                super::SelfParamKind::RefArc => (
                    vec![super::SurfaceLayer::SharedRef, super::SurfaceLayer::Arc],
                    true,
                ),
                super::SelfParamKind::Rc => (vec![super::SurfaceLayer::Rc], true),
                super::SelfParamKind::RefRc => (
                    vec![super::SurfaceLayer::SharedRef, super::SurfaceLayer::Rc],
                    true,
                ),
                super::SelfParamKind::Box => (vec![super::SurfaceLayer::Box], true),
                super::SelfParamKind::RefBox => (
                    vec![super::SurfaceLayer::SharedRef, super::SurfaceLayer::Box],
                    true,
                ),
                super::SelfParamKind::Arbitrary => {
                    let mut ls = Vec::new();
                    let ok = child_of_kind(node, "parameters")
                        .and_then(|p| {
                            child_of_kind(p, "self_parameter")
                                .or_else(|| Self::typed_self_param_node(p))
                        })
                        .and_then(|sp| sp.child_by_field_name("type"))
                        .is_some_and(|tn| {
                            self.extract_surface_layers_from_type_node(
                                tn,
                                true,
                                self.impl_target_is_allowlisted,
                                &mut ls,
                            )
                        });
                    (ls, ok)
                }
                super::SelfParamKind::None => (Vec::new(), false),
            };
            self.local_var_refs.insert(
                "self".to_owned(),
                super::ScopedTypeRef {
                    display_name: impl_ty,
                    segs: impl_segs,
                    scope: self.current_lexical_scope(),
                    is_type_param: false,
                    must_be_trait: false,
                    wrappers: Vec::new(),
                    err_inner: None,
                    surface_form: self_surface,
                    unwrapped_surface_form: None,
                    layers: self_layers,
                    layers_proven: self_layers_proven,
                },
            );
            self.local_surface_forms
                .insert("self".to_owned(), self_surface);
        }
    }

    /// Seed `local_vars` from function parameter types when `enhanced_graph` is enabled.
    pub(super) fn seed_param_types(&mut self, node: Node<'_>) {
        self.block_unqual_macros.clear();
        self.seed_self_param_type(node);
        let (generic_bounds, generic_bounds_ref) = self.collect_generic_trait_bounds(node);
        let Some(params) = child_of_kind(node, "parameters") else {
            return;
        };
        for child in children(params) {
            if child.kind() != "parameter" {
                continue;
            }
            if let Some(pat) = child.child_by_field_name("pattern") {
                self.record_pattern_bindings(pat);
            }
            let pat_is_mut = child_of_kind(child, "mutable_specifier").is_some()
                || child_of_kind(child, "mut_pattern").is_some()
                || child
                    .child_by_field_name("pattern")
                    .is_some_and(|p| p.kind() == "mut_pattern");
            let param_name = child_of_kind(child, "identifier")
                .or_else(|| {
                    child_of_kind(child, "mut_pattern").and_then(|m| child_of_kind(m, "identifier"))
                })
                .map(|n| self.norm_ident(self.text(n)).to_owned());
            if let Some(ref pn) = param_name {
                self.local_bindings.insert(pn.clone());
            }
            let ty_node_opt = children(child)
                .into_iter()
                .rev()
                .find(|s| PARAMETER_TYPE_KINDS.contains(&s.kind()));
            let param_surface = match ty_node_opt.map_or(
                super::SurfaceRefForm::Unknown {
                    pat_is_mut: Some(pat_is_mut),
                },
                |tn| self.classify_type_node_surface_form(tn, pat_is_mut),
            ) {
                super::SurfaceRefForm::Unknown { .. } => super::SurfaceRefForm::Unknown {
                    pat_is_mut: Some(pat_is_mut),
                },
                other => other,
            };
            let mut param_ref = ty_node_opt.and_then(|n| self.scoped_type_ref_from_node(n, None));
            let mut param_ty = param_ref
                .as_ref()
                .map(|t| t.display_name.clone())
                .filter(|t| !t.is_empty() && !is_builtin_type(t));
            if param_ref.is_none()
                && let Some(ty_node) = ty_node_opt
                && let Some((tp_name, mut outer_wrappers)) =
                    self.unwrap_type_param_ident_with_wrappers(ty_node)
                && let Some(bound) = generic_bounds.get(&tp_name)
                && let Some(bref) = generic_bounds_ref.get(&tp_name)
            {
                let mut merged = bref.clone();
                outer_wrappers.extend(merged.wrappers);
                merged.wrappers = outer_wrappers;
                if !merged
                    .wrappers
                    .iter()
                    .any(|w| matches!(w, super::WrapperKind::Option))
                {
                    param_ty = Some(bound.clone());
                }
                param_ref = Some(merged);
            }
            if let Some(name) = param_name.as_ref().filter(|n| !n.is_empty())
                && let Some(ty_node) = ty_node_opt.filter(|t| t.kind() != "inferred_type")
                && let Some(raw) = self.extract_raw_type_arg_node(ty_node)
            {
                self.local_var_raw_types
                    .insert(name.clone(), (self.current_lexical_scope(), raw));
            }
            if let (Some(name), Some(mut tref)) = (param_name.clone(), param_ref)
                && !name.is_empty()
            {
                if let Some(ty) = param_ty {
                    self.local_vars.insert(name.clone(), ty);
                }
                tref.surface_form = param_surface;
                self.local_var_refs.insert(name.clone(), tref);
                self.local_surface_forms.insert(name, param_surface);
            }
        }
    }

    fn call_target_parts<'a>(&self, expr: Node<'a>) -> Option<(Option<Node<'a>>, String, String)> {
        if expr.kind() != "call_expression" {
            return None;
        }
        let func = expr.child(0)?;
        match func.kind() {
            "identifier" => Some((None, String::new(), self.text(func).to_owned())),
            "scoped_identifier" => {
                let (_, full) = self.scoped_call_path_ast(func)?;
                let (left, right) = full.rsplit_once("::")?;
                let prefix = if left == "Self" {
                    self.impl_target.clone().unwrap_or_else(|| left.to_owned())
                } else {
                    func.child_by_field_name("path").map_or_else(
                        || left.rsplit("::").next().unwrap_or(left).to_owned(),
                        |p| {
                            clean_rust_type_node(self.source_text(), p, self.impl_target.as_deref())
                        },
                    )
                };
                Some((None, prefix, right.to_owned()))
            }
            "generic_function" => {
                if let Some(scoped) = child_of_kind(func, "scoped_identifier") {
                    let (_, full) = self.scoped_call_path_ast(scoped)?;
                    let (left, right) = full.rsplit_once("::")?;
                    let prefix = scoped.child_by_field_name("path").map_or_else(
                        || left.rsplit("::").next().unwrap_or(left).to_owned(),
                        |p| {
                            clean_rust_type_node(self.source_text(), p, self.impl_target.as_deref())
                        },
                    );
                    Some((None, prefix, right.to_owned()))
                } else if let Some(fe) = child_of_kind(func, "field_expression") {
                    let field = child_of_kind(fe, "field_identifier")?;
                    Some((fe.child(0), String::new(), self.text(field).to_owned()))
                } else {
                    child_of_kind(func, "identifier")
                        .map(|n| (None, String::new(), self.text(n).to_owned()))
                }
            }
            "field_expression" => {
                let field = child_of_kind(func, "field_identifier")?;
                Some((func.child(0), String::new(), self.text(field).to_owned()))
            }
            _ => None,
        }
    }

    fn pure_field_chain_ast(&self, node: Node<'_>, depth: usize) -> Option<String> {
        if depth > 8 {
            return None;
        }
        match node.kind() {
            "identifier" | "self" => {
                let s = self.norm_ident(self.text(node));
                (!s.is_empty()).then(|| s.to_owned())
            }
            "reference_expression"
            | "parenthesized_expression"
            | "try_expression"
            | "await_expression" => node
                .child_by_field_name("value")
                .or_else(|| node.named_child(0))
                .and_then(|inner| self.pure_field_chain_ast(inner, depth + 1)),
            "field_expression" => {
                let field = child_of_kind(node, "field_identifier")?;
                let base = node.child(0)?;
                let head = self.pure_field_chain_ast(base, depth + 1)?;
                let fname = self.norm_ident(self.text(field));
                (!fname.is_empty()).then(|| format!("{head}.{fname}"))
            }
            _ => None,
        }
    }

    fn collect_rust_scope_segments(&self, node: Node<'_>, segs: &mut Vec<String>) {
        match node.kind() {
            "identifier" | "type_identifier" | "primitive_type" | "crate" | "super" | "self" => {
                let s = self.text(node);
                if !s.is_empty() {
                    segs.push(s.to_owned());
                }
            }
            "scoped_identifier" | "scoped_type_identifier" => {
                if let Some(p) = node.child_by_field_name("path") {
                    self.collect_rust_scope_segments(p, segs);
                }
                if let Some(n) = node.child_by_field_name("name") {
                    self.collect_rust_scope_segments(n, segs);
                }
            }
            "generic_type" | "qualified_type" => {
                if let Some(t) = node.child_by_field_name("type") {
                    self.collect_rust_scope_segments(t, segs);
                }
            }
            "generic_function" => {
                if let Some(f) = node.child_by_field_name("function") {
                    self.collect_rust_scope_segments(f, segs);
                } else {
                    for c in children(node) {
                        if matches!(
                            c.kind(),
                            "identifier"
                                | "scoped_identifier"
                                | "generic_type"
                                | "field_expression"
                        ) {
                            self.collect_rust_scope_segments(c, segs);
                            break;
                        }
                    }
                }
            }
            "bracketed_type" => {
                if let Some(inner) = node
                    .child_by_field_name("type")
                    .or_else(|| children(node).into_iter().find(Node::is_named))
                {
                    self.collect_rust_scope_segments(inner, segs);
                }
            }
            _ => {}
        }
    }

    #[allow(clippy::too_many_lines)]
    pub(super) fn extract_raw_type_arg_node(&self, mut arg: Node<'_>) -> Option<super::RawTypeArg> {
        let src = self.source_text();
        for _ in 0..4 {
            if arg.kind() == "parenthesized_type"
                && let Some(inner) = children(arg)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
            {
                arg = inner;
            } else {
                break;
            }
        }
        match arg.kind() {
            "primitive_type" => Some(super::RawTypeArg::PrimitiveOrStd(
                slice_of(src, arg).to_owned(),
            )),
            "unit_type" => Some(super::RawTypeArg::PrimitiveOrStd("()".to_owned())),
            "never_type" => Some(super::RawTypeArg::PrimitiveOrStd("!".to_owned())),
            "integer_literal" | "boolean_literal" | "char_literal" => {
                Some(super::RawTypeArg::ConstVal(slice_of(src, arg).to_owned()))
            }
            "negative_literal" => {
                let mut inner = None;
                for c in children(arg) {
                    if c.is_named() && c.kind() == "integer_literal" {
                        inner = Some(c);
                        break;
                    }
                }
                let inner = inner?;
                Some(super::RawTypeArg::ConstVal(format!(
                    "-{}",
                    slice_of(src, inner)
                )))
            }
            "tuple_type" => {
                let elems: Vec<Node<'_>> =
                    children(arg).into_iter().filter(Node::is_named).collect();
                let mut parsed = Vec::with_capacity(elems.len());
                for e in elems {
                    parsed.push(self.extract_raw_type_arg_node(e)?);
                }
                Some(super::RawTypeArg::Tuple(parsed))
            }
            "reference_type" => {
                let is_mut = child_of_kind(arg, "mutable_specifier").is_some();
                let inner = arg.child_by_field_name("type")?;
                Some(super::RawTypeArg::Ref {
                    is_mut,
                    inner: Box::new(self.extract_raw_type_arg_node(inner)?),
                })
            }
            "array_type" => {
                let elem = arg.child_by_field_name("element")?;
                let len = arg
                    .child_by_field_name("length")
                    .map_or("", |l| slice_of(src, l));
                if len.is_empty() {
                    return None;
                }
                Some(super::RawTypeArg::Array {
                    elem: Box::new(self.extract_raw_type_arg_node(elem)?),
                    len: len.to_owned(),
                })
            }
            "type_identifier" => {
                let id = super::strip_raw_ident(
                    crate::visit_support::ident(src, arg).unwrap_or_else(|| slice_of(src, arg)),
                );
                if id.is_empty() || id == "Self" || self.type_param_names.contains_key(id) {
                    None
                } else {
                    Some(super::RawTypeArg::Nominal(vec![
                        super::AstPathSeg::simple_ident(id),
                    ]))
                }
            }
            "scoped_type_identifier" | "scoped_identifier" => {
                if !self.is_valid_wrapper_type_head(arg) {
                    return None;
                }
                let mut segs = Vec::new();
                let mut saw_gen = false;
                self.collect_ast_path_segs(arg, &mut segs, &mut saw_gen);
                (!saw_gen && !segs.is_empty()).then_some(super::RawTypeArg::Nominal(segs))
            }
            "generic_type" => {
                let head = arg.child_by_field_name("type")?;
                if !self.is_valid_wrapper_type_head(head) {
                    return None;
                }
                let mut segs = Vec::new();
                let mut saw_gen = false;
                self.collect_ast_path_segs(arg, &mut segs, &mut saw_gen);
                let has_parsed_args = matches!(
                    segs.last(),
                    Some(super::AstPathSeg::Ident {
                        type_args: Some(_),
                        ..
                    })
                );
                (!segs.is_empty() && has_parsed_args).then_some(super::RawTypeArg::Nominal(segs))
            }
            _ => None,
        }
    }

    pub(super) fn extract_raw_type_args_from_nodes(
        &self,
        nodes: &[Node<'_>],
    ) -> Option<Vec<super::RawTypeArg>> {
        let mut out = Vec::with_capacity(nodes.len());
        for &n in nodes {
            out.push(self.extract_raw_type_arg_node(n)?);
        }
        Some(out)
    }

    pub(super) fn collect_ast_path_segs(
        &self,
        node: Node<'_>,
        segs: &mut Vec<super::AstPathSeg>,
        saw_turbofish: &mut bool,
    ) {
        if segs.len() >= super::MAX_RUST_PATH_SEGMENTS {
            return;
        }
        match node.kind() {
            "crate" => segs.push(super::AstPathSeg::Crate),
            "self" => segs.push(super::AstPathSeg::SelfKw),
            "super" => segs.push(super::AstPathSeg::SuperKw),
            "identifier" | "type_identifier" | "primitive_type" => {
                let s = super::strip_raw_ident(
                    crate::visit_support::ident(self.source_text(), node)
                        .unwrap_or_else(|| self.text(node)),
                );
                if !s.is_empty() {
                    segs.push(super::AstPathSeg::simple_ident(s));
                }
            }
            "scoped_identifier" | "scoped_type_identifier" => {
                if let Some(p) = node.child_by_field_name("path") {
                    let before = segs.len();
                    self.collect_ast_path_segs(p, segs, saw_turbofish);
                    if before < super::MAX_RUST_PATH_SEGMENTS && segs.len() == before {
                        segs.clear();
                        return;
                    }
                } else {
                    segs.push(super::AstPathSeg::ExternRoot);
                }
                if let Some(n) = node.child_by_field_name("name") {
                    self.collect_ast_path_segs(n, segs, saw_turbofish);
                }
            }
            "generic_type" | "generic_type_with_turbofish" => {
                *saw_turbofish = true;
                if let Some(t) = node.child_by_field_name("type") {
                    self.collect_ast_path_segs(t, segs, saw_turbofish);
                }
                let parsed_args = node.child_by_field_name("type_arguments").and_then(|ta| {
                    let arg_nodes = non_lifetime_type_arg_nodes(ta);
                    self.extract_raw_type_args_from_nodes(&arg_nodes)
                });
                if let Some(super::AstPathSeg::Ident {
                    has_generics,
                    type_args,
                    ..
                }) = segs.last_mut()
                {
                    *has_generics = true;
                    *type_args = parsed_args;
                }
            }
            "generic_function" => {
                *saw_turbofish = true;
                if let Some(f) = node.child_by_field_name("function") {
                    self.collect_ast_path_segs(f, segs, saw_turbofish);
                } else {
                    for c in children(node) {
                        if matches!(
                            c.kind(),
                            "identifier"
                                | "scoped_identifier"
                                | "generic_type"
                                | "field_expression"
                        ) {
                            self.collect_ast_path_segs(c, segs, saw_turbofish);
                            break;
                        }
                    }
                }
                if let Some(super::AstPathSeg::Ident { has_generics, .. }) = segs.last_mut() {
                    *has_generics = true;
                }
            }
            "reference_type" | "pointer_type" => {
                if let Some(t) = node.child_by_field_name("type") {
                    self.collect_ast_path_segs(t, segs, saw_turbofish);
                }
            }
            "bounded_type" | "parenthesized_type" => {
                if let Some(inner) = children(node)
                    .into_iter()
                    .find(|c| c.is_named() && !is_non_type_arg_kind(c.kind()))
                {
                    self.collect_ast_path_segs(inner, segs, saw_turbofish);
                }
            }
            "bracketed_type" => {
                if let Some(inner) = node
                    .child_by_field_name("type")
                    .or_else(|| children(node).into_iter().find(Node::is_named))
                    && inner.kind() != "qualified_type"
                {
                    self.collect_ast_path_segs(inner, segs, saw_turbofish);
                }
            }
            _ => {}
        }
    }

    fn expand_leading_self(&self, segs: &mut Vec<super::AstPathSeg>) -> bool {
        let is_self_ty = matches!(
            segs.first(),
            Some(super::AstPathSeg::Ident { name, .. }) if name == "Self"
        );
        if !is_self_ty || !self.impl_target_is_allowlisted {
            return false;
        }
        let Some(impl_segs) = self.impl_target_segs.as_ref().filter(|s| !s.is_empty()) else {
            return false;
        };
        let mut expanded = impl_segs.clone();
        expanded.extend(segs.iter().skip(1).cloned());
        *segs = expanded;
        true
    }

    fn scoped_call_path_ast(&self, node: Node<'_>) -> Option<(Option<String>, String)> {
        let mut segs = Vec::new();
        self.collect_rust_scope_segments(node, &mut segs);
        if segs.is_empty() {
            return None;
        }
        let first = segs.first().cloned();
        Some((first, segs.join("::")))
    }

    fn classify_rust_receiver_kind(mut node: Node<'_>) -> &'static str {
        for _ in 0..8 {
            match node.kind() {
                "reference_expression"
                | "parenthesized_expression"
                | "try_expression"
                | "await_expression" => {
                    if let Some(inner) = node
                        .child_by_field_name("value")
                        .or_else(|| node.named_child(0))
                    {
                        node = inner;
                        continue;
                    }
                    break;
                }
                "call_expression" => return "call",
                "index_expression" => return "index",
                "range_expression" => return "range",
                "array_expression" | "tuple_expression" => return "literal",
                _ => break,
            }
        }
        "other"
    }

    fn expr_is_async_fn_call(&self, expr: Node<'_>) -> bool {
        if expr.kind() != "call_expression" {
            return false;
        }
        let Some((recv_node, prefix, method)) = self.call_target_parts(expr) else {
            return false;
        };
        if let Some(recv) = recv_node {
            let Some(recv_ty) = self.infer_expr_type(recv) else {
                return false;
            };
            return self
                .fn_return_types
                .get(&format!("{recv_ty}.{method}"))
                .is_some_and(|(_, _, _, is_async)| *is_async);
        }
        let key = if prefix.is_empty() {
            method
        } else {
            format!("{prefix}.{method}")
        };
        self.fn_return_types
            .get(&key)
            .is_some_and(|(_, _, _, is_async)| *is_async)
    }

    fn infer_expr_type(&self, expr: Node<'_>) -> Option<String> {
        self.infer_expr_type_inner(expr, false)
    }

    fn infer_expr_type_inner(&self, expr: Node<'_>, expect_async_call: bool) -> Option<String> {
        match expr.kind() {
            "await_expression" => {
                let inner = expr
                    .child_by_field_name("value")
                    .or_else(|| expr.named_child(0))?;
                if !self.expr_is_async_fn_call(inner) {
                    return None;
                }
                self.infer_expr_type_inner(inner, true)
            }
            "try_expression" | "reference_expression" | "parenthesized_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_expr_type_inner(inner, expect_async_call)),
            "identifier" => self
                .local_vars
                .get(self.norm_ident(self.text(expr)))
                .cloned(),
            "field_expression" => {
                let field = child_of_kind(expr, "field_identifier")?;
                let base = expr.child(0)?;
                let base_ty = if self.text(base) == "self" {
                    self.impl_target.clone()
                } else {
                    self.infer_expr_type(base)
                }?;
                self.file_struct_fields
                    .get(&(base_ty, self.norm_ident(self.text(field)).to_owned()))
                    .cloned()
            }
            "struct_expression" => expr.child(0).and_then(|ty| {
                if !self.is_valid_nominal_core_type_node(ty, true, self.impl_target_is_allowlisted)
                {
                    return None;
                }
                let clean =
                    clean_rust_type_node(self.source_text(), ty, self.impl_target.as_deref());
                (!clean.is_empty() && !is_builtin_type(&clean)).then_some(clean)
            }),
            "call_expression" => self.infer_call_expr_type(expr, expect_async_call),
            _ => None,
        }
    }

    fn infer_call_expr_type(&self, expr: Node<'_>, expect_async_call: bool) -> Option<String> {
        let (recv_node, prefix, method) = self.call_target_parts(expr)?;
        if let Some(recv) = recv_node {
            if method == "unwrap_err" {
                return self.infer_expr_err_type(recv);
            }
            if matches!(
                method.as_str(),
                "unwrap"
                    | "expect"
                    | "ok"
                    | "cloned"
                    | "copied"
                    | "as_ref"
                    | "as_mut"
                    | "as_deref"
                    | "into_inner"
                    | "lock"
                    | "read"
                    | "write"
            ) {
                return self.infer_expr_type_inner(recv, expect_async_call);
            }
            let recv_ty = self.infer_expr_type(recv)?;
            return self
                .fn_return_types
                .get(&format!("{recv_ty}.{method}"))
                .and_then(|(v, _, _, is_async)| {
                    (*is_async == expect_async_call)
                        .then(|| v.clone())
                        .flatten()
                });
        }
        let key = if prefix.is_empty() {
            method.clone()
        } else {
            format!("{prefix}.{method}")
        };
        if let Some((Some(ret), _, _, is_async)) = self.fn_return_types.get(&key) {
            return (*is_async == expect_async_call).then(|| ret.clone());
        }
        if expect_async_call {
            return None;
        }
        if !prefix.is_empty()
            && (self
                .file_enum_variants
                .contains_key(&(prefix.clone(), method.clone()))
                || (method == "default"
                    && self
                        .derived_defaults
                        .contains_key(&(self.inline_mod_stack.clone(), prefix.clone()))))
            && !is_builtin_type(&prefix)
        {
            return Some(prefix);
        }
        if prefix.is_empty()
            && self.file_tuple_structs.contains_key(&method)
            && !is_builtin_type(&method)
        {
            return Some(method);
        }
        None
    }

    fn infer_iter_elem_type(&self, expr: Node<'_>) -> Option<String> {
        self.infer_iter_elem_type_inner(expr, false)
    }

    fn infer_iter_elem_type_inner(
        &self,
        expr: Node<'_>,
        expect_async_call: bool,
    ) -> Option<String> {
        match expr.kind() {
            "await_expression" => {
                let inner = expr
                    .child_by_field_name("value")
                    .or_else(|| expr.named_child(0))?;
                if !self.expr_is_async_fn_call(inner) {
                    return None;
                }
                self.infer_iter_elem_type_inner(inner, true)
            }
            "try_expression" | "reference_expression" | "parenthesized_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_iter_elem_type_inner(inner, expect_async_call)),
            "call_expression" => {
                let (recv_node, prefix, method) = self.call_target_parts(expr)?;
                if let Some(recv) = recv_node {
                    if matches!(
                        method.as_str(),
                        "iter" | "into_iter" | "iter_mut" | "unwrap" | "expect"
                    ) {
                        return self.infer_iter_elem_type_inner(recv, expect_async_call);
                    }
                    let recv_ty = self.infer_expr_type(recv)?;
                    return self
                        .fn_return_types
                        .get(&format!("{recv_ty}.{method}"))
                        .and_then(|(_, _, it, is_async)| {
                            (*is_async == expect_async_call)
                                .then(|| it.clone())
                                .flatten()
                        });
                }
                let key = if prefix.is_empty() {
                    method
                } else {
                    format!("{prefix}.{method}")
                };
                self.fn_return_types
                    .get(&key)
                    .and_then(|(_, _, it, is_async)| {
                        (*is_async == expect_async_call)
                            .then(|| it.clone())
                            .flatten()
                    })
            }
            _ => self.infer_expr_type_inner(expr, expect_async_call),
        }
    }

    fn infer_expr_err_type(&self, expr: Node<'_>) -> Option<String> {
        self.infer_expr_err_type_inner(expr, false)
    }

    fn infer_expr_err_type_inner(&self, expr: Node<'_>, expect_async_call: bool) -> Option<String> {
        match expr.kind() {
            "await_expression" => {
                let inner = expr
                    .child_by_field_name("value")
                    .or_else(|| expr.named_child(0))?;
                if !self.expr_is_async_fn_call(inner) {
                    return None;
                }
                self.infer_expr_err_type_inner(inner, true)
            }
            "reference_expression" | "parenthesized_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_expr_err_type_inner(inner, expect_async_call)),
            "call_expression" => {
                let (recv_node, prefix, method) = self.call_target_parts(expr)?;
                if let Some(recv) = recv_node {
                    if matches!(method.as_str(), "err" | "as_ref" | "as_mut") {
                        return self.infer_expr_err_type_inner(recv, expect_async_call);
                    }
                    let recv_ty = self.infer_expr_type(recv)?;
                    return self
                        .fn_return_types
                        .get(&format!("{recv_ty}.{method}"))
                        .and_then(|(_, err, _, is_async)| {
                            (*is_async == expect_async_call)
                                .then(|| err.clone())
                                .flatten()
                        });
                }
                let key = if prefix.is_empty() {
                    method
                } else {
                    format!("{prefix}.{method}")
                };
                self.fn_return_types
                    .get(&key)
                    .and_then(|(_, err, _, is_async)| {
                        (*is_async == expect_async_call)
                            .then(|| err.clone())
                            .flatten()
                    })
            }
            _ => None,
        }
    }

    fn infer_expr_init(&self, expr: Node<'_>) -> Option<String> {
        match expr.kind() {
            "try_expression"
            | "reference_expression"
            | "await_expression"
            | "parenthesized_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_expr_init(inner)),
            "field_expression" => {
                let field = child_of_kind(expr, "field_identifier")?;
                let base = expr.child(0)?;
                let base_ty = self.infer_expr_type(base).or_else(|| {
                    (self.text(base) == "self")
                        .then(|| self.impl_target.clone())
                        .flatten()
                })?;
                Some(format!("field:{base_ty}.{}", self.text(field)))
            }
            "call_expression" => {
                let (recv_node, prefix, method) = self.call_target_parts(expr)?;
                if let Some(recv) = recv_node {
                    if matches!(method.as_str(), "unwrap" | "expect" | "ok" | "lock") {
                        return self.infer_expr_init(recv);
                    }
                    let recv_ty = self
                        .infer_expr_type(recv)
                        .or_else(|| self.pure_field_chain_ast(recv, 0))?;
                    Some(format!("call:{recv_ty}.{method}"))
                } else if prefix.is_empty() {
                    Some(format!("call:{method}"))
                } else {
                    Some(format!("call:{prefix}.{method}"))
                }
            }
            _ => None,
        }
    }

    fn mark_receiver_fact_iter(rfact: super::MethodReceiverFact) -> super::MethodReceiverFact {
        match rfact {
            super::MethodReceiverFact::FnCallReturn {
                callee_segs,
                call_scope,
                ..
            } => super::MethodReceiverFact::FnCallReturn {
                callee_segs,
                call_scope,
                is_iter: true,
            },
            super::MethodReceiverFact::MethodCallReturn { base, method, .. } => {
                super::MethodReceiverFact::MethodCallReturn {
                    base,
                    method,
                    is_iter: true,
                }
            }
            other => other,
        }
    }

    fn infer_iter_elem_receiver_fact(
        &self,
        expr: Node<'_>,
        depth: usize,
    ) -> Option<super::MethodReceiverFact> {
        if depth > 6 {
            return None;
        }
        let mut force_mut = None;
        let target_expr = if expr.kind() == "call_expression"
            && let Some((Some(recv), _, method)) = self.call_target_parts(expr)
        {
            match method.as_str() {
                "iter" => {
                    force_mut = Some(false);
                    recv
                }
                "iter_mut" => {
                    force_mut = Some(true);
                    recv
                }
                "into_iter" => recv,
                _ => expr,
            }
        } else {
            expr
        };
        let base_fact = self
            .infer_expr_receiver_fact(target_expr, depth)
            .map(Self::mark_receiver_fact_iter)?;
        Some(super::MethodReceiverFact::Unwrap {
            base: Box::new(base_fact),
            op: super::UnwrapOp::IterElem { force_mut },
            method_name: None,
        })
    }

    #[allow(clippy::too_many_lines)]
    fn infer_expr_receiver_fact(
        &self,
        expr: Node<'_>,
        depth: usize,
    ) -> Option<super::MethodReceiverFact> {
        if depth > 6 {
            return None;
        }
        match expr.kind() {
            "try_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_expr_receiver_fact(inner, depth + 1))
                .map(|base| super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op: super::UnwrapOp::Try,
                    method_name: None,
                }),
            "unary_expression" => {
                let op_is_deref = expr.child(0).is_some_and(|op| self.text(op) == "*");
                let inner = expr
                    .child_by_field_name("argument")
                    .or_else(|| expr.named_child(0))?;
                let base = self.infer_expr_receiver_fact(inner, depth + 1)?;
                if op_is_deref {
                    Some(super::MethodReceiverFact::Unwrap {
                        base: Box::new(base),
                        op: super::UnwrapOp::Deref,
                        method_name: None,
                    })
                } else {
                    Some(base)
                }
            }
            "await_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_expr_receiver_fact(inner, depth + 1))
                .map(|base| super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op: super::UnwrapOp::Await,
                    method_name: None,
                }),
            "reference_expression" => {
                let is_mut = child_of_kind(expr, "mutable_specifier").is_some();
                let mut inner = expr.child_by_field_name("value");
                if inner.is_none() {
                    for c in children(expr) {
                        if c.is_named() {
                            inner = Some(c);
                        }
                    }
                }
                let inner = inner?;
                let base = self.infer_expr_receiver_fact(inner, depth + 1)?;
                Some(super::MethodReceiverFact::Ref {
                    base: Box::new(base),
                    is_mut,
                })
            }
            "parenthesized_expression" => expr
                .child_by_field_name("value")
                .or_else(|| expr.named_child(0))
                .and_then(|inner| self.infer_expr_receiver_fact(inner, depth + 1)),
            "block" => {
                let named: Vec<Node<'_>> = children(expr)
                    .into_iter()
                    .filter(|c| {
                        c.is_named() && !matches!(c.kind(), "line_comment" | "block_comment")
                    })
                    .collect();
                (named.len() == 1)
                    .then(|| self.infer_expr_receiver_fact(named[0], depth + 1))
                    .flatten()
            }
            "identifier" => {
                let name = self.norm_ident(self.text(expr));
                if let Some(tref) = self.local_var_refs.get(name) {
                    return Some(super::MethodReceiverFact::Direct(tref.clone()));
                }
                if let Some(rfact) = self.local_init_facts.get(name) {
                    return Some(rfact.clone());
                }
                if name != "self"
                    && !self.local_bindings.contains(name)
                    && !self.local_vars.contains_key(name)
                    && !self.local_inits.contains_key(name)
                {
                    let clean = super::strip_raw_ident(name);
                    if !clean.is_empty() && !is_builtin_type(clean) {
                        return self
                            .scoped_type_ref_from_core_node(
                                expr,
                                clean.to_owned(),
                                None,
                                Vec::new(),
                                false,
                            )
                            .map(super::MethodReceiverFact::ValuePath);
                    }
                }
                None
            }
            "scoped_identifier" => self
                .scoped_type_ref_from_node(expr, None)
                .map(super::MethodReceiverFact::ValuePath),
            "self" => self
                .local_var_refs
                .get("self")
                .cloned()
                .map(super::MethodReceiverFact::Direct),
            "field_expression" => {
                let field_n = child_of_kind(expr, "field_identifier")?;
                let field = super::strip_raw_ident(self.text(field_n)).to_owned();
                let base_node = expr.child(0)?;
                let base = self.infer_expr_receiver_fact(base_node, depth + 1)?;
                Some(super::MethodReceiverFact::Field {
                    base: Box::new(base),
                    field,
                })
            }
            "struct_expression" => expr
                .child(0)
                .and_then(|ty| self.scoped_type_ref_from_node(ty, None))
                .map(super::MethodReceiverFact::Direct),
            "call_expression" => self.infer_call_expr_receiver_fact(expr, depth),
            _ => None,
        }
    }

    #[allow(clippy::too_many_lines)]
    fn infer_call_expr_receiver_fact(
        &self,
        expr: Node<'_>,
        depth: usize,
    ) -> Option<super::MethodReceiverFact> {
        let func = expr.child(0)?;
        let callable = if func.kind() == "generic_function" {
            func.child_by_field_name("function")
                .or_else(|| child_of_kind(func, "identifier"))
                .or_else(|| child_of_kind(func, "scoped_identifier"))
                .or_else(|| child_of_kind(func, "field_expression"))
                .unwrap_or(func)
        } else {
            func
        };
        if callable.kind() == "field_expression" {
            let field_n = child_of_kind(callable, "field_identifier")?;
            let method = super::strip_raw_ident(self.text(field_n)).to_owned();
            let recv = callable.child(0)?;
            if method == "unwrap_err" {
                let base = self.infer_expr_receiver_fact(recv, depth + 1)?;
                return Some(super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op: super::UnwrapOp::ResultErr,
                    method_name: Some(method),
                });
            }
            if method == "await" {
                let base = self.infer_expr_receiver_fact(recv, depth + 1)?;
                return Some(super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op: super::UnwrapOp::Await,
                    method_name: Some(method),
                });
            }
            let unwrap_op = match method.as_str() {
                "unwrap" | "expect" | "unwrap_or" | "unwrap_or_else" | "unwrap_or_default" => {
                    Some(super::UnwrapOp::OptionOrResult)
                }
                "ok" => Some(super::UnwrapOp::OkToOption),
                "lock" => Some(super::UnwrapOp::Lock),
                "read" => Some(super::UnwrapOp::ReadLock),
                "write" => Some(super::UnwrapOp::WriteLock),
                "borrow" => Some(super::UnwrapOp::Borrow),
                "borrow_mut" => Some(super::UnwrapOp::BorrowMut),
                "as_ref" => Some(super::UnwrapOp::AsRef),
                "as_mut" => Some(super::UnwrapOp::AsMut),
                "as_deref" => Some(super::UnwrapOp::OptionAsDeref),
                "as_deref_mut" => Some(super::UnwrapOp::OptionAsDerefMut),
                "take" => Some(super::UnwrapOp::OptionTake),
                "get_or_insert" | "get_or_insert_with" | "insert" => {
                    Some(super::UnwrapOp::OptionGetOrInsert)
                }
                "get_mut" => Some(super::UnwrapOp::PinGetMut),
                "into_inner" => Some(super::UnwrapOp::PinIntoInner),
                _ => None,
            };
            if let Some(op) = unwrap_op {
                let base = self.infer_expr_receiver_fact(recv, depth + 1)?;
                return Some(super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op,
                    method_name: Some(method),
                });
            }
            if matches!(method.as_str(), "cloned" | "copied") {
                return self.infer_expr_receiver_fact(recv, depth + 1);
            }
            let base = self.infer_expr_receiver_fact(recv, depth + 1)?;
            return Some(super::MethodReceiverFact::MethodCallReturn {
                base: Box::new(base),
                method,
                is_iter: false,
            });
        }
        let mut callee_segs = Vec::new();
        let mut dummy = false;
        self.collect_ast_path_segs(callable, &mut callee_segs, &mut dummy);
        let _ = self.expand_leading_self(&mut callee_segs);
        let mut first_arg = None;
        if let Some(args) = expr.child_by_field_name("arguments") {
            for c in children(args) {
                if c.is_named() {
                    first_arg = Some(c);
                    break;
                }
            }
        }
        let path_joined = super::segs_join_colon(&callee_segs);
        if !matches!(
            callee_segs.first(),
            Some(super::AstPathSeg::Ident { name, .. })
                if self.local_bindings.iter().any(|b| b == name.as_str())
        ) {
            let wrap_layer = match path_joined.as_str() {
                "Box::new"
                | "std::boxed::Box::new"
                | "ManuallyDrop::new"
                | "std::mem::ManuallyDrop::new"
                | "core::mem::ManuallyDrop::new" => Some(super::SurfaceLayer::Box),
                "Rc::new" | "std::rc::Rc::new" => Some(super::SurfaceLayer::Rc),
                "Arc::new" | "std::sync::Arc::new" => Some(super::SurfaceLayer::Arc),
                "Pin::new" | "std::pin::Pin::new" | "core::pin::Pin::new" => {
                    Some(super::SurfaceLayer::Pin)
                }
                "Mutex::new"
                | "std::sync::Mutex::new"
                | "RwLock::new"
                | "std::sync::RwLock::new" => Some(super::SurfaceLayer::Lock),
                "RefCell::new"
                | "std::cell::RefCell::new"
                | "Cell::new"
                | "std::cell::Cell::new" => Some(super::SurfaceLayer::Cell),
                "Some" | "Option::Some" | "std::option::Option::Some" => {
                    Some(super::SurfaceLayer::Option)
                }
                "Ok" | "Result::Ok" | "std::result::Result::Ok" => {
                    Some(super::SurfaceLayer::Result)
                }
                _ => None,
            };
            if let Some(layer) = wrap_layer
                && let Some(arg) = first_arg
                && let Some(base) = self.infer_expr_receiver_fact(arg, depth + 1)
            {
                return Some(super::MethodReceiverFact::Wrap {
                    base: Box::new(base),
                    layer,
                });
            }
            if matches!(
                path_joined.as_str(),
                "Rc::get_mut" | "std::rc::Rc::get_mut" | "Arc::get_mut" | "std::sync::Arc::get_mut"
            ) && let Some(arg) = first_arg
                && let Some(base) = self.infer_expr_receiver_fact(arg, depth + 1)
            {
                return Some(super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op: super::UnwrapOp::RcGetMut,
                    method_name: None,
                });
            }
            if matches!(
                path_joined.as_str(),
                "Rc::make_mut"
                    | "std::rc::Rc::make_mut"
                    | "Arc::make_mut"
                    | "std::sync::Arc::make_mut"
            ) && let Some(arg) = first_arg
                && let Some(base) = self.infer_expr_receiver_fact(arg, depth + 1)
            {
                return Some(super::MethodReceiverFact::Unwrap {
                    base: Box::new(base),
                    op: super::UnwrapOp::RcMakeMut,
                    method_name: None,
                });
            }
        }
        (!callee_segs.is_empty()).then(|| super::MethodReceiverFact::FnCallReturn {
            callee_segs,
            call_scope: self.current_lexical_scope(),
            is_iter: false,
        })
    }

    fn bind_simple_pattern(
        &mut self,
        pat: Node<'_>,
        ty: Option<String>,
        init: Option<String>,
        ty_ref: Option<super::ScopedTypeRef>,
        init_fact: Option<super::MethodReceiverFact>,
    ) {
        self.clear_pattern_bindings(pat);
        let ref_mut_spec = (pat.kind() == "ref_pattern")
            .then(|| child_of_kind(pat, "mutable_specifier").is_some());
        let pat_is_mut = pat.kind() == "mut_pattern";
        let ident = match pat.kind() {
            "identifier" => Some(self.norm_ident(self.text(pat)).to_owned()),
            "mut_pattern" | "ref_pattern" => {
                child_of_kind(pat, "identifier").map(|i| self.norm_ident(self.text(i)).to_owned())
            }
            _ => None,
        };
        if let Some(name) = ident.filter(|n| !n.is_empty()) {
            let bind_sf = match ref_mut_spec {
                Some(true) => super::SurfaceRefForm::MutRef,
                Some(false) => super::SurfaceRefForm::SharedRef,
                None => super::SurfaceRefForm::Unknown {
                    pat_is_mut: Some(pat_is_mut),
                },
            };
            self.local_surface_forms.insert(name.clone(), bind_sf);
            if let Some(t) = ty {
                self.local_vars.insert(name.clone(), t);
            }
            if let Some(i) = init {
                self.local_inits.insert(name.clone(), i);
            }
            if let Some(mut tr) = ty_ref {
                if let Some(is_mut) = ref_mut_spec {
                    tr.layers.insert(
                        0,
                        if is_mut {
                            super::SurfaceLayer::MutRef
                        } else {
                            super::SurfaceLayer::SharedRef
                        },
                    );
                }
                self.local_var_refs.insert(name, tr);
            } else if let Some(rf) = init_fact {
                let rf = if let Some(is_mut) = ref_mut_spec {
                    super::MethodReceiverFact::Ref {
                        base: Box::new(rf),
                        is_mut,
                    }
                } else {
                    rf
                };
                match rf {
                    super::MethodReceiverFact::Direct(mut tr) => {
                        tr.surface_form = bind_sf;
                        self.local_var_refs.insert(name, tr);
                    }
                    other => {
                        self.local_init_facts.insert(name, other);
                    }
                }
            }
        }
    }

    fn bind_wrapper_pattern(
        &mut self,
        pat: Node<'_>,
        ok_ty: Option<String>,
        err_ty: Option<String>,
        init: Option<String>,
        init_fact: Option<super::MethodReceiverFact>,
    ) {
        self.clear_pattern_bindings(pat);
        if pat.kind() == "tuple_struct_pattern" {
            let head_node = pat.child_by_field_name("type").or_else(|| pat.child(0));
            let head = head_node.map_or("", |n| self.text(n));
            let short = head.rsplit_once("::").map_or(head, |(_, r)| r);
            let inner_pat = children(pat).into_iter().find(|c| {
                head_node.is_none_or(|h| c.id() != h.id())
                    && matches!(c.kind(), "identifier" | "mut_pattern" | "ref_pattern")
            });
            if let Some(inner) = inner_pat {
                if short == "Err" {
                    let unwrapped_err_fact =
                        init_fact.map(|rf| super::MethodReceiverFact::Unwrap {
                            base: Box::new(rf),
                            op: super::UnwrapOp::MatchResultErr,
                            method_name: None,
                        });
                    self.bind_simple_pattern(inner, err_ty, None, None, unwrapped_err_fact);
                } else if matches!(short, "Some" | "Ok") {
                    let unwrapped_fact = init_fact.map(|rf| super::MethodReceiverFact::Unwrap {
                        base: Box::new(rf),
                        op: super::UnwrapOp::MatchOptionOrResult,
                        method_name: None,
                    });
                    self.bind_simple_pattern(inner, ok_ty, init, None, unwrapped_fact);
                }
            }
        } else {
            self.bind_simple_pattern(pat, ok_ty, init, None, init_fact);
        }
    }

    fn resolve_let_surface_form(
        &self,
        explicit_ty_node: Option<Node<'_>>,
        has_concrete_explicit_ty: bool,
        val_node: Option<Node<'_>>,
        pat_is_mut: bool,
    ) -> super::SurfaceRefForm {
        if let Some(tn) = explicit_ty_node.filter(|_| has_concrete_explicit_ty) {
            return match self.classify_type_node_surface_form(tn, pat_is_mut) {
                super::SurfaceRefForm::Unknown { .. } => super::SurfaceRefForm::Unknown {
                    pat_is_mut: Some(pat_is_mut),
                },
                other => other,
            };
        }
        if let Some(v) = val_node {
            return match self.infer_expr_surface_form(v) {
                super::SurfaceRefForm::Value { .. } => super::SurfaceRefForm::Value {
                    can_mut_borrow: pat_is_mut,
                },
                super::SurfaceRefForm::Unknown { .. } => super::SurfaceRefForm::Unknown {
                    pat_is_mut: Some(pat_is_mut),
                },
                other => other,
            };
        }
        super::SurfaceRefForm::Unknown {
            pat_is_mut: Some(pat_is_mut),
        }
    }

    #[allow(clippy::too_many_lines)]
    fn walk_let_declaration(&mut self, node: Node<'_>, source: &str) {
        let pattern = node.child_by_field_name("pattern").or_else(|| {
            child_of_kind(node, "identifier").or_else(|| child_of_kind(node, "mut_pattern"))
        });
        let val_node = node.child_by_field_name("value");
        if let Some(v) = val_node {
            self.walk_body(v, source);
        }
        if let Some(alt) = node.child_by_field_name("alternative") {
            let saved = self.save_local_env();
            self.walk_body(alt, source);
            self.restore_local_env(saved);
        }
        let explicit_ty_node = node.child_by_field_name("type").or_else(|| {
            children(node)
                .into_iter()
                .find(|c| PARAMETER_TYPE_KINDS.contains(&c.kind()))
        });
        let has_concrete_explicit_ty =
            explicit_ty_node.is_some_and(|t| t.kind() != "inferred_type" && self.text(t) != "_");
        let explicit_ty_ref =
            explicit_ty_node.and_then(|t| self.scoped_type_ref_from_node(t, None));
        let explicit_ty = explicit_ty_ref
            .as_ref()
            .map(|tref| tref.display_name.clone())
            .filter(|t| !t.is_empty() && !is_builtin_type(t));
        let inferred_ty = if has_concrete_explicit_ty {
            explicit_ty
        } else {
            val_node.and_then(|v| self.infer_expr_type(v))
        };
        let inferred_init = if has_concrete_explicit_ty || inferred_ty.is_some() {
            None
        } else {
            val_node.and_then(|v| self.infer_expr_init(v))
        };
        let inferred_rfact = if has_concrete_explicit_ty {
            None
        } else {
            val_node.and_then(|v| self.infer_expr_receiver_fact(v, 0))
        };
        let err_ty = if has_concrete_explicit_ty {
            explicit_ty_node
                .and_then(|t| self.extract_result_err_type_node(t, self.impl_target.as_deref()))
        } else {
            val_node.and_then(|v| self.infer_expr_err_type(v))
        };
        let pat_is_mut = (pattern.is_some_and(|p| p.kind() == "identifier")
            && child_of_kind(node, "mutable_specifier").is_some())
            || pattern.is_some_and(|p| {
                p.kind() == "mut_pattern" && child_of_kind(p, "identifier").is_some()
            });
        let inferred_surface_form = self.resolve_let_surface_form(
            explicit_ty_node,
            has_concrete_explicit_ty,
            val_node,
            pat_is_mut,
        );
        if let Some(p) = pattern {
            self.clear_pattern_bindings(p);
            if p.kind() == "tuple_struct_pattern"
                && node.child_by_field_name("alternative").is_some()
            {
                self.bind_wrapper_pattern(p, inferred_ty, err_ty, inferred_init, inferred_rfact);
                return;
            }
        }
        let ref_mut_spec = pattern
            .filter(|p| p.kind() == "ref_pattern")
            .map(|p| child_of_kind(p, "mutable_specifier").is_some());
        let Some(var_name) = pattern
            .and_then(|p| match p.kind() {
                "identifier" => Some(self.norm_ident(self.text(p)).to_owned()),
                "mut_pattern" | "ref_pattern" => {
                    child_of_kind(p, "identifier").map(|i| self.norm_ident(self.text(i)).to_owned())
                }
                _ => None,
            })
            .filter(|n| !n.is_empty())
        else {
            return;
        };
        if has_concrete_explicit_ty
            && let Some(tn) = explicit_ty_node
            && let Some(raw) = self.extract_raw_type_arg_node(tn)
        {
            self.local_var_raw_types
                .insert(var_name.clone(), (self.current_lexical_scope(), raw));
        }
        if let Some(ty) = inferred_ty {
            self.local_vars.insert(var_name.clone(), ty);
        } else if let Some(init) = inferred_init {
            self.local_inits.insert(var_name.clone(), init);
        }
        let eff_let_sf = match ref_mut_spec {
            Some(true) => super::SurfaceRefForm::MutRef,
            Some(false) => super::SurfaceRefForm::SharedRef,
            None => inferred_surface_form,
        };
        if let Some(mut tref) = explicit_ty_ref {
            tref.surface_form = eff_let_sf;
            if let Some(is_mut) = ref_mut_spec {
                tref.layers.insert(
                    0,
                    if is_mut {
                        super::SurfaceLayer::MutRef
                    } else {
                        super::SurfaceLayer::SharedRef
                    },
                );
            }
            self.local_var_refs.insert(var_name.clone(), tref);
            self.local_surface_forms.insert(var_name, eff_let_sf);
        } else if let Some(rfact) = inferred_rfact {
            let rfact = if let Some(is_mut) = ref_mut_spec {
                super::MethodReceiverFact::Ref {
                    base: Box::new(rfact),
                    is_mut,
                }
            } else {
                rfact
            };
            self.local_surface_forms
                .insert(var_name.clone(), eff_let_sf);
            match rfact {
                super::MethodReceiverFact::Direct(mut tref) => {
                    tref.surface_form = eff_let_sf;
                    self.local_var_refs.insert(var_name, tref);
                }
                other => {
                    self.local_init_facts.insert(var_name, other);
                }
            }
        }
    }

    fn walk_nested_fn_item(&mut self, node: Node<'_>, source: &str) {
        let saved_env = self.save_local_env();
        let saved_tps = self.push_type_param_scope(node);
        self.local_vars.clear();
        self.local_inits.clear();
        self.local_var_refs.clear();
        self.local_var_raw_types.clear();
        self.local_surface_forms.clear();
        self.local_init_facts.clear();
        self.local_bindings.clear();
        self.local_var_unqual_macros.clear();
        self.block_unqual_macros.clear();
        self.seed_param_types(node);
        if let Some(block) = child_of_kind(node, "block") {
            self.walk_body(block, source);
        }
        self.type_param_names = saved_tps;
        self.restore_local_env(saved_env);
    }

    fn walk_block_node(&mut self, node: Node<'_>, source: &str) {
        let has_local_scope_items = matches!(
            node.kind(),
            "block" | "unsafe_block" | "async_block" | "try_block" | "const_block" | "gen_block"
        ) && (children(node).iter().any(|c| {
            matches!(
                c.kind(),
                "use_declaration"
                    | "mod_item"
                    | "struct_item"
                    | "enum_item"
                    | "trait_item"
                    | "type_item"
                    | "union_item"
                    | "function_item"
                    | "const_item"
                    | "static_item"
                    | "macro_definition"
            )
        }) || self
            .block_has_non_exempt_item_macro_in_order(node));
        if !has_local_scope_items {
            let needs_save = block_can_mutate_current_locals(node);
            let saved = needs_save.then(|| self.save_local_env());
            for child in children(node) {
                if crate::limits::is_exceeded() {
                    break;
                }
                self.walk_body(child, source);
            }
            if let Some(saved) = saved {
                self.restore_local_env(saved);
            }
            return;
        }
        self.walk_scoped_block(node, source);
    }

    /// `_walk_body`.
    pub(super) fn walk_body(&mut self, node: Node<'_>, source: &str) {
        if crate::limits::is_exceeded() {
            return;
        }
        match node.kind() {
            "let_declaration" if self.enhanced_graph => {
                self.walk_let_declaration(node, source);
                return;
            }
            "if_expression" | "while_expression" if self.enhanced_graph => {
                self.walk_cond_expr(node, source);
                return;
            }
            "match_expression" if self.enhanced_graph => {
                self.walk_match_expr(node, source);
                return;
            }
            "for_expression" if self.enhanced_graph => {
                self.walk_for_expr(node, source);
                return;
            }
            "call_expression" => {
                if self.enhanced_graph && self.try_walk_combinator_call(node, source) {
                    return;
                }
                self.call_expression(node, source);
            }
            "struct_expression" => self.struct_expression(node, source),
            "macro_invocation" => self.macro_invocation(node, source),
            "macro_definition" if self.enhanced_graph => {
                if let Some(name_n) = child_of_kind(node, "identifier") {
                    let mname = super::strip_raw_ident(self.text(name_n));
                    if !mname.is_empty() {
                        let item_free = macro_def_is_provably_item_free(node, self.source_text());
                        self.local_macro_defs.insert(mname.to_owned(), item_free);
                    }
                }
                return;
            }
            "type_cast_expression" => self.type_cast(node, source),
            "block" | "unsafe_block" | "async_block" | "try_block" | "const_block"
            | "gen_block"
                if self.enhanced_graph =>
            {
                self.walk_block_node(node, source);
                return;
            }
            "function_item" if self.enhanced_graph => {
                self.walk_nested_fn_item(node, source);
                return;
            }
            "loop_expression" if self.enhanced_graph => {
                let saved = self.save_local_env();
                for child in children(node) {
                    if crate::limits::is_exceeded() {
                        break;
                    }
                    self.walk_body(child, source);
                }
                self.restore_local_env(saved);
                return;
            }
            "closure_expression" => {
                if self.enhanced_graph {
                    let saved = self.save_local_env();
                    if let Some(cparams) = child_of_kind(node, "closure_parameters") {
                        self.clear_pattern_bindings(cparams);
                    }
                    if let Some(block) = child_of_kind(node, "block") {
                        self.walk_body(block, source);
                    } else {
                        for child in children(node) {
                            if crate::limits::is_exceeded() {
                                break;
                            }
                            if child.kind() != "closure_parameters" {
                                self.walk_body(child, source);
                            }
                        }
                    }
                    self.restore_local_env(saved);
                    return;
                }
                // A block body is walked alone; an expression closure walks
                // every child (its parameters too).
                if let Some(block) = child_of_kind(node, "block") {
                    self.walk_body(block, source);
                    return;
                }
            }
            _ => {}
        }
        for child in children(node) {
            if crate::limits::is_exceeded() {
                return;
            }
            self.walk_body(child, source);
        }
    }

    fn build_block_alias_frame(&mut self, node: Node<'_>) -> super::visitor::BlockTypeAliasFrame {
        let mut alias_frame = super::visitor::BlockTypeAliasFrame::default();
        let mut raw_block_aliases: Vec<TypeItemAliasEntry> = Vec::new();
        for child in children(node) {
            match child.kind() {
                "use_declaration" => {
                    if use_decl_has_wildcard(child) {
                        alias_frame.opaque = true;
                    }
                    let mut names = Vec::new();
                    collect_use_bound_names_ast(child, self.source_text(), &mut names);
                    for nm in names {
                        alias_frame.use_names.insert(nm, true);
                    }
                }
                "type_item" => {
                    if let Some(entry) = self.extract_type_item_alias(child) {
                        raw_block_aliases.push(entry);
                    }
                }
                _ => {}
            }
        }
        if self.block_has_non_exempt_item_macro_in_order(node) {
            alias_frame.opaque = true;
        }
        let mut block_counts: HashMap<String, usize> = HashMap::new();
        for (alias, _, _) in &raw_block_aliases {
            *block_counts.entry(alias.clone()).or_insert(0) += 1;
        }
        let mut block_chains: HashMap<String, String> = HashMap::new();
        for (alias, err_opt, chain_head) in raw_block_aliases {
            if block_counts.get(&alias).copied().unwrap_or(0) > 1 {
                alias_frame.type_alias_errs.insert(alias, None);
                continue;
            }
            if let Some(pair) = err_opt {
                alias_frame.type_alias_errs.insert(alias, Some(pair));
            } else {
                alias_frame.type_alias_errs.insert(alias.clone(), None);
                if let Some(head) = chain_head {
                    block_chains.insert(alias, head);
                }
            }
        }
        for _ in 0..MAX_ALIAS_HOPS {
            let mut updates: Vec<(String, (super::ScopedTypeRef, String))> = Vec::new();
            for (alias, next_head) in &block_chains {
                if alias_frame
                    .type_alias_errs
                    .get(alias)
                    .is_some_and(Option::is_some)
                    || alias_frame.use_names.contains_key(next_head)
                {
                    continue;
                }
                if let Some(entry) = alias_frame.type_alias_errs.get(next_head) {
                    if let Some(pair) = entry {
                        updates.push((alias.clone(), pair.clone()));
                    }
                } else if !alias_frame.opaque
                    && let Some(pair) = self.lookup_alias_err_by_head(next_head)
                {
                    updates.push((alias.clone(), pair.clone()));
                }
            }
            if updates.is_empty() {
                break;
            }
            for (k, v) in updates {
                alias_frame.type_alias_errs.insert(k, Some(v));
            }
        }
        alias_frame
    }

    fn walk_scoped_block(&mut self, node: Node<'_>, source: &str) {
        self.next_block_scope_id = self.next_block_scope_id.saturating_add(1);
        let id = self.next_block_scope_id;
        self.block_scope_stack.push(id);
        let saved = self.save_local_env();
        if self.block_has_non_exempt_item_macro_in_order(node) {
            self.opaque_scopes
                .insert(self.current_lexical_scope(), true);
        }
        let alias_frame = self.build_block_alias_frame(node);
        self.block_alias_stack.push(alias_frame);

        for child in children(node) {
            match child.kind() {
                "use_declaration" => {
                    let mut bound_names = Vec::new();
                    collect_use_bound_names_ast(child, self.source_text(), &mut bound_names);
                    for bn in bound_names {
                        self.local_macro_defs.remove(&bn);
                    }
                    for uc in children(child) {
                        if uc.is_named()
                            && !matches!(uc.kind(), "attribute_item" | "visibility_modifier")
                        {
                            self.collect_use_tree_ast(uc, &[], false);
                        }
                    }
                }
                "mod_item" | "const_item" | "static_item" => {
                    if let Some(inode) = child_of_kind(child, "identifier") {
                        let iname = super::strip_raw_ident(
                            crate::visit_support::ident(self.source_text(), inode)
                                .unwrap_or_else(|| self.text(inode)),
                        );
                        if !iname.is_empty() {
                            self.push_use_fact(
                                Vec::new(),
                                Some(iname.to_owned()),
                                false,
                                false,
                                true,
                            );
                        }
                    }
                }
                "function_item" => {
                    self.precollect_fn_signature(child, None, None, false);
                    if let Some(inode) = child_of_kind(child, "identifier") {
                        let iname = super::strip_raw_ident(
                            crate::visit_support::ident(self.source_text(), inode)
                                .unwrap_or_else(|| self.text(inode)),
                        );
                        if !iname.is_empty() {
                            self.push_use_fact(
                                Vec::new(),
                                Some(iname.to_owned()),
                                false,
                                false,
                                true,
                            );
                        }
                    }
                }
                "struct_item" | "enum_item" | "trait_item" | "type_item" | "union_item" => {
                    if let Some(tnode) = child_of_kind(child, "type_identifier") {
                        let tname = super::strip_raw_ident(
                            crate::visit_support::ident(self.source_text(), tnode)
                                .unwrap_or_else(|| self.text(tnode)),
                        );
                        if !tname.is_empty() {
                            self.push_use_fact(
                                Vec::new(),
                                Some(tname.to_owned()),
                                false,
                                false,
                                true,
                            );
                        }
                    }
                }
                _ => {}
            }
        }

        for child in children(node) {
            if child.kind() != "use_declaration" {
                self.walk_body(child, source);
            }
        }

        self.restore_local_env(saved);
        self.block_alias_stack.pop();
        self.block_scope_stack.pop();
    }

    fn walk_cond_node_with_let_bindings(&mut self, cond_node: Node<'_>, source: &str) {
        if cond_node.kind() == "let_condition" {
            if let Some(val) = cond_node.child_by_field_name("value") {
                self.walk_body(val, source);
                let ok_ty = self.infer_expr_type(val);
                let err_ty = self.infer_expr_err_type(val);
                let init = self.infer_expr_init(val);
                let init_fact = self.infer_expr_receiver_fact(val, 0);
                if let Some(pat) = cond_node.child_by_field_name("pattern") {
                    self.bind_wrapper_pattern(pat, ok_ty, err_ty, init, init_fact);
                }
            } else if let Some(pat) = cond_node.child_by_field_name("pattern") {
                self.clear_pattern_bindings(pat);
            }
            return;
        }
        if cond_node.kind() == "let_chain" {
            for child in children(cond_node) {
                self.walk_cond_node_with_let_bindings(child, source);
            }
            return;
        }
        self.walk_body(cond_node, source);
    }

    fn walk_cond_expr(&mut self, node: Node<'_>, source: &str) {
        let cond = node
            .child_by_field_name("condition")
            .or_else(|| child_of_kind(node, "let_condition"))
            .or_else(|| child_of_kind(node, "let_chain"));
        let saved = self.save_local_env();
        if let Some(cond_node) = cond {
            self.walk_cond_node_with_let_bindings(cond_node, source);
        }
        if let Some(conseq) = node
            .child_by_field_name("consequence")
            .or_else(|| node.child_by_field_name("body"))
        {
            self.walk_body(conseq, source);
        }
        self.restore_local_env(saved);
        if let Some(alt) = node.child_by_field_name("alternative") {
            let saved_alt = self.save_local_env();
            self.walk_body(alt, source);
            self.restore_local_env(saved_alt);
        }
    }

    fn walk_match_expr(&mut self, node: Node<'_>, source: &str) {
        let value = node.child_by_field_name("value");
        let (ok_ty, err_ty, init, init_fact) = if let Some(val) = value {
            self.walk_body(val, source);
            (
                self.infer_expr_type(val),
                self.infer_expr_err_type(val),
                self.infer_expr_init(val),
                self.infer_expr_receiver_fact(val, 0),
            )
        } else {
            (None, None, None, None)
        };
        if let Some(body) = child_of_kind(node, "match_block") {
            for arm in children_of_kind(body, "match_arm") {
                let saved = self.save_local_env();
                if let Some(pat_node) = child_of_kind(arm, "match_pattern") {
                    self.clear_pattern_bindings(pat_node);
                    let guard_node = pat_node.child_by_field_name("condition");
                    for sub_pat in children(pat_node) {
                        if guard_node.is_some_and(|g| g.id() == sub_pat.id()) || !sub_pat.is_named()
                        {
                            continue;
                        }
                        self.bind_wrapper_pattern(
                            sub_pat,
                            ok_ty.clone(),
                            err_ty.clone(),
                            init.clone(),
                            init_fact.clone(),
                        );
                    }
                    if let Some(guard) = guard_node {
                        self.walk_body(guard, source);
                    }
                }
                for child in children(arm) {
                    if child.kind() != "match_pattern" {
                        self.walk_body(child, source);
                    }
                }
                self.restore_local_env(saved);
            }
        }
    }

    fn walk_for_expr(&mut self, node: Node<'_>, source: &str) {
        let pat = node.child_by_field_name("pattern");
        let val = node.child_by_field_name("value");
        if let Some(v) = val {
            self.walk_body(v, source);
        }
        let saved = self.save_local_env();
        if let (Some(p), Some(v)) = (pat, val) {
            let elem_ty = self.infer_iter_elem_type(v);
            let elem_init = self.infer_expr_init(v).map(|raw| format!("iter:{raw}"));
            let elem_fact = self.infer_iter_elem_receiver_fact(v, 0);
            self.bind_simple_pattern(p, elem_ty, elem_init, None, elem_fact);
        } else if let Some(p) = pat {
            self.clear_pattern_bindings(p);
        }
        if let Some(body) = node.child_by_field_name("body") {
            self.walk_body(body, source);
        }
        self.restore_local_env(saved);
    }

    fn bind_combinator_closure_param(
        &mut self,
        recv_node: Option<Node<'_>>,
        cparams: Node<'_>,
        is_err_comb: bool,
        bound_ty: Option<&str>,
    ) {
        self.clear_pattern_bindings(cparams);
        let Some(first_p) = children(cparams)
            .into_iter()
            .find(|c| matches!(c.kind(), "identifier" | "mut_pattern" | "parameter"))
        else {
            return;
        };
        let pname = match first_p.kind() {
            "identifier" => Some(self.text(first_p).to_owned()),
            "mut_pattern" | "parameter" => {
                child_of_kind(first_p, "identifier").map(|n| self.text(n).to_owned())
            }
            _ => None,
        };
        let Some(pn) = pname.filter(|n| !n.is_empty()) else {
            return;
        };
        if let Some(ty) = bound_ty {
            self.local_vars.insert(pn.clone(), ty.to_owned());
        }
        if let Some(rfact) = recv_node.and_then(|r| {
            self.infer_expr_receiver_fact(r, 0)
                .map(|rf| super::MethodReceiverFact::Unwrap {
                    base: Box::new(rf),
                    op: if is_err_comb {
                        super::UnwrapOp::ResultErr
                    } else {
                        super::UnwrapOp::OptionOrResult
                    },
                    method_name: None,
                })
        }) {
            match rfact {
                super::MethodReceiverFact::Direct(tref) => {
                    self.local_var_refs.insert(pn, tref);
                }
                other => {
                    self.local_init_facts.insert(pn, other);
                }
            }
        }
    }

    fn try_walk_combinator_call(&mut self, node: Node<'_>, source: &str) -> bool {
        let Some(func) = node.child(0) else {
            return false;
        };
        if func.kind() != "field_expression" {
            return false;
        }
        let Some(field) = child_of_kind(func, "field_identifier") else {
            return false;
        };
        let method = self.text(field);
        let is_err_comb = matches!(method, "map_err" | "or_else" | "is_err_and" | "inspect_err");
        let is_ok_comb = matches!(
            method,
            "map"
                | "and_then"
                | "is_some_and"
                | "is_ok_and"
                | "filter"
                | "inspect"
                | "map_or"
                | "map_or_else"
                | "unwrap_or_else"
                | "for_each"
                | "any"
                | "all"
                | "find"
        );
        if !is_err_comb && !is_ok_comb {
            return false;
        }
        let Some(args) = child_of_kind(node, "arguments") else {
            return false;
        };
        if children_of_kind(args, "closure_expression").is_empty() {
            return false;
        }
        self.call_expression(node, source);
        let recv_node = func.child(0);
        let bound_ty = recv_node.and_then(|r| {
            if is_err_comb {
                self.infer_expr_err_type(r)
            } else {
                self.infer_expr_type(r)
            }
        });
        if let Some(r) = recv_node {
            self.walk_body(r, source);
        }
        for arg in children(args) {
            if arg.kind() == "closure_expression"
                && let Some(cparams) = child_of_kind(arg, "closure_parameters")
            {
                let saved = self.save_local_env();
                self.bind_combinator_closure_param(
                    recv_node,
                    cparams,
                    is_err_comb,
                    bound_ty.as_deref(),
                );
                if let Some(block) = child_of_kind(arg, "block") {
                    self.walk_body(block, source);
                } else {
                    for cchild in children(arg) {
                        if cchild.kind() != "closure_parameters" {
                            self.walk_body(cchild, source);
                        }
                    }
                }
                self.restore_local_env(saved);
            } else {
                self.walk_body(arg, source);
            }
        }
        true
    }

    /// `_handle_call_expression`.
    fn call_expression(&mut self, node: Node<'_>, source: &str) {
        let Some(function) = node.child(0) else {
            return;
        };
        if self.enhanced_graph {
            self.call_expression_enhanced(node, function, source);
            return;
        }
        let mut annotations = Map::new();
        let mut target: Option<String> = None;
        match function.kind() {
            "identifier" => {
                target = Some(self.text(function).to_owned());
            }
            "field_expression" => {
                target = self.field_call_target(function, &mut annotations);
            }
            "scoped_identifier" => {
                let text = self.text(function);
                if let Some((head, _)) = text.split_once("::")
                    && let Some(resolved) = self.extern_crate_aliases.get(head)
                {
                    annotations
                        .insert("resolved_crate".to_owned(), Value::String(resolved.clone()));
                }
                target = Some(text.to_owned());
            }
            "generic_function" => {
                let inner = child_of_kind(function, "identifier")
                    .or_else(|| child_of_kind(function, "scoped_identifier"))
                    .or_else(|| child_of_kind(function, "field_expression"));
                if let Some(inner) = inner {
                    target = Some(self.text(inner).to_owned());
                    annotations.insert("is_turbofish".to_owned(), Value::Bool(true));
                }
            }
            _ => {}
        }
        let Some(mut target) = target.filter(|t| !t.is_empty()) else {
            return;
        };
        if let Some(rest) = target.strip_prefix("Self::")
            && let Some(impl_target) = self.impl_target.as_deref()
        {
            target = format!("{impl_target}::{rest}");
            annotations.insert("via_self".to_owned(), Value::Bool(true));
        }
        // Python quirk (operator precedence): with a `.` in the last `::`
        // segment the call is kept iff anything follows the first dot;
        // otherwise iff the segment is not a builtin type.
        let base = target.rsplit_once("::").map_or(target.as_str(), |(_, r)| r);
        let keep = match base.split_once('.') {
            Some((_, after)) => !after.is_empty(),
            None => !is_builtin_type(base),
        };
        if keep {
            self.relate(source, &target, RelationshipType::Calls, node, annotations);
        }
    }

    fn call_expression_enhanced(&mut self, node: Node<'_>, function: Node<'_>, source: &str) {
        let mut annotations = Map::new();
        let (callable, outer_turbofish) = if function.kind() == "generic_function" {
            annotations.insert("is_turbofish".to_owned(), Value::Bool(true));
            (
                function
                    .child_by_field_name("function")
                    .or_else(|| child_of_kind(function, "identifier"))
                    .or_else(|| child_of_kind(function, "scoped_identifier"))
                    .or_else(|| child_of_kind(function, "field_expression"))
                    .unwrap_or(function),
                true,
            )
        } else {
            (function, false)
        };
        match callable.kind() {
            "identifier" => {
                let ident = super::strip_raw_ident(
                    crate::visit_support::ident(self.source_text(), callable)
                        .unwrap_or_else(|| self.text(callable)),
                );
                if ident.is_empty() || self.local_bindings.contains(ident) || is_builtin_type(ident)
                {
                    return;
                }
                let head_is_tp = self.type_param_names.contains_key(ident);
                let call_args = self.extract_call_arg_facts(node);
                let fact = super::AstRelFact::ScopedPath {
                    segs: vec![super::AstPathSeg::Ident {
                        name: ident.to_owned(),
                        has_generics: outer_turbofish,
                        type_args: None,
                    }],
                    scope: self.current_lexical_scope(),
                    via_self: false,
                    head_is_type_param: head_is_tp,
                    guard_macros: self.block_unqual_macros.clone(),
                    call_args,
                    enclosing_impl_trait: None,
                };
                self.relate_with_fact(
                    source,
                    ident,
                    RelationshipType::Calls,
                    node,
                    annotations,
                    Some(fact),
                );
            }
            "field_expression" => {
                let fact = self.method_call_fact(node, callable);
                if let Some(target) = self.field_call_target(callable, &mut annotations)
                    && !target.is_empty()
                {
                    self.relate_with_fact(
                        source,
                        &target,
                        RelationshipType::Calls,
                        node,
                        annotations,
                        fact,
                    );
                }
            }
            "scoped_identifier" => {
                self.scoped_call_enhanced(node, callable, outer_turbofish, annotations, source);
            }
            _ => {}
        }
    }

    fn trait_qualified_call_enhanced(
        &mut self,
        node: Node<'_>,
        callable: Node<'_>,
        qual_node: Node<'_>,
        outer_turbofish: bool,
        mut annotations: Map<String, Value>,
        source: &str,
    ) {
        let mut type_segs = Vec::new();
        let mut type_turbofish = false;
        if let Some(ty) = qual_node.child_by_field_name("type") {
            self.collect_ast_path_segs(ty, &mut type_segs, &mut type_turbofish);
        }
        let type_is_tp = type_segs.len() == 1
            && type_segs
                .first()
                .is_some_and(|s| self.type_param_names.contains_key(s.as_str()));
        let via_self = self.expand_leading_self(&mut type_segs);
        let mut trait_segs = Vec::new();
        let mut trait_turbofish = false;
        if let Some(tr) = qual_node.child_by_field_name("alias") {
            self.collect_ast_path_segs(tr, &mut trait_segs, &mut trait_turbofish);
        }
        let Some(member_node) = callable.child_by_field_name("name") else {
            return;
        };
        let member = super::strip_raw_ident(
            crate::visit_support::ident(self.source_text(), member_node)
                .unwrap_or_else(|| self.text(member_node)),
        );
        if member.is_empty() || is_builtin_type(member) {
            return;
        }
        if outer_turbofish || type_turbofish || trait_turbofish {
            annotations.insert("is_turbofish".to_owned(), Value::Bool(true));
        }
        if via_self {
            annotations.insert("via_self".to_owned(), Value::Bool(true));
        }
        let type_last = type_segs.last().map_or("", super::AstPathSeg::as_str);
        let trait_last = trait_segs.last().map_or("", super::AstPathSeg::as_str);
        let target = if !type_last.is_empty() && !is_builtin_type(type_last) {
            format!("{type_last}::{member}")
        } else if !trait_last.is_empty() {
            format!("{trait_last}::{member}")
        } else {
            member.to_owned()
        };
        let fact = super::AstRelFact::TraitQualified {
            type_segs,
            trait_segs,
            member: member.to_owned(),
            scope: self.current_lexical_scope(),
            via_self,
            type_is_type_param: type_is_tp,
        };
        self.relate_with_fact(
            source,
            &target,
            RelationshipType::Calls,
            node,
            annotations,
            Some(fact),
        );
    }

    fn scoped_call_enhanced(
        &mut self,
        node: Node<'_>,
        callable: Node<'_>,
        outer_turbofish: bool,
        mut annotations: Map<String, Value>,
        source: &str,
    ) {
        if let Some(path_node) = callable.child_by_field_name("path")
            && path_node.kind() == "bracketed_type"
            && let Some(qual_node) = children(path_node)
                .into_iter()
                .find(|c| c.is_named() && c.kind() == "qualified_type")
        {
            self.trait_qualified_call_enhanced(
                node,
                callable,
                qual_node,
                outer_turbofish,
                annotations,
                source,
            );
            return;
        }

        let mut segs = Vec::new();
        let mut path_turbofish = false;
        self.collect_ast_path_segs(callable, &mut segs, &mut path_turbofish);
        let head_is_tp = matches!(
            segs.first(),
            Some(super::AstPathSeg::Ident { name: h, .. })
                if h != "Self" && self.type_param_names.contains_key(h.as_str())
        );
        let via_self = self.expand_leading_self(&mut segs);
        if outer_turbofish
            && let Some(super::AstPathSeg::Ident { has_generics, .. }) = segs.last_mut()
        {
            *has_generics = true;
        }
        if path_turbofish || outer_turbofish {
            annotations.insert("is_turbofish".to_owned(), Value::Bool(true));
        }
        if via_self {
            annotations.insert("via_self".to_owned(), Value::Bool(true));
        }
        if let Some(head_name) = segs
            .first()
            .and_then(super::AstPathSeg::is_ident_without_generics)
            && let Some(resolved) = self.extern_crate_aliases.get(head_name)
        {
            annotations.insert("resolved_crate".to_owned(), Value::String(resolved.clone()));
        }
        let last_seg = segs.last().map_or("", super::AstPathSeg::as_str);
        if !segs.is_empty() && !is_builtin_type(last_seg) {
            let target = super::segs_join_colon(&segs);
            let call_args = self.extract_call_arg_facts(node);
            let enclosing_impl_trait = if via_self {
                self.impl_trait_segs.clone()
            } else {
                None
            };
            let fact = super::AstRelFact::ScopedPath {
                segs,
                scope: self.current_lexical_scope(),
                via_self,
                head_is_type_param: head_is_tp,
                guard_macros: self.block_unqual_macros.clone(),
                call_args,
                enclosing_impl_trait,
            };
            self.relate_with_fact(
                source,
                &target,
                RelationshipType::Calls,
                node,
                annotations,
                Some(fact),
            );
        }
    }

    fn extract_single_call_arg_fact(&self, mut expr: Node<'_>) -> Option<super::CallArgTypeFact> {
        for _ in 0..4 {
            if expr.kind() == "parenthesized_expression"
                && let Some(inner) = expr
                    .child_by_field_name("value")
                    .or_else(|| expr.named_child(0))
            {
                expr = inner;
            } else {
                break;
            }
        }
        match expr.kind() {
            "string_literal" | "raw_string_literal" => {
                Some(super::CallArgTypeFact::Literal("&str"))
            }
            "boolean_literal" => Some(super::CallArgTypeFact::Literal("bool")),
            "char_literal" => Some(super::CallArgTypeFact::Literal("char")),
            "integer_literal" => {
                int_literal_type_suffix(self.text(expr)).map(super::CallArgTypeFact::Literal)
            }
            "float_literal" => {
                float_literal_type_suffix(self.text(expr)).map(super::CallArgTypeFact::Literal)
            }
            "unit_expression" => Some(super::CallArgTypeFact::Literal("()")),
            "type_cast_expression" => expr
                .child_by_field_name("type")
                .or_else(|| expr.named_child(1))
                .and_then(|ty| self.extract_raw_type_arg_node(ty))
                .map(|raw| super::CallArgTypeFact::Raw {
                    scope: self.current_lexical_scope(),
                    raw,
                }),
            "identifier" => {
                let name = self.norm_ident(self.text(expr));
                if let Some((scope, raw)) = self.local_var_raw_types.get(name) {
                    return Some(super::CallArgTypeFact::Raw {
                        scope: scope.clone(),
                        raw: raw.clone(),
                    });
                }
                self.infer_expr_receiver_fact(expr, 0)
                    .filter(|f| !matches!(f, super::MethodReceiverFact::Unresolved))
                    .map(super::CallArgTypeFact::Expr)
            }
            "reference_expression" => {
                let is_mut = child_of_kind(expr, "mutable_specifier").is_some();
                let mut inner = expr.child_by_field_name("value");
                if inner.is_none() {
                    for c in children(expr) {
                        if c.is_named() {
                            inner = Some(c);
                        }
                    }
                }
                if let Some(in_node) = inner
                    && in_node.kind() == "identifier"
                {
                    let name = self.norm_ident(self.text(in_node));
                    if let Some((scope, raw)) = self.local_var_raw_types.get(name) {
                        return Some(super::CallArgTypeFact::Raw {
                            scope: scope.clone(),
                            raw: super::RawTypeArg::Ref {
                                is_mut,
                                inner: Box::new(raw.clone()),
                            },
                        });
                    }
                }
                self.infer_expr_receiver_fact(expr, 0)
                    .filter(|f| !matches!(f, super::MethodReceiverFact::Unresolved))
                    .map(super::CallArgTypeFact::Expr)
            }
            _ => self
                .infer_expr_receiver_fact(expr, 0)
                .filter(|f| !matches!(f, super::MethodReceiverFact::Unresolved))
                .map(super::CallArgTypeFact::Expr),
        }
    }

    fn extract_call_arg_facts(
        &self,
        call_node: Node<'_>,
    ) -> Option<Box<[Option<super::CallArgTypeFact>]>> {
        if !self.enhanced_graph {
            return None;
        }
        let args_node = call_node
            .child_by_field_name("arguments")
            .or_else(|| child_of_kind(call_node, "arguments"))?;
        let arg_nodes: Vec<Node<'_>> = children(args_node)
            .into_iter()
            .filter(|c| c.is_named() && !matches!(c.kind(), "line_comment" | "block_comment"))
            .collect();
        if arg_nodes.len() > 4 {
            return None;
        }
        let facts: Vec<Option<super::CallArgTypeFact>> = arg_nodes
            .into_iter()
            .map(|a| self.extract_single_call_arg_fact(a))
            .collect();
        Some(facts.into_boxed_slice())
    }

    fn method_call_fact(
        &self,
        call_node: Node<'_>,
        callable: Node<'_>,
    ) -> Option<super::AstRelFact> {
        let field = child_of_kind(callable, "field_identifier")?;
        let method = super::strip_raw_ident(
            crate::visit_support::ident(self.source_text(), field)
                .unwrap_or_else(|| self.text(field)),
        );
        if method.is_empty() {
            return None;
        }
        let left_node = callable.child(0);
        let receiver = left_node
            .and_then(|ln| self.infer_expr_receiver_fact(ln, 0))
            .unwrap_or(super::MethodReceiverFact::Unresolved);
        let raw_receiver = left_node.and_then(|ln| self.pure_field_chain_ast(ln, 0));
        let guard_macros = left_node
            .and_then(|ln| root_ident_of_expr(self.source_text(), ln))
            .and_then(|root| self.local_var_unqual_macros.get(root))
            .cloned()
            .unwrap_or_default();
        let surface_form = left_node
            .map_or(super::SurfaceRefForm::Unknown { pat_is_mut: None }, |ln| {
                self.infer_expr_surface_form(ln)
            });
        Some(super::AstRelFact::MethodCall {
            caller_scope: self.current_lexical_scope(),
            method: method.to_owned(),
            receiver,
            raw_receiver,
            guard_macros,
            surface_form,
            call_args: self.extract_call_arg_facts(call_node),
        })
    }

    fn field_call_target(
        &self,
        callable: Node<'_>,
        annotations: &mut Map<String, Value>,
    ) -> Option<String> {
        let field = child_of_kind(callable, "field_identifier")?;
        let field_name = self.norm_ident(self.text(field));
        let left_node = callable.child(0);
        annotations.insert("is_method_call".to_owned(), Value::Bool(true));
        if !self.enhanced_graph {
            let left = left_node.map_or("", |n| self.text(n));
            return Some(format!("{left}.{field_name}"));
        }
        if let Some(chain) = left_node.and_then(|ln| self.pure_field_chain_ast(ln, 0)) {
            if let Some(rest) = chain.strip_prefix("self.")
                && !rest.contains('.')
                && let Some(impl_ty) = self.impl_target.as_deref()
            {
                annotations.insert("self_type".to_owned(), Value::String(impl_ty.to_owned()));
                annotations.insert("self_field".to_owned(), Value::String(rest.to_owned()));
                return Some(format!("{chain}.{field_name}"));
            }
            if !chain.contains('.')
                && let Some(var_ty) = self.local_vars.get(&chain)
            {
                annotations.insert("receiver_type".to_owned(), Value::String(var_ty.clone()));
                return Some(format!("{var_ty}.{field_name}"));
            }
            if let Some(inferred_ty) = left_node.and_then(|ln| self.infer_expr_type(ln)) {
                annotations.insert(
                    "receiver_type".to_owned(),
                    Value::String(inferred_ty.clone()),
                );
                return Some(format!("{inferred_ty}.{field_name}"));
            }
            let init_opt = (!chain.contains('.'))
                .then(|| self.local_inits.get(&chain).cloned())
                .flatten()
                .or_else(|| left_node.and_then(|ln| self.infer_expr_init(ln)));
            if let Some(init) = init_opt {
                annotations.insert("receiver_init".to_owned(), Value::String(init));
            }
            return Some(format!("{chain}.{field_name}"));
        }
        if let Some(inferred_ty) = left_node.and_then(|ln| self.infer_expr_type(ln)) {
            annotations.insert(
                "receiver_type".to_owned(),
                Value::String(inferred_ty.clone()),
            );
            return Some(format!("{inferred_ty}.{field_name}"));
        }
        if let Some(init) = left_node.and_then(|ln| self.infer_expr_init(ln)) {
            annotations.insert("receiver_init".to_owned(), Value::String(init));
        }
        let recv_kind = left_node.map_or("other", Self::classify_rust_receiver_kind);
        annotations.insert("receiver".to_owned(), Value::String(recv_kind.to_owned()));
        annotations.insert("unresolved_receiver".to_owned(), Value::Bool(true));
        Some(format!("<unresolved>.{field_name}"))
    }

    /// `_handle_struct_expression`: a `creates` edge to the literal's type
    /// (`Self` resolved to the impl target), then its field values walked.
    fn struct_expression(&mut self, node: Node<'_>, source: &str) {
        let Some(type_node) = node.child(0) else {
            return;
        };
        if self.enhanced_graph {
            if matches!(
                type_node.kind(),
                "type_identifier"
                    | "scoped_type_identifier"
                    | "generic_type_with_turbofish"
                    | "generic_type"
            ) {
                let mut segs = Vec::new();
                let mut saw_turbofish = false;
                self.collect_ast_path_segs(type_node, &mut segs, &mut saw_turbofish);
                let head_is_tp = segs
                    .first()
                    .and_then(super::AstPathSeg::is_ident_without_generics)
                    .is_some_and(|h| h != "Self" && self.type_param_names.contains_key(h));
                let via_self = self.expand_leading_self(&mut segs);
                let mut annotations = Map::new();
                if via_self {
                    annotations.insert("via_self".to_owned(), Value::Bool(true));
                }
                if saw_turbofish {
                    annotations.insert("is_turbofish".to_owned(), Value::Bool(true));
                }
                let last_seg = segs.last().map_or("", super::AstPathSeg::as_str);
                if !segs.is_empty() && !is_builtin_type(last_seg) {
                    let target = super::segs_join_colon(&segs);
                    let fact = super::AstRelFact::ScopedPath {
                        segs,
                        scope: self.current_lexical_scope(),
                        via_self,
                        head_is_type_param: head_is_tp,
                        guard_macros: self.block_unqual_macros.clone(),
                        call_args: None,
                        enclosing_impl_trait: None,
                    };
                    self.relate_with_fact(
                        source,
                        &target,
                        RelationshipType::Creates,
                        node,
                        annotations,
                        Some(fact),
                    );
                }
            }
            // `walk_body` recurses over `children(node)`, so do not walk
            // field initializers a second time.
            return;
        }
        if matches!(
            type_node.kind(),
            "type_identifier" | "scoped_type_identifier"
        ) {
            let mut target = self.text(type_node).to_owned();
            let mut annotations = Map::new();
            if target == "Self"
                && let Some(impl_target) = self.impl_target.as_deref()
            {
                target = impl_target.to_owned();
                annotations.insert("via_self".to_owned(), Value::Bool(true));
            }
            if !target.is_empty() && !is_builtin_type(&target) {
                self.relate(
                    source,
                    &target,
                    RelationshipType::Creates,
                    node,
                    annotations,
                );
            }
        }
        let Some(list) = child_of_kind(node, "field_initializer_list") else {
            return;
        };
        for child in children(list) {
            match child.kind() {
                "field_initializer" => {
                    for sub in children(child) {
                        if !matches!(sub.kind(), "field_identifier" | ":") {
                            self.walk_body(sub, source);
                        }
                    }
                }
                "base_field_initializer" => {
                    for sub in children(child) {
                        self.walk_body(sub, source);
                    }
                }
                _ => {}
            }
        }
    }

    /// `_handle_macro_invocation`: a `calls` edge to a non-builtin macro;
    /// under `enhanced_graph`, also re-parses expression-bearing macro `token_tree`s
    /// with exact source-line/column mapping.
    fn macro_invocation(&mut self, node: Node<'_>, source: &str) {
        let Some(name_node) =
            child_of_kind(node, "identifier").or_else(|| child_of_kind(node, "scoped_identifier"))
        else {
            return;
        };
        let name = self.text(name_node);
        if !name.is_empty() && !is_builtin_macro(name) {
            let annotations = object([("is_macro", Value::Bool(true))]);
            self.relate(source, name, RelationshipType::Calls, node, annotations);
        }
        if self.enhanced_graph && self.macro_reparse_depth < MAX_MACRO_REPARSE_DEPTH {
            self.reparse_macro_expressions(node, name, source);
        }
        if self.enhanced_graph {
            let short_node = if name_node.kind() == "scoped_identifier" {
                name_node.child_by_field_name("name").unwrap_or(name_node)
            } else {
                name_node
            };
            let short = super::strip_raw_ident(
                crate::visit_support::ident(self.source_text(), short_node)
                    .unwrap_or_else(|| self.text(short_node)),
            );
            if short == "paste" {
                self.clear_all_macro_local_types();
                return;
            }
            let is_known_name = is_builtin_macro(short)
                || matches!(
                    short,
                    "dbg" | "info" | "debug" | "warn" | "error" | "trace" | "format_args"
                );
            let exempt = if name_node.kind() == "scoped_identifier" {
                is_known_name && is_scoped_macro_known_root(name_node, self.source_text())
            } else {
                is_known_name && !self.local_macro_defs.contains_key(short)
            };
            if name_node.kind() == "identifier"
                && !self.local_macro_defs.contains_key(short)
                && !self.block_unqual_macros.iter().any(|m| m == short)
            {
                self.block_unqual_macros.push(short.to_owned());
            }
            if let Some(tt) = child_of_kind(node, "token_tree") {
                if !exempt {
                    self.clear_macro_tt_identifiers(tt);
                    if short != "select" {
                        for lhs_ident in collect_macro_lhs_bindings(tt, self.source_text()) {
                            self.clear_local_binding(&lhs_ident);
                        }
                    }
                } else if name_node.kind() == "identifier" {
                    let mut tt_idents = Vec::new();
                    collect_tt_all_idents(tt, self.source_text(), &mut tt_idents);
                    for ident in tt_idents {
                        let list = self.local_var_unqual_macros.entry(ident).or_default();
                        if !list.iter().any(|m| m == short) {
                            list.push(short.to_owned());
                        }
                    }
                }
            }
        }
    }

    fn clear_macro_tt_identifiers(&mut self, node: Node<'_>) {
        if node.kind() == "identifier" {
            let clean = super::strip_raw_ident(
                crate::visit_support::ident(self.source_text(), node)
                    .unwrap_or_else(|| self.text(node)),
            );
            if !clean.is_empty() && !is_builtin_type(clean) {
                self.clear_macro_local_type(clean);
            }
            return;
        }
        for child in children(node) {
            self.clear_macro_tt_identifiers(child);
        }
    }

    fn reparse_macro_expressions(&mut self, node: Node<'_>, macro_name: &str, source: &str) {
        let short = macro_name.rsplit_once("::").map_or(macro_name, |(_, r)| r);
        if matches!(
            short,
            "macro_rules"
                | "cfg"
                | "cfg_if"
                | "include"
                | "include_str"
                | "include_bytes"
                | "env"
                | "option_env"
                | "concat"
                | "stringify"
                | "compile_error"
                | "lazy_static"
                | "bitflags"
                | "paste"
                | "pin_project"
                | "thread_local"
        ) {
            return;
        }
        let Some(tt) = child_of_kind(node, "token_tree") else {
            return;
        };
        let raw_tt = self.text(tt);
        if raw_tt.len() < 2 || raw_tt.len() > MAX_MACRO_TT_BYTES {
            return;
        }
        let inner = &raw_tt[1..raw_tt.len() - 1];
        if inner.trim().is_empty() {
            return;
        }
        let tt_pos = tt.start_position();
        let mapped_base_row = if let Some(base_row) = self.macro_row_offset {
            tt_pos.row.saturating_sub(1) + base_row
        } else {
            tt_pos.row
        };
        let sanitized = if short == "matches" {
            slice_before_top_level_comma(inner).to_owned()
        } else {
            sanitize_macro_inner(inner)
        };
        let wrapped = format!(
            "fn __ekg_m() {{\n{}{}\n}}",
            " ".repeat(tt_pos.column + 1),
            sanitized
        );
        thread_local! {
            static MACRO_REPARSE_PARSERS: [std::cell::RefCell<tree_sitter::Parser>; MAX_MACRO_REPARSE_DEPTH] =
                std::array::from_fn(|_| {
                    let mut p = tree_sitter::Parser::new();
                    let _ = p.set_language(&tree_sitter_rust::LANGUAGE.into());
                    std::cell::RefCell::new(p)
                });
        }
        let Some(tree) = MACRO_REPARSE_PARSERS.with(|pool| {
            let slot = self.macro_reparse_depth.min(MAX_MACRO_REPARSE_DEPTH - 1);
            pool[slot].borrow_mut().parse(&wrapped, None)
        }) else {
            return;
        };
        let mut sub = Visitor::new(self.file, &wrapped);
        self.copy_state_for_macro_reparse(&mut sub, tt, short, mapped_base_row);
        if let Some(fn_item) = child_of_kind(tree.root_node(), "function_item")
            && let Some(block) = child_of_kind(fn_item, "block")
        {
            sub.walk_body(block, source);
        }
        self.next_block_scope_id = sub.next_block_scope_id;
        self.use_facts.extend(sub.use_facts);
        self.relationships.extend(sub.relationships);
        self.rel_facts.extend(sub.rel_facts);
    }

    fn copy_state_for_macro_reparse(
        &self,
        sub: &mut Visitor<'_>,
        tt: Node<'_>,
        short: &str,
        mapped_base_row: usize,
    ) {
        sub.enhanced_graph = true;
        sub.impl_target.clone_from(&self.impl_target);
        sub.impl_target_segs.clone_from(&self.impl_target_segs);
        sub.impl_trait_segs.clone_from(&self.impl_trait_segs);
        sub.impl_target_is_allowlisted = self.impl_target_is_allowlisted;
        sub.extern_crate_aliases
            .clone_from(&self.extern_crate_aliases);
        sub.local_vars.clone_from(&self.local_vars);
        sub.local_inits.clone_from(&self.local_inits);
        sub.local_var_refs.clone_from(&self.local_var_refs);
        sub.local_var_raw_types
            .clone_from(&self.local_var_raw_types);
        sub.local_surface_forms
            .clone_from(&self.local_surface_forms);
        sub.local_init_facts.clone_from(&self.local_init_facts);
        sub.local_bindings.clone_from(&self.local_bindings);
        sub.local_var_unqual_macros
            .clone_from(&self.local_var_unqual_macros);
        sub.block_unqual_macros
            .clone_from(&self.block_unqual_macros);
        sub.fn_return_types.clone_from(&self.fn_return_types);
        sub.file_struct_fields.clone_from(&self.file_struct_fields);
        sub.same_file_struct_fields
            .clone_from(&self.same_file_struct_fields);
        sub.module_type_alias_errs
            .clone_from(&self.module_type_alias_errs);
        sub.module_use_names.clone_from(&self.module_use_names);
        sub.module_opaque_scopes
            .clone_from(&self.module_opaque_scopes);
        sub.opaque_scopes.clone_from(&self.opaque_scopes);
        sub.block_alias_stack.clone_from(&self.block_alias_stack);
        sub.local_macro_defs.clone_from(&self.local_macro_defs);
        if short == "select" {
            for arm_ident in collect_select_arm_idents(tt, self.source_text()) {
                sub.clear_local_binding(&arm_ident);
            }
        }
        sub.file_enum_variants.clone_from(&self.file_enum_variants);
        sub.file_tuple_structs.clone_from(&self.file_tuple_structs);
        sub.inline_mod_stack.clone_from(&self.inline_mod_stack);
        sub.block_scope_stack.clone_from(&self.block_scope_stack);
        sub.next_block_scope_id = self.next_block_scope_id;
        sub.type_param_names.clone_from(&self.type_param_names);
        sub.macro_reparse_depth = self.macro_reparse_depth + 1;
        sub.macro_row_offset = Some(mapped_base_row);
    }

    /// `_handle_type_cast`: `x as T` references `T`'s core name.
    fn type_cast(&mut self, node: Node<'_>, source: &str) {
        for child in children(node) {
            if matches!(
                child.kind(),
                "type_identifier" | "generic_type" | "scoped_type_identifier"
            ) {
                let core = if self.enhanced_graph {
                    clean_rust_type_node(self.source_text(), child, self.impl_target.as_deref())
                } else {
                    super::visitor::core_type_name(self.text(child))
                };
                if !core.is_empty() && !is_builtin_type(&core) {
                    let annotations = object([("via_cast", Value::Bool(true))]);
                    self.relate(
                        source,
                        &core,
                        RelationshipType::References,
                        child,
                        annotations,
                    );
                }
            }
        }
    }
}

fn slice_before_top_level_comma(inner: &str) -> &str {
    let b = inner.as_bytes();
    let mut i = 0usize;
    let mut depth = 0usize;
    while i < b.len() {
        let ch = b[i];
        if ch == b'/' && b.get(i + 1) == Some(&b'/') {
            while i < b.len() && b[i] != b'\n' {
                i += 1;
            }
            continue;
        }
        if ch == b'"' {
            i += 1;
            while i < b.len() {
                if b[i] == b'\\' {
                    i += 2;
                    continue;
                }
                if b[i] == b'"' {
                    i += 1;
                    break;
                }
                i += 1;
            }
            continue;
        }
        match ch {
            b'(' | b'[' | b'{' => depth += 1,
            b')' | b']' | b'}' => depth = depth.saturating_sub(1),
            b',' if depth == 0 => return &inner[..i],
            _ => {}
        }
        i += 1;
    }
    inner
}

/// Convert top-level `,` argument separators in an expression-macro `token_tree`
/// into `;` and blank prefix `tracing` `?`/`%` sigils while preserving byte length
/// and exact `\n` offsets.
fn sanitize_macro_inner(inner: &str) -> String {
    let mut out = inner.as_bytes().to_vec();
    let len = out.len();
    let mut i = 0usize;
    let mut depth = 0usize;
    let mut expect_stmt_start = true;
    while i < len {
        let ch = out[i];
        if ch == b'/' && out.get(i + 1) == Some(&b'/') {
            while i < len && out[i] != b'\n' {
                i += 1;
            }
            continue;
        }
        if ch == b'/' && out.get(i + 1) == Some(&b'*') {
            i += 2;
            while i + 1 < len && !(out[i] == b'*' && out[i + 1] == b'/') {
                i += 1;
            }
            i = (i + 2).min(len);
            continue;
        }
        if ch == b'"' {
            expect_stmt_start = false;
            i += 1;
            while i < len {
                if out[i] == b'\\' {
                    i = (i + 2).min(len);
                    continue;
                }
                if out[i] == b'"' {
                    i += 1;
                    break;
                }
                i += 1;
            }
            continue;
        }
        if ch == b'\'' {
            if out.get(i + 1) == Some(&b'\\') {
                i += 2;
                while i < len && out[i] != b'\'' {
                    i += 1;
                }
                i = (i + 1).min(len);
                expect_stmt_start = false;
                continue;
            }
            // Distinguish `'x'` char literal from `'a` / `'_` lifetime.
            if let Some(after_ch) = inner[i + 1..].chars().next() {
                let end_idx = i + 1 + after_ch.len_utf8();
                if out.get(end_idx) == Some(&b'\'') {
                    i = end_idx + 1;
                    expect_stmt_start = false;
                    continue;
                }
            }
            i += 1;
            continue;
        }
        match ch {
            b'(' | b'[' | b'{' => {
                depth += 1;
                expect_stmt_start = true;
            }
            b')' | b']' | b'}' => {
                depth = depth.saturating_sub(1);
                expect_stmt_start = false;
            }
            b',' if depth == 0 => {
                out[i] = b';';
                expect_stmt_start = true;
            }
            b';' | b'=' => {
                expect_stmt_start = true;
            }
            b'?' | b'%'
                if expect_stmt_start
                    && out
                        .get(i + 1)
                        .is_some_and(|n| n.is_ascii_alphabetic() || *n == b'_') =>
            {
                out[i] = b' ';
            }
            c if c.is_ascii_whitespace() => {}
            _ => {
                expect_stmt_start = false;
            }
        }
        i += 1;
    }
    String::from_utf8(out).unwrap_or_else(|_| inner.to_owned())
}
