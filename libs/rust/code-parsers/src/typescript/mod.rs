//! The TypeScript / TSX parser: a port of the Python engine's
//! `parsers/typescript_enhanced_parser.py` (`TypeScriptEnhancedParser`).
//!
//! A file whose path ends in `.tsx` (case-sensitive, as Python's
//! `endswith`) is parsed with the TSX grammar and gets the React-component
//! metadata; every other file with the TypeScript grammar.
//!
//! [`TypeScriptParser::parse_files`] is `parse_multiple_files`:
//!
//! 1. every file is parsed on its own (`parse_file`) — in parallel here;
//! 2. the cross-file registries (`_global_class_locations`, interface,
//!    function, type-alias and the general symbol registry) are filled from
//!    the files that produced symbols, in the caller's order, a later file
//!    overwriting an earlier one;
//! 3. `inheritance`, `implementation`, `calls`, `references`, `creates` and
//!    `imports` relationships whose target name is registered to ANOTHER
//!    file get that file as `target_file`.
//!
//! The Python parser fills no `imports`, `exports`, `dependencies`,
//! `module_docstring`, `docstring`, `comments` or `signature`; neither does
//! this one.

pub(crate) mod ast;
mod relations;
mod source;
mod symbols;
#[cfg(test)]
mod tests;
pub(crate) mod tsconfig;

use super::LanguageParser;
use super::ParseOptions;
use super::limits;
use super::model::{ParseResult, RelationshipType, SymbolType};
use crate::input::Sources;
use rayon::prelude::*;
use serde_json::Value;
use source::Source;
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::rc::Rc;

/// Maximum barrel re-export (`export ... from`) hops followed in TS/JS.
pub const MAX_BARREL_HOPS: usize = 6;

pub(in crate::typescript) type FieldOwnerKey = (usize, String, String);

pub(super) fn is_ts_excluded_receiver_type(name: &str) -> bool {
    matches!(
        name.to_ascii_lowercase().as_str(),
        "string"
            | "number"
            | "boolean"
            | "any"
            | "void"
            | "never"
            | "unknown"
            | "null"
            | "undefined"
            | "object"
            | "symbol"
            | "bigint"
            | "typeof"
            | "keyof"
            | "readonly"
            | "this"
            | "array"
            | "readonlyarray"
            | "promise"
            | "map"
            | "readonlymap"
            | "set"
            | "readonlyset"
            | "weakmap"
            | "weakset"
            | "record"
            | "partial"
            | "required"
            | "pick"
            | "omit"
            | "int8array"
            | "uint8array"
            | "uint8clampedarray"
            | "int16array"
            | "uint16array"
            | "int32array"
            | "uint32array"
            | "float32array"
            | "float64array"
            | "bigint64array"
            | "biguint64array"
            | "arraybuffer"
            | "sharedarraybuffer"
            | "dataview"
            | "returntype"
            | "instancetype"
            | "parameters"
            | "constructorparameters"
            | "thisparametertype"
            | "omitthisparameter"
            | "awaited"
            | "nonnullable"
            | "extract"
            | "exclude"
    )
}

#[derive(Default)]
pub(in crate::typescript) struct TsTypeScopeFrame {
    pub(in crate::typescript) names: HashMap<String, bool>,
    pub(in crate::typescript) local_types: HashMap<String, bool>,
    pub(in crate::typescript) shared_local_types: Option<Rc<HashMap<String, bool>>>,
    pub(in crate::typescript) poison_all: bool,
    pub(in crate::typescript) is_ns_frame: bool,
}

#[derive(Default)]
pub(in crate::typescript) struct TsBlockedTypeScopes {
    frames: Vec<TsTypeScopeFrame>,
    allow_ns_types: bool,
}

impl TsBlockedTypeScopes {
    pub(in crate::typescript) fn for_relations() -> Self {
        Self {
            frames: Vec::new(),
            allow_ns_types: true,
        }
    }

    pub(in crate::typescript) fn push_type_params(
        &mut self,
        node: tree_sitter::Node<'_>,
        source: &Source,
    ) {
        self.frames.push(collect_ts_type_param_frame(node, source));
    }

    pub(in crate::typescript) fn push_local_types(
        &mut self,
        container: tree_sitter::Node<'_>,
        source: &Source,
    ) {
        self.frames
            .push(collect_ts_local_type_frame(container, source));
    }

    pub(in crate::typescript) fn push_local_types_with_shared(
        &mut self,
        container: tree_sitter::Node<'_>,
        source: &Source,
        shared_local_types: Option<Rc<HashMap<String, bool>>>,
    ) {
        let mut frame = collect_ts_local_type_frame(container, source);
        frame.shared_local_types = shared_local_types;
        frame.is_ns_frame = true;
        self.frames.push(frame);
    }

    pub(in crate::typescript) fn push_shared_local_types(
        &mut self,
        shared: Rc<HashMap<String, bool>>,
    ) {
        self.frames.push(TsTypeScopeFrame {
            shared_local_types: Some(shared),
            is_ns_frame: true,
            ..TsTypeScopeFrame::default()
        });
    }

    pub(in crate::typescript) fn push_single_local_type(&mut self, name: &str) {
        let mut frame = TsTypeScopeFrame::default();
        if !name.is_empty() {
            frame.local_types.insert(name.to_owned(), true);
        }
        self.frames.push(frame);
    }

    pub(in crate::typescript) fn pop(&mut self) {
        self.frames.pop();
    }

    pub(in crate::typescript) fn depth(&self) -> usize {
        self.frames.len()
    }

    pub(in crate::typescript) fn is_blocked(&self, name: &str) -> bool {
        for f in self.frames.iter().rev() {
            if f.poison_all || f.names.contains_key(name) {
                return true;
            }
            if f.local_types.contains_key(name)
                || f.shared_local_types
                    .as_deref()
                    .is_some_and(|m| m.contains_key(name))
            {
                return !(self.allow_ns_types && f.is_ns_frame);
            }
        }
        false
    }

    pub(in crate::typescript) fn is_blocked_above(&self, name: &str, min_depth: usize) -> bool {
        self.frames.iter().skip(min_depth).any(|f| {
            f.poison_all
                || f.names.contains_key(name)
                || f.local_types.contains_key(name)
                || f.shared_local_types
                    .as_deref()
                    .is_some_and(|m| m.contains_key(name))
        })
    }

    pub(in crate::typescript) fn is_poisoned(&self) -> bool {
        self.frames.iter().rev().any(|f| f.poison_all)
    }

    pub(in crate::typescript) fn is_local_type_or_ns(&self, name: &str) -> bool {
        for f in self.frames.iter().rev() {
            if f.local_types.contains_key(name)
                || f.shared_local_types
                    .as_deref()
                    .is_some_and(|m| m.contains_key(name))
            {
                return !(self.allow_ns_types && f.is_ns_frame);
            }
        }
        false
    }

    pub(in crate::typescript) fn is_type_param_or_poisoned(&self, name: &str) -> bool {
        self.frames
            .iter()
            .rev()
            .any(|f| f.poison_all || f.names.contains_key(name))
    }

    pub(in crate::typescript) fn has_type_param(&self, name: &str) -> bool {
        self.frames.iter().rev().any(|f| f.names.contains_key(name))
    }

    pub(in crate::typescript) fn current_local_type_names(&self) -> Vec<String> {
        self.frames
            .last()
            .map(|f| f.local_types.keys().cloned().collect())
            .unwrap_or_default()
    }
}

fn is_ts_type_param_modifier(name: &str) -> bool {
    matches!(name, "" | "in" | "out" | "const")
}

fn commit_ts_param_slot_tokens(
    slot_tokens: &mut Vec<String>,
    names: &mut HashMap<String, bool>,
    extracted_any: &mut bool,
    saw_bad: &mut bool,
) {
    if slot_tokens.is_empty() {
        return;
    }
    let orig_len = slot_tokens.len();
    let mut idx = 0usize;
    while idx + 1 < orig_len && is_ts_type_param_modifier(&slot_tokens[idx]) {
        idx += 1;
    }
    if idx + 1 == orig_len {
        let cand = &slot_tokens[idx];
        let allow_as_param_name = !is_ts_type_param_modifier(cand)
            || (orig_len >= 2 && matches!(cand.as_str(), "out" | "in"));
        if allow_as_param_name && !cand.is_empty() {
            names.insert(cand.clone(), true);
            *extracted_any = true;
        } else {
            *saw_bad = true;
        }
    } else {
        *saw_bad = true;
    }
    slot_tokens.clear();
}

fn collect_ts_error_type_param_step(
    ch: tree_sitter::Node<'_>,
    source: &Source,
    names: &mut HashMap<String, bool>,
    extracted_any: &mut bool,
    saw_bad: &mut bool,
    skip_until_comma: &mut bool,
    slot_tokens: &mut Vec<String>,
) {
    match ch.kind() {
        "comment" | "<" | ">" => {}
        "," => {
            commit_ts_param_slot_tokens(slot_tokens, names, extracted_any, saw_bad);
            *skip_until_comma = false;
        }
        "extends" | "=" | ":" | "constraint" | "default_type" | "type_annotation"
        | "type_arguments" => {
            commit_ts_param_slot_tokens(slot_tokens, names, extracted_any, saw_bad);
            *skip_until_comma = true;
        }
        "in" | "out" | "const" => {
            if !*skip_until_comma {
                slot_tokens.push(ch.kind().to_owned());
            }
        }
        "type_identifier" | "identifier" => {
            if !*skip_until_comma {
                let nm = ast::text(source, ch);
                if !nm.is_empty() {
                    slot_tokens.push(nm.to_owned());
                }
            }
        }
        "ERROR" | "type_parameter" | "type_parameters" => {
            collect_ts_error_type_param_idents_inner(
                ch,
                source,
                names,
                extracted_any,
                saw_bad,
                skip_until_comma,
                slot_tokens,
            );
        }
        _ => {
            if ch.is_missing() || ch.kind() == "missing" {
                if !*skip_until_comma {
                    *saw_bad = true;
                }
                return;
            }
            if !*skip_until_comma && !ch.is_named() && ast::text(source, ch).is_empty() {
                return;
            }
            if !*skip_until_comma && !ast::children(ch).is_empty() {
                collect_ts_error_type_param_idents_inner(
                    ch,
                    source,
                    names,
                    extracted_any,
                    saw_bad,
                    skip_until_comma,
                    slot_tokens,
                );
            } else if !*skip_until_comma {
                *saw_bad = true;
            }
        }
    }
}

fn collect_ts_error_type_param_idents_inner(
    node: tree_sitter::Node<'_>,
    source: &Source,
    names: &mut HashMap<String, bool>,
    extracted_any: &mut bool,
    saw_bad: &mut bool,
    skip_until_comma: &mut bool,
    slot_tokens: &mut Vec<String>,
) {
    for ch in ast::children(node) {
        collect_ts_error_type_param_step(
            ch,
            source,
            names,
            extracted_any,
            saw_bad,
            skip_until_comma,
            slot_tokens,
        );
    }
}

fn collect_ts_error_type_param_idents(
    node: tree_sitter::Node<'_>,
    source: &Source,
    names: &mut HashMap<String, bool>,
    extracted_any: &mut bool,
    skip_until_comma: &mut bool,
) -> bool {
    let mut saw_bad = false;
    let mut slot_tokens = Vec::new();
    collect_ts_error_type_param_idents_inner(
        node,
        source,
        names,
        extracted_any,
        &mut saw_bad,
        skip_until_comma,
        &mut slot_tokens,
    );
    commit_ts_param_slot_tokens(&mut slot_tokens, names, extracted_any, &mut saw_bad);
    saw_bad
}

#[derive(Default, PartialEq, Eq)]
enum RawAngleState {
    #[default]
    Idle,
    Open,
    Closed,
}

#[derive(Default)]
struct RawAngleParamScan {
    state: RawAngleState,
    skip_until_comma: bool,
    extracted: bool,
    saw_bad: bool,
    slot_tokens: Vec<String>,
}

impl RawAngleParamScan {
    fn start(&mut self) {
        self.state = RawAngleState::Open;
        self.skip_until_comma = false;
        self.extracted = false;
        self.saw_bad = false;
        self.slot_tokens.clear();
    }

    fn is_open(&self) -> bool {
        self.state == RawAngleState::Open
    }

    fn step(&mut self, ch: tree_sitter::Node<'_>, source: &Source, frame: &mut TsTypeScopeFrame) {
        if ch.kind() == ">" && !ch.is_missing() {
            commit_ts_param_slot_tokens(
                &mut self.slot_tokens,
                &mut frame.names,
                &mut self.extracted,
                &mut self.saw_bad,
            );
            self.state = RawAngleState::Closed;
            if !self.extracted || self.saw_bad {
                frame.poison_all = true;
            }
        } else {
            collect_ts_error_type_param_step(
                ch,
                source,
                &mut frame.names,
                &mut self.extracted,
                &mut self.saw_bad,
                &mut self.skip_until_comma,
                &mut self.slot_tokens,
            );
        }
    }
}

fn scan_pre_lparen_params(
    formal_params: tree_sitter::Node<'_>,
    source: &Source,
    frame: &mut TsTypeScopeFrame,
    raw: &mut RawAngleParamScan,
    has_type_params: bool,
) {
    let mut pre = RawAngleParamScan::default();
    let mut saw_pre = false;
    for pc in ast::children(formal_params) {
        if pc.kind() == "(" {
            break;
        }
        if pc.kind() == "comment" {
            continue;
        }
        saw_pre = true;
        if raw.is_open() {
            raw.step(pc, source, frame);
        } else {
            pre.step(pc, source, frame);
        }
    }
    if saw_pre && !pre.slot_tokens.is_empty() {
        commit_ts_param_slot_tokens(
            &mut pre.slot_tokens,
            &mut frame.names,
            &mut pre.extracted,
            &mut pre.saw_bad,
        );
    }
    if saw_pre && (!pre.extracted || pre.saw_bad) && !has_type_params && !raw.is_open() {
        frame.poison_all = true;
    }
}

fn split_ts_type_param_header<'a>(
    node: tree_sitter::Node<'a>,
    source: &Source,
    frame: &mut TsTypeScopeFrame,
) -> Option<tree_sitter::Node<'a>> {
    let mut params_opt = None;
    let mut raw = RawAngleParamScan::default();
    for ch in ast::children(node) {
        if matches!(
            ch.kind(),
            "interface_body"
                | "class_body"
                | "formal_parameters"
                | "statement_block"
                | "type_annotation"
                | "enum_body"
        ) {
            if ch.kind() == "formal_parameters" {
                scan_pre_lparen_params(ch, source, frame, &mut raw, params_opt.is_some());
            }
            break;
        }
        if raw.is_open() {
            raw.step(ch, source, frame);
            continue;
        }
        if ch.kind() == "<" {
            raw.start();
            continue;
        }
        match ch.kind() {
            "type_parameters" => {
                params_opt = Some(ch);
            }
            "ERROR" | "type_arguments" => {
                let mut skip_until_comma = false;
                let mut extracted = false;
                let saw_bad = collect_ts_error_type_param_idents(
                    ch,
                    source,
                    &mut frame.names,
                    &mut extracted,
                    &mut skip_until_comma,
                );
                if !extracted || saw_bad {
                    frame.poison_all = true;
                }
            }
            kind if ch.has_error()
                && !matches!(
                    kind,
                    "class_heritage"
                        | "extends_type_clause"
                        | "implements_clause"
                        | "decorator"
                        | "computed_property_name"
                ) =>
            {
                let mut skip_until_comma = false;
                let mut extracted = false;
                let saw_bad = collect_ts_error_type_param_idents(
                    ch,
                    source,
                    &mut frame.names,
                    &mut extracted,
                    &mut skip_until_comma,
                );
                if !extracted || saw_bad {
                    frame.poison_all = true;
                }
            }
            _ => {}
        }
    }
    if raw.is_open() {
        frame.poison_all = true;
    }
    params_opt
}

pub(in crate::typescript) fn collect_ts_type_param_frame(
    node: tree_sitter::Node<'_>,
    source: &Source,
) -> TsTypeScopeFrame {
    let mut frame = TsTypeScopeFrame::default();
    let Some(params) = split_ts_type_param_header(node, source, &mut frame) else {
        return frame;
    };
    if params.has_error() {
        let has_close_angle = ast::children(params)
            .into_iter()
            .any(|c| c.kind() == ">" && !c.is_missing());
        let mut skip_until_comma = false;
        let mut extracted = false;
        let saw_bad = collect_ts_error_type_param_idents(
            params,
            source,
            &mut frame.names,
            &mut extracted,
            &mut skip_until_comma,
        );
        if !extracted || saw_bad || !has_close_angle {
            frame.poison_all = true;
        }
        return frame;
    }
    let mut saw_unparsed = false;
    for ch in ast::children(params) {
        match ch.kind() {
            "type_parameter" => {
                if let Some(id) = ch
                    .child_by_field_name("name")
                    .or_else(|| ast::find_child(ch, &["type_identifier", "identifier"]))
                {
                    let nm = ast::text(source, id);
                    let has_modifier = ast::children(ch)
                        .into_iter()
                        .any(|c| is_ts_type_param_modifier(c.kind()));
                    if nm.is_empty()
                        || (is_ts_type_param_modifier(nm)
                            && (!has_modifier || !matches!(nm, "out" | "in")))
                    {
                        saw_unparsed = true;
                    } else {
                        frame.names.insert(nm.to_owned(), true);
                    }
                } else {
                    saw_unparsed = true;
                }
            }
            "," | "<" | ">" | "comment" => {}
            _ => {
                saw_unparsed = true;
            }
        }
    }
    if saw_unparsed {
        frame.poison_all = true;
    }
    frame
}

fn leftmost_nested_ident<'n>(node: tree_sitter::Node<'_>, source: &'n Source) -> Option<&'n str> {
    let mut cur = node;
    for _ in 0..16 {
        match cur.kind() {
            "identifier" | "type_identifier" => {
                let s = ast::text(source, cur);
                return (!s.is_empty()).then_some(s);
            }
            "nested_identifier" | "nested_type_identifier" => {
                let first = ast::children(cur).into_iter().find(|c| {
                    matches!(
                        c.kind(),
                        "identifier"
                            | "type_identifier"
                            | "nested_identifier"
                            | "nested_type_identifier"
                    )
                })?;
                cur = first;
            }
            _ => return None,
        }
    }
    None
}

pub(in crate::typescript) fn is_declare_global(node: tree_sitter::Node<'_>) -> bool {
    ast::has_child(node, "global")
}

#[derive(Default)]
pub(in crate::typescript) struct TsReopenedNsMaps {
    pub(in crate::typescript) exported_types: HashMap<(usize, String), Rc<HashMap<String, bool>>>,
    pub(in crate::typescript) exported_values: HashMap<(usize, String), Rc<HashMap<String, bool>>>,
}

fn collect_ts_ns_segments_into(
    name_node: tree_sitter::Node<'_>,
    source: &Source,
    out: &mut Vec<String>,
) {
    let mut stack = vec![name_node];
    let mut rev_parts = Vec::new();
    while let Some(cur) = stack.pop() {
        match cur.kind() {
            "identifier" | "type_identifier" => {
                let txt = ast::text(source, cur);
                if !txt.is_empty() {
                    rev_parts.push(txt.to_owned());
                }
            }
            "nested_identifier" | "nested_type_identifier" => {
                for ch in ast::children(cur) {
                    if matches!(
                        ch.kind(),
                        "identifier"
                            | "type_identifier"
                            | "nested_identifier"
                            | "nested_type_identifier"
                    ) {
                        stack.push(ch);
                    }
                }
            }
            _ => {}
        }
    }
    rev_parts.reverse();
    out.extend(rev_parts);
}

fn collect_ts_pattern_idents_into(
    lhs: tree_sitter::Node<'_>,
    out: &mut Vec<String>,
    source: &Source,
) {
    let mut stack = vec![lhs];
    while let Some(cur) = stack.pop() {
        match cur.kind() {
            "identifier" | "shorthand_property_identifier_pattern" => {
                let txt = ast::text(source, cur);
                if !txt.is_empty() {
                    out.push(txt.to_owned());
                }
            }
            "pair_pattern" => {
                if let Some(val) = cur.child_by_field_name("value") {
                    stack.push(val);
                }
            }
            "assignment_pattern" | "object_assignment_pattern" => {
                if let Some(left) = cur.child_by_field_name("left") {
                    stack.push(left);
                }
            }
            "object_pattern" | "array_pattern" | "rest_pattern" => {
                for ch in ast::children(cur).into_iter().rev() {
                    stack.push(ch);
                }
            }
            _ => {}
        }
    }
}

fn collect_ts_ns_exported_stmt(
    stmt: tree_sitter::Node<'_>,
    source: &Source,
    types_out: &mut HashMap<String, bool>,
    values_out: &mut HashMap<String, bool>,
) {
    let mut stack = Vec::new();
    for ch in ast::children(stmt) {
        if ch.is_named() {
            stack.push(ch);
        }
    }
    while let Some(decl) = stack.pop() {
        match decl.kind() {
            "ambient_declaration" => {
                if !is_declare_global(decl) {
                    for ch in ast::children(decl) {
                        if ch.is_named() {
                            stack.push(ch);
                        }
                    }
                }
            }
            "interface_declaration" | "type_alias_declaration" => {
                if let Some(id) = ast::find_child(decl, &["type_identifier", "identifier"]) {
                    let nm = ast::text(source, id);
                    if !nm.is_empty() {
                        types_out.insert(nm.to_owned(), true);
                    }
                }
            }
            "class_declaration" | "abstract_class_declaration" => {
                if let Some(id) = ast::find_child(decl, &["type_identifier", "identifier"]) {
                    let nm = ast::text(source, id);
                    if !nm.is_empty() {
                        types_out.insert(nm.to_owned(), true);
                        values_out.insert(nm.to_owned(), true);
                    }
                }
            }
            "enum_declaration" => {
                if let Some(id) = decl
                    .child_by_field_name("name")
                    .or_else(|| ast::find_child(decl, &["identifier"]))
                {
                    let nm = ast::text(source, id);
                    if !nm.is_empty() {
                        types_out.insert(nm.to_owned(), true);
                        values_out.insert(nm.to_owned(), true);
                    }
                }
            }
            "import_alias" => {
                if let Some(id) = ast::find_child(decl, &["identifier", "type_identifier"]) {
                    let nm = ast::text(source, id);
                    if !nm.is_empty() {
                        types_out.insert(nm.to_owned(), true);
                        values_out.insert(nm.to_owned(), true);
                    }
                }
            }
            "internal_module" | "module" if decl.is_named() => {
                if let Some(name_node) = decl.child_by_field_name("name")
                    && let Some(root) = leftmost_nested_ident(name_node, source)
                {
                    types_out.insert(root.to_owned(), true);
                    values_out.insert(root.to_owned(), true);
                }
            }
            "expression_statement" => {
                for ch in ast::children(decl) {
                    if matches!(ch.kind(), "internal_module" | "module") && ch.is_named() {
                        stack.push(ch);
                    }
                }
            }
            "function_declaration" | "generator_function_declaration" | "function_signature" => {
                if let Some(id) = ast::find_child(decl, &["identifier"]) {
                    let nm = ast::text(source, id);
                    if !nm.is_empty() {
                        values_out.insert(nm.to_owned(), true);
                    }
                }
            }
            "lexical_declaration" | "variable_declaration" => {
                let mut names = Vec::new();
                for ch in ast::children(decl) {
                    if ch.kind() == "variable_declarator"
                        && let Some(lhs) = ch.child_by_field_name("name")
                    {
                        collect_ts_pattern_idents_into(lhs, &mut names, source);
                    }
                }
                for nm in names {
                    values_out.insert(nm, true);
                }
            }
            _ => {}
        }
    }
}

fn join_ns_path(segs: &[String]) -> String {
    let mut out = String::new();
    for seg in segs {
        if !seg.is_empty() {
            if !out.is_empty() {
                out.push('.');
            }
            out.push_str(seg);
        }
    }
    out
}

fn finalize_reopened_ns_maps(
    block_counts: HashMap<(usize, String), usize>,
    mut raw_types: HashMap<(usize, String), HashMap<String, bool>>,
    mut raw_values: HashMap<(usize, String), HashMap<String, bool>>,
) -> TsReopenedNsMaps {
    let mut out = TsReopenedNsMaps::default();
    if block_counts.is_empty() {
        return out;
    }
    for (key, count) in block_counts {
        if count >= 2 {
            if let Some(m) = raw_types.remove(&key)
                && !m.is_empty()
            {
                out.exported_types.insert(key.clone(), Rc::new(m));
            }
            if let Some(m) = raw_values.remove(&key)
                && !m.is_empty()
            {
                out.exported_values.insert(key, Rc::new(m));
            }
        }
    }
    out
}

fn should_scan_reopened_ns_child(ch: tree_sitter::Node<'_>) -> bool {
    ch.child_count() > 0
        && !matches!(
            ch.kind(),
            "import_statement"
                | "import_clause"
                | "named_imports"
                | "interface_declaration"
                | "type_alias_declaration"
                | "enum_declaration"
                | "type_annotation"
                | "type_arguments"
                | "type_parameters"
                | "object_type"
                | "tuple_type"
                | "union_type"
                | "intersection_type"
                | "generic_type"
                | "property_signature"
                | "method_signature"
                | "comment"
                | "string"
                | "template_string"
                | "regex"
        )
}

pub(in crate::typescript) fn collect_reopened_ns_maps<'a>(
    root: tree_sitter::Node<'a>,
    source: &Source,
) -> TsReopenedNsMaps {
    enum Event<'a> {
        Visit(tree_sitter::Node<'a>),
        PopContainer(Vec<String>),
        TruncateNs(usize),
    }

    let mut block_counts: HashMap<(usize, String), usize> = HashMap::new();
    let mut raw_types: HashMap<(usize, String), HashMap<String, bool>> = HashMap::new();
    let mut raw_values: HashMap<(usize, String), HashMap<String, bool>> = HashMap::new();
    let mut cid_stack: Vec<usize> = Vec::new();
    let mut ns_prefix: Vec<String> = Vec::new();
    let mut events = vec![Event::Visit(root)];

    let push_children = |n: tree_sitter::Node<'a>, stack: &mut Vec<Event<'a>>| {
        for i in (0..n.child_count()).rev() {
            if let Some(ch) = n.child(i)
                && should_scan_reopened_ns_child(ch)
            {
                stack.push(Event::Visit(ch));
            }
        }
    };

    while let Some(ev) = events.pop() {
        match ev {
            Event::PopContainer(prev_ns) => {
                cid_stack.pop();
                ns_prefix = prev_ns;
            }
            Event::TruncateNs(saved_len) => {
                ns_prefix.truncate(saved_len);
            }
            Event::Visit(node) => match node.kind() {
                "program" => {
                    let prev_ns = std::mem::take(&mut ns_prefix);
                    cid_stack.push(node.id());
                    events.push(Event::PopContainer(prev_ns));
                    push_children(node, &mut events);
                }
                "statement_block" | "switch_body" => {
                    let is_lexical_block = node.kind() == "switch_body"
                        || !node.parent().is_some_and(|p| {
                            matches!(
                                p.kind(),
                                "internal_module" | "module" | "ambient_declaration"
                            )
                        });
                    if is_lexical_block {
                        let prev_ns = std::mem::take(&mut ns_prefix);
                        cid_stack.push(node.id());
                        events.push(Event::PopContainer(prev_ns));
                    }
                    push_children(node, &mut events);
                }
                "ambient_declaration" if is_declare_global(node) => {}
                "internal_module" | "module" if node.is_named() => {
                    let mut segs = Vec::new();
                    if let Some(name_node) = node.child_by_field_name("name") {
                        collect_ts_ns_segments_into(name_node, source, &mut segs);
                    }
                    if !segs.is_empty() {
                        let cid = cid_stack.last().copied().unwrap_or(0);
                        let saved_len = ns_prefix.len();
                        events.push(Event::TruncateNs(saved_len));
                        let total = segs.len();
                        for (i, seg) in segs.iter().enumerate() {
                            ns_prefix.push(seg.clone());
                            let key = (cid, join_ns_path(&ns_prefix));
                            *block_counts.entry(key.clone()).or_insert(0) += 1;
                            if i + 1 < total {
                                let next_seg = segs[i + 1].clone();
                                raw_types
                                    .entry(key.clone())
                                    .or_default()
                                    .insert(next_seg.clone(), true);
                                raw_values.entry(key).or_default().insert(next_seg, true);
                            } else if let Some(body) = ast::find_child(node, &["statement_block"]) {
                                let types_entry = raw_types.entry(key.clone()).or_default();
                                let values_entry = raw_values.entry(key).or_default();
                                for ch in ast::children(body) {
                                    if ch.kind() == "export_statement" {
                                        collect_ts_ns_exported_stmt(
                                            ch,
                                            source,
                                            types_entry,
                                            values_entry,
                                        );
                                    }
                                }
                            }
                        }
                    }
                    push_children(node, &mut events);
                }
                _ => push_children(node, &mut events),
            },
        }
    }

    finalize_reopened_ns_maps(block_counts, raw_types, raw_values)
}

#[derive(Clone)]
struct TsNsMemberScope {
    full_name: String,
    stripped_name: String,
    ns_container_id: usize,
    ns_body_id: usize,
    is_exported: bool,
    is_type: bool,
    is_value: bool,
}

fn decode_enclosing_ns(val: Option<Value>) -> Vec<(String, usize, usize)> {
    let Some(Value::Array(items)) = val else {
        return Vec::new();
    };
    let mut out = Vec::with_capacity(items.len());
    for item in items {
        if let Value::Array(mut parts) = item
            && parts.len() == 3
            && let (Some(bid), Some(cid), Value::String(path)) = (
                parts.pop().and_then(|v| v.as_u64()),
                parts.pop().and_then(|v| v.as_u64()),
                parts.swap_remove(0),
            )
        {
            out.push((
                path,
                usize::try_from(cid).unwrap_or(0),
                usize::try_from(bid).unwrap_or(0),
            ));
        }
    }
    out
}

fn lookup_ns_member_scope_at_path<'a>(
    ns_locals: &'a HashMap<String, Vec<TsNsMemberScope>>,
    enclosing_ns: &[(String, usize, usize)],
    ns_path: &str,
    raw: &str,
    want_type: bool,
) -> Option<&'a TsNsMemberScope> {
    let (cid, bid) = enclosing_ns
        .iter()
        .rev()
        .find(|(scope_path, _, _)| scope_path == ns_path)
        .map(|(_, cid, bid)| (*cid, *bid))?;
    let cand = if ns_path.is_empty() {
        raw.to_owned()
    } else {
        format!("{ns_path}.{raw}")
    };
    let entries = ns_locals.get(&cand)?;
    let kind_ok = |e: &&TsNsMemberScope| if want_type { e.is_type } else { e.is_value };
    if bid != 0
        && let Some(hit) = entries.iter().find(|e| {
            kind_ok(e) && e.ns_container_id == cid && !e.is_exported && e.ns_body_id == bid
        })
    {
        return Some(hit);
    }
    entries.iter().find(|e| {
        kind_ok(e)
            && e.ns_container_id == cid
            && (e.is_exported || (bid != 0 && e.ns_body_id == bid))
    })
}

fn lookup_ns_member_scope_in_scopes<'a>(
    ns_locals: &'a HashMap<String, Vec<TsNsMemberScope>>,
    enclosing_ns: &[(String, usize, usize)],
    raw: &str,
    want_type: bool,
) -> Option<&'a TsNsMemberScope> {
    for (ns_path, _, _) in enclosing_ns.iter().rev() {
        if let Some(hit) =
            lookup_ns_member_scope_at_path(ns_locals, enclosing_ns, ns_path, raw, want_type)
        {
            return Some(hit);
        }
    }
    None
}

fn lookup_ns_member_at_path(
    ns_locals: &HashMap<String, Vec<TsNsMemberScope>>,
    enclosing_ns: &[(String, usize, usize)],
    ns_path: &str,
    raw: &str,
) -> Option<String> {
    lookup_ns_member_scope_at_path(ns_locals, enclosing_ns, ns_path, raw, false)
        .filter(|e| !e.full_name.is_empty())
        .map(|e| e.full_name.clone())
}

fn lookup_ns_member_in_scopes(
    ns_locals: &HashMap<String, Vec<TsNsMemberScope>>,
    enclosing_ns: &[(String, usize, usize)],
    raw: &str,
) -> Option<String> {
    lookup_ns_member_scope_in_scopes(ns_locals, enclosing_ns, raw, false)
        .filter(|e| !e.full_name.is_empty())
        .map(|e| e.full_name.clone())
}

fn collect_stmt_local_types(
    stmt: tree_sitter::Node<'_>,
    source: &Source,
    out: &mut HashMap<String, bool>,
) {
    match stmt.kind() {
        "class_declaration"
        | "abstract_class_declaration"
        | "interface_declaration"
        | "type_alias_declaration" => {
            if let Some(id) = ast::find_child(stmt, &["type_identifier", "identifier"]) {
                let nm = ast::text(source, id);
                if !nm.is_empty() {
                    out.insert(nm.to_owned(), true);
                }
            }
        }
        "enum_declaration" => {
            if let Some(id) = stmt
                .child_by_field_name("name")
                .or_else(|| ast::find_child(stmt, &["identifier"]))
            {
                let nm = ast::text(source, id);
                if !nm.is_empty() {
                    out.insert(nm.to_owned(), true);
                }
            }
        }
        "import_alias" => {
            if let Some(id) = ast::find_child(stmt, &["identifier", "type_identifier"]) {
                let nm = ast::text(source, id);
                if !nm.is_empty() {
                    out.insert(nm.to_owned(), true);
                }
            }
        }
        "import_statement" => {
            for ch in ast::children(stmt) {
                if ch.kind() == "import_alias" {
                    collect_stmt_local_types(ch, source, out);
                }
            }
        }
        "internal_module" | "module" if stmt.is_named() => {
            if let Some(name_node) = stmt.child_by_field_name("name")
                && let Some(root) = leftmost_nested_ident(name_node, source)
            {
                out.insert(root.to_owned(), true);
            }
        }
        "export_statement" => {
            for ch in ast::children(stmt) {
                if ch.is_named() {
                    collect_stmt_local_types(ch, source, out);
                }
            }
        }
        "ambient_declaration" => {
            if !is_declare_global(stmt) {
                for ch in ast::children(stmt) {
                    if ch.is_named() {
                        collect_stmt_local_types(ch, source, out);
                    }
                }
            }
        }
        "expression_statement" => {
            for ch in ast::children(stmt) {
                if matches!(ch.kind(), "internal_module" | "module") && ch.is_named() {
                    collect_stmt_local_types(ch, source, out);
                }
            }
        }
        _ => {}
    }
}

pub(in crate::typescript) fn collect_ts_local_type_frame(
    container: tree_sitter::Node<'_>,
    source: &Source,
) -> TsTypeScopeFrame {
    let mut frame = TsTypeScopeFrame::default();
    if container.kind() == "switch_body" {
        for arm in ast::children(container) {
            if matches!(arm.kind(), "switch_case" | "switch_default") {
                for ch in ast::children(arm) {
                    collect_stmt_local_types(ch, source, &mut frame.local_types);
                }
            }
        }
    } else {
        for ch in ast::children(container) {
            collect_stmt_local_types(ch, source, &mut frame.local_types);
        }
    }
    frame
}

pub(in crate::typescript) fn is_error_recovered_module_block(node: tree_sitter::Node<'_>) -> bool {
    if node.kind() != "statement_block" {
        return false;
    }
    if let Some(parent) = node.parent() {
        if matches!(
            parent.kind(),
            "internal_module" | "module" | "ambient_declaration"
        ) {
            return false;
        }
        if matches!(
            parent.kind(),
            "ERROR"
                | "interface_declaration"
                | "interface_body"
                | "object_type"
                | "type_alias_declaration"
                | "call_signature"
                | "method_signature"
                | "construct_signature"
        ) {
            return true;
        }
    } else {
        return true;
    }
    ast::children(node)
        .into_iter()
        .any(|c| matches!(c.kind(), "export_statement" | "import_statement"))
}

pub(in crate::typescript) fn ts_function_type_return(
    node: tree_sitter::Node<'_>,
    source: &Source,
    scopes: &TsBlockedTypeScopes,
) -> (Option<String>, Option<String>) {
    let Some(ty) = ts_unwrap_non_nullish_type(node, source) else {
        return (None, None);
    };
    if ty.kind() != "function_type" {
        return (None, None);
    }
    let own = collect_ts_type_param_frame(ty, source);
    if own.poison_all {
        return (None, None);
    }
    let ret = ty.child_by_field_name("return_type").or_else(|| {
        ast::children(ty)
            .into_iter()
            .rfind(|c| c.is_named() && !matches!(c.kind(), "formal_parameters" | "type_parameters"))
    });
    match ret {
        Some(r) => (
            ts_single_named_type(r, source, scopes).filter(|n| !own.names.contains_key(n)),
            ts_awaited_single_named_type(r, source, scopes).filter(|n| !own.names.contains_key(n)),
        ),
        None => (None, None),
    }
}

pub(in crate::typescript) fn ts_nested_type_name(
    node: tree_sitter::Node<'_>,
    source: &Source,
) -> Option<String> {
    let mut parts = Vec::new();
    for ch in ast::children(node) {
        match ch.kind() {
            "identifier" | "type_identifier" => {
                let s = ast::text(source, ch);
                if !s.is_empty() {
                    parts.push(s.to_owned());
                }
            }
            "nested_type_identifier" => {
                if let Some(inner) = ts_nested_type_name(ch, source) {
                    parts.push(inner);
                }
            }
            _ => {}
        }
    }
    (!parts.is_empty()).then(|| parts.join("."))
}

fn collect_ts_union_arms<'n>(node: tree_sitter::Node<'n>, out: &mut Vec<tree_sitter::Node<'n>>) {
    for ch in ast::children(node) {
        if !ch.is_named() {
            continue;
        }
        if ch.kind() == "union_type" {
            collect_ts_union_arms(ch, out);
        } else {
            out.push(ch);
        }
    }
}

fn is_ts_nullish_type_node(node: tree_sitter::Node<'_>, source: &Source) -> bool {
    match node.kind() {
        "predefined_type" | "identifier" => {
            matches!(ast::text(source, node), "null" | "undefined" | "void")
        }
        "literal_type" => ast::children(node).into_iter().any(|c| {
            matches!(c.kind(), "null" | "undefined")
                || matches!(ast::text(source, c), "null" | "undefined")
        }),
        "parenthesized_type" => ast::children(node)
            .into_iter()
            .find(tree_sitter::Node::is_named)
            .is_some_and(|inner| is_ts_nullish_type_node(inner, source)),
        _ => false,
    }
}

pub(in crate::typescript) fn ts_single_named_type(
    node: tree_sitter::Node<'_>,
    source: &Source,
    scopes: &TsBlockedTypeScopes,
) -> Option<String> {
    match node.kind() {
        "type_annotation" => ast::children(node)
            .into_iter()
            .find(|c| c.kind() != ":")
            .and_then(|c| ts_single_named_type(c, source, scopes)),
        "parenthesized_type" => ast::children(node)
            .into_iter()
            .find(tree_sitter::Node::is_named)
            .and_then(|c| ts_single_named_type(c, source, scopes)),
        "readonly_type" => {
            let inner = ast::children(node)
                .into_iter()
                .find(|c| c.is_named() && c.kind() != "readonly")?;
            if matches!(inner.kind(), "array_type" | "tuple_type") {
                None
            } else {
                ts_single_named_type(inner, source, scopes)
            }
        }
        "union_type" => {
            let mut arms = Vec::new();
            collect_ts_union_arms(node, &mut arms);
            let non_nullish: Vec<_> = arms
                .into_iter()
                .filter(|a| !is_ts_nullish_type_node(*a, source))
                .collect();
            if let [only] = non_nullish[..] {
                ts_single_named_type(only, source, scopes)
            } else {
                None
            }
        }
        "generic_type" => ast::find_child(
            node,
            &["type_identifier", "nested_type_identifier", "identifier"],
        )
        .and_then(|b| ts_single_named_type(b, source, scopes)),
        "type_identifier" | "identifier" => {
            let s = ast::text(source, node);
            (!s.is_empty() && !is_ts_excluded_receiver_type(s) && !scopes.is_blocked(s))
                .then(|| s.to_owned())
        }
        "nested_type_identifier" => {
            if scopes.is_poisoned() {
                return None;
            }
            if let Some(root) = leftmost_nested_ident(node, source)
                && scopes.is_local_type_or_ns(root)
            {
                return None;
            }
            let joined = ts_nested_type_name(node, source)?;
            (!is_ts_excluded_receiver_type(&joined)).then_some(joined)
        }
        _ => None,
    }
}

pub(in crate::typescript) fn ts_unwrap_non_nullish_type<'n>(
    mut node: tree_sitter::Node<'n>,
    source: &Source,
) -> Option<tree_sitter::Node<'n>> {
    for _ in 0..8 {
        match node.kind() {
            "type_annotation" => {
                node = ast::children(node).into_iter().find(|c| c.kind() != ":")?;
            }
            "parenthesized_type" => {
                node = ast::children(node)
                    .into_iter()
                    .find(tree_sitter::Node::is_named)?;
            }
            "readonly_type" => {
                let inner = ast::children(node)
                    .into_iter()
                    .find(|c| c.is_named() && c.kind() != "readonly")?;
                if matches!(inner.kind(), "array_type" | "tuple_type") {
                    return None;
                }
                node = inner;
            }
            "union_type" => {
                let mut arms = Vec::new();
                collect_ts_union_arms(node, &mut arms);
                let non_nullish: Vec<_> = arms
                    .into_iter()
                    .filter(|a| !is_ts_nullish_type_node(*a, source))
                    .collect();
                if let [only] = non_nullish.as_slice() {
                    node = *only;
                } else {
                    return None;
                }
            }
            _ => return Some(node),
        }
    }
    Some(node)
}

fn ts_unwrap_container_type<'n>(
    mut node: tree_sitter::Node<'n>,
    source: &Source,
) -> Option<tree_sitter::Node<'n>> {
    for _ in 0..8 {
        match node.kind() {
            "type_annotation" => {
                node = ast::children(node).into_iter().find(|c| c.kind() != ":")?;
            }
            "parenthesized_type" => {
                node = ast::children(node)
                    .into_iter()
                    .find(tree_sitter::Node::is_named)?;
            }
            "readonly_type" => {
                node = ast::children(node)
                    .into_iter()
                    .find(|c| c.is_named() && c.kind() != "readonly")?;
            }
            "union_type" => {
                let mut arms = Vec::new();
                collect_ts_union_arms(node, &mut arms);
                let non_nullish: Vec<_> = arms
                    .into_iter()
                    .filter(|a| !is_ts_nullish_type_node(*a, source))
                    .collect();
                if let [only] = non_nullish.as_slice() {
                    node = *only;
                } else {
                    return None;
                }
            }
            _ => return Some(node),
        }
    }
    Some(node)
}

pub(in crate::typescript) fn ts_iterable_element_type(
    node: tree_sitter::Node<'_>,
    source: &Source,
    scopes: &TsBlockedTypeScopes,
) -> Option<String> {
    let ty = ts_unwrap_container_type(node, source)?;
    match ty.kind() {
        "array_type" => ast::children(ty)
            .into_iter()
            .find(|c| c.is_named() && !matches!(c.kind(), "[" | "]"))
            .and_then(|elem| ts_single_named_type(elem, source, scopes)),
        "generic_type" => {
            let base = ast::find_child(ty, &["type_identifier"])?;
            if !matches!(
                ast::text(source, base),
                "Array"
                    | "ReadonlyArray"
                    | "Set"
                    | "ReadonlySet"
                    | "Iterable"
                    | "IterableIterator"
                    | "Generator"
            ) {
                return None;
            }
            let args = ast::find_child(ty, &["type_arguments"])?;
            let first = ast::children(args)
                .into_iter()
                .find(|c| c.is_named() && !matches!(c.kind(), "<" | ">" | ","))?;
            ts_single_named_type(first, source, scopes)
        }
        _ => None,
    }
}

pub(in crate::typescript) fn ts_map_value_type(
    node: tree_sitter::Node<'_>,
    source: &Source,
    scopes: &TsBlockedTypeScopes,
) -> Option<String> {
    let ty = ts_unwrap_container_type(node, source)?;
    if ty.kind() != "generic_type" {
        return None;
    }
    let base = ast::find_child(ty, &["type_identifier"])?;
    if !matches!(ast::text(source, base), "Map" | "ReadonlyMap") {
        return None;
    }
    let args = ast::find_child(ty, &["type_arguments"])?;
    let second = ast::children(args)
        .into_iter()
        .filter(|c| c.is_named() && !matches!(c.kind(), "<" | ">" | ","))
        .nth(1)?;
    ts_single_named_type(second, source, scopes)
}

pub(in crate::typescript) fn ts_awaited_single_named_type(
    node: tree_sitter::Node<'_>,
    source: &Source,
    scopes: &TsBlockedTypeScopes,
) -> Option<String> {
    match node.kind() {
        "type_annotation" => ast::children(node)
            .into_iter()
            .find(|c| c.kind() != ":")
            .and_then(|c| ts_awaited_single_named_type(c, source, scopes)),
        "parenthesized_type" => ast::children(node)
            .into_iter()
            .find(tree_sitter::Node::is_named)
            .and_then(|c| ts_awaited_single_named_type(c, source, scopes)),
        "union_type" => {
            let mut arms = Vec::new();
            collect_ts_union_arms(node, &mut arms);
            let non_nullish: Vec<_> = arms
                .into_iter()
                .filter(|a| !is_ts_nullish_type_node(*a, source))
                .collect();
            if let [only] = non_nullish[..] {
                ts_awaited_single_named_type(only, source, scopes)
            } else {
                None
            }
        }
        "generic_type" => {
            let base = ast::find_child(node, &["type_identifier"])?;
            if ast::text(source, base) != "Promise" {
                return None;
            }
            let args = ast::find_child(node, &["type_arguments"])?;
            let first = ast::children(args)
                .into_iter()
                .find(|c| c.is_named() && !matches!(c.kind(), "<" | ">" | ","))?;
            ts_single_named_type(first, source, scopes)
        }
        _ => None,
    }
}

/// The TypeScript language parser.
#[derive(Debug, Default, Clone, Copy)]
pub struct TypeScriptParser;

/// Worker stack for the recursive walks. Python ran them under its own
/// recursion limit; a deeply nested file needs more than rayon's default.
const WORKER_STACK: usize = 64 * 1024 * 1024;

struct ParsedTsFile {
    result: ParseResult,
    exports_complete: bool,
    type_prop_types: HashMap<(String, String), String>,
    exported_iterable_elems: HashMap<String, String>,
    exported_map_values: HashMap<String, String>,
    fn_returns: HashMap<String, Option<String>>,
    fn_awaited_returns: HashMap<String, Option<String>>,
    fn_obj_returns: HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>,
    fn_awaited_obj_returns: HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>,
    ns_member_facts: Vec<symbols::TsNsMemberFact>,
    self_typed_interface_consts: HashMap<String, bool>,
}

impl ParsedTsFile {
    fn empty(result: ParseResult) -> Self {
        Self {
            result,
            exports_complete: false,
            type_prop_types: HashMap::new(),
            exported_iterable_elems: HashMap::new(),
            exported_map_values: HashMap::new(),
            fn_returns: HashMap::new(),
            fn_awaited_returns: HashMap::new(),
            fn_obj_returns: HashMap::new(),
            fn_awaited_obj_returns: HashMap::new(),
            ns_member_facts: Vec::new(),
            self_typed_interface_consts: HashMap::new(),
        }
    }
}

impl LanguageParser for TypeScriptParser {
    fn language(&self) -> &'static str {
        "typescript"
    }

    fn parse_sources(
        &self,
        files: &[String],
        sources: Sources<'_>,
    ) -> BTreeMap<String, ParseResult> {
        self.parse_with(files, sources, ParseOptions::default())
    }

    fn parse_with(
        &self,
        files: &[String],
        sources: Sources<'_>,
        options: ParseOptions,
    ) -> BTreeMap<String, ParseResult> {
        let parse_all = || -> Vec<ParsedTsFile> {
            files
                .par_iter()
                .map(|f| parse_path_facts(f, sources, options))
                .collect()
        };
        let parsed = match limits::on_worker_pool("TypeScript", WORKER_STACK, parse_all) {
            Ok(parsed) => parsed,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| {
                        (f.clone(), {
                            let mut result = ParseResult::new(f, "typescript");
                            result.errors.push(error.clone());
                            result
                        })
                    })
                    .collect();
            }
        };
        let mut results: Vec<ParseResult> = Vec::with_capacity(parsed.len());
        let mut exports_complete: Vec<bool> = Vec::with_capacity(parsed.len());
        let mut type_prop_types: Vec<HashMap<(String, String), String>> =
            Vec::with_capacity(parsed.len());
        let mut exported_iterable_elems: Vec<HashMap<String, String>> =
            Vec::with_capacity(parsed.len());
        let mut exported_map_values: Vec<HashMap<String, String>> =
            Vec::with_capacity(parsed.len());
        let mut fn_returns: Vec<HashMap<String, Option<String>>> = Vec::with_capacity(parsed.len());
        let mut fn_awaited_returns: Vec<HashMap<String, Option<String>>> =
            Vec::with_capacity(parsed.len());
        let mut fn_obj_returns: Vec<
            HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>,
        > = Vec::with_capacity(parsed.len());
        let mut fn_awaited_obj_returns: Vec<
            HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>,
        > = Vec::with_capacity(parsed.len());
        let mut ns_member_facts: Vec<Vec<symbols::TsNsMemberFact>> =
            Vec::with_capacity(parsed.len());
        let mut self_typed_interface_consts: Vec<HashMap<String, bool>> =
            Vec::with_capacity(parsed.len());
        for p in parsed {
            results.push(p.result);
            exports_complete.push(p.exports_complete);
            type_prop_types.push(p.type_prop_types);
            exported_iterable_elems.push(p.exported_iterable_elems);
            exported_map_values.push(p.exported_map_values);
            fn_returns.push(p.fn_returns);
            fn_awaited_returns.push(p.fn_awaited_returns);
            fn_obj_returns.push(p.fn_obj_returns);
            fn_awaited_obj_returns.push(p.fn_awaited_obj_returns);
            ns_member_facts.push(p.ns_member_facts);
            self_typed_interface_consts.push(p.self_typed_interface_consts);
        }
        resolve_cross_file(
            files,
            sources,
            &mut results,
            &exports_complete,
            &type_prop_types,
            &exported_iterable_elems,
            &exported_map_values,
            &fn_returns,
            &fn_awaited_returns,
            &fn_obj_returns,
            &fn_awaited_obj_returns,
            &ns_member_facts,
            &self_typed_interface_consts,
            options.enhanced_graph,
        );
        files.iter().cloned().zip(results).collect()
    }
}

/// Read and parse one file; a read failure is an `errors` entry, as the
/// Python `parse_file`'s exception handler records it.
fn parse_path_facts(path: &str, sources: Sources<'_>, options: ParseOptions) -> ParsedTsFile {
    match sources.read(path) {
        Ok(bytes) => {
            let source = Source::decode_with(&bytes, options.exact_offsets);
            limits::with_output_budget(|| parse_file_with_facts(path, &source, options))
                .unwrap_or_else(|error| {
                    let mut result = ParseResult::new(path, "typescript");
                    result.errors.push(error.to_owned());
                    ParsedTsFile::empty(result)
                })
        }
        Err(error) => {
            let mut result = ParseResult::new(path, "typescript");
            result.errors.push(format!("Parse error: {error}"));
            ParsedTsFile::empty(result)
        }
    }
}

/// `TypeScriptEnhancedParser.parse_file` for already-decoded text (`ParseOptions::default()`, test helper).
#[cfg(test)]
fn parse_file(path: &str, source: &Source, call_receivers: bool) -> ParseResult {
    let opts = ParseOptions {
        call_receivers,
        ..ParseOptions::default()
    };
    parse_file_with_facts(path, source, opts).result
}

/// `TypeScriptEnhancedParser.parse_file` for already-decoded text with full options.
fn parse_file_with_facts(path: &str, source: &Source, options: ParseOptions) -> ParsedTsFile {
    let mut result = ParseResult::new(path, "typescript");
    let language = if ast::is_tsx(path) {
        tree_sitter_typescript::LANGUAGE_TSX
    } else {
        tree_sitter_typescript::LANGUAGE_TYPESCRIPT
    };
    let mut parser = tree_sitter::Parser::new();
    if parser.set_language(&language.into()).is_err() {
        result
            .errors
            .push("Tree-sitter parser not available".to_owned());
        return ParsedTsFile::empty(result);
    }
    let Some(tree) = parser.parse(source.bytes(), None) else {
        result
            .errors
            .push("Failed to parse TypeScript file".to_owned());
        return ParsedTsFile::empty(result);
    };
    let root = tree.root_node();
    if limits::too_deep(root) {
        result
            .errors
            .push(format!("Parse error: {}", limits::RECURSION_ERROR));
        return ParsedTsFile::empty(result);
    }

    let reopened_ns = if options.enhanced_graph {
        collect_reopened_ns_maps(root, source)
    } else {
        TsReopenedNsMaps::default()
    };

    let mut symbol_walk =
        symbols::SymbolExtractor::new(source, path, options.enhanced_graph, &reopened_ns);
    symbol_walk.visit(root);
    let symbols = std::mem::take(&mut symbol_walk.symbols);
    let field_relationships = std::mem::take(&mut symbol_walk.relationships);
    let field_receiver_types = std::mem::take(&mut symbol_walk.field_receiver_types);
    let type_prop_types = std::mem::take(&mut symbol_walk.type_prop_types);
    let exported_iterable_elems = std::mem::take(&mut symbol_walk.exported_iterable_elems);
    let exported_map_values = std::mem::take(&mut symbol_walk.exported_map_values);
    let exports_complete = symbol_walk.exports_complete;
    let fn_returns = std::mem::take(&mut symbol_walk.fn_returns);
    let fn_awaited_returns = std::mem::take(&mut symbol_walk.fn_awaited_returns);
    let fn_obj_returns = std::mem::take(&mut symbol_walk.fn_obj_returns);
    let fn_awaited_obj_returns = std::mem::take(&mut symbol_walk.fn_awaited_obj_returns);
    let ns_member_facts = std::mem::take(&mut symbol_walk.ns_member_facts);
    let self_typed_interface_consts = std::mem::take(&mut symbol_walk.self_typed_interface_consts);
    let mut imported_names: HashMap<String, bool> = HashMap::new();
    if options.enhanced_graph {
        for rel in &field_relationships {
            if rel.relationship_type == RelationshipType::Imports
                && let Some(local) = rel
                    .annotations
                    .get("local_name")
                    .and_then(Value::as_str)
                    .filter(|s| !s.is_empty())
            {
                imported_names.insert(local.to_owned(), true);
            }
        }
    }

    let mut relationship_walk = relations::RelationshipExtractor::new(
        source,
        path,
        &symbols,
        options.enhanced_graph,
        field_receiver_types,
        type_prop_types.clone(),
        imported_names,
        &reopened_ns,
    );
    relationship_walk.call_receivers = options.call_receivers;
    relationship_walk.visit(root);
    let mut relationships = std::mem::take(&mut relationship_walk.relationships);
    relationships.extend(relations::defines_relationships(&symbols, path));
    relationships.extend(field_relationships);

    result.symbols = symbols;
    result.relationships = relationships;
    result.validate();
    let exports_complete = exports_complete && result.errors.is_empty();
    ParsedTsFile {
        result,
        exports_complete,
        type_prop_types,
        exported_iterable_elems,
        exported_map_values,
        fn_returns,
        fn_awaited_returns,
        fn_obj_returns,
        fn_awaited_obj_returns,
        ns_member_facts,
        self_typed_interface_consts,
    }
}

/// Passes 2 and 3 of `parse_multiple_files`. `results` is in the caller's
/// order; the registries are filled in that order so the last file to
/// register a name wins, as in Python.
#[allow(clippy::too_many_arguments)]
fn resolve_cross_file(
    files: &[String],
    sources: Sources<'_>,
    results: &mut [ParseResult],
    exports_complete: &[bool],
    type_prop_types: &[HashMap<(String, String), String>],
    exported_iterable_elems: &[HashMap<String, String>],
    exported_map_values: &[HashMap<String, String>],
    fn_returns: &[HashMap<String, Option<String>>],
    fn_awaited_returns: &[HashMap<String, Option<String>>],
    fn_obj_returns: &[HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>],
    fn_awaited_obj_returns: &[HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>],
    ns_member_facts: &[Vec<symbols::TsNsMemberFact>],
    self_typed_interface_consts: &[HashMap<String, bool>],
    enhanced_graph: bool,
) {
    #[derive(Default)]
    struct Registries<'r> {
        class: HashMap<&'r str, usize>,
        interface: HashMap<&'r str, usize>,
        function: HashMap<&'r str, usize>,
        type_alias: HashMap<&'r str, usize>,
        symbol: HashMap<&'r str, usize>,
    }
    if enhanced_graph {
        resolve_cross_file_enhanced(
            files,
            sources,
            results,
            exports_complete,
            type_prop_types,
            exported_iterable_elems,
            exported_map_values,
            fn_returns,
            fn_awaited_returns,
            fn_obj_returns,
            fn_awaited_obj_returns,
            ns_member_facts,
            self_typed_interface_consts,
        );
        return;
    }

    let mut registries = Registries::default();
    for (index, result) in results.iter().enumerate() {
        for symbol in &result.symbols {
            let registry = match symbol.symbol_type {
                SymbolType::Class => Some(&mut registries.class),
                SymbolType::Interface => Some(&mut registries.interface),
                SymbolType::Function | SymbolType::Method => Some(&mut registries.function),
                SymbolType::TypeAlias => Some(&mut registries.type_alias),
                SymbolType::Constant => None,
                _ => continue,
            };
            let full = symbol.full_name.as_deref().filter(|f| !f.is_empty());
            if let Some(registry) = registry {
                registry.insert(symbol.name.as_str(), index);
                if let Some(full) = full {
                    registry.insert(full, index);
                }
            }
            if let Some(full) = full {
                registries.symbol.insert(full, index);
            }
            registries.symbol.insert(symbol.name.as_str(), index);
        }
    }

    let lookup = |target: &str| -> Option<usize> {
        registries
            .class
            .get(target)
            .or_else(|| registries.interface.get(target))
            .or_else(|| registries.function.get(target))
            .or_else(|| registries.type_alias.get(target))
            .or_else(|| registries.symbol.get(target))
            .copied()
    };
    let resolved: Vec<Vec<Option<usize>>> = results
        .iter()
        .map(|result| {
            if result.symbols.is_empty() {
                return Vec::new();
            }
            result
                .relationships
                .iter()
                .map(|rel| {
                    matches!(
                        rel.relationship_type,
                        RelationshipType::Inheritance
                            | RelationshipType::Implementation
                            | RelationshipType::Calls
                            | RelationshipType::References
                            | RelationshipType::Creates
                            | RelationshipType::Imports
                    )
                    .then(|| lookup(&rel.target_symbol))
                    .flatten()
                })
                .collect()
        })
        .collect();
    let paths: Vec<String> = results.iter().map(|r| r.file_path.clone()).collect();
    for (result, targets) in results.iter_mut().zip(resolved) {
        for (rel, target) in result.relationships.iter_mut().zip(targets) {
            if let Some(target) = target
                && paths[target] != rel.source_file
            {
                rel.target_file = Some(paths[target].clone());
            }
        }
    }
}

#[derive(Clone)]
struct TsBarrelEdge {
    exported_name: String,
    local_name: String,
    source_file: Option<usize>,
    has_source_module: bool,
    is_wildcard: bool,
    is_namespace_reexport: bool,
}

#[derive(Clone)]
struct TsImportBinding {
    local_name: String,
    imported_name: String,
    is_namespace: bool,
    target_file: usize,
    resolved_symbol: String,
}

#[derive(Clone)]
enum TsExportRes {
    Found(usize, String),
    Namespace(usize),
    Ambiguous,
    Missing,
}

#[derive(Clone)]
enum TsBindingEntry {
    Resolved(TsImportBinding),
    Ambiguous,
}

#[allow(clippy::too_many_arguments, clippy::too_many_lines)]
fn resolve_ts_export_step(
    current: usize,
    sym_name: &str,
    hop: usize,
    file_exported_locals: &[HashMap<String, String>],
    file_locals: &[HashMap<String, String>],
    file_barrels: &[Vec<TsBarrelEdge>],
    file_exports_complete: &[bool],
    visited: &mut HashSet<(usize, String)>,
    saw_incomplete: &mut bool,
) -> TsExportRes {
    if !file_exports_complete[current] {
        *saw_incomplete = true;
    }
    if !visited.insert((current, sym_name.to_owned())) {
        return TsExportRes::Missing;
    }
    if sym_name != "default"
        && let Some(canon) = file_exported_locals[current].get(sym_name)
    {
        return TsExportRes::Found(current, canon.clone());
    }
    if sym_name == "default"
        && let Some(def_edge) = file_barrels[current]
            .iter()
            .find(|e| e.exported_name == "default" && !e.has_source_module)
    {
        if let Some(canon) = file_locals[current].get(&def_edge.local_name) {
            return TsExportRes::Found(current, canon.clone());
        }
        return TsExportRes::Found(current, def_edge.local_name.clone());
    }
    if let Some(local_edge) = file_barrels[current]
        .iter()
        .find(|e| e.exported_name == sym_name && !e.is_wildcard && !e.has_source_module)
    {
        if let Some(canon) = file_locals[current].get(&local_edge.local_name) {
            return TsExportRes::Found(current, canon.clone());
        }
        return TsExportRes::Found(current, local_edge.local_name.clone());
    }
    if hop >= MAX_BARREL_HOPS {
        *saw_incomplete = true;
        return TsExportRes::Missing;
    }
    if let Some(reexp) = file_barrels[current]
        .iter()
        .find(|e| e.exported_name == sym_name && !e.is_wildcard && e.has_source_module)
    {
        if reexp.is_namespace_reexport {
            if let Some(next_file) = reexp.source_file {
                return TsExportRes::Namespace(next_file);
            }
            *saw_incomplete = true;
            return TsExportRes::Missing;
        }
        if let Some(next_file) = reexp.source_file {
            return resolve_ts_export_step(
                next_file,
                &reexp.local_name,
                hop + 1,
                file_exported_locals,
                file_locals,
                file_barrels,
                file_exports_complete,
                visited,
                saw_incomplete,
            );
        }
        *saw_incomplete = true;
        return TsExportRes::Missing;
    }
    if sym_name != "default" {
        let mut found: Option<(usize, String)> = None;
        let mut seen_targets: HashSet<(usize, String)> = HashSet::new();
        for wild in file_barrels[current]
            .iter()
            .filter(|e| e.is_wildcard && e.has_source_module)
        {
            let Some(next_file) = wild.source_file else {
                *saw_incomplete = true;
                continue;
            };
            let mut branch_visited = visited.clone();
            match resolve_ts_export_step(
                next_file,
                sym_name,
                hop + 1,
                file_exported_locals,
                file_locals,
                file_barrels,
                file_exports_complete,
                &mut branch_visited,
                saw_incomplete,
            ) {
                TsExportRes::Ambiguous => return TsExportRes::Ambiguous,
                TsExportRes::Found(f, s) => {
                    if seen_targets.insert((f, s.clone())) {
                        if seen_targets.len() > 1 {
                            return TsExportRes::Ambiguous;
                        }
                        found = Some((f, s));
                    }
                }
                TsExportRes::Namespace(f) => {
                    if seen_targets.insert((f, "*".to_owned())) {
                        if seen_targets.len() > 1 {
                            return TsExportRes::Ambiguous;
                        }
                        found = Some((f, "*".to_owned()));
                    }
                }
                TsExportRes::Missing => {}
            }
        }
        if let Some((f, s)) = found {
            return if s == "*" {
                TsExportRes::Namespace(f)
            } else {
                TsExportRes::Found(f, s)
            };
        }
    }
    TsExportRes::Missing
}

#[allow(clippy::too_many_lines, clippy::too_many_arguments)]
fn resolve_cross_file_enhanced(
    files: &[String],
    sources: Sources<'_>,
    results: &mut [ParseResult],
    file_exports_complete: &[bool],
    type_prop_types: &[HashMap<(String, String), String>],
    exported_iterable_elems: &[HashMap<String, String>],
    exported_map_values: &[HashMap<String, String>],
    fn_returns: &[HashMap<String, Option<String>>],
    fn_awaited_returns: &[HashMap<String, Option<String>>],
    fn_obj_returns: &[HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>],
    fn_awaited_obj_returns: &[HashMap<String, Option<HashMap<String, symbols::TsRetPropSource>>>],
    ns_member_facts: &[Vec<symbols::TsNsMemberFact>],
    self_typed_interface_consts: &[HashMap<String, bool>],
) {
    let tsconfig_index = tsconfig::TsConfigIndex::discover(files, sources);
    let file_to_idx: HashMap<&str, usize> = files
        .iter()
        .enumerate()
        .map(|(i, p)| (p.as_str(), i))
        .collect();

    // Per-file local declared symbol map + lexical-only map + type-only map + container map + exported symbol map + barrel re-exports
    let mut file_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_full_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut type_owner_stripped: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_ns_member_full_names: Vec<HashMap<String, bool>> =
        vec![HashMap::new(); files.len()];
    let mut file_ns_lexical_locals: Vec<HashMap<String, Vec<TsNsMemberScope>>> =
        vec![HashMap::new(); files.len()];
    let mut file_non_ns_lexical_locals: Vec<HashMap<String, String>> =
        vec![HashMap::new(); files.len()];
    let mut file_nested_containers: Vec<HashMap<String, bool>> = vec![HashMap::new(); files.len()];
    let mut file_nested_bare_targets: Vec<HashMap<String, bool>> =
        vec![HashMap::new(); files.len()];
    let mut file_type_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_non_static_class_members: Vec<HashMap<String, bool>> =
        vec![HashMap::new(); files.len()];
    let mut file_static_or_ns_members: Vec<HashMap<String, bool>> =
        vec![HashMap::new(); files.len()];
    let mut file_top_classes_or_enums: Vec<HashMap<String, bool>> =
        vec![HashMap::new(); files.len()];
    let mut file_top_value_fallbacks: Vec<HashMap<String, bool>> =
        vec![HashMap::new(); files.len()];
    let mut file_exported_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_barrels: Vec<Vec<TsBarrelEdge>> = vec![Vec::new(); files.len()];
    for (idx, (path, result)) in files.iter().zip(results.iter()).enumerate() {
        let fstem = ast::stem(path);
        let stem_prefix = format!("{fstem}.");
        for fact in &ns_member_facts[idx] {
            if fact.is_value && !fact.full_name.is_empty() {
                file_ns_member_full_names[idx].insert(fact.full_name.clone(), true);
            }
            file_ns_lexical_locals[idx]
                .entry(fact.stripped_name.clone())
                .or_default()
                .push(TsNsMemberScope {
                    full_name: fact.full_name.clone(),
                    stripped_name: fact.stripped_name.clone(),
                    ns_container_id: fact.ns_container_id,
                    ns_body_id: fact.ns_body_id,
                    is_exported: fact.is_exported,
                    is_type: fact.is_type,
                    is_value: fact.is_value,
                });
        }
        let mut namespace_full_names: HashMap<&str, bool> = HashMap::new();
        let mut class_full_names: HashMap<&str, bool> = HashMap::new();
        let mut enum_full_names: HashMap<&str, bool> = HashMap::new();
        let mut interface_full_names: HashMap<&str, bool> = HashMap::new();
        for sym in &result.symbols {
            let Some(full) = sym.full_name.as_deref() else {
                continue;
            };
            match sym.symbol_type {
                SymbolType::Namespace => {
                    namespace_full_names.insert(full, true);
                }
                SymbolType::Class => {
                    class_full_names.insert(full, true);
                }
                SymbolType::Enum => {
                    enum_full_names.insert(full, true);
                }
                SymbolType::Interface => {
                    interface_full_names.insert(full, true);
                }
                _ => {}
            }
        }
        for sym in &result.symbols {
            if matches!(sym.symbol_type, SymbolType::Module | SymbolType::Parameter) {
                continue;
            }
            let full = sym
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
                .unwrap_or(&sym.name);
            let stripped = full.strip_prefix(&stem_prefix).unwrap_or(full).to_owned();
            let is_anon_cb = sym
                .metadata
                .get("anonymous_callback")
                .and_then(Value::as_bool)
                == Some(true);
            let is_member_sym = matches!(
                sym.symbol_type,
                SymbolType::Method
                    | SymbolType::Field
                    | SymbolType::Property
                    | SymbolType::Constructor
                    | SymbolType::Namespace
            );
            let is_top_decl = (sym.parent_symbol.as_deref() == Some(fstem.as_str())
                || sym.parent_symbol.is_none())
                && !is_member_sym
                && !is_anon_cb;
            let is_ns_member = file_ns_member_full_names[idx].contains_key(full);
            let is_ns_member_fn = is_ns_member
                || (sym.symbol_type == SymbolType::Method
                    && !class_full_names.contains_key(sym.parent_symbol.as_deref().unwrap_or(""))
                    && sym
                        .parent_symbol
                        .as_deref()
                        .is_some_and(|p| namespace_full_names.contains_key(p)));
            let is_lexical_sym = (!is_member_sym || is_ns_member_fn) && !is_anon_cb;
            let is_type_sym = matches!(
                sym.symbol_type,
                SymbolType::Class
                    | SymbolType::Interface
                    | SymbolType::TypeAlias
                    | SymbolType::Enum
            );
            let is_exported = sym
                .metadata
                .get("is_exported")
                .and_then(Value::as_bool)
                .unwrap_or(false);
            if !is_top_decl
                && !is_anon_cb
                && sym
                    .parent_symbol
                    .as_deref()
                    .is_some_and(|p| p != fstem.as_str())
            {
                if matches!(
                    sym.symbol_type,
                    SymbolType::Class | SymbolType::Enum | SymbolType::Namespace
                ) {
                    file_nested_containers[idx].insert(sym.name.clone(), true);
                }
                if is_lexical_sym {
                    file_nested_bare_targets[idx].insert(sym.name.clone(), true);
                }
            }
            if is_top_decl {
                file_locals[idx]
                    .entry(sym.name.clone())
                    .or_insert_with(|| full.to_owned());
                if !is_ns_member {
                    file_non_ns_lexical_locals[idx]
                        .entry(sym.name.clone())
                        .or_insert_with(|| full.to_owned());
                }
                if matches!(sym.symbol_type, SymbolType::Class | SymbolType::Enum) {
                    file_top_classes_or_enums[idx].insert(sym.name.clone(), true);
                } else if !is_type_sym {
                    file_top_value_fallbacks[idx].insert(sym.name.clone(), true);
                }
                if is_type_sym {
                    file_type_locals[idx]
                        .entry(sym.name.clone())
                        .or_insert_with(|| full.to_owned());
                }
                if is_exported {
                    file_exported_locals[idx]
                        .entry(sym.name.clone())
                        .or_insert_with(|| full.to_owned());
                }
            } else if sym.symbol_type == SymbolType::Namespace
                && (sym.parent_symbol.as_deref() == Some(fstem.as_str())
                    || sym.parent_symbol.is_none())
            {
                file_top_value_fallbacks[idx].insert(sym.name.clone(), true);
            }
            if is_ns_member {
                file_static_or_ns_members[idx].insert(stripped.clone(), true);
                file_static_or_ns_members[idx].insert(full.to_owned(), true);
            }
            if matches!(
                sym.symbol_type,
                SymbolType::Method
                    | SymbolType::Field
                    | SymbolType::Property
                    | SymbolType::Constructor
            ) && let Some(parent) = sym.parent_symbol.as_deref()
            {
                if is_ns_member_fn || enum_full_names.contains_key(parent) {
                    file_static_or_ns_members[idx].insert(stripped.clone(), true);
                    file_static_or_ns_members[idx].insert(full.to_owned(), true);
                } else if class_full_names.contains_key(parent) {
                    if sym.is_static {
                        file_static_or_ns_members[idx].insert(stripped.clone(), true);
                        file_static_or_ns_members[idx].insert(full.to_owned(), true);
                    } else {
                        file_non_static_class_members[idx].insert(stripped.clone(), true);
                        file_non_static_class_members[idx].insert(full.to_owned(), true);
                    }
                } else if interface_full_names.contains_key(parent) {
                    if sym.is_abstract || sym.symbol_type == SymbolType::Property {
                        if self_typed_interface_consts[idx].contains_key(parent) {
                            file_static_or_ns_members[idx].insert(stripped.clone(), true);
                            file_static_or_ns_members[idx].insert(full.to_owned(), true);
                        } else {
                            file_non_static_class_members[idx].insert(stripped.clone(), true);
                            file_non_static_class_members[idx].insert(full.to_owned(), true);
                        }
                    } else {
                        file_static_or_ns_members[idx].insert(stripped.clone(), true);
                        file_static_or_ns_members[idx].insert(full.to_owned(), true);
                    }
                }
            }
            if matches!(sym.symbol_type, SymbolType::Class | SymbolType::Interface) {
                type_owner_stripped[idx].insert(full.to_owned(), stripped.clone());
            }
            file_full_locals[idx]
                .entry(full.to_owned())
                .or_insert_with(|| full.to_owned());
            file_locals[idx]
                .entry(stripped.clone())
                .or_insert_with(|| full.to_owned());
            if is_lexical_sym && !is_ns_member {
                file_non_ns_lexical_locals[idx]
                    .entry(stripped.clone())
                    .or_insert_with(|| full.to_owned());
            }
            if is_type_sym {
                file_type_locals[idx]
                    .entry(stripped.clone())
                    .or_insert_with(|| full.to_owned());
            }
            if is_exported {
                file_exported_locals[idx]
                    .entry(stripped)
                    .or_insert_with(|| full.to_owned());
            }
        }
        for rel in &result.relationships {
            if rel.relationship_type == RelationshipType::Exports {
                let src_mod = rel.annotations.get("source_module").and_then(Value::as_str);
                let src_file = src_mod.and_then(|s| {
                    tsconfig::resolve_module_specifier_with_config(
                        path,
                        s,
                        &file_to_idx,
                        tsconfig_index.for_file(idx),
                    )
                });
                let has_source_module = src_mod.is_some();
                let is_wildcard = rel
                    .annotations
                    .get("is_wildcard")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                let is_namespace_reexport = rel
                    .annotations
                    .get("is_namespace_reexport")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                let exported_name = rel
                    .annotations
                    .get("exported_name")
                    .and_then(Value::as_str)
                    .unwrap_or(&rel.target_symbol)
                    .to_owned();
                let local_name = rel
                    .annotations
                    .get("local_name")
                    .and_then(Value::as_str)
                    .unwrap_or(&exported_name)
                    .to_owned();
                if !has_source_module && !is_wildcard {
                    let canon = file_locals[idx]
                        .get(&local_name)
                        .cloned()
                        .unwrap_or_else(|| local_name.clone());
                    file_exported_locals[idx]
                        .entry(exported_name.clone())
                        .or_insert(canon);
                }
                file_barrels[idx].push(TsBarrelEdge {
                    exported_name,
                    local_name,
                    source_file: src_file,
                    has_source_module,
                    is_wildcard,
                    is_namespace_reexport,
                });
            }
        }
    }

    let resolve_export = |start_file: usize, wanted: &str| -> (TsExportRes, bool) {
        let mut visited = HashSet::new();
        let mut saw_incomplete = false;
        let res = resolve_ts_export_step(
            start_file,
            wanted,
            0,
            &file_exported_locals,
            &file_locals,
            &file_barrels,
            file_exports_complete,
            &mut visited,
            &mut saw_incomplete,
        );
        (res, saw_incomplete)
    };

    // Resolve per-file `Imports` + collect import bindings
    let mut per_file_bindings: Vec<HashMap<String, TsBindingEntry>> =
        vec![HashMap::new(); files.len()];
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let cfg = tsconfig_index.for_file(idx);
        for rel in &mut result.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            let Some(spec) = rel
                .annotations
                .get("source_module")
                .and_then(Value::as_str)
                .map(str::to_owned)
            else {
                continue;
            };
            let kind = tsconfig::classify_specifier(&spec, cfg);
            rel.annotations.insert(
                "specifier_kind".to_owned(),
                Value::String(kind.as_str().to_owned()),
            );
            let import_type = rel
                .annotations
                .get("import_type")
                .and_then(Value::as_str)
                .unwrap_or("named")
                .to_owned();
            let Some(init_file) =
                tsconfig::resolve_module_specifier_with_config(path, &spec, &file_to_idx, cfg)
            else {
                continue;
            };
            if init_file != idx {
                rel.annotations.insert(
                    "module_file".to_owned(),
                    Value::String(files[init_file].clone()),
                );
            }
            if import_type == "side_effect" {
                if init_file != idx {
                    rel.target_file = Some(files[init_file].clone());
                }
                continue;
            }
            let imported_name = rel
                .annotations
                .get("imported_name")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_owned();
            let local_name = rel
                .annotations
                .get("local_name")
                .and_then(Value::as_str)
                .unwrap_or(&imported_name)
                .to_owned();
            if import_type == "namespace" {
                if init_file != idx {
                    rel.target_file = Some(files[init_file].clone());
                }
                per_file_bindings[idx].insert(
                    local_name.clone(),
                    TsBindingEntry::Resolved(TsImportBinding {
                        local_name: local_name.clone(),
                        imported_name,
                        is_namespace: true,
                        target_file: init_file,
                        resolved_symbol: local_name,
                    }),
                );
            } else {
                let (res, saw_incomplete) = resolve_export(init_file, &imported_name);
                match res {
                    TsExportRes::Found(final_file, resolved_sym) => {
                        if final_file != idx {
                            rel.target_file = Some(files[final_file].clone());
                        }
                        per_file_bindings[idx].insert(
                            local_name.clone(),
                            TsBindingEntry::Resolved(TsImportBinding {
                                local_name,
                                imported_name,
                                is_namespace: false,
                                target_file: final_file,
                                resolved_symbol: resolved_sym,
                            }),
                        );
                    }
                    TsExportRes::Namespace(final_file) => {
                        if final_file != idx {
                            rel.target_file = Some(files[final_file].clone());
                        }
                        per_file_bindings[idx].insert(
                            local_name.clone(),
                            TsBindingEntry::Resolved(TsImportBinding {
                                local_name: local_name.clone(),
                                imported_name,
                                is_namespace: true,
                                target_file: final_file,
                                resolved_symbol: local_name,
                            }),
                        );
                    }
                    TsExportRes::Ambiguous => {
                        rel.annotations
                            .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        per_file_bindings[idx].insert(local_name, TsBindingEntry::Ambiguous);
                    }
                    TsExportRes::Missing => {
                        if !saw_incomplete {
                            rel.annotations
                                .insert("unexported".to_owned(), Value::Bool(true));
                        }
                    }
                }
            }
        }
    }

    // Resolve Inheritance / Implementation / References / Creates / Composition / Aggregation first
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let bindings = &per_file_bindings[idx];
        let locals = &file_locals[idx];
        let lexical_locals = &file_non_ns_lexical_locals[idx];
        let ns_lexical_locals = &file_ns_lexical_locals[idx];
        let type_locals = &file_type_locals[idx];
        let fstem = ast::stem(path);
        let stem_prefix = format!("{fstem}.");
        for rel in &mut result.relationships {
            if !matches!(
                rel.relationship_type,
                RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::References
                    | RelationshipType::Creates
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
            ) {
                continue;
            }
            let enclosing_ns = decode_enclosing_ns(rel.annotations.remove("_enclosing_ns"));
            let _this_in_static = rel.annotations.remove("_this_in_static").is_some();
            let shadowed_root = rel.annotations.remove("_shadowed_root").is_some();
            if rel.annotations.get("local").and_then(Value::as_bool) == Some(true) || shadowed_root
            {
                if shadowed_root {
                    rel.annotations
                        .insert("local".to_owned(), Value::Bool(true));
                }
                rel.target_file = None;
                continue;
            }
            let type_only_rel = matches!(
                rel.relationship_type,
                RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
            );
            let same_file_map = if type_only_rel { type_locals } else { locals };
            let raw = rel.target_symbol.as_str();
            if let Some((head, tail)) = raw.split_once('.') {
                if !enclosing_ns.is_empty()
                    && let Some(ns_hit) = lookup_ns_member_scope_in_scopes(
                        ns_lexical_locals,
                        &enclosing_ns,
                        head,
                        type_only_rel,
                    )
                {
                    if ns_hit.full_name.is_empty() {
                        rel.annotations
                            .insert("local".to_owned(), Value::Bool(true));
                    } else {
                        let ns_raw = format!("{}.{tail}", ns_hit.stripped_name);
                        if let Some(canon) = same_file_map.get(&ns_raw) {
                            rel.target_symbol.clone_from(canon);
                        } else {
                            rel.annotations
                                .insert("local".to_owned(), Value::Bool(true));
                        }
                    }
                } else {
                    match bindings.get(head) {
                        Some(TsBindingEntry::Resolved(binding)) => {
                            if binding.is_namespace {
                                let (res, saw_incomplete) =
                                    resolve_export(binding.target_file, tail);
                                match res {
                                    TsExportRes::Found(tgt_file, resolved_sym) => {
                                        if tgt_file != idx {
                                            rel.target_file = Some(files[tgt_file].clone());
                                        }
                                        rel.target_symbol = resolved_sym;
                                    }
                                    TsExportRes::Namespace(tgt_file) => {
                                        if tgt_file != idx {
                                            rel.target_file = Some(files[tgt_file].clone());
                                        }
                                    }
                                    TsExportRes::Ambiguous => {
                                        rel.annotations.insert(
                                            "ambiguous_reexport".to_owned(),
                                            Value::Bool(true),
                                        );
                                    }
                                    TsExportRes::Missing => {
                                        if !saw_incomplete {
                                            rel.annotations
                                                .insert("unexported".to_owned(), Value::Bool(true));
                                        }
                                    }
                                }
                            } else {
                                if binding.target_file != idx {
                                    rel.target_file = Some(files[binding.target_file].clone());
                                }
                                let base_name = if binding.imported_name == "default" {
                                    binding
                                        .resolved_symbol
                                        .rsplit('.')
                                        .next()
                                        .unwrap_or(&binding.local_name)
                                } else {
                                    binding.imported_name.as_str()
                                };
                                let cand = format!("{base_name}.{tail}");
                                let tgt_map = if type_only_rel {
                                    &file_type_locals[binding.target_file]
                                } else {
                                    &file_locals[binding.target_file]
                                };
                                if let Some(canon) = tgt_map.get(&cand) {
                                    rel.target_symbol.clone_from(canon);
                                } else {
                                    rel.target_symbol = cand;
                                }
                            }
                        }
                        Some(TsBindingEntry::Ambiguous) => {
                            rel.annotations
                                .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        }
                        None => {
                            if let Some(canon) = same_file_map.get(raw) {
                                rel.target_symbol.clone_from(canon);
                            }
                        }
                    }
                }
            } else {
                let scoped_hit = if type_only_rel {
                    None
                } else {
                    let src_scope = if rel.source_symbol == fstem {
                        ""
                    } else {
                        rel.source_symbol
                            .strip_prefix(&stem_prefix)
                            .unwrap_or(rel.source_symbol.as_str())
                    };
                    let mut hit: Option<String> = None;
                    let mut cur = src_scope;
                    while !cur.is_empty() {
                        let cand = format!("{cur}.{raw}");
                        if let Some(canon) = lexical_locals.get(&cand) {
                            hit = Some(canon.clone());
                            break;
                        }
                        if let Some(ns_hit) =
                            lookup_ns_member_at_path(ns_lexical_locals, &enclosing_ns, cur, raw)
                        {
                            hit = Some(ns_hit);
                            break;
                        }
                        cur = cur.rsplit_once('.').map_or("", |(p, _)| p);
                    }
                    hit.or_else(|| {
                        lookup_ns_member_in_scopes(ns_lexical_locals, &enclosing_ns, raw)
                    })
                };
                if let Some(canon) = scoped_hit {
                    rel.target_symbol = canon;
                } else if !enclosing_ns.is_empty()
                    && !type_only_rel
                    && lookup_ns_member_scope_in_scopes(
                        ns_lexical_locals,
                        &enclosing_ns,
                        raw,
                        false,
                    )
                    .is_some_and(|hit| hit.full_name.is_empty())
                {
                    rel.annotations
                        .insert("local".to_owned(), Value::Bool(true));
                } else {
                    match bindings.get(raw) {
                        Some(TsBindingEntry::Resolved(binding)) => {
                            if binding.target_file != idx {
                                rel.target_file = Some(files[binding.target_file].clone());
                            }
                            if !binding.resolved_symbol.is_empty()
                                && binding.resolved_symbol != "default"
                            {
                                rel.target_symbol.clone_from(&binding.resolved_symbol);
                            }
                        }
                        Some(TsBindingEntry::Ambiguous) => {
                            rel.annotations
                                .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        }
                        None => {
                            let bare_map = if type_only_rel {
                                type_locals
                            } else {
                                lexical_locals
                            };
                            if let Some(canon) = bare_map.get(raw) {
                                rel.target_symbol.clone_from(canon);
                            }
                        }
                    }
                }
            }
        }
    }

    // Build method & inheritance indices plus unique sync/awaited return maps for PB5 & PB8
    let mut class_methods: HashMap<(usize, String, String), String> = HashMap::new();
    let mut class_bases: HashMap<(usize, String), Vec<(usize, String)>> = HashMap::new();
    let mut all_type_props: HashMap<(usize, String, String), String> = HashMap::new();
    let mut ret_sync_map: HashMap<(usize, String), Option<String>> = HashMap::new();
    let mut ret_await_map: HashMap<(usize, String), Option<String>> = HashMap::new();
    let mut obj_ret_sync_map: HashMap<
        (usize, String),
        Option<HashMap<String, symbols::TsRetPropSource>>,
    > = HashMap::new();
    let mut obj_ret_await_map: HashMap<
        (usize, String),
        Option<HashMap<String, symbols::TsRetPropSource>>,
    > = HashMap::new();
    for (idx, (path, result)) in files.iter().zip(results.iter()).enumerate() {
        let fstem = ast::stem(path);
        let stem_prefix = format!("{fstem}.");
        for ((owner, prop), prop_ty) in &type_prop_types[idx] {
            all_type_props.insert((idx, owner.clone(), prop.clone()), prop_ty.clone());
        }
        let mut declared_type_owners: HashMap<&str, (bool, &str)> = HashMap::new();
        for sym in &result.symbols {
            if matches!(sym.symbol_type, SymbolType::Class | SymbolType::Interface) {
                let is_top = sym.parent_symbol.as_deref() == Some(fstem.as_str())
                    || sym.parent_symbol.is_none();
                let full_key = sym.full_name.as_deref().unwrap_or(sym.name.as_str());
                let owner_stripped = type_owner_stripped[idx]
                    .get(full_key)
                    .map_or(sym.name.as_str(), String::as_str);
                declared_type_owners.insert(full_key, (is_top, owner_stripped));
            }
        }
        let mut class_method_is_top: HashMap<(String, String), bool> = HashMap::new();
        for sym in &result.symbols {
            if sym.symbol_type == SymbolType::Method
                && let Some(parent) = sym.parent_symbol.as_deref()
                && let Some(&(is_top_owner, parent_stripped)) = declared_type_owners.get(parent)
            {
                let owner_short = parent.rsplit('.').next().unwrap_or(parent);
                let full_sym = sym
                    .full_name
                    .as_deref()
                    .filter(|f| !f.is_empty())
                    .unwrap_or(&sym.name);
                if !parent_stripped.is_empty() && parent_stripped != owner_short {
                    class_methods
                        .entry((idx, parent_stripped.to_owned(), sym.name.clone()))
                        .or_insert_with(|| full_sym.to_owned());
                }
                if !owner_short.is_empty() {
                    let key = (idx, owner_short.to_owned(), sym.name.clone());
                    let top_key = (owner_short.to_owned(), sym.name.clone());
                    if is_top_owner && !class_method_is_top.get(&top_key).copied().unwrap_or(false)
                    {
                        class_methods.insert(key, full_sym.to_owned());
                        class_method_is_top.insert(top_key, true);
                    } else if let std::collections::hash_map::Entry::Vacant(e) =
                        class_methods.entry(key)
                    {
                        e.insert(full_sym.to_owned());
                        class_method_is_top.insert(top_key, is_top_owner);
                    }
                }
            }
        }
        for (items, map) in [
            (&fn_returns[idx], &mut ret_sync_map),
            (&fn_awaited_returns[idx], &mut ret_await_map),
        ] {
            for (full, ret_opt) in items {
                for key in [
                    full.as_str(),
                    full.strip_prefix(&stem_prefix).unwrap_or(full),
                ] {
                    map.entry((idx, key.to_owned()))
                        .and_modify(|e| {
                            if e.as_ref() != ret_opt.as_ref() {
                                *e = None;
                            }
                        })
                        .or_insert_with(|| ret_opt.clone());
                }
            }
        }
        for (items, map) in [
            (&fn_obj_returns[idx], &mut obj_ret_sync_map),
            (&fn_awaited_obj_returns[idx], &mut obj_ret_await_map),
        ] {
            for (full, ret_opt) in items {
                for key in [
                    full.as_str(),
                    full.strip_prefix(&stem_prefix).unwrap_or(full),
                ] {
                    map.entry((idx, key.to_owned()))
                        .and_modify(|e| {
                            if e.as_ref() != ret_opt.as_ref() {
                                *e = None;
                            }
                        })
                        .or_insert_with(|| ret_opt.clone());
                }
            }
        }
        for rel in &result.relationships {
            if rel.relationship_type == RelationshipType::Inheritance {
                let sub = rel
                    .source_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&rel.source_symbol)
                    .to_owned();
                let base_file = rel
                    .target_file
                    .as_deref()
                    .and_then(|p| file_to_idx.get(p).copied())
                    .unwrap_or(idx);
                let sup = rel
                    .target_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&rel.target_symbol)
                    .to_owned();
                if !sub.is_empty() && !sup.is_empty() && (base_file != idx || sub != sup) {
                    class_bases
                        .entry((idx, sub))
                        .or_default()
                        .push((base_file, sup));
                }
            }
        }
    }

    let resolve_ts_type_decl = |src_file: usize,
                                type_name: &str,
                                enclosing_ns: &[(String, usize, usize)]|
     -> Option<(usize, String)> {
        if let Some((head, tail)) = type_name.split_once('.') {
            if !enclosing_ns.is_empty()
                && let Some(ns_hit) = lookup_ns_member_scope_in_scopes(
                    &file_ns_lexical_locals[src_file],
                    enclosing_ns,
                    head,
                    true,
                )
            {
                if ns_hit.full_name.is_empty() {
                    return None;
                }
                let cand = format!("{}.{tail}", ns_hit.stripped_name);
                return file_type_locals[src_file]
                    .contains_key(&cand)
                    .then_some((src_file, cand));
            }
            if let Some(TsBindingEntry::Resolved(binding)) = per_file_bindings[src_file].get(head) {
                if binding.is_namespace {
                    if let (TsExportRes::Found(tf, sym), _) =
                        resolve_export(binding.target_file, tail)
                    {
                        let short = sym.rsplit('.').next().unwrap_or(tail).to_owned();
                        return Some((tf, short));
                    }
                } else {
                    let short = tail.rsplit('.').next().unwrap_or(tail).to_owned();
                    return Some((binding.target_file, short));
                }
            }
            return None;
        }
        if !enclosing_ns.is_empty()
            && let Some(ns_hit) = lookup_ns_member_scope_in_scopes(
                &file_ns_lexical_locals[src_file],
                enclosing_ns,
                type_name,
                true,
            )
        {
            if ns_hit.full_name.is_empty() {
                return None;
            }
            return file_type_locals[src_file]
                .contains_key(&ns_hit.stripped_name)
                .then(|| (src_file, ns_hit.stripped_name.clone()));
        }
        if let Some(TsBindingEntry::Resolved(binding)) = per_file_bindings[src_file].get(type_name)
        {
            let short = binding
                .resolved_symbol
                .rsplit('.')
                .next()
                .filter(|s| !s.is_empty() && *s != "default")
                .unwrap_or(type_name)
                .to_owned();
            return Some((binding.target_file, short));
        }
        file_type_locals[src_file].get(type_name).map(|canon| {
            let short = canon.rsplit('.').next().unwrap_or(type_name).to_owned();
            (src_file, short)
        })
    };

    let lookup_ts_method = |def_file: usize,
                            type_short: &str,
                            meth: &str|
     -> Option<(usize, String)> {
        let mut queue = VecDeque::new();
        let mut visited = HashSet::new();
        queue.push_back((def_file, type_short.to_owned()));
        visited.insert((def_file, type_short.to_owned()));
        for _ in 0..8 {
            let level = queue.len();
            if level == 0 {
                break;
            }
            for _ in 0..level {
                let Some((cur_f, cur_ty)) = queue.pop_front() else {
                    break;
                };
                if let Some(full_m) = class_methods.get(&(cur_f, cur_ty.clone(), meth.to_owned())) {
                    return Some((cur_f, full_m.clone()));
                }
                if let Some(bases) = class_bases.get(&(cur_f, cur_ty)) {
                    for (bf, bt) in bases {
                        if visited.insert((*bf, bt.clone())) {
                            queue.push_back((*bf, bt.clone()));
                        }
                    }
                }
            }
        }
        None
    };

    let lookup_lexical_local = |caller_idx: usize,
                                src_scope: &str,
                                name: &str,
                                caller_enclosing_ns: &[(String, usize, usize)]|
     -> Option<String> {
        let mut cur = src_scope;
        while !cur.is_empty() {
            let cand = format!("{cur}.{name}");
            if let Some(canon) = file_non_ns_lexical_locals[caller_idx].get(&cand) {
                return Some(canon.clone());
            }
            if let Some(ns_hit) = lookup_ns_member_at_path(
                &file_ns_lexical_locals[caller_idx],
                caller_enclosing_ns,
                cur,
                name,
            ) {
                return Some(ns_hit);
            }
            cur = cur.rsplit_once('.').map_or("", |(p, _)| p);
        }
        lookup_ns_member_in_scopes(
            &file_ns_lexical_locals[caller_idx],
            caller_enclosing_ns,
            name,
        )
    };

    // Resolve `Calls` in ascending span order so chained calls resolve inner -> outer (PB5 & PB8)
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let bindings = &per_file_bindings[idx];
        let locals = &file_locals[idx];
        let lexical_locals = &file_non_ns_lexical_locals[idx];
        let fstem = ast::stem(path);
        let stem_prefix = format!("{fstem}.");
        let caller_scope_of = |sym: &str| -> String {
            if sym == fstem {
                String::new()
            } else {
                sym.strip_prefix(&stem_prefix).unwrap_or(sym).to_owned()
            }
        };
        let mut call_indices: Vec<usize> = result
            .relationships
            .iter()
            .enumerate()
            .filter_map(|(i, r)| (r.relationship_type == RelationshipType::Calls).then_some(i))
            .collect();
        call_indices.sort_by_key(|&i| {
            let r = result.relationships[i].source_range.unwrap_or_default();
            (r.end.line, r.end.column, r.start.line, r.start.column)
        });
        let mut call_sync_ret_by_span: HashMap<String, (usize, String)> = HashMap::new();
        let mut call_await_ret_by_span: HashMap<String, (usize, String)> = HashMap::new();

        for ri in call_indices {
            let rel = &mut result.relationships[ri];
            let inner_key = rel
                .annotations
                .remove("_inner_call_key")
                .and_then(|v| v.as_str().map(str::to_owned));
            let inner_await_key = rel
                .annotations
                .remove("_inner_await_call_key")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_call_src = rel
                .annotations
                .remove("_receiver_call_source")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_call_prop = rel
                .annotations
                .remove("_receiver_call_prop")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_type_prop_owner = rel
                .annotations
                .remove("_receiver_type_prop_owner")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_member_type_owner = rel
                .annotations
                .remove("_receiver_member_type_owner")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_member_name = rel
                .annotations
                .remove("_receiver_member_name")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_imported_iter = rel
                .annotations
                .remove("_receiver_imported_iter")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_imported_map_val = rel
                .annotations
                .remove("_receiver_imported_map_val")
                .and_then(|v| v.as_str().map(str::to_owned));
            let recv_call_awaited = rel.annotations.remove("_receiver_call_awaited").is_some();
            let shadowed_root = rel.annotations.remove("_shadowed_root").is_some();
            let enclosing_ns = decode_enclosing_ns(rel.annotations.remove("_enclosing_ns"));
            let this_in_static = rel.annotations.remove("_this_in_static").is_some();

            if rel.annotations.get("local").and_then(Value::as_bool) == Some(true) {
                rel.target_file = None;
                continue;
            }

            let resolve_call_target_in = |caller_idx: usize,
                                          caller_sym: &str,
                                          csrc: &str,
                                          caller_enclosing_ns: &[(String, usize, usize)]|
             -> Option<(usize, String)> {
                let cbindings = &per_file_bindings[caller_idx];
                let cstem_prefix = format!("{}.", ast::stem(&files[caller_idx]));
                let rel_sym = caller_sym.strip_prefix(&cstem_prefix);
                if let Some((h, t)) = csrc.split_once('.') {
                    if h == "this" {
                        return rel_sym
                            .unwrap_or(caller_sym)
                            .rsplit('.')
                            .nth(1)
                            .map(|cls| (caller_idx, format!("{cls}.{t}")));
                    }
                    if !caller_enclosing_ns.is_empty()
                        && let Some(ns_hit) = lookup_ns_member_scope_in_scopes(
                            &file_ns_lexical_locals[caller_idx],
                            caller_enclosing_ns,
                            h,
                            false,
                        )
                    {
                        if ns_hit.full_name.is_empty() {
                            return None;
                        }
                        return file_locals[caller_idx]
                            .get(&format!("{}.{t}", ns_hit.stripped_name))
                            .map(|sym| (caller_idx, sym.clone()));
                    }
                    if let Some(TsBindingEntry::Resolved(binding)) = cbindings.get(h)
                        && binding.is_namespace
                        && let (TsExportRes::Found(tf, sym), _) =
                            resolve_export(binding.target_file, t)
                    {
                        return Some((tf, sym));
                    }
                    return None;
                }
                let src_scope = rel_sym.unwrap_or("");
                if let Some(canon) =
                    lookup_lexical_local(caller_idx, src_scope, csrc, caller_enclosing_ns)
                {
                    return Some((caller_idx, canon));
                }
                if !caller_enclosing_ns.is_empty()
                    && lookup_ns_member_scope_in_scopes(
                        &file_ns_lexical_locals[caller_idx],
                        caller_enclosing_ns,
                        csrc,
                        false,
                    )
                    .is_some_and(|hit| hit.full_name.is_empty())
                {
                    return None;
                }
                if let Some(TsBindingEntry::Resolved(binding)) = cbindings.get(csrc) {
                    return Some((binding.target_file, binding.resolved_symbol.clone()));
                }
                file_locals[caller_idx]
                    .get(csrc)
                    .map(|sym| (caller_idx, sym.clone()))
            };

            let raw = rel.target_symbol.clone();
            let mut typed_recv: Option<(usize, String)> = if let Some(ref k) = inner_key {
                call_sync_ret_by_span.get(k).cloned()
            } else if let Some(ref k) = inner_await_key {
                call_await_ret_by_span.get(k).cloned()
            } else if let Some(rt) = rel.annotations.get("receiver_type").and_then(Value::as_str) {
                resolve_ts_type_decl(idx, rt, &enclosing_ns)
            } else if let Some(ref csrc) = recv_call_src {
                resolve_call_target_in(idx, &rel.source_symbol, csrc, &enclosing_ns).and_then(
                    |(cf, csym)| {
                        if let Some(ref prop) = recv_call_prop {
                            let obj_map = if recv_call_awaited {
                                obj_ret_await_map.get(&(cf, csym.clone()))
                            } else {
                                obj_ret_sync_map.get(&(cf, csym.clone()))
                            };
                            let from_obj = obj_map
                                .and_then(Option::as_ref)
                                .and_then(|m| m.get(prop))
                                .and_then(|src| match src {
                                    symbols::TsRetPropSource::NamedType(t) => {
                                        resolve_ts_type_decl(cf, t, &[])
                                    }
                                    symbols::TsRetPropSource::Call { callee, awaited } => {
                                        resolve_call_target_in(cf, &csym, callee, &[]).and_then(
                                            |(ncf, ncsym)| {
                                                let nret = if *awaited {
                                                    ret_await_map
                                                        .get(&(ncf, ncsym))
                                                        .and_then(Option::as_ref)
                                                } else {
                                                    ret_sync_map
                                                        .get(&(ncf, ncsym))
                                                        .and_then(Option::as_ref)
                                                };
                                                nret.and_then(|r| resolve_ts_type_decl(ncf, r, &[]))
                                            },
                                        )
                                    }
                                });
                            from_obj.or_else(|| {
                                let ret_opt = if recv_call_awaited {
                                    ret_await_map.get(&(cf, csym)).and_then(Option::as_ref)
                                } else {
                                    ret_sync_map.get(&(cf, csym)).and_then(Option::as_ref)
                                };
                                ret_opt
                                    .and_then(|ret| resolve_ts_type_decl(cf, ret, &[]))
                                    .and_then(|(tf, tshort)| {
                                        all_type_props
                                            .get(&(tf, tshort, prop.clone()))
                                            .and_then(|pty| resolve_ts_type_decl(tf, pty, &[]))
                                    })
                            })
                        } else {
                            let ret_opt = if recv_call_awaited {
                                ret_await_map.get(&(cf, csym)).and_then(Option::as_ref)
                            } else {
                                ret_sync_map.get(&(cf, csym)).and_then(Option::as_ref)
                            };
                            ret_opt.and_then(|ret| resolve_ts_type_decl(cf, ret, &[]))
                        }
                    },
                )
            } else if let (Some(owner_ty), Some(meth_name)) = (
                recv_member_type_owner.as_deref(),
                recv_member_name.as_deref(),
            ) {
                resolve_ts_type_decl(idx, owner_ty, &enclosing_ns).and_then(
                    |(def_file, type_short)| {
                        let mut queue = VecDeque::new();
                        let mut visited = HashSet::new();
                        queue.push_back((def_file, type_short.clone()));
                        visited.insert((def_file, type_short));
                        for _ in 0..8 {
                            let level = queue.len();
                            if level == 0 {
                                break;
                            }
                            for _ in 0..level {
                                let Some((cur_f, cur_ty)) = queue.pop_front() else {
                                    break;
                                };
                                let mkey = (cur_f, format!("{cur_ty}.{meth_name}"));
                                if let Some(ref prop) = recv_call_prop {
                                    let obj_map = if recv_call_awaited {
                                        obj_ret_await_map.get(&mkey)
                                    } else {
                                        obj_ret_sync_map.get(&mkey)
                                    };
                                    let from_obj = obj_map
                                        .and_then(Option::as_ref)
                                        .and_then(|m| m.get(prop))
                                        .and_then(|src| match src {
                                            symbols::TsRetPropSource::NamedType(t) => {
                                                resolve_ts_type_decl(cur_f, t, &[])
                                            }
                                            symbols::TsRetPropSource::Call { .. } => None,
                                        });
                                    if let Some(hit) = from_obj {
                                        return Some(hit);
                                    }
                                    let ret_opt = if recv_call_awaited {
                                        ret_await_map.get(&mkey).and_then(Option::as_ref)
                                    } else {
                                        ret_sync_map.get(&mkey).and_then(Option::as_ref)
                                    };
                                    if let Some((tf, tshort)) =
                                        ret_opt.and_then(|r| resolve_ts_type_decl(cur_f, r, &[]))
                                    {
                                        return all_type_props
                                            .get(&(tf, tshort, prop.clone()))
                                            .and_then(|pty| resolve_ts_type_decl(tf, pty, &[]));
                                    }
                                } else {
                                    let ret_opt = if recv_call_awaited {
                                        ret_await_map.get(&mkey).and_then(Option::as_ref)
                                    } else {
                                        ret_sync_map.get(&mkey).and_then(Option::as_ref)
                                    };
                                    if let Some(hit) = ret_opt
                                        .and_then(|ret| resolve_ts_type_decl(cur_f, ret, &[]))
                                    {
                                        return Some(hit);
                                    }
                                }
                                if let Some(bases) = class_bases.get(&(cur_f, cur_ty)) {
                                    for (bf, bt) in bases {
                                        if visited.insert((*bf, bt.clone())) {
                                            queue.push_back((*bf, bt.clone()));
                                        }
                                    }
                                }
                            }
                        }
                        None
                    },
                )
            } else if let Some(ref imp_name) = recv_imported_iter {
                if let Some(TsBindingEntry::Resolved(binding)) =
                    per_file_bindings[idx].get(imp_name)
                    && !binding.is_namespace
                {
                    exported_iterable_elems[binding.target_file]
                        .get(&binding.resolved_symbol)
                        .and_then(|ty| resolve_ts_type_decl(binding.target_file, ty, &[]))
                } else {
                    None
                }
            } else if let Some(ref imp_name) = recv_imported_map_val {
                if let Some(TsBindingEntry::Resolved(binding)) =
                    per_file_bindings[idx].get(imp_name)
                    && !binding.is_namespace
                {
                    exported_map_values[binding.target_file]
                        .get(&binding.resolved_symbol)
                        .or_else(|| {
                            exported_iterable_elems[binding.target_file]
                                .get(&binding.resolved_symbol)
                        })
                        .and_then(|ty| resolve_ts_type_decl(binding.target_file, ty, &[]))
                } else {
                    None
                }
            } else if let (Some(owner_ty), Some(prop)) =
                (recv_type_prop_owner.as_deref(), recv_call_prop.as_deref())
            {
                resolve_ts_type_decl(idx, owner_ty, &enclosing_ns).and_then(|(tf, tshort)| {
                    all_type_props
                        .get(&(tf, tshort, prop.to_owned()))
                        .and_then(|pty| resolve_ts_type_decl(tf, pty, &[]))
                })
            } else {
                None
            };

            let dot_split = raw.split_once('.');
            let mut resolved_fn: Option<(usize, String)> = None;
            if let Some((def_file, type_short)) = typed_recv.take() {
                rel.annotations
                    .entry("receiver_type".to_owned())
                    .or_insert_with(|| Value::String(type_short.clone()));
                let meth = raw.rsplit('.').next().unwrap_or(&raw);
                if let Some((m_file, full_meth)) = lookup_ts_method(def_file, &type_short, meth) {
                    rel.target_symbol.clone_from(&full_meth);
                    if m_file != idx {
                        rel.target_file = Some(files[m_file].clone());
                    }
                    resolved_fn = Some((m_file, full_meth));
                }
            } else if shadowed_root {
                rel.annotations
                    .insert("local".to_owned(), Value::Bool(true));
            } else if let Some((head, tail)) = dot_split {
                let called_on_class_value =
                    match rel.annotations.get("receiver").and_then(Value::as_str) {
                        Some("name") => {
                            rel.annotations.get("receiver_name").and_then(Value::as_str)
                                == Some(head)
                                && !rel.annotations.contains_key("receiver_type")
                        }
                        Some("attribute") => !rel.annotations.contains_key("receiver_type"),
                        _ => false,
                    };
                let is_self_receiver =
                    rel.annotations.get("receiver").and_then(Value::as_str) == Some("this");
                if !is_self_receiver
                    && !enclosing_ns.is_empty()
                    && let Some(ns_hit) = lookup_ns_member_scope_in_scopes(
                        &file_ns_lexical_locals[idx],
                        &enclosing_ns,
                        head,
                        false,
                    )
                {
                    if ns_hit.full_name.is_empty() {
                        rel.annotations
                            .insert("local".to_owned(), Value::Bool(true));
                    } else {
                        let ns_raw = format!("{}.{tail}", ns_hit.stripped_name);
                        let is_instance_member = called_on_class_value
                            && file_non_static_class_members[idx].contains_key(&ns_raw)
                            && !file_static_or_ns_members[idx].contains_key(&ns_raw);
                        if !is_instance_member && let Some(canon) = locals.get(&ns_raw) {
                            rel.target_symbol.clone_from(canon);
                            resolved_fn = Some((idx, canon.clone()));
                        } else {
                            rel.annotations
                                .insert("local".to_owned(), Value::Bool(true));
                        }
                    }
                } else {
                    match if is_self_receiver {
                        None
                    } else {
                        bindings.get(head)
                    } {
                        Some(TsBindingEntry::Resolved(binding)) => {
                            if binding.is_namespace {
                                let (res, saw_incomplete) =
                                    resolve_export(binding.target_file, tail);
                                match res {
                                    TsExportRes::Found(tgt_file, resolved_sym) => {
                                        let is_instance_member = called_on_class_value
                                            && file_non_static_class_members[tgt_file]
                                                .contains_key(&resolved_sym)
                                            && !file_static_or_ns_members[tgt_file]
                                                .contains_key(&resolved_sym);
                                        if is_instance_member {
                                            rel.annotations
                                                .insert("local".to_owned(), Value::Bool(true));
                                        } else {
                                            if tgt_file != idx {
                                                rel.target_file = Some(files[tgt_file].clone());
                                            }
                                            rel.target_symbol.clone_from(&resolved_sym);
                                            resolved_fn = Some((tgt_file, resolved_sym));
                                        }
                                    }
                                    TsExportRes::Namespace(tgt_file) => {
                                        if tgt_file != idx {
                                            rel.target_file = Some(files[tgt_file].clone());
                                        }
                                    }
                                    TsExportRes::Ambiguous => {
                                        rel.annotations.insert(
                                            "ambiguous_reexport".to_owned(),
                                            Value::Bool(true),
                                        );
                                    }
                                    TsExportRes::Missing => {
                                        if !saw_incomplete {
                                            rel.annotations
                                                .insert("unexported".to_owned(), Value::Bool(true));
                                        }
                                    }
                                }
                            } else {
                                let base_name = if binding.imported_name == "default" {
                                    binding
                                        .resolved_symbol
                                        .rsplit('.')
                                        .next()
                                        .unwrap_or(&binding.local_name)
                                } else {
                                    binding.imported_name.as_str()
                                };
                                let cand = format!("{base_name}.{tail}");
                                let is_instance_member = called_on_class_value
                                    && file_non_static_class_members[binding.target_file]
                                        .contains_key(&cand)
                                    && !file_static_or_ns_members[binding.target_file]
                                        .contains_key(&cand);
                                if is_instance_member {
                                    rel.annotations
                                        .insert("local".to_owned(), Value::Bool(true));
                                } else {
                                    if binding.target_file != idx {
                                        rel.target_file = Some(files[binding.target_file].clone());
                                    }
                                    if let Some(canon) = file_locals[binding.target_file].get(&cand)
                                    {
                                        rel.target_symbol.clone_from(canon);
                                        resolved_fn = Some((binding.target_file, canon.clone()));
                                    } else {
                                        rel.target_symbol.clone_from(&cand);
                                        resolved_fn = Some((binding.target_file, cand));
                                    }
                                }
                            }
                        }
                        Some(TsBindingEntry::Ambiguous) => {
                            rel.annotations
                                .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        }
                        None => {
                            let is_instance_member = (called_on_class_value || this_in_static)
                                && file_non_static_class_members[idx].contains_key(&raw)
                                && !file_static_or_ns_members[idx].contains_key(&raw);
                            if !is_instance_member
                                && let Some(canon) = locals.get(&raw).or_else(|| {
                                    is_self_receiver
                                        .then(|| file_full_locals[idx].get(&raw))
                                        .flatten()
                                })
                            {
                                rel.target_symbol.clone_from(canon);
                                resolved_fn = Some((idx, canon.clone()));
                            } else if is_instance_member
                                || (called_on_class_value
                                    && !file_top_value_fallbacks[idx].contains_key(head)
                                    && (file_top_classes_or_enums[idx].contains_key(head)
                                        || file_nested_containers[idx].contains_key(head)))
                            {
                                rel.annotations
                                    .insert("local".to_owned(), Value::Bool(true));
                            }
                        }
                    }
                }
            } else if rel
                .annotations
                .get("receiver")
                .and_then(Value::as_str)
                .is_none_or(|r| r == "none")
            {
                let src_scope = caller_scope_of(&rel.source_symbol);
                let scoped_hit = lookup_lexical_local(idx, &src_scope, &raw, &enclosing_ns);
                if let Some(canon) = scoped_hit {
                    rel.target_symbol.clone_from(&canon);
                    resolved_fn = Some((idx, canon));
                } else if !enclosing_ns.is_empty()
                    && lookup_ns_member_scope_in_scopes(
                        &file_ns_lexical_locals[idx],
                        &enclosing_ns,
                        &raw,
                        false,
                    )
                    .is_some_and(|hit| hit.full_name.is_empty())
                {
                    rel.annotations
                        .insert("local".to_owned(), Value::Bool(true));
                } else {
                    match bindings.get(&raw) {
                        Some(TsBindingEntry::Resolved(binding)) => {
                            if binding.target_file != idx {
                                rel.target_file = Some(files[binding.target_file].clone());
                            }
                            if !binding.resolved_symbol.is_empty()
                                && binding.resolved_symbol != "default"
                            {
                                rel.target_symbol.clone_from(&binding.resolved_symbol);
                                resolved_fn =
                                    Some((binding.target_file, binding.resolved_symbol.clone()));
                            }
                        }
                        Some(TsBindingEntry::Ambiguous) => {
                            rel.annotations
                                .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        }
                        None => {
                            if let Some(canon) = lexical_locals.get(&raw) {
                                rel.target_symbol.clone_from(canon);
                                resolved_fn = Some((idx, canon.clone()));
                            } else if file_nested_bare_targets[idx].contains_key(&raw) {
                                rel.annotations
                                    .insert("local".to_owned(), Value::Bool(true));
                            }
                        }
                    }
                }
            }

            if let (Some((fn_file, fn_sym)), Some(rng)) = (resolved_fn, rel.source_range) {
                let span_key = format!(
                    "{}:{}:{}:{}",
                    rng.start.line, rng.start.column, rng.end.line, rng.end.column
                );
                if let Some(Some(ret)) = ret_sync_map.get(&(fn_file, fn_sym.clone()))
                    && let Some(resolved_ret) = resolve_ts_type_decl(fn_file, ret, &[])
                {
                    call_sync_ret_by_span.insert(span_key.clone(), resolved_ret);
                }
                if let Some(Some(await_ret)) = ret_await_map.get(&(fn_file, fn_sym))
                    && let Some(resolved_ret) = resolve_ts_type_decl(fn_file, await_ret, &[])
                {
                    call_await_ret_by_span.insert(span_key, resolved_ret);
                }
            }
        }
    }
}
