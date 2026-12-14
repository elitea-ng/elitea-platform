//! Facts the Python engine does not record, added with
//! [`crate::ParseOptions::call_receivers`] after the cross-file pass.
//!
//! - Every `calls` and `creates` relationship gets its receiver, as
//!   annotations:
//!   - `receiver`: `none` (`f()`), `self`, `cls`, `super` (`super().f()`),
//!     `name` (`x.f()`, with `receiver_name` `x`), `attribute` (`self.rows.get()`,
//!     with `receiver_path` `self.rows`), `call` (`make().f()`), `subscript`
//!     (`items[0].f()`) or `other`.
//!   - Under `enhanced_graph`, known single-class Python receiver types emit
//!     `receiver_type` (qualified type as written/resolved, e.g.
//!     `shop.models.Service`, or unqualified local `Service` when defined in
//!     the same file), `receiver_type_short` (short class name, e.g.
//!     `Service`), and `receiver_type_source` (`self`, `annotation`,
//!     `constructor`, `module`, `return_annotation`, or `guessed`) indicating
//!     what established the type.
//!   - The engine records only the called name, so `x.get()` and `get()` are
//!     the same relationship; the receiver is what tells them apart.
//! - Every variable or constant symbol assigned from a call gets
//!   `assigned_from` in its metadata: the callee as written (`A`, `models.A`,
//!   `self.make`). Its declared type is already the symbol's `return_type`
//!   (`a: A = …`).
//!
//! A relationship is matched to its call by the call's start position and the
//! called name: the engine's `source_range` is the call node's. Two calls of
//! one name starting at one position (`x.f().f()`) are read as the first, the
//! inner one.

use super::ast::{self, BinOp, Const, Expr, ExprKind, Node, Stmt, StmtKind, TypeParam};
use super::{FilePick, ResolvedImport, pick_unique_file_with};
use crate::model::{ParseResult, RelationshipType, SymbolType};
use serde_json::Value;
use std::collections::{HashMap, HashSet};

/// A call's receiver: its kind and, for `name` and `attribute`, the name or
/// the dotted path.
type Receiver = (&'static str, Option<(&'static str, String)>);

/// Add the facts to `result`, from the file's tree `module`.
pub(super) fn add(module: &[Stmt], result: &mut ParseResult) {
    let mut calls: HashMap<(u32, u32, &str), Receiver> = HashMap::new();
    let mut assigned: HashMap<(u32, u32), String> = HashMap::new();
    ast::walk_module(module, &mut |node| match node {
        Node::Expr(expr) => {
            if let ExprKind::Call { func, .. } = &expr.kind
                && let Some(name) = called_name(func)
            {
                calls
                    .entry((expr.loc.line, expr.loc.col, name))
                    .or_insert_with(|| receiver(func));
            }
        }
        Node::Stmt(stmt) => record_assignment(stmt, &mut assigned),
        _ => {}
    });
    for relationship in &mut result.relationships {
        if !matches!(
            relationship.relationship_type,
            RelationshipType::Calls | RelationshipType::Creates
        ) {
            continue;
        }
        let Some(range) = relationship.source_range else {
            continue;
        };
        let key = (
            range.start.line,
            range.start.column,
            relationship.target_symbol.as_str(),
        );
        let Some((kind, detail)) = calls.get(&key) else {
            continue;
        };
        relationship
            .annotations
            .insert("receiver".to_owned(), Value::String((*kind).to_owned()));
        if let Some((field, value)) = detail {
            relationship
                .annotations
                .insert((*field).to_owned(), Value::String(value.clone()));
        }
    }
    for symbol in &mut result.symbols {
        if !matches!(
            symbol.symbol_type,
            SymbolType::Variable | SymbolType::Constant
        ) {
            continue;
        }
        if let Some(from) = assigned.get(&(symbol.range.start.line, symbol.range.start.column)) {
            symbol
                .metadata
                .insert("assigned_from".to_owned(), Value::String(from.clone()));
        }
    }
}

const PY_NON_RECEIVER_TYPES: &[&str] = &[
    "None",
    "NoneType",
    "Any",
    "Self",
    "NoReturn",
    "Never",
    "LiteralString",
    "object",
    "type",
    "Type",
    "bool",
    "int",
    "float",
    "complex",
    "str",
    "bytes",
    "bytearray",
    "memoryview",
    "list",
    "List",
    "dict",
    "Dict",
    "set",
    "Set",
    "frozenset",
    "FrozenSet",
    "tuple",
    "Tuple",
    "range",
    "slice",
    "Optional",
    "Union",
    "Annotated",
    "Final",
    "ClassVar",
    "Required",
    "NotRequired",
    "ReadOnly",
    "Literal",
    "Callable",
    "Protocol",
    "Generic",
    "Sequence",
    "MutableSequence",
    "Mapping",
    "MutableMapping",
    "Iterable",
    "Iterator",
    "Generator",
    "AsyncGenerator",
    "AsyncIterator",
    "AsyncIterable",
    "Coroutine",
    "Awaitable",
    "Collection",
    "AbstractSet",
    "KeysView",
    "ValuesView",
    "ItemsView",
];

fn is_py_none_expr(expr: &Expr) -> bool {
    match &expr.kind {
        ExprKind::Constant {
            value: Const::None, ..
        } => true,
        ExprKind::Name { id, .. } => matches!(id.as_str(), "None" | "NoneType"),
        _ => false,
    }
}

fn outer_type_name(expr: &Expr) -> Option<&str> {
    match &expr.kind {
        ExprKind::Name { id, .. } => Some(id.as_str()),
        ExprKind::Attribute { attr, .. } => Some(attr.as_str()),
        _ => None,
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct PyAstType {
    pub(super) prefix: Vec<String>,
    pub(super) name: String,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct ImportTypeTarget {
    pub(super) qualified: String,
    pub(super) terminal_name: String,
    pub(super) module_file: Option<usize>,
    pub(super) symbol_origin_file: Option<usize>,
    pub(super) container_module_file: Option<usize>,
    pub(super) is_ambiguous: bool,
    pub(super) ambiguous_files: Vec<usize>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) enum ScopeTypeBinding {
    Import(ImportTypeTarget),
    PlainPkgHead(String),
    LocalClass {
        file_idx: usize,
        name: String,
    },
    LocalFunc,
    Rebound,
    Ambiguous {
        short: Option<String>,
        has_class_candidate: bool,
    },
}

pub(super) struct TypeScopeFrame {
    is_class: bool,
    bindings: HashMap<String, ScopeTypeBinding>,
}

struct EnclosingTypeContext<'a> {
    enclosing_scopes: &'a [TypeScopeFrame],
    file_classes: &'a HashSet<String>,
}

impl<'a> EnclosingTypeContext<'a> {
    fn lookup_binding(&self, name: &str, steps: &mut usize) -> Option<&'a ScopeTypeBinding> {
        *steps += 1;
        for frame in self.enclosing_scopes.iter().rev() {
            if frame.is_class {
                continue;
            }
            if let Some(b) = frame.bindings.get(name) {
                return Some(b);
            }
        }
        None
    }

    fn is_rebindable(&self, name: &str, steps: &mut usize) -> bool {
        self.lookup_binding(name, steps).is_some() || self.file_classes.contains(name)
    }
}

fn walrus_has_rebind_target(
    expr: &Expr,
    enc: &EnclosingTypeContext<'_>,
    steps: &mut usize,
) -> bool {
    let mut names = Vec::new();
    collect_walrus_targets(expr, &mut names);
    names.into_iter().any(|n| enc.is_rebindable(&n, steps))
}

fn target_has_rebind(target: &Expr, enc: &EnclosingTypeContext<'_>, steps: &mut usize) -> bool {
    let mut names = Vec::new();
    collect_target_names(target, &mut names);
    names.into_iter().any(|n| enc.is_rebindable(&n, steps))
}

fn class_body_control_flow_has_rebind<'a>(
    kind: &'a StmtKind,
    enc: &EnclosingTypeContext<'_>,
    steps: &mut usize,
    stack: &mut Vec<&'a Stmt>,
) -> bool {
    match kind {
        StmtKind::For {
            target,
            iter,
            body,
            orelse,
        } => {
            if target_has_rebind(target, enc, steps) || walrus_has_rebind_target(iter, enc, steps) {
                return true;
            }
            stack.extend(body.iter());
            stack.extend(orelse.iter());
        }
        StmtKind::While { test, body, orelse } | StmtKind::If { test, body, orelse } => {
            if walrus_has_rebind_target(test, enc, steps) {
                return true;
            }
            stack.extend(body.iter());
            stack.extend(orelse.iter());
        }
        StmtKind::With { items, body } => {
            if items.iter().any(|item| {
                walrus_has_rebind_target(&item.context_expr, enc, steps)
                    || item
                        .optional_vars
                        .as_ref()
                        .is_some_and(|v| target_has_rebind(v, enc, steps))
            }) {
                return true;
            }
            stack.extend(body.iter());
        }
        StmtKind::Match { subject, cases } => {
            if walrus_has_rebind_target(subject, enc, steps) {
                return true;
            }
            for c in cases {
                let mut pat_names = Vec::new();
                collect_pattern_names(&c.pattern, &mut pat_names);
                if pat_names.into_iter().any(|n| enc.is_rebindable(&n, steps))
                    || c.guard
                        .as_ref()
                        .is_some_and(|g| walrus_has_rebind_target(g, enc, steps))
                {
                    return true;
                }
                stack.extend(c.body.iter());
            }
        }
        StmtKind::Try {
            body,
            handlers,
            orelse,
            finalbody,
        } => {
            stack.extend(body.iter());
            for h in handlers {
                if h.type_
                    .as_ref()
                    .is_some_and(|t| walrus_has_rebind_target(t, enc, steps))
                    || h.name
                        .as_deref()
                        .is_some_and(|n| !n.is_empty() && enc.is_rebindable(n, steps))
                {
                    return true;
                }
                stack.extend(h.body.iter());
            }
            stack.extend(orelse.iter());
            stack.extend(finalbody.iter());
        }
        _ => {}
    }
    false
}

fn class_body_has_rebind_target(
    stmts: &[Stmt],
    enc: &EnclosingTypeContext<'_>,
    steps: &mut usize,
) -> bool {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        *steps += 1;
        match &stmt.kind {
            StmtKind::ClassDef(cls) => {
                if (!cls.name.is_empty() && enc.is_rebindable(&cls.name, steps))
                    || cls
                        .decorators
                        .iter()
                        .chain(&cls.bases)
                        .any(|e| walrus_has_rebind_target(e, enc, steps))
                    || cls
                        .keywords
                        .iter()
                        .any(|kw| walrus_has_rebind_target(&kw.value, enc, steps))
                {
                    return true;
                }
            }
            StmtKind::FunctionDef(def) => {
                if (!def.name.is_empty() && enc.is_rebindable(&def.name, steps))
                    || def
                        .decorators
                        .iter()
                        .chain(&def.args.defaults)
                        .chain(def.args.kw_defaults.iter().flatten())
                        .any(|e| walrus_has_rebind_target(e, enc, steps))
                {
                    return true;
                }
            }
            StmtKind::Assign { targets, value } => {
                if walrus_has_rebind_target(value, enc, steps)
                    || targets.iter().any(|t| target_has_rebind(t, enc, steps))
                {
                    return true;
                }
            }
            StmtKind::AnnAssign {
                target,
                annotation,
                value,
            } => {
                if walrus_has_rebind_target(annotation, enc, steps)
                    || value.as_ref().is_some_and(|v| {
                        walrus_has_rebind_target(v, enc, steps)
                            || target_has_rebind(target, enc, steps)
                    })
                {
                    return true;
                }
            }
            StmtKind::AugAssign { target, value, .. }
            | StmtKind::TypeAlias {
                name: target,
                value,
                ..
            } => {
                if walrus_has_rebind_target(value, enc, steps)
                    || target_has_rebind(target, enc, steps)
                {
                    return true;
                }
            }
            StmtKind::Delete(targets) => {
                if targets.iter().any(|t| target_has_rebind(t, enc, steps)) {
                    return true;
                }
            }
            StmtKind::Return(Some(e)) | StmtKind::Assert { test: e, .. } | StmtKind::Expr(e) => {
                if walrus_has_rebind_target(e, enc, steps) {
                    return true;
                }
            }
            StmtKind::Raise { exc, cause } => {
                if exc
                    .as_ref()
                    .is_some_and(|e| walrus_has_rebind_target(e, enc, steps))
                    || cause
                        .as_ref()
                        .is_some_and(|c| walrus_has_rebind_target(c, enc, steps))
                {
                    return true;
                }
            }
            other if class_body_control_flow_has_rebind(other, enc, steps, &mut stack) => {
                return true;
            }
            _ => {}
        }
    }
    false
}

impl TypeScopeFrame {
    pub(super) fn module_for(
        stmts: &[Stmt],
        file_idx: usize,
        tables: &ModuleTypeInputs<'_>,
    ) -> Self {
        let mut steps = 0usize;
        Self::module_for_with_steps(stmts, file_idx, tables, &mut steps)
    }

    fn module_for_with_steps(
        stmts: &[Stmt],
        file_idx: usize,
        tables: &ModuleTypeInputs<'_>,
        steps: &mut usize,
    ) -> Self {
        let mut bindings =
            build_scope_type_bindings_if_needed(stmts, file_idx, tables, false, None, steps);
        if !bindings.is_empty() {
            let mut declared = HashSet::new();
            collect_scope_declared_names_counted(stmts, &mut declared, steps);
            let mut global_rebound = HashSet::new();
            collect_global_rebound_names(stmts, &mut global_rebound);
            mark_rebound_names(
                global_rebound.into_iter().collect(),
                &declared,
                None,
                &mut bindings,
                steps,
            );
        }
        Self {
            is_class: false,
            bindings,
        }
    }

    pub(super) fn class_for(
        stmts: &[Stmt],
        file_idx: usize,
        tables: &ModuleTypeInputs<'_>,
        enclosing_scopes: &[Self],
        steps: &mut usize,
    ) -> Self {
        let enc = EnclosingTypeContext {
            enclosing_scopes,
            file_classes: &tables.file_classes[file_idx],
        };
        Self {
            is_class: true,
            bindings: build_scope_type_bindings_if_needed(
                stmts,
                file_idx,
                tables,
                false,
                Some(&enc),
                steps,
            ),
        }
    }

    pub(super) fn function_for(
        stmts: &[Stmt],
        file_idx: usize,
        tables: &ModuleTypeInputs<'_>,
    ) -> Self {
        let mut steps = 0usize;
        Self {
            is_class: false,
            bindings: build_scope_type_bindings_if_needed(
                stmts, file_idx, tables, true, None, &mut steps,
            ),
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum ReceiverTypeSource {
    SelfCls,
    Annotation,
    Constructor,
    Module,
    ReturnAnnotation,
    Guessed,
}

impl ReceiverTypeSource {
    pub(super) const fn as_str(self) -> &'static str {
        match self {
            Self::SelfCls => "self",
            Self::Annotation => "annotation",
            Self::Constructor => "constructor",
            Self::Module => "module",
            Self::ReturnAnnotation => "return_annotation",
            Self::Guessed => "guessed",
        }
    }

    const fn rank(self) -> u8 {
        match self {
            Self::Guessed => 0,
            Self::ReturnAnnotation => 1,
            Self::Module => 2,
            Self::Constructor => 3,
            Self::Annotation => 4,
            Self::SelfCls => 5,
        }
    }

    pub(super) fn merge(self, other: Self) -> Self {
        if self == Self::Guessed || other == Self::Guessed {
            Self::Guessed
        } else if self.rank() >= other.rank() {
            self
        } else {
            other
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct PyType {
    pub(super) qualified: String,
    pub(super) short: String,
    pub(super) is_unqualified_local: bool,
    pub(super) origin_file: Option<usize>,
    pub(super) is_ambiguous: bool,
    pub(super) source: ReceiverTypeSource,
}

impl PyType {
    pub(super) fn local(name: &str, file_idx: usize, source: ReceiverTypeSource) -> Self {
        Self {
            qualified: name.to_owned(),
            short: name.to_owned(),
            is_unqualified_local: true,
            origin_file: Some(file_idx),
            is_ambiguous: false,
            source,
        }
    }

    pub(super) fn ambiguous(short: &str) -> Self {
        Self {
            qualified: String::new(),
            short: short.to_owned(),
            is_unqualified_local: false,
            origin_file: None,
            is_ambiguous: true,
            source: ReceiverTypeSource::Guessed,
        }
    }

    pub(super) fn in_module(
        name: &str,
        file_idx: usize,
        file_modules: &[String],
        source: ReceiverTypeSource,
    ) -> Self {
        let mod_name = file_modules.get(file_idx).map_or("", String::as_str);
        let qualified = if mod_name.is_empty() {
            name.to_owned()
        } else {
            format!("{mod_name}.{name}")
        };
        Self {
            qualified,
            short: name.to_owned(),
            is_unqualified_local: false,
            origin_file: Some(file_idx),
            is_ambiguous: false,
            source,
        }
    }

    pub(super) fn same_type(&self, other: &Self) -> bool {
        self.qualified == other.qualified
            && self.short == other.short
            && self.is_unqualified_local == other.is_unqualified_local
            && self.origin_file == other.origin_file
            && self.is_ambiguous == other.is_ambiguous
    }

    pub(super) fn with_source(mut self, source: ReceiverTypeSource) -> Self {
        self.source = source;
        self
    }

    pub(super) fn adapt_for_caller(&self, caller_file_idx: usize, file_modules: &[String]) -> Self {
        if self.is_ambiguous {
            return self.clone();
        }
        if self.is_unqualified_local
            && let Some(def_idx) = self.origin_file
            && def_idx != caller_file_idx
            && let Some(mod_name) = file_modules.get(def_idx).filter(|m| !m.is_empty())
        {
            return Self {
                qualified: format!("{mod_name}.{}", self.qualified),
                short: self.short.clone(),
                is_unqualified_local: false,
                origin_file: Some(def_idx),
                is_ambiguous: false,
                source: self.source,
            };
        }
        self.clone()
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum StarImportTarget {
    InRepo(usize),
    Ambiguous,
    External,
}

pub(super) struct ModuleTypeInputs<'a> {
    pub(super) files: &'a [String],
    pub(super) file_modules: &'a [String],
    pub(super) file_classes: &'a [HashSet<String>],
    pub(super) file_scope_imports: &'a [HashMap<(u32, u32, String), ScopeTypeBinding>],
    pub(super) abs_mod_to_files: &'a HashMap<String, Vec<usize>>,
    pub(super) file_decorator_defs: &'a [HashSet<String>],
    pub(super) file_sm_callables: &'a [HashSet<String>],
    pub(super) file_star_imports: &'a [HashMap<(u32, u32), StarImportTarget>],
    pub(super) file_star_exports: &'a [HashSet<String>],
    pub(super) file_has_unresolved_star: &'a [bool],
}

pub(super) struct CollectedReturnFieldOutputs<'a> {
    pub(super) file_func_returns: &'a mut HashMap<String, Option<PyType>>,
    pub(super) unique_func_returns: &'a mut HashMap<String, Option<PyType>>,
    pub(super) file_class_method_returns: &'a mut HashMap<(String, String), Option<PyType>>,
    pub(super) file_class_field_types: &'a mut HashMap<(String, String), Option<PyType>>,
}

fn collect_attr_segments(expr: &Expr, prefix: &mut Vec<String>) -> Option<String> {
    match &expr.kind {
        ExprKind::Name { id, .. } => (!id.is_empty()).then(|| id.clone()),
        ExprKind::Attribute { value, attr, .. } => {
            if attr.is_empty() {
                return None;
            }
            let head = collect_attr_segments(value, prefix)?;
            prefix.push(head);
            Some(attr.clone())
        }
        _ => None,
    }
}

/// Extract a single concrete receiver class AST reference from a Python type
/// annotation (`T`, `mod.T`, `Optional[T]`, `T | None`, `Annotated[T, ...]`).
///
/// Refuses multi-branch unions (`A | B`, `Union[A, B]`), container types
/// (`list[T]`, `dict[K, V]`, `tuple[...]`, `Callable`, `Literal`, `Any`),
/// primitives, and active PEP 695 type parameters (`type_params`).
pub(super) fn py_single_type_expr(expr: &Expr, type_params: &HashSet<String>) -> Option<PyAstType> {
    match &expr.kind {
        ExprKind::Name { id, .. } => (!id.is_empty()
            && !PY_NON_RECEIVER_TYPES.contains(&id.as_str())
            && !type_params.contains(id.as_str()))
        .then(|| PyAstType {
            prefix: Vec::new(),
            name: id.clone(),
        }),
        ExprKind::Attribute { value, attr, .. } => {
            if attr.is_empty()
                || PY_NON_RECEIVER_TYPES.contains(&attr.as_str())
                || type_params.contains(attr.as_str())
            {
                return None;
            }
            let mut prefix = Vec::new();
            let head = collect_attr_segments(value, &mut prefix)?;
            prefix.push(head);
            Some(PyAstType {
                prefix,
                name: attr.clone(),
            })
        }
        ExprKind::BinOp {
            left,
            op: BinOp::BitOr,
            right,
        } => {
            if is_py_none_expr(left) {
                py_single_type_expr(right, type_params)
            } else if is_py_none_expr(right) {
                py_single_type_expr(left, type_params)
            } else {
                None
            }
        }
        ExprKind::Subscript { value, slice, .. } => {
            let wrapper = outer_type_name(value)?;
            match wrapper {
                "Optional" => py_single_type_expr(slice, type_params),
                "Annotated" | "Final" | "ClassVar" | "Required" | "NotRequired" | "ReadOnly" => {
                    match &slice.kind {
                        ExprKind::Tuple { elts, .. } => elts
                            .first()
                            .and_then(|e| py_single_type_expr(e, type_params)),
                        _ => py_single_type_expr(slice, type_params),
                    }
                }
                "Union" => match &slice.kind {
                    ExprKind::Tuple { elts, .. } => {
                        let non_none: Vec<&Expr> =
                            elts.iter().filter(|e| !is_py_none_expr(e)).collect();
                        if non_none.len() == 1 {
                            py_single_type_expr(non_none[0], type_params)
                        } else {
                            None
                        }
                    }
                    _ => py_single_type_expr(slice, type_params),
                },
                other => {
                    if PY_NON_RECEIVER_TYPES.contains(&other) || type_params.contains(other) {
                        None
                    } else {
                        py_single_type_expr(value, type_params)
                    }
                }
            }
        }
        _ => None,
    }
}

fn scope_has_import_or_class(stmts: &[Stmt]) -> bool {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::ClassDef(_) | StmtKind::Import(_) | StmtKind::ImportFrom { .. } => {
                return true;
            }
            // Do not descend into child FunctionDef scopes.
            StmtKind::If { body, orelse, .. }
            | StmtKind::For { body, orelse, .. }
            | StmtKind::While { body, orelse, .. } => {
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { body, .. } => stack.extend(body.iter()),
            StmtKind::Match { cases, .. } => {
                for c in cases {
                    stack.extend(c.body.iter());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            _ => {}
        }
    }
    false
}

fn binding_short(b: &ScopeTypeBinding) -> Option<&str> {
    match b {
        ScopeTypeBinding::Import(imp) => {
            (!imp.terminal_name.is_empty()).then_some(imp.terminal_name.as_str())
        }
        ScopeTypeBinding::PlainPkgHead(head) => Some(head.as_str()),
        ScopeTypeBinding::LocalClass { name, .. } => Some(name.as_str()),
        ScopeTypeBinding::LocalFunc | ScopeTypeBinding::Rebound => None,
        ScopeTypeBinding::Ambiguous { short, .. } => short.as_deref(),
    }
}

fn binding_has_class_candidate(b: &ScopeTypeBinding, file_classes: &[HashSet<String>]) -> bool {
    match b {
        ScopeTypeBinding::LocalClass { .. } => true,
        ScopeTypeBinding::Import(imp) => imp
            .symbol_origin_file
            .is_some_and(|f| file_classes[f].contains(imp.terminal_name.as_str())),
        ScopeTypeBinding::PlainPkgHead(_)
        | ScopeTypeBinding::LocalFunc
        | ScopeTypeBinding::Rebound => false,
        ScopeTypeBinding::Ambiguous {
            has_class_candidate,
            ..
        } => *has_class_candidate,
    }
}

fn merge_two_type_bindings(
    a: ScopeTypeBinding,
    b: &ScopeTypeBinding,
    file_classes: &[HashSet<String>],
) -> ScopeTypeBinding {
    if &a == b {
        return a;
    }
    if matches!(a, ScopeTypeBinding::Rebound | ScopeTypeBinding::LocalFunc)
        || matches!(b, ScopeTypeBinding::Rebound | ScopeTypeBinding::LocalFunc)
    {
        return ScopeTypeBinding::Rebound;
    }
    let short = match (binding_short(&a), binding_short(b)) {
        (Some(sa), Some(sb)) if sa == sb => Some(sa.to_owned()),
        _ => None,
    };
    let has_class_candidate = binding_has_class_candidate(&a, file_classes)
        || binding_has_class_candidate(b, file_classes);
    ScopeTypeBinding::Ambiguous {
        short,
        has_class_candidate,
    }
}

fn merge_branch_type_bindings(
    branches: &[HashMap<String, ScopeTypeBinding>],
    file_classes: &[HashSet<String>],
    enclosing: Option<&EnclosingTypeContext<'_>>,
    steps: &mut usize,
) -> HashMap<String, ScopeTypeBinding> {
    let mut keys: Vec<String> = Vec::new();
    let mut seen: HashSet<String> = HashSet::new();
    for map in branches {
        for k in map.keys() {
            if seen.insert(k.clone()) {
                keys.push(k.clone());
            }
        }
    }
    let mut merged = HashMap::with_capacity(keys.len());
    for k in keys {
        let mut acc: Option<ScopeTypeBinding> = None;
        for map in branches {
            if let Some(b) = map
                .get(&k)
                .or_else(|| enclosing.and_then(|e| e.lookup_binding(k.as_str(), steps)))
            {
                acc = Some(match acc {
                    None => b.clone(),
                    Some(prev) => merge_two_type_bindings(prev, b, file_classes),
                });
            }
        }
        if let Some(val) = acc {
            merged.insert(k, val);
        }
    }
    merged
}

fn import_bound_head(alias: &ast::Alias, is_from: bool) -> &str {
    alias.asname.as_deref().unwrap_or_else(|| {
        if is_from {
            alias.name.as_str()
        } else {
            alias.name.split('.').next().unwrap_or(&alias.name)
        }
    })
}

fn collect_scope_declared_names_counted(
    stmts: &[Stmt],
    out: &mut HashSet<String>,
    steps: &mut usize,
) {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        *steps += 1;
        match &stmt.kind {
            StmtKind::ClassDef(cls) => {
                if !cls.name.is_empty() {
                    out.insert(cls.name.clone());
                }
            }
            StmtKind::FunctionDef(def) => {
                if !def.name.is_empty() {
                    out.insert(def.name.clone());
                }
            }
            StmtKind::Import(aliases) => {
                for a in aliases {
                    let local = import_bound_head(a, false);
                    if !local.is_empty() {
                        out.insert(local.to_owned());
                    }
                }
            }
            StmtKind::ImportFrom { names, .. } => {
                for a in names {
                    if a.name == "*" {
                        continue;
                    }
                    let local = import_bound_head(a, true);
                    if !local.is_empty() {
                        out.insert(local.to_owned());
                    }
                }
            }
            StmtKind::With { body, .. } => stack.extend(body.iter()),
            StmtKind::If { body, orelse, .. }
            | StmtKind::For { body, orelse, .. }
            | StmtKind::While { body, orelse, .. } => {
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::Match { cases, .. } => {
                for c in cases {
                    stack.extend(c.body.iter());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            _ => {}
        }
    }
}

#[allow(clippy::too_many_lines)]
fn collect_single_scope_global_rebinds(stmts: &[Stmt], out: &mut HashSet<String>) {
    let mut globals = HashSet::new();
    let mut bound = HashSet::new();
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::FunctionDef(def) => {
                if !def.name.is_empty() {
                    bound.insert(def.name.clone());
                }
                for dec in &def.decorators {
                    collect_walrus_targets_into(dec, &mut bound);
                }
                for d in &def.args.defaults {
                    collect_walrus_targets_into(d, &mut bound);
                }
                for d in def.args.kw_defaults.iter().flatten() {
                    collect_walrus_targets_into(d, &mut bound);
                }
                collect_single_scope_global_rebinds(&def.body, out);
            }
            StmtKind::ClassDef(cls) => {
                if !cls.name.is_empty() {
                    bound.insert(cls.name.clone());
                }
                for dec in &cls.decorators {
                    collect_walrus_targets_into(dec, &mut bound);
                }
                for b in &cls.bases {
                    collect_walrus_targets_into(b, &mut bound);
                }
                for kw in &cls.keywords {
                    collect_walrus_targets_into(&kw.value, &mut bound);
                }
                collect_single_scope_global_rebinds(&cls.body, out);
            }
            StmtKind::Global(names) => {
                for name in names {
                    if !name.is_empty() {
                        globals.insert(name.clone());
                    }
                }
            }
            StmtKind::Assign { targets, value } => {
                for t in targets {
                    collect_target_names_into(t, &mut bound);
                }
                collect_walrus_targets_into(value, &mut bound);
            }
            StmtKind::AnnAssign {
                target,
                annotation,
                value,
            } => {
                collect_walrus_targets_into(annotation, &mut bound);
                if let Some(val) = value {
                    collect_walrus_targets_into(val, &mut bound);
                    collect_target_names_into(target, &mut bound);
                }
            }
            StmtKind::AugAssign { target, value, .. } => {
                collect_walrus_targets_into(value, &mut bound);
                collect_target_names_into(target, &mut bound);
            }
            StmtKind::TypeAlias { name, value, .. } => {
                collect_walrus_targets_into(value, &mut bound);
                collect_target_names_into(name, &mut bound);
            }
            StmtKind::Delete(targets) => {
                for t in targets {
                    collect_target_names_into(t, &mut bound);
                }
            }
            StmtKind::Import(aliases) => {
                for a in aliases {
                    let local = import_bound_head(a, false);
                    if !local.is_empty() {
                        bound.insert(local.to_owned());
                    }
                }
            }
            StmtKind::ImportFrom { names, .. } => {
                for a in names {
                    if a.name == "*" {
                        continue;
                    }
                    let local = import_bound_head(a, true);
                    if !local.is_empty() {
                        bound.insert(local.to_owned());
                    }
                }
            }
            StmtKind::For {
                target,
                iter,
                body,
                orelse,
            } => {
                collect_target_names_into(target, &mut bound);
                collect_walrus_targets_into(iter, &mut bound);
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::While { test, body, orelse } | StmtKind::If { test, body, orelse } => {
                collect_walrus_targets_into(test, &mut bound);
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { items, body } => {
                for item in items {
                    collect_walrus_targets_into(&item.context_expr, &mut bound);
                    if let Some(vars) = &item.optional_vars {
                        collect_target_names_into(vars, &mut bound);
                    }
                }
                stack.extend(body.iter());
            }
            StmtKind::Match { subject, cases } => {
                collect_walrus_targets_into(subject, &mut bound);
                for c in cases {
                    collect_pattern_names_into(&c.pattern, &mut bound);
                    if let Some(g) = &c.guard {
                        collect_walrus_targets_into(g, &mut bound);
                    }
                    stack.extend(c.body.iter());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    if let Some(t) = &h.type_ {
                        collect_walrus_targets_into(t, &mut bound);
                    }
                    if let Some(name) = &h.name
                        && !name.is_empty()
                    {
                        bound.insert(name.clone());
                    }
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            StmtKind::Return(Some(e)) | StmtKind::Assert { test: e, .. } | StmtKind::Expr(e) => {
                collect_walrus_targets_into(e, &mut bound);
            }
            StmtKind::Raise { exc, cause } => {
                if let Some(e) = exc {
                    collect_walrus_targets_into(e, &mut bound);
                }
                if let Some(c) = cause {
                    collect_walrus_targets_into(c, &mut bound);
                }
            }
            _ => {}
        }
    }
    for g in globals {
        if bound.contains(g.as_str()) {
            out.insert(g);
        }
    }
}

fn collect_global_rebound_names(module: &[Stmt], out: &mut HashSet<String>) {
    let mut stack: Vec<&Stmt> = module.iter().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::FunctionDef(def) => collect_single_scope_global_rebinds(&def.body, out),
            StmtKind::ClassDef(cls) => collect_single_scope_global_rebinds(&cls.body, out),
            StmtKind::For { body, orelse, .. }
            | StmtKind::While { body, orelse, .. }
            | StmtKind::If { body, orelse, .. } => {
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { body, .. } => stack.extend(body.iter()),
            StmtKind::Match { cases, .. } => {
                for c in cases {
                    stack.extend(c.body.iter());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            _ => {}
        }
    }
}

fn mark_rebound_names(
    names: Vec<String>,
    declared: &HashSet<String>,
    enclosing: Option<&EnclosingTypeContext<'_>>,
    map: &mut HashMap<String, ScopeTypeBinding>,
    steps: &mut usize,
) {
    for name in names {
        if declared.contains(name.as_str())
            || enclosing.is_some_and(|e| e.is_rebindable(name.as_str(), steps))
        {
            map.insert(name, ScopeTypeBinding::Rebound);
        }
    }
}

fn mark_target_expr_rebound(
    target: &Expr,
    declared: &HashSet<String>,
    enclosing: Option<&EnclosingTypeContext<'_>>,
    map: &mut HashMap<String, ScopeTypeBinding>,
    steps: &mut usize,
) {
    let mut names = Vec::new();
    collect_target_names(target, &mut names);
    mark_rebound_names(names, declared, enclosing, map, steps);
}

fn mark_walrus_expr_rebound(
    expr: &Expr,
    declared: &HashSet<String>,
    enclosing: Option<&EnclosingTypeContext<'_>>,
    map: &mut HashMap<String, ScopeTypeBinding>,
    steps: &mut usize,
) {
    let mut names = Vec::new();
    collect_walrus_targets(expr, &mut names);
    mark_rebound_names(names, declared, enclosing, map, steps);
}

fn insert_stmt_import_bindings(
    stmt: &Stmt,
    aliases: &[ast::Alias],
    is_from: bool,
    scope_imports: &HashMap<(u32, u32, String), ScopeTypeBinding>,
    enclosing: Option<&EnclosingTypeContext<'_>>,
    out: &mut HashMap<String, ScopeTypeBinding>,
    steps: &mut usize,
) {
    for alias in aliases {
        if is_from && alias.name == "*" {
            continue;
        }
        let local = import_bound_head(alias, is_from).to_owned();
        if let Some(binding) = scope_imports.get(&(stmt.loc.line, stmt.loc.col, local.clone())) {
            out.insert(local, binding.clone());
        } else if out.contains_key(local.as_str())
            || enclosing.is_some_and(|e| e.lookup_binding(local.as_str(), steps).is_some())
        {
            out.insert(local, ScopeTypeBinding::Rebound);
        }
    }
}

struct TypeBindingCtx<'a> {
    file_idx: usize,
    tables: &'a ModuleTypeInputs<'a>,
    declared: &'a HashSet<String>,
    is_fn_scope: bool,
    enclosing: Option<&'a EnclosingTypeContext<'a>>,
}

#[allow(clippy::too_many_lines)]
fn collect_stmts_type_bindings(
    stmts: &[Stmt],
    ctx: &TypeBindingCtx<'_>,
    map: &mut HashMap<String, ScopeTypeBinding>,
    steps: &mut usize,
) {
    let TypeBindingCtx {
        file_idx,
        tables,
        declared,
        is_fn_scope,
        enclosing,
    } = *ctx;
    let scope_imports = &tables.file_scope_imports[file_idx];
    for stmt in stmts {
        *steps += 1;
        match &stmt.kind {
            StmtKind::ClassDef(cls) => {
                for dec in &cls.decorators {
                    mark_walrus_expr_rebound(dec, declared, enclosing, map, steps);
                }
                for b in &cls.bases {
                    mark_walrus_expr_rebound(b, declared, enclosing, map, steps);
                }
                for kw in &cls.keywords {
                    mark_walrus_expr_rebound(&kw.value, declared, enclosing, map, steps);
                }
                if !cls.name.is_empty() {
                    map.insert(
                        cls.name.clone(),
                        ScopeTypeBinding::LocalClass {
                            file_idx,
                            name: cls.name.clone(),
                        },
                    );
                }
            }
            StmtKind::FunctionDef(def) => {
                for dec in &def.decorators {
                    mark_walrus_expr_rebound(dec, declared, enclosing, map, steps);
                }
                for d in &def.args.defaults {
                    mark_walrus_expr_rebound(d, declared, enclosing, map, steps);
                }
                for d in def.args.kw_defaults.iter().flatten() {
                    mark_walrus_expr_rebound(d, declared, enclosing, map, steps);
                }
                if !def.name.is_empty() {
                    if is_fn_scope {
                        mark_rebound_names(vec![def.name.clone()], declared, enclosing, map, steps);
                    } else {
                        map.insert(def.name.clone(), ScopeTypeBinding::LocalFunc);
                    }
                }
            }
            StmtKind::Import(aliases) => {
                insert_stmt_import_bindings(
                    stmt,
                    aliases,
                    false,
                    scope_imports,
                    enclosing,
                    map,
                    steps,
                );
            }
            StmtKind::ImportFrom { names, .. } => {
                insert_stmt_import_bindings(
                    stmt,
                    names,
                    true,
                    scope_imports,
                    enclosing,
                    map,
                    steps,
                );
            }
            StmtKind::Assign { targets, value } => {
                mark_walrus_expr_rebound(value, declared, enclosing, map, steps);
                let is_none = is_py_none_expr(value);
                for t in targets {
                    let mut names = Vec::new();
                    collect_target_names(t, &mut names);
                    if is_none {
                        for n in names {
                            if map.contains_key(n.as_str())
                                || enclosing.is_some_and(|e| e.is_rebindable(n.as_str(), steps))
                            {
                                map.insert(n, ScopeTypeBinding::Rebound);
                            }
                        }
                    } else {
                        mark_rebound_names(names, declared, enclosing, map, steps);
                    }
                }
            }
            StmtKind::AnnAssign {
                target,
                annotation,
                value,
            } => {
                mark_walrus_expr_rebound(annotation, declared, enclosing, map, steps);
                if let Some(val) = value {
                    mark_walrus_expr_rebound(val, declared, enclosing, map, steps);
                    let mut names = Vec::new();
                    collect_target_names(target, &mut names);
                    if is_py_none_expr(val) {
                        for n in names {
                            if map.contains_key(n.as_str())
                                || enclosing.is_some_and(|e| e.is_rebindable(n.as_str(), steps))
                            {
                                map.insert(n, ScopeTypeBinding::Rebound);
                            }
                        }
                    } else {
                        mark_rebound_names(names, declared, enclosing, map, steps);
                    }
                }
            }
            StmtKind::AugAssign { target, value, .. } => {
                mark_walrus_expr_rebound(value, declared, enclosing, map, steps);
                mark_target_expr_rebound(target, declared, enclosing, map, steps);
            }
            StmtKind::TypeAlias { name, value, .. } => {
                mark_walrus_expr_rebound(value, declared, enclosing, map, steps);
                mark_target_expr_rebound(name, declared, enclosing, map, steps);
            }
            StmtKind::Delete(targets) => {
                for t in targets {
                    mark_target_expr_rebound(t, declared, enclosing, map, steps);
                }
            }
            StmtKind::With { items, body } => {
                for item in items {
                    mark_walrus_expr_rebound(&item.context_expr, declared, enclosing, map, steps);
                    if let Some(vars) = &item.optional_vars {
                        mark_target_expr_rebound(vars, declared, enclosing, map, steps);
                    }
                }
                collect_stmts_type_bindings(body, ctx, map, steps);
            }
            StmtKind::For {
                target,
                iter,
                body,
                orelse,
            } => {
                mark_walrus_expr_rebound(iter, declared, enclosing, map, steps);
                let pre = map.clone();
                let mut after_body = pre.clone();
                mark_target_expr_rebound(target, declared, enclosing, &mut after_body, steps);
                collect_stmts_type_bindings(body, ctx, &mut after_body, steps);
                let mut after_orelse = pre;
                collect_stmts_type_bindings(orelse, ctx, &mut after_orelse, steps);
                *map = merge_branch_type_bindings(
                    &[after_body, after_orelse],
                    tables.file_classes,
                    enclosing,
                    steps,
                );
            }
            StmtKind::If { test, body, orelse } | StmtKind::While { test, body, orelse } => {
                mark_walrus_expr_rebound(test, declared, enclosing, map, steps);
                let pre = map.clone();
                let mut after_body = pre.clone();
                collect_stmts_type_bindings(body, ctx, &mut after_body, steps);
                let mut after_orelse = pre;
                collect_stmts_type_bindings(orelse, ctx, &mut after_orelse, steps);
                *map = merge_branch_type_bindings(
                    &[after_body, after_orelse],
                    tables.file_classes,
                    enclosing,
                    steps,
                );
            }
            StmtKind::Match { subject, cases } => {
                mark_walrus_expr_rebound(subject, declared, enclosing, map, steps);
                let mut running_pre = map.clone();
                let mut branches = Vec::with_capacity(cases.len() + 1);
                let mut has_irrefutable = false;
                for case in cases {
                    let mut pat_names = Vec::new();
                    collect_pattern_names(&case.pattern, &mut pat_names);
                    mark_rebound_names(pat_names, declared, enclosing, &mut running_pre, steps);
                    let mut branch = running_pre.clone();
                    if case.guard.is_none() && is_irrefutable_pattern(&case.pattern) {
                        has_irrefutable = true;
                    }
                    if let Some(guard) = &case.guard {
                        mark_walrus_expr_rebound(
                            guard,
                            declared,
                            enclosing,
                            &mut running_pre,
                            steps,
                        );
                        mark_walrus_expr_rebound(guard, declared, enclosing, &mut branch, steps);
                    }
                    collect_stmts_type_bindings(&case.body, ctx, &mut branch, steps);
                    branches.push(branch);
                }
                if !has_irrefutable {
                    branches.push(running_pre);
                }
                *map = merge_branch_type_bindings(&branches, tables.file_classes, enclosing, steps);
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                let pre = map.clone();
                let mut after_body = pre.clone();
                collect_stmts_type_bindings(body, ctx, &mut after_body, steps);
                collect_stmts_type_bindings(orelse, ctx, &mut after_body, steps);
                let mut branches = Vec::with_capacity(handlers.len() + 1);
                branches.push(after_body);
                for h in handlers {
                    let mut branch = pre.clone();
                    if let Some(t) = &h.type_ {
                        mark_walrus_expr_rebound(t, declared, enclosing, &mut branch, steps);
                    }
                    if let Some(name) = &h.name
                        && !name.is_empty()
                    {
                        mark_rebound_names(
                            vec![name.clone()],
                            declared,
                            enclosing,
                            &mut branch,
                            steps,
                        );
                    }
                    collect_stmts_type_bindings(&h.body, ctx, &mut branch, steps);
                    branches.push(branch);
                }
                *map = merge_branch_type_bindings(&branches, tables.file_classes, enclosing, steps);
                collect_stmts_type_bindings(finalbody, ctx, map, steps);
            }
            StmtKind::Return(Some(e)) | StmtKind::Assert { test: e, .. } | StmtKind::Expr(e) => {
                mark_walrus_expr_rebound(e, declared, enclosing, map, steps);
            }
            StmtKind::Raise { exc, cause } => {
                if let Some(e) = exc {
                    mark_walrus_expr_rebound(e, declared, enclosing, map, steps);
                }
                if let Some(c) = cause {
                    mark_walrus_expr_rebound(c, declared, enclosing, map, steps);
                }
            }
            _ => {}
        }
    }
}

fn build_scope_type_bindings_if_needed(
    stmts: &[Stmt],
    file_idx: usize,
    tables: &ModuleTypeInputs<'_>,
    is_fn_scope: bool,
    enclosing: Option<&EnclosingTypeContext<'_>>,
    steps: &mut usize,
) -> HashMap<String, ScopeTypeBinding> {
    if !scope_has_import_or_class(stmts)
        && !enclosing.is_some_and(|enc| class_body_has_rebind_target(stmts, enc, steps))
    {
        return HashMap::new();
    }
    let mut declared = HashSet::new();
    collect_scope_declared_names_counted(stmts, &mut declared, steps);
    let mut map = HashMap::new();
    let ctx = TypeBindingCtx {
        file_idx,
        tables,
        declared: &declared,
        is_fn_scope,
        enclosing,
    };
    collect_stmts_type_bindings(stmts, &ctx, &mut map, steps);
    *steps += declared.len() + map.len();
    map
}

fn lookup_type_binding<'a>(
    scopes: &'a [TypeScopeFrame],
    name: &str,
) -> Option<&'a ScopeTypeBinding> {
    let in_class_body = scopes.last().is_some_and(|s| s.is_class);
    let last_idx = scopes.len().saturating_sub(1);
    for (idx, frame) in scopes.iter().enumerate().rev() {
        if frame.is_class && (!in_class_body || idx != last_idx) {
            continue;
        }
        if let Some(binding) = frame.bindings.get(name) {
            return Some(binding);
        }
    }
    None
}

fn resolve_abs_mod_file<'a>(
    mod_path: &str,
    file_idx: usize,
    src_is_test: bool,
    tables: &'a ModuleTypeInputs<'a>,
) -> (FilePick, Option<&'a [usize]>) {
    let Some(cands) = tables.abs_mod_to_files.get(mod_path) else {
        return (FilePick::None, None);
    };
    let pick = pick_unique_file_with(
        &tables.files[file_idx],
        cands,
        tables.files,
        src_is_test,
        Some(mod_path),
    );
    (pick, Some(cands.as_slice()))
}

enum ModuleAttrPick<'a> {
    None,
    Unique(usize),
    Ambiguous(&'a [usize]),
}

fn resolve_ann_module_type(
    mod_path: &str,
    short: &str,
    file_idx: usize,
    src_is_test: bool,
    tables: &ModuleTypeInputs<'_>,
) -> PyType {
    let (pick, _) = resolve_abs_mod_file(mod_path, file_idx, src_is_test, tables);
    match pick {
        FilePick::Unique(fidx) => PyType::in_module(
            short,
            fidx,
            tables.file_modules,
            ReceiverTypeSource::Annotation,
        ),
        FilePick::Ambiguous => PyType::ambiguous(short),
        FilePick::None => PyType {
            qualified: if mod_path.is_empty() {
                short.to_owned()
            } else {
                format!("{mod_path}.{short}")
            },
            short: short.to_owned(),
            is_unqualified_local: false,
            origin_file: None,
            is_ambiguous: false,
            source: ReceiverTypeSource::Annotation,
        },
    }
}

fn resolve_prefixed_binding(
    ast_ty: &PyAstType,
    file_idx: usize,
    src_is_test: bool,
    binding: &ScopeTypeBinding,
    tables: &ModuleTypeInputs<'_>,
) -> PyType {
    match binding {
        ScopeTypeBinding::Ambiguous { .. } => PyType::ambiguous(&ast_ty.name),
        ScopeTypeBinding::LocalFunc | ScopeTypeBinding::Rebound => {
            let mut qualified = ast_ty.prefix.join(".");
            qualified.push('.');
            qualified.push_str(&ast_ty.name);
            PyType {
                qualified,
                short: ast_ty.name.clone(),
                is_unqualified_local: false,
                origin_file: None,
                is_ambiguous: false,
                source: ReceiverTypeSource::Guessed,
            }
        }
        ScopeTypeBinding::LocalClass {
            file_idx: def_idx,
            name,
        } => {
            let mut prefix_name = name.clone();
            for seg in ast_ty.prefix.iter().skip(1) {
                prefix_name.push('.');
                prefix_name.push_str(seg);
            }
            PyType {
                qualified: format!("{prefix_name}.{}", ast_ty.name),
                short: ast_ty.name.clone(),
                is_unqualified_local: true,
                origin_file: Some(*def_idx),
                is_ambiguous: false,
                source: ReceiverTypeSource::Annotation,
            }
            .adapt_for_caller(file_idx, tables.file_modules)
        }
        ScopeTypeBinding::PlainPkgHead(head_name) => {
            let mut mod_path = head_name.clone();
            for seg in ast_ty.prefix.iter().skip(1) {
                mod_path.push('.');
                mod_path.push_str(seg);
            }
            resolve_ann_module_type(&mod_path, &ast_ty.name, file_idx, src_is_test, tables)
        }
        ScopeTypeBinding::Import(imp) => {
            if imp.is_ambiguous {
                return PyType::ambiguous(&ast_ty.name);
            }
            if ast_ty.prefix.len() == 1 {
                if let Some(fidx) = imp.module_file {
                    return PyType::in_module(
                        &ast_ty.name,
                        fidx,
                        tables.file_modules,
                        ReceiverTypeSource::Annotation,
                    );
                }
                let qualified = if imp.qualified.is_empty() {
                    ast_ty.name.clone()
                } else {
                    format!("{}.{}", imp.qualified, ast_ty.name)
                };
                return PyType {
                    qualified,
                    short: ast_ty.name.clone(),
                    is_unqualified_local: false,
                    origin_file: imp.symbol_origin_file,
                    is_ambiguous: false,
                    source: ReceiverTypeSource::Annotation,
                };
            }
            let mut mod_path = imp.qualified.clone();
            for seg in ast_ty.prefix.iter().skip(1) {
                if !mod_path.is_empty() {
                    mod_path.push('.');
                }
                mod_path.push_str(seg);
            }
            resolve_ann_module_type(&mod_path, &ast_ty.name, file_idx, src_is_test, tables)
        }
    }
}

pub(super) fn resolve_ast_type_in_scopes(
    ast_ty: &PyAstType,
    file_idx: usize,
    src_is_test: bool,
    scopes: &[TypeScopeFrame],
    tables: &ModuleTypeInputs<'_>,
) -> PyType {
    if let Some(head) = ast_ty.prefix.first() {
        if let Some(binding) = lookup_type_binding(scopes, head.as_str()) {
            return resolve_prefixed_binding(ast_ty, file_idx, src_is_test, binding, tables);
        }
        let mut qualified = ast_ty.prefix.join(".");
        qualified.push('.');
        qualified.push_str(&ast_ty.name);
        return PyType {
            qualified,
            short: ast_ty.name.clone(),
            is_unqualified_local: false,
            origin_file: None,
            is_ambiguous: false,
            source: ReceiverTypeSource::Guessed,
        };
    }
    if let Some(binding) = lookup_type_binding(scopes, ast_ty.name.as_str()) {
        return match binding {
            ScopeTypeBinding::Import(imp) => {
                if imp.is_ambiguous {
                    PyType::ambiguous(&imp.terminal_name)
                } else {
                    PyType {
                        qualified: imp.qualified.clone(),
                        short: imp.terminal_name.clone(),
                        is_unqualified_local: false,
                        origin_file: imp.symbol_origin_file,
                        is_ambiguous: false,
                        source: ReceiverTypeSource::Annotation,
                    }
                }
            }
            ScopeTypeBinding::LocalClass {
                file_idx: def_idx,
                name,
            } => PyType::local(name, *def_idx, ReceiverTypeSource::Annotation)
                .adapt_for_caller(file_idx, tables.file_modules),
            ScopeTypeBinding::PlainPkgHead(_)
            | ScopeTypeBinding::LocalFunc
            | ScopeTypeBinding::Rebound => {
                PyType::local(&ast_ty.name, file_idx, ReceiverTypeSource::Guessed)
            }
            ScopeTypeBinding::Ambiguous { short, .. } => {
                PyType::ambiguous(short.as_deref().unwrap_or(""))
            }
        };
    }
    PyType::local(&ast_ty.name, file_idx, ReceiverTypeSource::Guessed)
}

fn resolve_module_attr_file<'a>(
    value: &Expr,
    file_idx: usize,
    src_is_test: bool,
    scopes: &'a [TypeScopeFrame],
    tables: &'a ModuleTypeInputs<'a>,
) -> ModuleAttrPick<'a> {
    let mut prefix = Vec::new();
    let Some(tail) = collect_attr_segments(value, &mut prefix) else {
        return ModuleAttrPick::None;
    };
    prefix.push(tail);
    let Some(head) = prefix.first() else {
        return ModuleAttrPick::None;
    };
    let Some(binding) = lookup_type_binding(scopes, head.as_str()) else {
        return ModuleAttrPick::None;
    };
    let mod_path = match binding {
        ScopeTypeBinding::Import(imp) => {
            if prefix.len() == 1 {
                if imp.is_ambiguous {
                    return ModuleAttrPick::Ambiguous(&imp.ambiguous_files);
                }
                return imp
                    .module_file
                    .filter(|&f| {
                        src_is_test || !crate::linkers::tests::is_test_path(&tables.files[f])
                    })
                    .map_or(ModuleAttrPick::None, ModuleAttrPick::Unique);
            }
            if imp.is_ambiguous {
                return ModuleAttrPick::Ambiguous(&imp.ambiguous_files);
            }
            let mut full = imp.qualified.clone();
            for seg in prefix.iter().skip(1) {
                if !full.is_empty() {
                    full.push('.');
                }
                full.push_str(seg);
            }
            full
        }
        ScopeTypeBinding::PlainPkgHead(head_name) => {
            let mut full = head_name.clone();
            for seg in prefix.iter().skip(1) {
                full.push('.');
                full.push_str(seg);
            }
            full
        }
        ScopeTypeBinding::LocalClass { .. }
        | ScopeTypeBinding::LocalFunc
        | ScopeTypeBinding::Rebound
        | ScopeTypeBinding::Ambiguous { .. } => {
            return ModuleAttrPick::None;
        }
    };
    let (pick, cands) = resolve_abs_mod_file(&mod_path, file_idx, src_is_test, tables);
    match pick {
        FilePick::Unique(fidx) => ModuleAttrPick::Unique(fidx),
        FilePick::Ambiguous => ModuleAttrPick::Ambiguous(cands.unwrap_or(&[])),
        FilePick::None => ModuleAttrPick::None,
    }
}

fn resolve_ctor_type(
    func: &Expr,
    file_idx: usize,
    src_is_test: bool,
    scopes: &[TypeScopeFrame],
    tables: &ModuleTypeInputs<'_>,
) -> Option<PyType> {
    match &func.kind {
        ExprKind::Name { id, .. } => {
            if let Some(binding) = lookup_type_binding(scopes, id.as_str()) {
                return match binding {
                    ScopeTypeBinding::Import(imp) => {
                        if imp.is_ambiguous {
                            return None;
                        }
                        let orig_fidx = imp.symbol_origin_file?;
                        tables.file_classes[orig_fidx]
                            .contains(imp.terminal_name.as_str())
                            .then(|| PyType {
                                qualified: imp.qualified.clone(),
                                short: imp.terminal_name.clone(),
                                is_unqualified_local: false,
                                origin_file: Some(orig_fidx),
                                is_ambiguous: false,
                                source: ReceiverTypeSource::Constructor,
                            })
                    }
                    ScopeTypeBinding::LocalClass {
                        file_idx: def_idx,
                        name,
                    } => Some(
                        PyType::local(name, *def_idx, ReceiverTypeSource::Constructor)
                            .adapt_for_caller(file_idx, tables.file_modules),
                    ),
                    ScopeTypeBinding::PlainPkgHead(_)
                    | ScopeTypeBinding::LocalFunc
                    | ScopeTypeBinding::Rebound => None,
                    ScopeTypeBinding::Ambiguous {
                        short,
                        has_class_candidate,
                    } => has_class_candidate
                        .then(|| PyType::ambiguous(short.as_deref().unwrap_or(""))),
                };
            }
            tables.file_classes[file_idx]
                .contains(id.as_str())
                .then(|| PyType::local(id, file_idx, ReceiverTypeSource::Guessed))
        }
        ExprKind::Attribute { value, attr, .. } => {
            match resolve_module_attr_file(value, file_idx, src_is_test, scopes, tables) {
                ModuleAttrPick::Unique(target_fidx) => tables.file_classes[target_fidx]
                    .contains(attr.as_str())
                    .then(|| {
                        PyType::in_module(
                            attr,
                            target_fidx,
                            tables.file_modules,
                            ReceiverTypeSource::Module,
                        )
                    }),
                ModuleAttrPick::Ambiguous(cands) => cands
                    .iter()
                    .any(|&f| {
                        (src_is_test || !crate::linkers::tests::is_test_path(&tables.files[f]))
                            && tables.file_classes[f].contains(attr.as_str())
                    })
                    .then(|| PyType::ambiguous(attr)),
                ModuleAttrPick::None => None,
            }
        }
        _ => None,
    }
}

pub(super) struct EnhancedFactsContext<'a> {
    pub(super) file_index: usize,
    pub(super) src_is_test: bool,
    pub(super) tables: &'a ModuleTypeInputs<'a>,
    pub(super) resolved_imports: &'a HashMap<String, ResolvedImport>,
    pub(super) all_file_func_returns: &'a [HashMap<String, Option<PyType>>],
    pub(super) unique_func_returns: &'a HashMap<String, Option<PyType>>,
    pub(super) all_file_class_method_returns: &'a [HashMap<(String, String), Option<PyType>>],
    pub(super) all_file_class_field_types: &'a [HashMap<(String, String), Option<PyType>>],
    pub(super) all_file_class_bases: &'a [HashMap<String, Vec<PyType>>],
}

struct PyScope {
    is_function: bool,
    is_class: bool,
    is_comprehension: bool,
    non_local_decls: HashSet<String>,
    explicit_globals: HashSet<String>,
    nested_fn_defs: HashSet<String>,
    local_bindings: HashSet<String>,
    var_types: HashMap<String, PyType>,
    masked_vars: HashSet<String>,
}

struct RecordedCall {
    receiver: Receiver,
    receiver_type: Option<PyType>,
    is_local: bool,
}

trait NameSink {
    fn push_name(&mut self, name: &str);
}

impl NameSink for Vec<String> {
    fn push_name(&mut self, name: &str) {
        self.push(name.to_owned());
    }
}

impl NameSink for HashSet<String> {
    fn push_name(&mut self, name: &str) {
        self.insert(name.to_owned());
    }
}

fn collect_target_names_sink(expr: &Expr, out: &mut impl NameSink) {
    match &expr.kind {
        ExprKind::Name { id, .. } => {
            if !id.is_empty() {
                out.push_name(id);
            }
        }
        ExprKind::Tuple { elts, .. } | ExprKind::List { elts, .. } => {
            for elt in elts {
                collect_target_names_sink(elt, out);
            }
        }
        ExprKind::Starred { value, .. } => collect_target_names_sink(value, out),
        _ => {}
    }
}

fn collect_target_names(expr: &Expr, out: &mut Vec<String>) {
    collect_target_names_sink(expr, out);
}

fn collect_target_names_into(expr: &Expr, out: &mut HashSet<String>) {
    collect_target_names_sink(expr, out);
}

fn collect_walrus_targets_sink(expr: &Expr, out: &mut impl NameSink) {
    if let ExprKind::NamedExpr { target, .. } = &expr.kind {
        collect_target_names_sink(target, out);
    }
    ast::for_each_child(Node::Expr(expr), &mut |child| match child {
        Node::Expr(e) => collect_walrus_targets_sink(e, out),
        Node::Keyword(k) => collect_walrus_targets_sink(&k.value, out),
        Node::Comprehension(c) => {
            collect_walrus_targets_sink(&c.iter, out);
            for cond in &c.ifs {
                collect_walrus_targets_sink(cond, out);
            }
        }
        _ => {}
    });
}

fn collect_walrus_targets(expr: &Expr, out: &mut Vec<String>) {
    collect_walrus_targets_sink(expr, out);
}

fn collect_walrus_targets_into(expr: &Expr, out: &mut HashSet<String>) {
    collect_walrus_targets_sink(expr, out);
}

fn collect_pattern_names_sink(pat: &ast::Pattern, out: &mut impl NameSink) {
    match pat {
        ast::Pattern::As { pattern, name } => {
            if let Some(n) = name
                && !n.is_empty()
            {
                out.push_name(n);
            }
            if let Some(inner) = pattern {
                collect_pattern_names_sink(inner, out);
            }
        }
        ast::Pattern::Star(opt) => {
            if let Some(n) = opt
                && !n.is_empty()
            {
                out.push_name(n);
            }
        }
        ast::Pattern::Sequence(items) | ast::Pattern::Or(items) => {
            for item in items {
                collect_pattern_names_sink(item, out);
            }
        }
        ast::Pattern::Mapping { patterns, rest, .. } => {
            for p in patterns {
                collect_pattern_names_sink(p, out);
            }
            if let Some(n) = rest
                && !n.is_empty()
            {
                out.push_name(n);
            }
        }
        ast::Pattern::Class {
            patterns,
            kwd_patterns,
            ..
        } => {
            for p in patterns.iter().chain(kwd_patterns) {
                collect_pattern_names_sink(p, out);
            }
        }
        ast::Pattern::Value(_) | ast::Pattern::Singleton => {}
    }
}

fn collect_pattern_names(pat: &ast::Pattern, out: &mut Vec<String>) {
    collect_pattern_names_sink(pat, out);
}

fn collect_pattern_names_into(pat: &ast::Pattern, out: &mut HashSet<String>) {
    collect_pattern_names_sink(pat, out);
}

#[allow(clippy::too_many_lines)]
fn scan_fn_scope_decls(body: &[Stmt], scope: &mut PyScope) -> usize {
    let mut steps = 0usize;
    let mut scope_defs: HashSet<String> = HashSet::new();
    let mut stack: Vec<&Stmt> = body.iter().collect();
    while let Some(stmt) = stack.pop() {
        steps += 1;
        match &stmt.kind {
            StmtKind::FunctionDef(def) => {
                // Nested defs produce Symbols; never descend or mark as non-symbol locals.
                if !def.name.is_empty() {
                    scope_defs.insert(def.name.clone());
                    scope.nested_fn_defs.insert(def.name.clone());
                }
            }
            StmtKind::ClassDef(def) => {
                if !def.name.is_empty() {
                    scope_defs.insert(def.name.clone());
                }
            }
            StmtKind::Global(names) => {
                for name in names {
                    scope.explicit_globals.insert(name.clone());
                    scope.non_local_decls.insert(name.clone());
                }
            }
            StmtKind::Nonlocal(names) => {
                for name in names {
                    scope.non_local_decls.insert(name.clone());
                }
            }
            StmtKind::Import(aliases) => {
                for a in aliases {
                    let bound = a
                        .asname
                        .as_deref()
                        .unwrap_or_else(|| a.name.split('.').next().unwrap_or(&a.name));
                    if !bound.is_empty() {
                        scope_defs.insert(bound.to_owned());
                    }
                }
            }
            StmtKind::ImportFrom { names, .. } => {
                for a in names {
                    let bound = a.asname.as_deref().unwrap_or(a.name.as_str());
                    if !bound.is_empty() && bound != "*" {
                        scope_defs.insert(bound.to_owned());
                    }
                }
            }
            StmtKind::Assign { targets, value } => {
                for t in targets {
                    collect_expr_targets_to_bindings(t, scope);
                }
                let mut walrus = Vec::new();
                collect_walrus_targets(value, &mut walrus);
                record_names(&walrus, scope);
            }
            StmtKind::AnnAssign { target, value, .. } => {
                collect_expr_targets_to_bindings(target, scope);
                if let Some(val) = value {
                    let mut walrus = Vec::new();
                    collect_walrus_targets(val, &mut walrus);
                    record_names(&walrus, scope);
                }
            }
            StmtKind::AugAssign { target, value, .. } => {
                collect_expr_targets_to_bindings(target, scope);
                let mut walrus = Vec::new();
                collect_walrus_targets(value, &mut walrus);
                record_names(&walrus, scope);
            }
            StmtKind::For {
                target,
                iter,
                body,
                orelse,
            } => {
                collect_expr_targets_to_bindings(target, scope);
                let mut walrus = Vec::new();
                collect_walrus_targets(iter, &mut walrus);
                record_names(&walrus, scope);
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { items, body } => {
                for item in items {
                    if let Some(vars) = &item.optional_vars {
                        collect_expr_targets_to_bindings(vars, scope);
                    }
                    let mut walrus = Vec::new();
                    collect_walrus_targets(&item.context_expr, &mut walrus);
                    record_names(&walrus, scope);
                }
                stack.extend(body.iter());
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for handler in handlers {
                    if let Some(name) = &handler.name
                        && !name.is_empty()
                    {
                        scope.local_bindings.insert(name.clone());
                    }
                    stack.extend(handler.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            StmtKind::If { test, body, orelse } | StmtKind::While { test, body, orelse } => {
                let mut walrus = Vec::new();
                collect_walrus_targets(test, &mut walrus);
                record_names(&walrus, scope);
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::Match { subject, cases } => {
                let mut walrus = Vec::new();
                collect_walrus_targets(subject, &mut walrus);
                record_names(&walrus, scope);
                for case in cases {
                    let mut pnames = Vec::new();
                    collect_pattern_names(&case.pattern, &mut pnames);
                    record_names(&pnames, scope);
                    if let Some(g) = &case.guard {
                        let mut gnames = Vec::new();
                        collect_walrus_targets(g, &mut gnames);
                        record_names(&gnames, scope);
                    }
                    stack.extend(case.body.iter());
                }
            }
            StmtKind::Return(Some(e)) | StmtKind::Assert { test: e, .. } | StmtKind::Expr(e) => {
                let mut walrus = Vec::new();
                collect_walrus_targets(e, &mut walrus);
                record_names(&walrus, scope);
            }
            _ => {}
        }
    }
    for g in &scope.non_local_decls {
        scope.local_bindings.remove(g);
    }
    for d in &scope_defs {
        scope.local_bindings.remove(d);
        scope.non_local_decls.insert(d.clone());
    }
    steps
}

fn record_names(names: &[String], scope: &mut PyScope) {
    for n in names {
        scope.local_bindings.insert(n.clone());
    }
}

fn collect_expr_targets_to_bindings(expr: &Expr, scope: &mut PyScope) {
    let mut names = Vec::new();
    collect_target_names(expr, &mut names);
    record_names(&names, scope);
}

fn collect_all_global_decls(stmts: &[Stmt], out: &mut HashSet<String>) {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::Global(names) => out.extend(names.iter().filter(|n| !n.is_empty()).cloned()),
            StmtKind::FunctionDef(def) => stack.extend(def.body.iter()),
            StmtKind::ClassDef(cls) => stack.extend(cls.body.iter()),
            StmtKind::For { body, orelse, .. }
            | StmtKind::While { body, orelse, .. }
            | StmtKind::If { body, orelse, .. } => {
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { body, .. } => stack.extend(body.iter()),
            StmtKind::Match { cases, .. } => {
                for c in cases {
                    stack.extend(c.body.iter());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            _ => {}
        }
    }
}

fn collect_nested_nonlocal_decls(stmts: &[Stmt], in_nested_fn: bool, out: &mut HashSet<String>) {
    for stmt in stmts {
        match &stmt.kind {
            StmtKind::Nonlocal(names) if in_nested_fn => {
                out.extend(names.iter().filter(|n| !n.is_empty()).cloned());
            }
            StmtKind::FunctionDef(def) => {
                collect_nested_nonlocal_decls(&def.body, true, out);
            }
            StmtKind::ClassDef(cls) => {
                collect_nested_nonlocal_decls(&cls.body, in_nested_fn, out);
            }
            StmtKind::For { body, orelse, .. }
            | StmtKind::While { body, orelse, .. }
            | StmtKind::If { body, orelse, .. } => {
                collect_nested_nonlocal_decls(body, in_nested_fn, out);
                collect_nested_nonlocal_decls(orelse, in_nested_fn, out);
            }
            StmtKind::With { body, .. } => {
                collect_nested_nonlocal_decls(body, in_nested_fn, out);
            }
            StmtKind::Match { cases, .. } => {
                for c in cases {
                    collect_nested_nonlocal_decls(&c.body, in_nested_fn, out);
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                collect_nested_nonlocal_decls(body, in_nested_fn, out);
                for h in handlers {
                    collect_nested_nonlocal_decls(&h.body, in_nested_fn, out);
                }
                collect_nested_nonlocal_decls(orelse, in_nested_fn, out);
                collect_nested_nonlocal_decls(finalbody, in_nested_fn, out);
            }
            _ => {}
        }
    }
}

#[allow(clippy::too_many_lines)]
fn collect_assigned_names_in_stmts(stmts: &[Stmt], out: &mut HashSet<String>) -> usize {
    let mut steps = 0usize;
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        steps += 1;
        match &stmt.kind {
            StmtKind::FunctionDef(def) => {
                if !def.name.is_empty() {
                    out.insert(def.name.clone());
                }
                let mut tmp = PyScope {
                    is_function: true,
                    is_class: false,
                    is_comprehension: false,
                    non_local_decls: HashSet::new(),
                    explicit_globals: HashSet::new(),
                    nested_fn_defs: HashSet::new(),
                    local_bindings: HashSet::new(),
                    var_types: HashMap::new(),
                    masked_vars: HashSet::new(),
                };
                steps += scan_fn_scope_decls(&def.body, &mut tmp);
                out.extend(tmp.non_local_decls);
            }
            StmtKind::ClassDef(cls) => {
                if !cls.name.is_empty() {
                    out.insert(cls.name.clone());
                }
            }
            StmtKind::Assign { targets, value } => {
                let mut names = Vec::new();
                for t in targets {
                    collect_target_names(t, &mut names);
                }
                collect_walrus_targets(value, &mut names);
                out.extend(names);
            }
            StmtKind::AnnAssign {
                target,
                annotation,
                value,
            } => {
                let mut names = Vec::new();
                collect_target_names(target, &mut names);
                collect_walrus_targets(annotation, &mut names);
                if let Some(v) = value {
                    collect_walrus_targets(v, &mut names);
                }
                out.extend(names);
            }
            StmtKind::AugAssign { target, value, .. } => {
                let mut names = Vec::new();
                collect_target_names(target, &mut names);
                collect_walrus_targets(value, &mut names);
                out.extend(names);
            }
            StmtKind::Delete(targets) => {
                let mut names = Vec::new();
                for t in targets {
                    collect_target_names(t, &mut names);
                }
                out.extend(names);
            }
            StmtKind::For {
                target,
                iter,
                body,
                orelse,
            } => {
                let mut names = Vec::new();
                collect_target_names(target, &mut names);
                collect_walrus_targets(iter, &mut names);
                out.extend(names);
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::While { test, body, orelse } | StmtKind::If { test, body, orelse } => {
                let mut names = Vec::new();
                collect_walrus_targets(test, &mut names);
                out.extend(names);
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { items, body } => {
                let mut names = Vec::new();
                for item in items {
                    collect_walrus_targets(&item.context_expr, &mut names);
                    if let Some(vars) = &item.optional_vars {
                        collect_target_names(vars, &mut names);
                    }
                }
                out.extend(names);
                stack.extend(body.iter());
            }
            StmtKind::Match { subject, cases } => {
                let mut names = Vec::new();
                collect_walrus_targets(subject, &mut names);
                for c in cases {
                    collect_pattern_names(&c.pattern, &mut names);
                    if let Some(g) = &c.guard {
                        collect_walrus_targets(g, &mut names);
                    }
                    stack.extend(c.body.iter());
                }
                out.extend(names);
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    if let Some(name) = &h.name
                        && !name.is_empty()
                    {
                        out.insert(name.clone());
                    }
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            StmtKind::Import(aliases) | StmtKind::ImportFrom { names: aliases, .. } => {
                for a in aliases {
                    let bound = a
                        .asname
                        .as_deref()
                        .unwrap_or_else(|| a.name.split('.').next().unwrap_or(&a.name));
                    if !bound.is_empty() {
                        out.insert(bound.to_owned());
                    }
                }
            }
            StmtKind::Return(Some(e)) | StmtKind::Assert { test: e, .. } | StmtKind::Expr(e) => {
                let mut names = Vec::new();
                collect_walrus_targets(e, &mut names);
                out.extend(names);
            }
            StmtKind::Raise { exc, cause } => {
                let mut names = Vec::new();
                if let Some(e) = exc {
                    collect_walrus_targets(e, &mut names);
                }
                if let Some(c) = cause {
                    collect_walrus_targets(c, &mut names);
                }
                out.extend(names);
            }
            _ => {}
        }
    }
    steps
}

fn stmt_list_has_break(stmts: &[Stmt]) -> bool {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::Break => return true,
            StmtKind::If { body, orelse, .. } => {
                stack.extend(body.iter());
                stack.extend(orelse.iter());
            }
            StmtKind::With { body, .. } => stack.extend(body.iter()),
            StmtKind::Match { cases, .. } => {
                for c in cases {
                    stack.extend(c.body.iter());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(body.iter());
                for h in handlers {
                    stack.extend(h.body.iter());
                }
                stack.extend(orelse.iter());
                stack.extend(finalbody.iter());
            }
            _ => {}
        }
    }
    false
}

fn stmt_terminates(stmt: &Stmt) -> bool {
    match &stmt.kind {
        StmtKind::Return(_) | StmtKind::Raise { .. } | StmtKind::Break | StmtKind::Continue => true,
        StmtKind::If { body, orelse, .. } => {
            !orelse.is_empty() && stmt_list_terminates(body) && stmt_list_terminates(orelse)
        }
        StmtKind::Match { cases, .. } => {
            cases
                .iter()
                .any(|c| c.guard.is_none() && is_irrefutable_pattern(&c.pattern))
                && cases.iter().all(|c| stmt_list_terminates(&c.body))
        }
        StmtKind::Try {
            body,
            handlers,
            orelse,
            finalbody,
        } => {
            stmt_list_terminates(finalbody)
                || ((stmt_list_terminates(body) || stmt_list_terminates(orelse))
                    && handlers.iter().all(|h| stmt_list_terminates(&h.body)))
        }
        _ => false,
    }
}

fn stmt_list_terminates(stmts: &[Stmt]) -> bool {
    stmts.iter().any(stmt_terminates)
}

fn is_irrefutable_pattern(pat: &ast::Pattern) -> bool {
    match pat {
        ast::Pattern::As { pattern: None, .. } => true,
        ast::Pattern::As {
            pattern: Some(inner),
            ..
        } => is_irrefutable_pattern(inner),
        ast::Pattern::Or(alts) => alts.iter().any(is_irrefutable_pattern),
        _ => false,
    }
}

fn merge_branch_var_types(branches: &[HashMap<String, PyType>]) -> HashMap<String, PyType> {
    let Some(first) = branches.first() else {
        return HashMap::new();
    };
    if branches.len() == 1 {
        return first.clone();
    }
    first
        .iter()
        .filter_map(|(k, v)| {
            let mut merged_src = v.source;
            for b in &branches[1..] {
                let other = b.get(k)?;
                if !v.same_type(other) {
                    return None;
                }
                merged_src = merged_src.merge(other.source);
            }
            Some((k.clone(), v.clone().with_source(merged_src)))
        })
        .collect()
}

struct EnhancedFactsWalker<'a, 's> {
    ctx: &'a EnhancedFactsContext<'a>,
    type_params: Vec<HashSet<String>>,
    class_stack: Vec<String>,
    type_scopes: Vec<TypeScopeFrame>,
    decorator_scopes: Vec<DecoratorScopeInfo>,
    scopes: Vec<PyScope>,
    /// Variables reassigned later in the same block or in an enclosing loop;
    /// nested functions/lambdas/comprehensions must not capture stale types for them.
    closure_mask_counts: HashMap<String, usize>,
    assigned_scan_steps: usize,
    class_scope_steps: usize,
    calls: HashMap<(u32, u32, u32, u32, &'s str), RecordedCall>,
    assigned: HashMap<(u32, u32), String>,
    local_refs: HashSet<(u32, u32, String)>,
}

const KNOWN_METHOD_DECORATORS: &[&str] = &[
    "classmethod",
    "property",
    "cached_property",
    "abstractmethod",
    "abstractproperty",
    "abstractclassmethod",
    "override",
    "final",
    "overload",
    "deprecated",
    "no_type_check",
    "dataclass_transform",
    "cache",
    "lru_cache",
    "wraps",
    "contextmanager",
    "asynccontextmanager",
    "fixture",
    "retry",
    "backoff",
    "computed_field",
    "field_validator",
    "validator",
    "root_validator",
    "model_validator",
    "singledispatchmethod",
];

fn push_control_flow_children<'a>(kind: &'a StmtKind, stack: &mut Vec<&'a Stmt>) {
    match kind {
        StmtKind::If { body, orelse, .. }
        | StmtKind::For { body, orelse, .. }
        | StmtKind::While { body, orelse, .. } => {
            stack.extend(body.iter());
            stack.extend(orelse.iter());
        }
        StmtKind::With { body, .. } => stack.extend(body.iter()),
        StmtKind::Match { cases, .. } => {
            for c in cases {
                stack.extend(c.body.iter());
            }
        }
        StmtKind::Try {
            body,
            handlers,
            orelse,
            finalbody,
        } => {
            stack.extend(body.iter());
            for h in handlers {
                stack.extend(h.body.iter());
            }
            stack.extend(orelse.iter());
            stack.extend(finalbody.iter());
        }
        _ => {}
    }
}

fn parent_has_sm_callable(name: &str, parent_scopes: &[DecoratorScopeInfo]) -> bool {
    for scope in parent_scopes.iter().rev() {
        if scope.is_class {
            continue;
        }
        if scope.sm_callables.contains(name) {
            return true;
        }
        if scope.tainted_rebinds.contains(name)
            || scope.method_dec_aliases.contains(name)
            || scope.local_defs.contains(name)
        {
            return false;
        }
    }
    false
}

fn expr_is_staticmethod_ref(
    expr: &Expr,
    local_sm: &HashSet<String>,
    local_non_sm: &HashSet<String>,
    parent_scopes: &[DecoratorScopeInfo],
) -> bool {
    match &expr.kind {
        ExprKind::Name { id, .. } => {
            matches!(id.as_str(), "staticmethod" | "abstractstaticmethod")
                || local_sm.contains(id.as_str())
                || (!local_non_sm.contains(id.as_str())
                    && parent_has_sm_callable(id.as_str(), parent_scopes))
        }
        ExprKind::Attribute { attr, .. } => {
            matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod")
        }
        ExprKind::Call { func, .. } => {
            expr_is_staticmethod_ref(func, local_sm, local_non_sm, parent_scopes)
        }
        ExprKind::Lambda { body, .. } => {
            expr_is_staticmethod_ref(body, local_sm, local_non_sm, parent_scopes)
        }
        _ => false,
    }
}

const MAX_SM_HELPER_DEPTH: usize = 8;

fn fn_returns_staticmethod(
    stmts: &[Stmt],
    local_outer_sm: &HashSet<String>,
    parent_scopes: &[DecoratorScopeInfo],
) -> bool {
    fn_returns_staticmethod_bounded(stmts, local_outer_sm, parent_scopes, 0)
}

fn fn_returns_staticmethod_bounded(
    stmts: &[Stmt],
    local_outer_sm: &HashSet<String>,
    parent_scopes: &[DecoratorScopeInfo],
    depth: usize,
) -> bool {
    let mut local_sm: HashSet<String> = HashSet::new();
    let mut local_non_sm: HashSet<String> = HashSet::new();
    let mut stack: Vec<&Stmt> = stmts.iter().rev().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::ImportFrom { names, .. } => {
                for alias in names {
                    if alias.name == "*" {
                        local_sm.clear();
                        continue;
                    }
                    let local = import_bound_head(alias, true);
                    if !local.is_empty() {
                        if matches!(alias.name.as_str(), "staticmethod" | "abstractstaticmethod") {
                            local_non_sm.remove(local);
                            local_sm.insert(local.to_owned());
                        } else {
                            local_sm.remove(local);
                            local_non_sm.insert(local.to_owned());
                        }
                    }
                }
            }
            StmtKind::Return(Some(expr)) => {
                let matches_local = matches!(&expr.kind, ExprKind::Name { id, .. } if local_outer_sm.contains(id.as_str()) && !local_non_sm.contains(id.as_str()));
                if matches_local
                    || expr_is_staticmethod_ref(expr, &local_sm, &local_non_sm, parent_scopes)
                {
                    return true;
                }
            }
            StmtKind::Assign { targets, value } => {
                let is_sm = expr_is_staticmethod_ref(
                    value,
                    &local_sm,
                    &local_non_sm,
                    parent_scopes,
                ) || matches!(&value.kind, ExprKind::Name { id, .. } if local_outer_sm.contains(id.as_str()) && !local_non_sm.contains(id.as_str()));
                for t in targets {
                    let mut names = Vec::new();
                    collect_target_names(t, &mut names);
                    for n in names {
                        if is_sm && matches!(&t.kind, ExprKind::Name { .. }) {
                            local_non_sm.remove(n.as_str());
                            local_sm.insert(n);
                        } else {
                            local_sm.remove(n.as_str());
                            local_non_sm.insert(n);
                        }
                    }
                }
            }
            StmtKind::AnnAssign {
                target,
                value: Some(value),
                ..
            } => {
                let is_sm = expr_is_staticmethod_ref(
                    value,
                    &local_sm,
                    &local_non_sm,
                    parent_scopes,
                ) || matches!(&value.kind, ExprKind::Name { id, .. } if local_outer_sm.contains(id.as_str()) && !local_non_sm.contains(id.as_str()));
                let mut names = Vec::new();
                collect_target_names(target, &mut names);
                for n in names {
                    if is_sm && matches!(&target.kind, ExprKind::Name { .. }) {
                        local_non_sm.remove(n.as_str());
                        local_sm.insert(n);
                    } else {
                        local_sm.remove(n.as_str());
                        local_non_sm.insert(n);
                    }
                }
            }
            StmtKind::FunctionDef(inner) if !inner.name.is_empty() => {
                if depth < MAX_SM_HELPER_DEPTH
                    && fn_returns_staticmethod_bounded(
                        &inner.body,
                        local_outer_sm,
                        parent_scopes,
                        depth + 1,
                    )
                {
                    local_non_sm.remove(inner.name.as_str());
                    local_sm.insert(inner.name.clone());
                } else {
                    local_sm.remove(inner.name.as_str());
                    local_non_sm.insert(inner.name.clone());
                }
            }
            StmtKind::ClassDef(_) | StmtKind::FunctionDef(_) => {}
            _ => push_control_flow_children(&stmt.kind, &mut stack),
        }
    }
    false
}

#[derive(Clone, Default)]
struct DecoratorScopeInfo {
    is_class: bool,
    local_defs: HashSet<String>,
    tainted_rebinds: HashSet<String>,
    method_dec_aliases: HashSet<String>,
    star_valid_defs: HashSet<String>,
    sm_callables: HashSet<String>,
    post_non_methods: HashSet<String>,
    seen_imports: HashSet<String>,
    from_imports: Vec<(u32, u32, String)>,
    star_imports: Vec<(u32, u32)>,
    has_star_import: bool,
    has_unresolved_star: bool,
}

#[derive(Default)]
pub(super) struct ModuleDecoratorSummary {
    pub(super) valid_defs: HashSet<String>,
    pub(super) sm_callables: HashSet<String>,
    pub(super) value_rebinds: HashSet<String>,
    pub(super) locally_bound: HashSet<String>,
    pub(super) explicit_all: Option<HashSet<String>>,
    pub(super) has_dynamic_all: bool,
    pub(super) module_from_imports: Vec<(u32, u32, String)>,
    pub(super) module_star_imports: Vec<(u32, u32)>,
}

pub(super) fn is_known_method_decorator(name: &str) -> bool {
    KNOWN_METHOD_DECORATORS.contains(&name)
}

enum LocalDecStatus {
    Blocked,
    ValidDirect,
    ValidStar,
}

fn scopes_have_unresolved_star(dec_scopes: &[DecoratorScopeInfo]) -> bool {
    let innermost_idx = dec_scopes.len().saturating_sub(1);
    dec_scopes
        .iter()
        .enumerate()
        .any(|(idx, frame)| (!frame.is_class || idx == innermost_idx) && frame.has_unresolved_star)
}

fn scope_has_class_def(stmts: &[Stmt]) -> bool {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        match &stmt.kind {
            StmtKind::ClassDef(_) => return true,
            StmtKind::FunctionDef(def) => stack.extend(def.body.iter()),
            other => push_control_flow_children(other, &mut stack),
        }
    }
    false
}

fn class_needs_decorator_scope(stmts: &[Stmt], steps: &mut usize) -> bool {
    let mut stack: Vec<&Stmt> = stmts.iter().collect();
    while let Some(stmt) = stack.pop() {
        *steps += 1;
        match &stmt.kind {
            StmtKind::ClassDef(_) => return true,
            StmtKind::ImportFrom { names, .. } if names.iter().any(|a| a.name == "*") => {
                return true;
            }
            StmtKind::FunctionDef(def) => {
                if !def.decorators.is_empty() || scope_has_class_def(&def.body) {
                    return true;
                }
            }
            StmtKind::Assign { value, .. }
            | StmtKind::AnnAssign {
                value: Some(value), ..
            } if matches!(&value.kind, ExprKind::Call { .. }) => return true,
            other => push_control_flow_children(other, &mut stack),
        }
    }
    false
}

#[derive(Clone, Copy)]
struct DecoratorEvalEnv<'a> {
    type_scopes: &'a [TypeScopeFrame],
    file_idx: usize,
    tables: &'a ModuleTypeInputs<'a>,
}

fn is_external_module_expr(
    value: &Expr,
    cur: Option<&DecoratorScopeInfo>,
    dec_scopes: &[DecoratorScopeInfo],
    type_scopes: &[TypeScopeFrame],
) -> bool {
    let Some(root) = root_expr_name(value) else {
        return false;
    };
    if cur.is_some_and(|c| {
        c.sm_callables.contains(root)
            || c.tainted_rebinds.contains(root)
            || c.local_defs.contains(root)
            || c.method_dec_aliases.contains(root)
            || c.star_valid_defs.contains(root)
    }) || lookup_local_dec_name(root, dec_scopes).is_some()
    {
        return false;
    }
    match lookup_type_binding(type_scopes, root) {
        Some(ScopeTypeBinding::Import(imp)) => {
            !imp.is_ambiguous
                && imp.module_file.is_none()
                && imp.symbol_origin_file.is_none()
                && imp.container_module_file.is_none()
        }
        Some(ScopeTypeBinding::PlainPkgHead(_)) => true,
        None => {
            root == "builtins"
                && !cur.is_some_and(|c| c.has_unresolved_star)
                && !scopes_have_unresolved_star(dec_scopes)
        }
        Some(_) => false,
    }
}

fn dec_root_blocked(
    expr: &Expr,
    cur: &DecoratorScopeInfo,
    parent_scopes: &[DecoratorScopeInfo],
) -> bool {
    root_expr_name(expr).is_some_and(|root| {
        if cur.sm_callables.contains(root) || cur.tainted_rebinds.contains(root) {
            return true;
        }
        if cur.method_dec_aliases.contains(root)
            || cur.star_valid_defs.contains(root)
            || cur.local_defs.contains(root)
        {
            return false;
        }
        matches!(
            lookup_local_dec_name(root, parent_scopes),
            Some(LocalDecStatus::Blocked)
        )
    })
}

fn expr_is_resolved_sm_value(
    expr: &Expr,
    cur: &DecoratorScopeInfo,
    visible_sm: &HashSet<String>,
    parent_scopes: &[DecoratorScopeInfo],
    env: Option<DecoratorEvalEnv<'_>>,
) -> bool {
    let empty_non_sm = HashSet::new();
    if expr_is_staticmethod_ref(expr, visible_sm, &empty_non_sm, parent_scopes) {
        return true;
    }
    let Some(env) = env else {
        return false;
    };
    match &expr.kind {
        ExprKind::Name { id, .. } => {
            !cur.local_defs.contains(id.as_str())
                && !cur.method_dec_aliases.contains(id.as_str())
                && lookup_local_dec_name(id.as_str(), parent_scopes).is_none()
                && is_imported_sm_callable(id.as_str(), env)
        }
        ExprKind::Attribute { value, attr, .. } => {
            matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod")
                || (!dec_root_blocked(value, cur, parent_scopes)
                    && matches!(
                        resolve_module_attr_file(
                            value,
                            env.file_idx,
                            false,
                            env.type_scopes,
                            env.tables,
                        ),
                        ModuleAttrPick::Unique(orig)
                            if env.tables.file_sm_callables[orig].contains(attr.as_str())
                    ))
        }
        ExprKind::Call { func, .. } => {
            let shadowed_local = matches!(&func.kind, ExprKind::Name { id, .. }
                if cur.tainted_rebinds.contains(id.as_str())
                    || cur.method_dec_aliases.contains(id.as_str())
                    || cur.star_valid_defs.contains(id.as_str())
                    || cur.local_defs.contains(id.as_str()));
            !shadowed_local && callee_produces_staticmethod(func, parent_scopes, env)
        }
        _ => false,
    }
}

fn expr_is_transparent_decorator_value(
    expr: &Expr,
    cur: &DecoratorScopeInfo,
    parent_scopes: &[DecoratorScopeInfo],
    env: Option<DecoratorEvalEnv<'_>>,
) -> bool {
    match &expr.kind {
        ExprKind::Name { id, .. } => {
            if matches!(id.as_str(), "staticmethod" | "abstractstaticmethod")
                || cur.sm_callables.contains(id.as_str())
                || cur.tainted_rebinds.contains(id.as_str())
            {
                return false;
            }
            if cur.method_dec_aliases.contains(id.as_str())
                || cur.local_defs.contains(id.as_str())
                || (!cur.has_unresolved_star
                    && !scopes_have_unresolved_star(parent_scopes)
                    && cur.star_valid_defs.contains(id.as_str()))
            {
                return true;
            }
            if let Some(env) = env {
                !cur.has_unresolved_star && decorator_allows_method_self(expr, parent_scopes, env)
            } else {
                !cur.has_star_import
                    && !cur.from_imports.iter().any(|(_, _, local)| local == id)
                    && matches!(id.as_str(), "classmethod" | "property")
            }
        }
        ExprKind::Attribute { value, attr, .. } => {
            !matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod")
                && !dec_root_blocked(value, cur, parent_scopes)
                && env.is_some_and(|e| decorator_allows_method_self(expr, parent_scopes, e))
        }
        ExprKind::Call { func, .. } => {
            let Some(env) = env else {
                return false;
            };
            match &func.kind {
                ExprKind::Name { id, .. } => {
                    if cur.sm_callables.contains(id.as_str())
                        || cur.tainted_rebinds.contains(id.as_str())
                        || cur.local_defs.contains(id.as_str())
                        || cur.method_dec_aliases.contains(id.as_str())
                        || cur.star_valid_defs.contains(id.as_str())
                        || lookup_local_dec_name(id.as_str(), parent_scopes).is_some()
                    {
                        return false;
                    }
                    matches!(
                        lookup_type_binding(env.type_scopes, id.as_str()),
                        Some(ScopeTypeBinding::Import(imp))
                            if !imp.is_ambiguous
                                && imp.module_file.is_none()
                                && imp.symbol_origin_file.is_none()
                                && imp.container_module_file.is_none()
                                && KNOWN_METHOD_DECORATORS.contains(&imp.terminal_name.as_str())
                    )
                }
                ExprKind::Attribute { value, attr, .. } => {
                    !matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod")
                        && matches!(
                            resolve_module_attr_file(
                                value,
                                env.file_idx,
                                false,
                                env.type_scopes,
                                env.tables,
                            ),
                            ModuleAttrPick::None
                        )
                        && is_external_module_expr(value, Some(cur), parent_scopes, env.type_scopes)
                        && (KNOWN_METHOD_DECORATORS.contains(&attr.as_str())
                            || matches!(
                                attr.as_str(),
                                "parametrize"
                                    | "skip"
                                    | "skipif"
                                    | "xfail"
                                    | "usefixtures"
                                    | "filterwarnings"
                                    | "timeout"
                                    | "patch"
                            ))
                }
                _ => false,
            }
        }
        _ => false,
    }
}

impl DecoratorScopeInfo {
    fn mark_tainted(&mut self, name: String) {
        self.method_dec_aliases.remove(name.as_str());
        self.star_valid_defs.remove(name.as_str());
        self.tainted_rebinds.insert(name);
    }

    fn taint_all_prior_bindings(&mut self) {
        let names: Vec<String> = self
            .method_dec_aliases
            .iter()
            .chain(&self.star_valid_defs)
            .chain(&self.local_defs)
            .chain(&self.seen_imports)
            .cloned()
            .collect();
        for name in names {
            self.mark_tainted(name);
        }
    }

    fn mark_tainted_walrus(&mut self, expr: &Expr) {
        let mut names = Vec::new();
        collect_walrus_targets(expr, &mut names);
        for n in names {
            self.mark_tainted(n);
        }
    }

    fn mark_tainted_target(&mut self, target: &Expr) {
        let mut names = Vec::new();
        collect_target_names(target, &mut names);
        for n in names {
            self.mark_tainted(n);
        }
    }

    fn record_assigned_targets<'s>(
        &mut self,
        targets: &[Expr],
        value: &'s Expr,
        visible_sm: &mut HashSet<String>,
        parent_scopes: &[Self],
        env: Option<DecoratorEvalEnv<'_>>,
        post_calls: &mut Vec<(String, &'s Expr)>,
    ) {
        self.mark_tainted_walrus(value);
        let is_sm = expr_is_resolved_sm_value(value, self, visible_sm, parent_scopes, env);
        let is_transparent =
            !is_sm && expr_is_transparent_decorator_value(value, self, parent_scopes, env);
        for t in targets {
            let mut names = Vec::new();
            collect_target_names(t, &mut names);
            if self.is_class
                && let ExprKind::Name { id: m, .. } = &t.kind
                && let ExprKind::Call { func, args, .. } = &value.kind
                && let Some(first) = args.first()
                && matches!(&first.kind, ExprKind::Name { id: arg, .. } if arg == m)
            {
                post_calls.push((m.clone(), func));
            }
            for n in names {
                if is_sm && matches!(&t.kind, ExprKind::Name { .. }) {
                    self.sm_callables.insert(n.clone());
                    visible_sm.insert(n.clone());
                    self.mark_tainted(n);
                } else if is_transparent
                    && matches!(&t.kind, ExprKind::Name { .. })
                    && !self.tainted_rebinds.contains(n.as_str())
                {
                    self.method_dec_aliases.insert(n);
                } else {
                    self.mark_tainted(n);
                }
            }
        }
    }

    fn collect_control_flow<'s>(&mut self, kind: &'s StmtKind, stack: &mut Vec<&'s Stmt>) {
        match kind {
            StmtKind::With { items, body } => {
                for item in items {
                    self.mark_tainted_walrus(&item.context_expr);
                    if let Some(vars) = &item.optional_vars {
                        self.mark_tainted_target(vars);
                    }
                }
                stack.extend(body.iter().rev());
            }
            StmtKind::For {
                target,
                iter,
                body,
                orelse,
            } => {
                self.mark_tainted_target(target);
                self.mark_tainted_walrus(iter);
                stack.extend(orelse.iter().rev());
                stack.extend(body.iter().rev());
            }
            StmtKind::If { test, body, orelse } | StmtKind::While { test, body, orelse } => {
                self.mark_tainted_walrus(test);
                stack.extend(orelse.iter().rev());
                stack.extend(body.iter().rev());
            }
            StmtKind::Match { subject, cases } => {
                self.mark_tainted_walrus(subject);
                for c in cases.iter().rev() {
                    let mut pat_names = Vec::new();
                    collect_pattern_names(&c.pattern, &mut pat_names);
                    for n in pat_names {
                        self.mark_tainted(n);
                    }
                    if let Some(g) = &c.guard {
                        self.mark_tainted_walrus(g);
                    }
                    stack.extend(c.body.iter().rev());
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                stack.extend(finalbody.iter().rev());
                stack.extend(orelse.iter().rev());
                for h in handlers.iter().rev() {
                    if let Some(t) = &h.type_ {
                        self.mark_tainted_walrus(t);
                    }
                    if let Some(name) = &h.name
                        && !name.is_empty()
                    {
                        self.mark_tainted(name.clone());
                    }
                    stack.extend(h.body.iter().rev());
                }
                stack.extend(body.iter().rev());
            }
            _ => {}
        }
    }

    fn record_import_from(
        &mut self,
        stmt: &Stmt,
        names: &[ast::Alias],
        visible_sm: &mut HashSet<String>,
        env: Option<DecoratorEvalEnv<'_>>,
    ) {
        for alias in names {
            if alias.name == "*" {
                self.has_star_import = true;
                self.star_imports.push((stmt.loc.line, stmt.loc.col));
                let Some(env) = env else {
                    continue;
                };
                match env
                    .tables
                    .file_star_imports
                    .get(env.file_idx)
                    .and_then(|m| m.get(&(stmt.loc.line, stmt.loc.col)))
                    .copied()
                {
                    Some(StarImportTarget::InRepo(orig)) if orig != env.file_idx => {
                        if env.tables.file_has_unresolved_star[orig] {
                            self.has_unresolved_star = true;
                            self.taint_all_prior_bindings();
                        }
                        for exported in &env.tables.file_star_exports[orig] {
                            if env.tables.file_sm_callables[orig].contains(exported.as_str()) {
                                self.sm_callables.insert(exported.clone());
                                visible_sm.insert(exported.clone());
                                self.mark_tainted(exported.clone());
                            } else if !env.tables.file_has_unresolved_star[orig]
                                && env.tables.file_decorator_defs[orig].contains(exported.as_str())
                            {
                                if !self.tainted_rebinds.contains(exported.as_str())
                                    && !self.seen_imports.contains(exported.as_str())
                                {
                                    self.star_valid_defs.insert(exported.clone());
                                }
                            } else {
                                self.mark_tainted(exported.clone());
                            }
                        }
                    }
                    Some(StarImportTarget::InRepo(_)) => {}
                    Some(StarImportTarget::External | StarImportTarget::Ambiguous) | None => {
                        self.has_unresolved_star = true;
                        self.taint_all_prior_bindings();
                    }
                }
                continue;
            }
            let local = import_bound_head(alias, true);
            if local.is_empty() {
                continue;
            }
            self.star_valid_defs.remove(local);
            self.seen_imports.insert(local.to_owned());
            if matches!(alias.name.as_str(), "staticmethod" | "abstractstaticmethod") {
                self.sm_callables.insert(local.to_owned());
                visible_sm.insert(local.to_owned());
                self.mark_tainted(local.to_owned());
            }
            self.from_imports
                .push((stmt.loc.line, stmt.loc.col, local.to_owned()));
        }
    }

    fn collect_raw<'s>(
        stmts: &'s [Stmt],
        is_class: bool,
        parent_scopes: &[Self],
        env: Option<DecoratorEvalEnv<'_>>,
        steps: &mut usize,
    ) -> (Self, Vec<(String, &'s Expr)>) {
        let mut info = Self {
            is_class,
            ..Self::default()
        };
        let mut post_calls: Vec<(String, &'s Expr)> = Vec::new();
        let mut visible_sm = HashSet::new();
        let mut stack: Vec<&'s Stmt> = stmts.iter().rev().collect();
        while let Some(stmt) = stack.pop() {
            *steps += 1;
            match &stmt.kind {
                StmtKind::FunctionDef(def) if !def.name.is_empty() => {
                    info.star_valid_defs.remove(def.name.as_str());
                    if fn_returns_staticmethod(&def.body, &visible_sm, parent_scopes) {
                        info.sm_callables.insert(def.name.clone());
                        visible_sm.insert(def.name.clone());
                    } else {
                        info.local_defs.insert(def.name.clone());
                    }
                }
                StmtKind::Import(names) => {
                    for alias in names {
                        let local = import_bound_head(alias, false);
                        if !local.is_empty() {
                            info.star_valid_defs.remove(local);
                            info.seen_imports.insert(local.to_owned());
                        }
                    }
                }
                StmtKind::ImportFrom { names, .. } => {
                    info.record_import_from(stmt, names, &mut visible_sm, env);
                }
                StmtKind::ClassDef(cls) if !cls.name.is_empty() => {
                    info.mark_tainted(cls.name.clone());
                }
                StmtKind::Assign { targets, value } => {
                    info.record_assigned_targets(
                        targets,
                        value,
                        &mut visible_sm,
                        parent_scopes,
                        env,
                        &mut post_calls,
                    );
                }
                StmtKind::AnnAssign {
                    target,
                    annotation,
                    value,
                } => {
                    info.mark_tainted_walrus(annotation);
                    if let Some(val) = value {
                        info.record_assigned_targets(
                            std::slice::from_ref(target),
                            val,
                            &mut visible_sm,
                            parent_scopes,
                            env,
                            &mut post_calls,
                        );
                    }
                }
                StmtKind::AugAssign { target, value, .. }
                | StmtKind::TypeAlias {
                    name: target,
                    value,
                    ..
                } => {
                    info.mark_tainted_walrus(value);
                    info.mark_tainted_target(target);
                }
                StmtKind::Delete(targets) => {
                    for t in targets {
                        info.mark_tainted_target(t);
                    }
                }
                StmtKind::Return(Some(e))
                | StmtKind::Assert { test: e, .. }
                | StmtKind::Expr(e) => {
                    info.mark_tainted_walrus(e);
                }
                StmtKind::Raise { exc, cause } => {
                    if let Some(e) = exc {
                        info.mark_tainted_walrus(e);
                    }
                    if let Some(c) = cause {
                        info.mark_tainted_walrus(c);
                    }
                }
                other => info.collect_control_flow(other, &mut stack),
            }
        }
        *steps += info.local_defs.len()
            + info.tainted_rebinds.len()
            + info.method_dec_aliases.len()
            + info.star_valid_defs.len()
            + info.sm_callables.len();
        (info, post_calls)
    }

    fn push_for_class(
        stmts: &[Stmt],
        dec_scopes: &mut Vec<Self>,
        env: DecoratorEvalEnv<'_>,
        steps: &mut usize,
    ) {
        if !class_needs_decorator_scope(stmts, steps) {
            dec_scopes.push(Self {
                is_class: true,
                ..Self::default()
            });
            return;
        }
        let (info, post_calls) = Self::collect_raw(stmts, true, dec_scopes, Some(env), steps);
        dec_scopes.push(info);
        if !post_calls.is_empty() {
            let bad_methods: Vec<String> = post_calls
                .into_iter()
                .filter_map(|(method_name, func)| {
                    (!decorator_allows_method_self(func, dec_scopes, env)).then_some(method_name)
                })
                .collect();
            if let Some(top) = dec_scopes.last_mut() {
                top.post_non_methods.extend(bad_methods);
            }
        }
    }

    fn seed_param_rebinds(&mut self, args: &ast::Arguments) {
        for arg in args
            .posonlyargs
            .iter()
            .chain(&args.args)
            .chain(&args.vararg)
            .chain(&args.kwonlyargs)
            .chain(&args.kwarg)
        {
            if !arg.name.is_empty() {
                self.mark_tainted(arg.name.clone());
            }
        }
    }
}

fn static_str_list(expr: &Expr) -> Option<HashSet<String>> {
    let (ExprKind::List { elts, .. } | ExprKind::Tuple { elts, .. }) = &expr.kind else {
        return None;
    };
    let mut out = HashSet::with_capacity(elts.len());
    for elt in elts {
        let ExprKind::Constant {
            value: Const::Str(s),
            ..
        } = &elt.kind
        else {
            return None;
        };
        if !s.is_empty() {
            out.insert(s.clone());
        }
    }
    Some(out)
}

fn target_has_all(target: &Expr) -> bool {
    let mut stack = vec![target];
    while let Some(cur) = stack.pop() {
        match &cur.kind {
            ExprKind::Name { id, .. } => {
                if id == "__all__" {
                    return true;
                }
            }
            ExprKind::Tuple { elts, .. } | ExprKind::List { elts, .. } => {
                stack.extend(elts.iter());
            }
            ExprKind::Starred { value, .. } => stack.push(value),
            _ => {}
        }
    }
    false
}

fn walrus_has_all(expr: &Expr) -> bool {
    if matches!(
        &expr.kind,
        ExprKind::Constant { .. } | ExprKind::Name { .. }
    ) {
        return false;
    }
    let mut stack = vec![expr];
    while let Some(cur) = stack.pop() {
        if let ExprKind::NamedExpr { target, value, .. } = &cur.kind {
            if target_has_all(target) {
                return true;
            }
            stack.push(value);
            continue;
        }
        ast::for_each_child(Node::Expr(cur), &mut |child| {
            if let Node::Expr(e) = child
                && !matches!(&e.kind, ExprKind::Constant { .. } | ExprKind::Name { .. })
            {
                stack.push(e);
            }
        });
    }
    false
}

fn collect_module_all(module: &[Stmt]) -> (Option<HashSet<String>>, bool) {
    let mut static_all: Option<HashSet<String>> = None;
    let mut top_stack: Vec<(&Stmt, bool)> = module.iter().map(|s| (s, true)).collect();
    while let Some((stmt, is_top)) = top_stack.pop() {
        match &stmt.kind {
            StmtKind::Assign { targets, value } => {
                if walrus_has_all(value) {
                    return (None, true);
                }
                if targets.iter().any(target_has_all) {
                    if !is_top || targets.len() != 1 || static_all.is_some() {
                        return (None, true);
                    }
                    let Some(set) = static_str_list(value) else {
                        return (None, true);
                    };
                    static_all = Some(set);
                }
            }
            StmtKind::AnnAssign {
                target,
                annotation,
                value,
            } => {
                if walrus_has_all(annotation) || value.as_ref().is_some_and(walrus_has_all) {
                    return (None, true);
                }
                if target_has_all(target) {
                    let Some(v) = value else {
                        return (None, true);
                    };
                    if !is_top || static_all.is_some() {
                        return (None, true);
                    }
                    let Some(set) = static_str_list(v) else {
                        return (None, true);
                    };
                    static_all = Some(set);
                }
            }
            StmtKind::AugAssign { target, .. } if target_has_all(target) => {
                return (None, true);
            }
            StmtKind::Delete(targets) if targets.iter().any(target_has_all) => {
                return (None, true);
            }
            StmtKind::Expr(e) => {
                if let ExprKind::Call { func, .. } = &e.kind
                    && let ExprKind::Attribute { value, .. } = &func.kind
                    && matches!(&value.kind, ExprKind::Name { id, .. } if id == "__all__")
                {
                    return (None, true);
                }
            }
            other => {
                let mut children = Vec::new();
                push_control_flow_children(other, &mut children);
                top_stack.extend(children.into_iter().map(|c| (c, false)));
            }
        }
    }
    (static_all, false)
}

pub(super) fn collect_module_decorator_summary(module: &[Stmt]) -> ModuleDecoratorSummary {
    let mut steps = 0usize;
    let (explicit_all, has_dynamic_all) = collect_module_all(module);
    let (info, _) = DecoratorScopeInfo::collect_raw(module, false, &[], None, &mut steps);
    let locally_bound: HashSet<String> = info
        .local_defs
        .iter()
        .chain(&info.method_dec_aliases)
        .chain(&info.tainted_rebinds)
        .chain(&info.sm_callables)
        .chain(&info.seen_imports)
        .cloned()
        .collect();
    let mut valid_defs: HashSet<String> = info
        .local_defs
        .into_iter()
        .chain(info.method_dec_aliases)
        .filter(|name| {
            !info.tainted_rebinds.contains(name.as_str())
                && !info.sm_callables.contains(name.as_str())
        })
        .collect();
    for name in &info.sm_callables {
        valid_defs.remove(name.as_str());
    }
    ModuleDecoratorSummary {
        valid_defs,
        sm_callables: info.sm_callables,
        value_rebinds: info.tainted_rebinds,
        locally_bound,
        explicit_all,
        has_dynamic_all,
        module_from_imports: info.from_imports,
        module_star_imports: info.star_imports,
    }
}

fn lookup_local_dec_name(name: &str, dec_scopes: &[DecoratorScopeInfo]) -> Option<LocalDecStatus> {
    let innermost_idx = dec_scopes.len().saturating_sub(1);
    for (idx, frame) in dec_scopes.iter().enumerate().rev() {
        if frame.is_class && idx != innermost_idx {
            continue;
        }
        if frame.sm_callables.contains(name) || frame.tainted_rebinds.contains(name) {
            return Some(LocalDecStatus::Blocked);
        }
        if frame.method_dec_aliases.contains(name) || frame.local_defs.contains(name) {
            return Some(LocalDecStatus::ValidDirect);
        }
        if frame.star_valid_defs.contains(name) {
            return Some(LocalDecStatus::ValidStar);
        }
    }
    None
}

fn is_imported_sm_callable(name: &str, env: DecoratorEvalEnv<'_>) -> bool {
    if let Some(ScopeTypeBinding::Import(imp)) = lookup_type_binding(env.type_scopes, name) {
        return matches!(
            imp.terminal_name.as_str(),
            "staticmethod" | "abstractstaticmethod"
        ) || imp
            .symbol_origin_file
            .or(imp.container_module_file)
            .is_some_and(|orig| {
                env.tables.file_sm_callables[orig].contains(imp.terminal_name.as_str())
            });
    }
    false
}

fn callee_produces_staticmethod(
    func: &Expr,
    dec_scopes: &[DecoratorScopeInfo],
    env: DecoratorEvalEnv<'_>,
) -> bool {
    let innermost_idx = dec_scopes.len().saturating_sub(1);
    match &func.kind {
        ExprKind::Name { id, .. } => {
            if matches!(id.as_str(), "staticmethod" | "abstractstaticmethod") {
                return true;
            }
            for (idx, frame) in dec_scopes.iter().enumerate().rev() {
                if frame.is_class && idx != innermost_idx {
                    continue;
                }
                if frame.sm_callables.contains(id.as_str()) {
                    return true;
                }
                if frame.tainted_rebinds.contains(id.as_str())
                    || frame.method_dec_aliases.contains(id.as_str())
                    || frame.local_defs.contains(id.as_str())
                {
                    return false;
                }
            }
            is_imported_sm_callable(id.as_str(), env)
        }
        ExprKind::Attribute { value, attr, .. } => {
            if matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod") {
                return true;
            }
            matches!(
                resolve_module_attr_file(value, env.file_idx, false, env.type_scopes, env.tables),
                ModuleAttrPick::Unique(orig)
                    if env.tables.file_sm_callables[orig].contains(attr.as_str())
            )
        }
        ExprKind::Call { func: inner, .. } => callee_produces_staticmethod(inner, dec_scopes, env),
        ExprKind::Lambda { body, .. } => {
            let empty_sm = HashSet::new();
            let empty_non_sm = HashSet::new();
            expr_is_staticmethod_ref(body, &empty_sm, &empty_non_sm, &[])
        }
        _ => false,
    }
}

fn decorator_call_allows_method_self(
    func: &Expr,
    dec_scopes: &[DecoratorScopeInfo],
    env: DecoratorEvalEnv<'_>,
) -> bool {
    if callee_produces_staticmethod(func, dec_scopes, env) {
        return false;
    }
    match &func.kind {
        ExprKind::Name { id, .. } => {
            if matches!(id.as_str(), "staticmethod" | "abstractstaticmethod") {
                return false;
            }
            if let Some(status) = lookup_local_dec_name(id.as_str(), dec_scopes) {
                return matches!(status, LocalDecStatus::ValidDirect);
            }
            match lookup_type_binding(env.type_scopes, id.as_str()) {
                Some(ScopeTypeBinding::Import(imp)) => {
                    if imp.is_ambiguous
                        || imp.module_file.is_some()
                        || matches!(
                            imp.terminal_name.as_str(),
                            "staticmethod" | "abstractstaticmethod"
                        )
                    {
                        false
                    } else if let Some(orig) = imp.symbol_origin_file.or(imp.container_module_file)
                    {
                        !env.tables.file_sm_callables[orig].contains(imp.terminal_name.as_str())
                            && env.tables.file_decorator_defs[orig]
                                .contains(imp.terminal_name.as_str())
                    } else {
                        true
                    }
                }
                Some(ScopeTypeBinding::LocalFunc) => {
                    !env.tables.file_sm_callables[env.file_idx].contains(id.as_str())
                }
                _ => false,
            }
        }
        ExprKind::Attribute { value, attr, .. } => {
            if matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod") {
                return false;
            }
            match resolve_module_attr_file(value, env.file_idx, false, env.type_scopes, env.tables)
            {
                ModuleAttrPick::Unique(orig) => {
                    !env.tables.file_sm_callables[orig].contains(attr.as_str())
                        && env.tables.file_decorator_defs[orig].contains(attr.as_str())
                }
                ModuleAttrPick::Ambiguous(_) => false,
                ModuleAttrPick::None => {
                    is_external_module_expr(value, None, dec_scopes, env.type_scopes)
                }
            }
        }
        _ => false,
    }
}

fn decorator_allows_method_self(
    dec: &Expr,
    dec_scopes: &[DecoratorScopeInfo],
    env: DecoratorEvalEnv<'_>,
) -> bool {
    match &dec.kind {
        ExprKind::Name { id, .. } => {
            if matches!(id.as_str(), "staticmethod" | "abstractstaticmethod") {
                return false;
            }
            if let Some(status) = lookup_local_dec_name(id.as_str(), dec_scopes) {
                return match status {
                    LocalDecStatus::ValidDirect => true,
                    LocalDecStatus::ValidStar => !scopes_have_unresolved_star(dec_scopes),
                    LocalDecStatus::Blocked => false,
                };
            }
            if let Some(binding) = lookup_type_binding(env.type_scopes, id.as_str()) {
                return match binding {
                    ScopeTypeBinding::Import(imp) => {
                        if imp.is_ambiguous
                            || imp.module_file.is_some()
                            || matches!(
                                imp.terminal_name.as_str(),
                                "staticmethod" | "abstractstaticmethod"
                            )
                        {
                            return false;
                        }
                        if let Some(orig) = imp.symbol_origin_file.or(imp.container_module_file) {
                            !env.tables.file_sm_callables[orig].contains(imp.terminal_name.as_str())
                                && env.tables.file_decorator_defs[orig]
                                    .contains(imp.terminal_name.as_str())
                        } else {
                            KNOWN_METHOD_DECORATORS.contains(&imp.terminal_name.as_str())
                        }
                    }
                    ScopeTypeBinding::LocalFunc => {
                        !env.tables.file_sm_callables[env.file_idx].contains(id.as_str())
                    }
                    _ => false,
                };
            }
            !scopes_have_unresolved_star(dec_scopes)
                && matches!(id.as_str(), "classmethod" | "property")
        }
        ExprKind::Attribute { value, attr, .. } => {
            if matches!(attr.as_str(), "staticmethod" | "abstractstaticmethod") {
                return false;
            }
            if matches!(attr.as_str(), "setter" | "deleter" | "getter") {
                return !matches!(&value.kind, ExprKind::Name { id, .. } if id == "staticmethod");
            }
            match resolve_module_attr_file(value, env.file_idx, false, env.type_scopes, env.tables)
            {
                ModuleAttrPick::Unique(orig) => {
                    !env.tables.file_sm_callables[orig].contains(attr.as_str())
                        && env.tables.file_decorator_defs[orig].contains(attr.as_str())
                }
                ModuleAttrPick::Ambiguous(_) => false,
                ModuleAttrPick::None => {
                    KNOWN_METHOD_DECORATORS.contains(&attr.as_str())
                        && is_external_module_expr(value, None, dec_scopes, env.type_scopes)
                }
            }
        }
        ExprKind::Call { func, .. } => decorator_call_allows_method_self(func, dec_scopes, env),
        _ => false,
    }
}

fn can_seed_method_self_cls(
    def: &ast::FunctionDef,
    dec_scopes: &[DecoratorScopeInfo],
    env: DecoratorEvalEnv<'_>,
) -> bool {
    if dec_scopes
        .last()
        .is_some_and(|s| s.is_class && s.post_non_methods.contains(def.name.as_str()))
    {
        return false;
    }
    def.decorators
        .iter()
        .all(|dec| decorator_allows_method_self(dec, dec_scopes, env))
}

fn root_expr_name(expr: &Expr) -> Option<&str> {
    let mut cur = expr;
    while let ExprKind::Attribute { value, .. } = &cur.kind {
        cur = value;
    }
    match &cur.kind {
        ExprKind::Name { id, .. } if !id.is_empty() => Some(id.as_str()),
        _ => None,
    }
}

fn first_positional_param(args: &ast::Arguments) -> Option<&ast::Arg> {
    args.posonlyargs.first().or_else(|| args.args.first())
}

impl<'s> EnhancedFactsWalker<'_, 's> {
    fn clear_var_type(&mut self, name: &str) {
        if !name.is_empty()
            && let Some(scope) = self.scopes.last_mut()
        {
            scope.var_types.remove(name);
        }
    }

    fn clear_walrus_var_type(&mut self, name: &str) {
        if name.is_empty() {
            return;
        }
        self.clear_var_type(name);
        if self.scopes.last().is_some_and(|s| s.is_comprehension) {
            for scope in self.scopes.iter_mut().rev() {
                if !scope.is_comprehension {
                    scope.var_types.remove(name);
                    break;
                }
            }
        }
    }

    fn clear_target_expr_var_types(&mut self, target: &Expr) {
        let mut names = Vec::new();
        collect_target_names(target, &mut names);
        for name in names {
            self.clear_var_type(name.as_str());
        }
    }

    fn is_shadowed_by_nested_def(&self, name: &str) -> bool {
        for scope in self.scopes.iter().rev() {
            if scope.explicit_globals.contains(name) {
                return false;
            }
            if scope.is_function && scope.nested_fn_defs.contains(name) {
                return true;
            }
        }
        false
    }

    fn is_shadowed_in_fn_scope(&self, name: &str) -> bool {
        self.is_local_binding(name)
            || self.is_type_param(name)
            || self.is_shadowed_by_nested_def(name)
    }

    fn active_type_params(&self) -> HashSet<String> {
        let mut out = HashSet::new();
        for frame in &self.type_params {
            out.extend(frame.iter().cloned());
        }
        out
    }

    fn is_type_param(&self, name: &str) -> bool {
        self.type_params.iter().any(|f| f.contains(name))
    }

    fn snapshot_var_types(&self) -> HashMap<String, PyType> {
        self.scopes
            .last()
            .map(|s| s.var_types.clone())
            .unwrap_or_default()
    }

    fn restore_var_types(&mut self, map: HashMap<String, PyType>) {
        if let Some(scope) = self.scopes.last_mut() {
            scope.var_types = map;
        }
    }

    fn is_local_binding(&self, name: &str) -> bool {
        for scope in self.scopes.iter().rev() {
            if scope.non_local_decls.contains(name) {
                return false;
            }
            if scope.is_function && scope.local_bindings.contains(name) {
                return true;
            }
        }
        false
    }

    fn lookup_var_type(&self, name: &str) -> Option<PyType> {
        let innermost_idx = self.scopes.len().saturating_sub(1);
        for (idx, scope) in self.scopes.iter().enumerate().rev() {
            if scope.is_class && idx != innermost_idx {
                continue;
            }
            if idx < innermost_idx && self.closure_mask_counts.contains_key(name) {
                return None;
            }
            if scope.masked_vars.contains(name) {
                return None;
            }
            if let Some(ty) = scope.var_types.get(name) {
                return Some(ty.clone());
            }
            if scope.non_local_decls.contains(name) {
                continue;
            }
            if scope.is_function && scope.local_bindings.contains(name) {
                return None;
            }
        }
        None
    }

    fn resolve_class_member_type(
        &self,
        recv: &PyType,
        member: &str,
        member_tables: &[HashMap<(String, String), Option<PyType>>],
    ) -> Option<PyType> {
        let start_fidx = recv.origin_file?;
        let mut visited = HashSet::new();
        let mut queue = vec![(start_fidx, recv.short.clone())];
        while let Some((fidx, cls)) = queue.pop() {
            if !visited.insert((fidx, cls.clone())) {
                continue;
            }
            if let Some(Some(ty)) = member_tables
                .get(fidx)
                .and_then(|m| m.get(&(cls.clone(), member.to_owned())))
            {
                return Some(
                    ty.adapt_for_caller(self.ctx.file_index, self.ctx.tables.file_modules),
                );
            }
            if let Some(bases) = self
                .ctx
                .all_file_class_bases
                .get(fidx)
                .and_then(|m| m.get(&cls))
            {
                for b in bases {
                    if let Some(bfidx) = b.origin_file {
                        queue.push((bfidx, b.short.clone()));
                    }
                }
            }
        }
        None
    }

    fn resolve_func_return(&self, name: &str) -> Option<PyType> {
        if let Some(binding) = lookup_type_binding(&self.type_scopes, name) {
            match binding {
                ScopeTypeBinding::Import(imp) => {
                    if imp.is_ambiguous {
                        return None;
                    }
                    let orig_fidx = imp.symbol_origin_file?;
                    return self
                        .ctx
                        .all_file_func_returns
                        .get(orig_fidx)
                        .and_then(|m| m.get(&imp.terminal_name))
                        .and_then(Option::as_ref)
                        .map(|ty| {
                            ty.adapt_for_caller(self.ctx.file_index, self.ctx.tables.file_modules)
                        });
                }
                ScopeTypeBinding::LocalFunc => {}
                ScopeTypeBinding::PlainPkgHead(_)
                | ScopeTypeBinding::LocalClass { .. }
                | ScopeTypeBinding::Rebound
                | ScopeTypeBinding::Ambiguous { .. } => return None,
            }
        }
        if let Some(opt_ret) = self
            .ctx
            .all_file_func_returns
            .get(self.ctx.file_index)
            .and_then(|m| m.get(name))
        {
            return opt_ret
                .as_ref()
                .map(|ty| ty.adapt_for_caller(self.ctx.file_index, self.ctx.tables.file_modules));
        }
        let _ = &self.ctx.resolved_imports;
        self.ctx
            .unique_func_returns
            .get(name)
            .and_then(Clone::clone)
            .map(|ty| ty.with_source(ReceiverTypeSource::Guessed))
    }

    fn infer_expr_type(&self, expr: &Expr) -> Option<PyType> {
        match &expr.kind {
            ExprKind::Name { id, .. } => self.lookup_var_type(id),
            ExprKind::Attribute { value, attr, .. } => {
                let recv_ty = self.infer_expr_type(value)?;
                let member_ty = self.resolve_class_member_type(
                    &recv_ty,
                    attr,
                    self.ctx.all_file_class_field_types,
                )?;
                if recv_ty.source == ReceiverTypeSource::Guessed {
                    Some(member_ty.with_source(ReceiverTypeSource::Guessed))
                } else {
                    Some(member_ty)
                }
            }
            ExprKind::Call { func, .. } => self.infer_call_return_type(func),
            _ => None,
        }
    }

    fn infer_class_or_super_attr_return(&self, value: &Expr, attr: &str) -> Option<PyType> {
        if let ExprKind::Name { id: cls_name, .. } = &value.kind
            && !self.is_shadowed_in_fn_scope(cls_name)
            && self.ctx.tables.file_classes[self.ctx.file_index].contains(cls_name.as_str())
        {
            let binding = lookup_type_binding(&self.type_scopes, cls_name.as_str());
            if matches!(binding, None | Some(ScopeTypeBinding::LocalClass { .. }))
                && let Some(ty) = self.resolve_class_member_type(
                    &PyType::local(
                        cls_name,
                        self.ctx.file_index,
                        ReceiverTypeSource::Annotation,
                    ),
                    attr,
                    self.ctx.all_file_class_method_returns,
                )
            {
                return if binding.is_none() {
                    Some(ty.with_source(ReceiverTypeSource::Guessed))
                } else {
                    Some(ty)
                };
            }
        }
        if let ExprKind::Call { func: inner, .. } = &value.kind
            && matches!(&inner.kind, ExprKind::Name { id, .. } if id == "super")
            && !self.is_shadowed_in_fn_scope("super")
            && let Some(cls) = self.class_stack.last()
            && let Some(bases) = self
                .ctx
                .all_file_class_bases
                .get(self.ctx.file_index)
                .and_then(|m| m.get(cls))
        {
            for b in bases {
                if let Some(ty) =
                    self.resolve_class_member_type(b, attr, self.ctx.all_file_class_method_returns)
                {
                    return if b.source == ReceiverTypeSource::Guessed {
                        Some(ty.with_source(ReceiverTypeSource::Guessed))
                    } else {
                        Some(ty)
                    };
                }
            }
        }
        None
    }

    fn infer_attr_call_return_type(&self, value: &Expr, attr: &str) -> Option<PyType> {
        if let Some(recv_ty) = self.infer_expr_type(value) {
            let ret_ty = self.resolve_class_member_type(
                &recv_ty,
                attr,
                self.ctx.all_file_class_method_returns,
            )?;
            return if recv_ty.source == ReceiverTypeSource::Guessed {
                Some(ret_ty.with_source(ReceiverTypeSource::Guessed))
            } else {
                Some(ret_ty)
            };
        }
        if !root_expr_name(value).is_some_and(|head| self.is_shadowed_in_fn_scope(head)) {
            match resolve_module_attr_file(
                value,
                self.ctx.file_index,
                self.ctx.src_is_test,
                &self.type_scopes,
                self.ctx.tables,
            ) {
                ModuleAttrPick::Unique(target_fidx) => {
                    if self.ctx.tables.file_classes[target_fidx].contains(attr) {
                        return Some(PyType::in_module(
                            attr,
                            target_fidx,
                            self.ctx.tables.file_modules,
                            ReceiverTypeSource::Module,
                        ));
                    }
                    return self
                        .ctx
                        .all_file_func_returns
                        .get(target_fidx)
                        .and_then(|m| m.get(attr))
                        .and_then(Option::as_ref)
                        .map(|ty| {
                            let adapted = ty.adapt_for_caller(
                                self.ctx.file_index,
                                self.ctx.tables.file_modules,
                            );
                            if adapted.source == ReceiverTypeSource::Guessed {
                                adapted
                            } else {
                                adapted.with_source(ReceiverTypeSource::Module)
                            }
                        });
                }
                ModuleAttrPick::Ambiguous(cands) => {
                    if cands.iter().any(|&f| {
                        (self.ctx.src_is_test
                            || !crate::linkers::tests::is_test_path(&self.ctx.tables.files[f]))
                            && self.ctx.tables.file_classes[f].contains(attr)
                    }) {
                        return Some(PyType::ambiguous(attr));
                    }
                    return None;
                }
                ModuleAttrPick::None => {}
            }
        }
        self.infer_class_or_super_attr_return(value, attr)
    }

    fn infer_call_return_type(&self, func: &Expr) -> Option<PyType> {
        match &func.kind {
            ExprKind::Name { id, .. } => {
                if self.is_shadowed_in_fn_scope(id) {
                    return None;
                }
                if let Some(ctor_ty) = resolve_ctor_type(
                    func,
                    self.ctx.file_index,
                    self.ctx.src_is_test,
                    &self.type_scopes,
                    self.ctx.tables,
                ) {
                    return Some(ctor_ty);
                }
                self.resolve_func_return(id)
            }
            ExprKind::Attribute { value, attr, .. } => {
                self.infer_attr_call_return_type(value, attr.as_str())
            }
            _ => None,
        }
    }

    fn push_closure_mask<'n>(&mut self, names: impl IntoIterator<Item = &'n String>) {
        for name in names {
            *self.closure_mask_counts.entry(name.clone()).or_insert(0) += 1;
        }
    }

    fn pop_closure_mask<'n>(&mut self, names: impl IntoIterator<Item = &'n String>) {
        for name in names {
            if let Some(count) = self.closure_mask_counts.get_mut(name.as_str()) {
                if *count <= 1 {
                    self.closure_mask_counts.remove(name.as_str());
                } else {
                    *count -= 1;
                }
            }
        }
    }

    fn visit_stmts(&mut self, stmts: &'s [Stmt]) {
        if stmts.len() <= 1 {
            if let Some(stmt) = stmts.first() {
                self.visit_stmt(stmt);
            }
            return;
        }
        let mut tail_sets: Vec<Vec<String>> = Vec::with_capacity(stmts.len());
        tail_sets.push(Vec::new());
        let mut set = HashSet::new();
        for stmt in stmts.iter().skip(1) {
            set.clear();
            self.assigned_scan_steps +=
                collect_assigned_names_in_stmts(std::slice::from_ref(stmt), &mut set);
            let names: Vec<String> = set.drain().collect();
            self.push_closure_mask(&names);
            tail_sets.push(names);
        }
        for (idx, stmt) in stmts.iter().enumerate() {
            if idx > 0 {
                self.pop_closure_mask(&tail_sets[idx]);
            }
            self.visit_stmt(stmt);
        }
    }

    fn push_type_params(&mut self, params: &[TypeParam]) -> bool {
        if params.is_empty() {
            return false;
        }
        let mut set = HashSet::new();
        for p in params {
            if !p.name.is_empty() {
                set.insert(p.name.clone());
            }
        }
        self.type_params.push(set);
        true
    }

    fn visit_type_expr_refs(&self, expr: &Expr, local_refs: &mut HashSet<(u32, u32, String)>) {
        match &expr.kind {
            ExprKind::Name { id, .. } => {
                if self.is_type_param(id) {
                    local_refs.insert((expr.loc.line, expr.loc.col, id.clone()));
                }
            }
            ExprKind::Subscript { value, slice, .. } => {
                self.visit_type_expr_refs(value, local_refs);
                self.visit_type_expr_refs(slice, local_refs);
            }
            ExprKind::BinOp { left, right, .. } => {
                self.visit_type_expr_refs(left, local_refs);
                self.visit_type_expr_refs(right, local_refs);
            }
            ExprKind::Tuple { elts, .. } | ExprKind::List { elts, .. } => {
                for elt in elts {
                    self.visit_type_expr_refs(elt, local_refs);
                }
            }
            _ => {}
        }
    }

    #[allow(clippy::too_many_lines)]
    fn visit_stmt(&mut self, stmt: &'s Stmt) {
        match &stmt.kind {
            StmtKind::ClassDef(def) => {
                for dec in &def.decorators {
                    self.visit_expr(dec);
                }
                let pushed_tp = self.push_type_params(&def.type_params);
                for tp in &def.type_params {
                    if let Some(bound) = &tp.bound {
                        self.visit_expr(bound);
                    }
                }
                for base in &def.bases {
                    let mut extra = HashSet::new();
                    self.visit_type_expr_refs(base, &mut extra);
                    self.local_refs.extend(extra);
                    self.visit_expr(base);
                }
                for kw in &def.keywords {
                    self.visit_expr(&kw.value);
                }
                self.class_stack.push(def.name.clone());
                let class_type_scope = TypeScopeFrame::class_for(
                    &def.body,
                    self.ctx.file_index,
                    self.ctx.tables,
                    &self.type_scopes,
                    &mut self.class_scope_steps,
                );
                self.type_scopes.push(class_type_scope);
                DecoratorScopeInfo::push_for_class(
                    &def.body,
                    &mut self.decorator_scopes,
                    DecoratorEvalEnv {
                        type_scopes: &self.type_scopes,
                        file_idx: self.ctx.file_index,
                        tables: self.ctx.tables,
                    },
                    &mut self.class_scope_steps,
                );
                self.scopes.push(PyScope {
                    is_function: false,
                    is_class: true,
                    is_comprehension: false,
                    non_local_decls: HashSet::new(),
                    explicit_globals: HashSet::new(),
                    nested_fn_defs: HashSet::new(),
                    local_bindings: HashSet::new(),
                    var_types: HashMap::new(),
                    masked_vars: HashSet::new(),
                });
                self.visit_stmts(&def.body);
                self.scopes.pop();
                self.decorator_scopes.pop();
                self.type_scopes.pop();
                self.class_stack.pop();
                if pushed_tp {
                    self.type_params.pop();
                }
                self.clear_var_type(&def.name);
            }
            StmtKind::FunctionDef(def) => {
                for dec in &def.decorators {
                    self.visit_expr(dec);
                }
                for d in &def.args.defaults {
                    self.visit_expr(d);
                }
                for d in def.args.kw_defaults.iter().flatten() {
                    self.visit_expr(d);
                }
                let pushed_tp = self.push_type_params(&def.type_params);
                for tp in &def.type_params {
                    if let Some(bound) = &tp.bound {
                        self.visit_expr(bound);
                    }
                }
                let active_tp = self.active_type_params();
                let mut fn_scope = PyScope {
                    is_function: true,
                    is_class: false,
                    is_comprehension: false,
                    non_local_decls: HashSet::new(),
                    explicit_globals: HashSet::new(),
                    nested_fn_defs: HashSet::new(),
                    local_bindings: HashSet::new(),
                    var_types: HashMap::new(),
                    masked_vars: HashSet::new(),
                };
                for arg in def
                    .args
                    .posonlyargs
                    .iter()
                    .chain(&def.args.args)
                    .chain(&def.args.vararg)
                    .chain(&def.args.kwonlyargs)
                    .chain(&def.args.kwarg)
                {
                    if let Some(ann) = &arg.annotation {
                        let mut extra = HashSet::new();
                        self.visit_type_expr_refs(ann, &mut extra);
                        self.local_refs.extend(extra);
                        self.visit_expr(ann);
                    }
                    fn_scope.local_bindings.insert(arg.name.clone());
                    if let Some(ann) = &arg.annotation
                        && let Some(ast_ty) = py_single_type_expr(ann, &active_tp)
                    {
                        let mut ty = resolve_ast_type_in_scopes(
                            &ast_ty,
                            self.ctx.file_index,
                            self.ctx.src_is_test,
                            &self.type_scopes,
                            self.ctx.tables,
                        );
                        let head = ast_ty.prefix.first().unwrap_or(&ast_ty.name);
                        if self.is_shadowed_in_fn_scope(head) {
                            ty = ty.with_source(ReceiverTypeSource::Guessed);
                        }
                        fn_scope.var_types.insert(arg.name.clone(), ty);
                    }
                }
                if let Some(cls_name) = self
                    .scopes
                    .last()
                    .filter(|s| s.is_class)
                    .and_then(|_| self.class_stack.last())
                    .cloned()
                    && can_seed_method_self_cls(
                        def,
                        &self.decorator_scopes,
                        DecoratorEvalEnv {
                            type_scopes: &self.type_scopes,
                            file_idx: self.ctx.file_index,
                            tables: self.ctx.tables,
                        },
                    )
                    && let Some(first_arg) = first_positional_param(&def.args)
                    && matches!(first_arg.name.as_str(), "self" | "cls")
                    && fn_scope
                        .var_types
                        .get(&first_arg.name)
                        .is_none_or(|t| t.source == ReceiverTypeSource::Guessed)
                {
                    fn_scope.var_types.insert(
                        first_arg.name.clone(),
                        PyType::local(&cls_name, self.ctx.file_index, ReceiverTypeSource::SelfCls),
                    );
                }
                if let Some(ret) = &def.returns {
                    let mut extra = HashSet::new();
                    self.visit_type_expr_refs(ret, &mut extra);
                    self.local_refs.extend(extra);
                    self.visit_expr(ret);
                }
                let _ = scan_fn_scope_decls(&def.body, &mut fn_scope);
                collect_nested_nonlocal_decls(&def.body, false, &mut fn_scope.masked_vars);
                self.clear_var_type(&def.name);
                self.type_scopes.push(TypeScopeFrame::function_for(
                    &def.body,
                    self.ctx.file_index,
                    self.ctx.tables,
                ));
                let pushed_dec = scope_has_class_def(&def.body);
                if pushed_dec {
                    let (mut fn_dec_scope, _) = DecoratorScopeInfo::collect_raw(
                        &def.body,
                        false,
                        &self.decorator_scopes,
                        Some(DecoratorEvalEnv {
                            type_scopes: &self.type_scopes,
                            file_idx: self.ctx.file_index,
                            tables: self.ctx.tables,
                        }),
                        &mut self.class_scope_steps,
                    );
                    fn_dec_scope.seed_param_rebinds(&def.args);
                    self.decorator_scopes.push(fn_dec_scope);
                }
                self.scopes.push(fn_scope);
                self.visit_stmts(&def.body);
                self.scopes.pop();
                if pushed_dec {
                    self.decorator_scopes.pop();
                }
                self.type_scopes.pop();
                if pushed_tp {
                    self.type_params.pop();
                }
            }
            StmtKind::TypeAlias {
                name,
                type_params,
                value,
            } => {
                let pushed_tp = self.push_type_params(type_params);
                for tp in type_params {
                    if let Some(bound) = &tp.bound {
                        self.visit_expr(bound);
                    }
                }
                let mut extra = HashSet::new();
                self.visit_type_expr_refs(value, &mut extra);
                self.local_refs.extend(extra);
                self.visit_expr(value);
                if pushed_tp {
                    self.type_params.pop();
                }
                self.clear_target_expr_var_types(name);
            }
            StmtKind::Assign { targets, value } => {
                record_assignment(stmt, &mut self.assigned);
                for t in targets {
                    self.visit_expr(t);
                }
                self.visit_expr(value);
                let inferred = self.infer_expr_type(value);
                for target in targets {
                    if let ExprKind::Name { id, .. } = &target.kind
                        && let Some(scope) = self.scopes.last_mut()
                    {
                        if let Some(ref ty) = inferred {
                            scope.var_types.insert(id.clone(), ty.clone());
                        } else {
                            scope.var_types.remove(id.as_str());
                        }
                    } else {
                        self.clear_target_expr_var_types(target);
                    }
                }
            }
            StmtKind::AnnAssign {
                target,
                annotation,
                value,
            } => {
                record_assignment(stmt, &mut self.assigned);
                let active_tp = self.active_type_params();
                let mut extra = HashSet::new();
                self.visit_type_expr_refs(annotation, &mut extra);
                self.local_refs.extend(extra);
                self.visit_expr(target);
                self.visit_expr(annotation);
                if let Some(val) = value {
                    self.visit_expr(val);
                }
                let ann_ty = py_single_type_expr(annotation, &active_tp).map(|ast_ty| {
                    let mut ty = resolve_ast_type_in_scopes(
                        &ast_ty,
                        self.ctx.file_index,
                        self.ctx.src_is_test,
                        &self.type_scopes,
                        self.ctx.tables,
                    );
                    let head = ast_ty.prefix.first().unwrap_or(&ast_ty.name);
                    if self.is_shadowed_in_fn_scope(head) {
                        ty = ty.with_source(ReceiverTypeSource::Guessed);
                    }
                    ty
                });
                let val_ty = value.as_ref().and_then(|v| self.infer_expr_type(v));
                if let ExprKind::Name { id, .. } = &target.kind
                    && let Some(scope) = self.scopes.last_mut()
                {
                    if let Some(ty) = ann_ty.or(val_ty) {
                        scope.var_types.insert(id.clone(), ty);
                    } else {
                        scope.var_types.remove(id.as_str());
                    }
                } else {
                    self.clear_target_expr_var_types(target);
                }
            }
            StmtKind::AugAssign { target, value, .. } => {
                self.visit_expr(target);
                self.visit_expr(value);
            }
            StmtKind::Return(Some(val)) | StmtKind::Expr(val) => self.visit_expr(val),
            StmtKind::Delete(targets) => {
                for t in targets {
                    self.visit_expr(t);
                    self.clear_target_expr_var_types(t);
                }
            }
            StmtKind::For {
                target,
                iter,
                body,
                orelse,
            } => {
                self.visit_expr(target);
                self.visit_expr(iter);
                let mut loop_assigned = HashSet::new();
                let mut target_names = Vec::new();
                collect_target_names(target, &mut target_names);
                loop_assigned.extend(target_names);
                self.assigned_scan_steps +=
                    collect_assigned_names_in_stmts(body, &mut loop_assigned);
                let pre = self.snapshot_var_types();
                let mut invariant = pre.clone();
                invariant.retain(|k, _| !loop_assigned.contains(k));
                self.restore_var_types(invariant.clone());
                self.push_closure_mask(&loop_assigned);
                self.visit_stmts(body);
                self.pop_closure_mask(&loop_assigned);
                let mut surviving = if stmt_list_has_break(body) {
                    vec![invariant.clone()]
                } else {
                    Vec::new()
                };
                if orelse.is_empty() {
                    surviving.push(invariant);
                } else {
                    self.restore_var_types(invariant);
                    self.visit_stmts(orelse);
                    if !stmt_list_terminates(orelse) {
                        surviving.push(self.snapshot_var_types());
                    }
                }
                if surviving.is_empty() {
                    self.restore_var_types(pre);
                } else {
                    self.restore_var_types(merge_branch_var_types(&surviving));
                }
            }
            StmtKind::While { test, body, orelse } => {
                let mut loop_assigned = HashSet::new();
                let mut walrus = Vec::new();
                collect_walrus_targets(test, &mut walrus);
                loop_assigned.extend(walrus);
                self.assigned_scan_steps +=
                    collect_assigned_names_in_stmts(body, &mut loop_assigned);
                let pre = self.snapshot_var_types();
                let mut invariant = pre.clone();
                invariant.retain(|k, _| !loop_assigned.contains(k));
                self.restore_var_types(invariant.clone());
                self.visit_expr(test);
                self.push_closure_mask(&loop_assigned);
                self.visit_stmts(body);
                self.pop_closure_mask(&loop_assigned);
                let mut surviving = if stmt_list_has_break(body) {
                    vec![invariant.clone()]
                } else {
                    Vec::new()
                };
                if orelse.is_empty() {
                    surviving.push(invariant);
                } else {
                    self.restore_var_types(invariant);
                    self.visit_stmts(orelse);
                    if !stmt_list_terminates(orelse) {
                        surviving.push(self.snapshot_var_types());
                    }
                }
                if surviving.is_empty() {
                    self.restore_var_types(pre);
                } else {
                    self.restore_var_types(merge_branch_var_types(&surviving));
                }
            }
            StmtKind::If { test, body, orelse } => {
                self.visit_expr(test);
                let pre = self.snapshot_var_types();
                self.visit_stmts(body);
                let body_term = stmt_list_terminates(body);
                let body_end = self.snapshot_var_types();
                let mut surviving = Vec::new();
                if !body_term {
                    surviving.push(body_end);
                }
                if orelse.is_empty() {
                    surviving.push(pre.clone());
                } else {
                    self.restore_var_types(pre.clone());
                    self.visit_stmts(orelse);
                    if !stmt_list_terminates(orelse) {
                        surviving.push(self.snapshot_var_types());
                    }
                }
                if surviving.is_empty() {
                    self.restore_var_types(pre);
                } else {
                    self.restore_var_types(merge_branch_var_types(&surviving));
                }
            }
            StmtKind::With { items, body } => {
                for item in items {
                    self.visit_expr(&item.context_expr);
                    if let Some(vars) = &item.optional_vars {
                        self.visit_expr(vars);
                        self.clear_target_expr_var_types(vars);
                    }
                }
                self.visit_stmts(body);
            }
            StmtKind::Match { subject, cases } => {
                self.visit_expr(subject);
                let mut running_pre = self.snapshot_var_types();
                let mut surviving = Vec::new();
                let mut has_irrefutable = false;
                for case in cases {
                    let mut pat_names = Vec::new();
                    collect_pattern_names(&case.pattern, &mut pat_names);
                    for name in pat_names {
                        running_pre.remove(name.as_str());
                    }
                    self.restore_var_types(running_pre.clone());
                    if case.guard.is_none() && is_irrefutable_pattern(&case.pattern) {
                        has_irrefutable = true;
                    }
                    if let Some(guard) = &case.guard {
                        self.visit_expr(guard);
                        let mut g_walrus = Vec::new();
                        collect_walrus_targets(guard, &mut g_walrus);
                        for name in g_walrus {
                            running_pre.remove(name.as_str());
                        }
                    }
                    self.visit_stmts(&case.body);
                    if !stmt_list_terminates(&case.body) {
                        surviving.push(self.snapshot_var_types());
                    }
                }
                if !has_irrefutable {
                    surviving.push(running_pre.clone());
                }
                if surviving.is_empty() {
                    self.restore_var_types(running_pre);
                } else {
                    self.restore_var_types(merge_branch_var_types(&surviving));
                }
            }
            StmtKind::Raise { exc, cause } => {
                if let Some(e) = exc {
                    self.visit_expr(e);
                }
                if let Some(c) = cause {
                    self.visit_expr(c);
                }
            }
            StmtKind::Try {
                body,
                handlers,
                orelse,
                finalbody,
            } => {
                let pre = self.snapshot_var_types();
                let mut body_assigned = HashSet::new();
                self.assigned_scan_steps +=
                    collect_assigned_names_in_stmts(body, &mut body_assigned);
                let mut handler_entry = pre.clone();
                handler_entry.retain(|k, _| !body_assigned.contains(k));

                let mut post_body_mask = HashSet::new();
                self.assigned_scan_steps +=
                    collect_assigned_names_in_stmts(orelse, &mut post_body_mask);
                for h in handlers {
                    if let Some(hname) = &h.name
                        && !hname.is_empty()
                    {
                        post_body_mask.insert(hname.clone());
                    }
                    self.assigned_scan_steps +=
                        collect_assigned_names_in_stmts(&h.body, &mut post_body_mask);
                }
                let mut finally_assigned = HashSet::new();
                if !finalbody.is_empty() {
                    self.assigned_scan_steps +=
                        collect_assigned_names_in_stmts(finalbody, &mut finally_assigned);
                }

                self.push_closure_mask(&finally_assigned);
                self.push_closure_mask(&post_body_mask);
                self.visit_stmts(body);
                self.pop_closure_mask(&post_body_mask);

                let mut normal_term = stmt_list_terminates(body);
                if !normal_term && !orelse.is_empty() {
                    self.visit_stmts(orelse);
                    normal_term = stmt_list_terminates(orelse);
                }
                let mut surviving = Vec::new();
                if !normal_term {
                    surviving.push(self.snapshot_var_types());
                }
                let mut all_handler_states = vec![handler_entry.clone()];
                for h in handlers {
                    let mut h_init = handler_entry.clone();
                    if let Some(hname) = &h.name
                        && !hname.is_empty()
                    {
                        h_init.remove(hname.as_str());
                    }
                    self.restore_var_types(h_init);
                    if let Some(t) = &h.type_ {
                        self.visit_expr(t);
                    }
                    self.visit_stmts(&h.body);
                    let h_end = self.snapshot_var_types();
                    all_handler_states.push(h_end.clone());
                    if !stmt_list_terminates(&h.body) {
                        surviving.push(h_end);
                    }
                }
                self.pop_closure_mask(&finally_assigned);
                if finalbody.is_empty() {
                    if surviving.is_empty() {
                        self.restore_var_types(pre);
                    } else {
                        self.restore_var_types(merge_branch_var_types(&surviving));
                    }
                } else {
                    let mut finally_pool = vec![pre.clone(), handler_entry];
                    finally_pool.extend(surviving.iter().cloned());
                    finally_pool.extend(all_handler_states);
                    let finally_entry = merge_branch_var_types(&finally_pool);
                    self.restore_var_types(finally_entry);
                    self.visit_stmts(finalbody);
                    let after_finally = self.snapshot_var_types();
                    if stmt_list_terminates(finalbody) || surviving.is_empty() {
                        self.restore_var_types(after_finally);
                    } else {
                        let mut post = merge_branch_var_types(&surviving);
                        for name in &finally_assigned {
                            if let Some(v) = after_finally.get(name) {
                                post.insert(name.clone(), v.clone());
                            } else {
                                post.remove(name.as_str());
                            }
                        }
                        self.restore_var_types(post);
                    }
                }
            }
            StmtKind::Assert { test, msg } => {
                self.visit_expr(test);
                if let Some(m) = msg {
                    self.visit_expr(m);
                }
            }
            StmtKind::Import(aliases) => {
                for a in aliases {
                    let bound = import_bound_head(a, false);
                    self.clear_var_type(bound);
                }
            }
            StmtKind::ImportFrom { names, .. } => {
                for a in names {
                    if a.name == "*" {
                        if let Some(scope) = self.scopes.last_mut() {
                            scope.var_types.clear();
                        }
                    } else {
                        let bound = import_bound_head(a, true);
                        self.clear_var_type(bound);
                    }
                }
            }
            StmtKind::Return(None)
            | StmtKind::Global(_)
            | StmtKind::Nonlocal(_)
            | StmtKind::Pass
            | StmtKind::Break
            | StmtKind::Continue => {}
        }
    }

    #[allow(clippy::too_many_lines)]
    fn visit_expr(&mut self, expr: &'s Expr) {
        match &expr.kind {
            ExprKind::Call {
                func,
                args,
                keywords,
            } => {
                self.visit_expr(func);
                for a in args {
                    self.visit_expr(a);
                }
                for kw in keywords {
                    self.visit_expr(&kw.value);
                }
                if let Some(name) = called_name(func) {
                    let recv = receiver(func);
                    let recv_type = match &func.kind {
                        ExprKind::Attribute { value, .. } => {
                            if matches!(&value.kind, ExprKind::Name { id, .. } if id == "self" || id == "cls")
                                || matches!(&value.kind, ExprKind::Call { func: inner, .. } if matches!(&inner.kind, ExprKind::Name { id, .. } if id == "super"))
                            {
                                None
                            } else {
                                self.infer_expr_type(value)
                            }
                        }
                        _ => None,
                    };
                    let is_local = match &func.kind {
                        ExprKind::Name { id, .. } => {
                            self.is_local_binding(id) || self.is_type_param(id)
                        }
                        _ => false,
                    };
                    self.calls
                        .entry((
                            expr.loc.line,
                            expr.loc.col,
                            expr.loc.end_line,
                            expr.loc.end_col,
                            name,
                        ))
                        .or_insert(RecordedCall {
                            receiver: recv,
                            receiver_type: recv_type,
                            is_local,
                        });
                }
            }
            ExprKind::NamedExpr { target, value } => {
                self.visit_expr(value);
                self.visit_expr(target);
                let mut names = Vec::new();
                collect_target_names(target, &mut names);
                for name in names {
                    self.clear_walrus_var_type(name.as_str());
                }
            }
            ExprKind::Lambda { args, body } => {
                for d in &args.defaults {
                    self.visit_expr(d);
                }
                for d in args.kw_defaults.iter().flatten() {
                    self.visit_expr(d);
                }
                let mut lam_scope = PyScope {
                    is_function: true,
                    is_class: false,
                    is_comprehension: false,
                    non_local_decls: HashSet::new(),
                    explicit_globals: HashSet::new(),
                    nested_fn_defs: HashSet::new(),
                    local_bindings: HashSet::new(),
                    var_types: HashMap::new(),
                    masked_vars: HashSet::new(),
                };
                for arg in args
                    .posonlyargs
                    .iter()
                    .chain(&args.args)
                    .chain(&args.vararg)
                    .chain(&args.kwonlyargs)
                    .chain(&args.kwarg)
                {
                    lam_scope.local_bindings.insert(arg.name.clone());
                }
                self.scopes.push(lam_scope);
                self.visit_expr(body);
                self.scopes.pop();
            }
            ExprKind::ListComp { elt, generators }
            | ExprKind::SetComp { elt, generators }
            | ExprKind::GeneratorExp { elt, generators } => {
                let mut comp_scope = PyScope {
                    is_function: true,
                    is_class: false,
                    is_comprehension: true,
                    non_local_decls: HashSet::new(),
                    explicit_globals: HashSet::new(),
                    nested_fn_defs: HashSet::new(),
                    local_bindings: HashSet::new(),
                    var_types: HashMap::new(),
                    masked_vars: HashSet::new(),
                };
                for g in generators {
                    self.visit_expr(&g.iter);
                    let mut names = Vec::new();
                    collect_target_names(&g.target, &mut names);
                    record_names(&names, &mut comp_scope);
                }
                self.scopes.push(comp_scope);
                for g in generators {
                    self.visit_expr(&g.target);
                    for cond in &g.ifs {
                        self.visit_expr(cond);
                    }
                }
                self.visit_expr(elt);
                self.scopes.pop();
            }
            ExprKind::DictComp {
                key,
                value,
                generators,
            } => {
                let mut comp_scope = PyScope {
                    is_function: true,
                    is_class: false,
                    is_comprehension: true,
                    non_local_decls: HashSet::new(),
                    explicit_globals: HashSet::new(),
                    nested_fn_defs: HashSet::new(),
                    local_bindings: HashSet::new(),
                    var_types: HashMap::new(),
                    masked_vars: HashSet::new(),
                };
                for g in generators {
                    self.visit_expr(&g.iter);
                    let mut names = Vec::new();
                    collect_target_names(&g.target, &mut names);
                    record_names(&names, &mut comp_scope);
                }
                self.scopes.push(comp_scope);
                for g in generators {
                    self.visit_expr(&g.target);
                    for cond in &g.ifs {
                        self.visit_expr(cond);
                    }
                }
                self.visit_expr(key);
                self.visit_expr(value);
                self.scopes.pop();
            }
            _ => ast::for_each_child(Node::Expr(expr), &mut |child| match child {
                Node::Expr(e) => self.visit_expr(e),
                Node::Keyword(k) => self.visit_expr(&k.value),
                _ => {}
            }),
        }
    }
}

/// Conflict-safe insertion into return/field type maps (`Some(a)` + `Some(b)`
/// with `a != b` downgrades to `None`; missing/unknown downgrades to `None`).
pub(super) fn merge_opt_type<K: std::hash::Hash + Eq>(
    map: &mut HashMap<K, Option<PyType>>,
    key: K,
    next: Option<PyType>,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(next);
        }
        Entry::Occupied(mut o) => match (o.get_mut(), next) {
            (Some(cur), Some(candidate)) if cur.same_type(&candidate) => {
                cur.source = cur.source.merge(candidate.source);
            }
            (cur, candidate) if cur.as_ref() != candidate.as_ref() => {
                *cur = None;
            }
            _ => {}
        },
    }
}

fn finalize_return_source(ty: PyType, tables: &ModuleTypeInputs<'_>) -> PyType {
    if ty.is_ambiguous {
        return ty;
    }
    let names_class = ty.source != ReceiverTypeSource::Guessed
        && ty
            .origin_file
            .is_none_or(|f| tables.file_classes[f].contains(ty.short.as_str()));
    let source = if names_class {
        ReceiverTypeSource::ReturnAnnotation
    } else {
        ReceiverTypeSource::Guessed
    };
    ty.with_source(source)
}

/// Extract module-level function returns, class method returns, and class field
/// types for Pass-2 cross-file Python receiver inference (`PB6`).
pub(super) fn collect_file_return_and_field_facts(
    module: &[Stmt],
    file_idx: usize,
    tables: &ModuleTypeInputs<'_>,
    out: &mut CollectedReturnFieldOutputs<'_>,
) {
    let _ = collect_file_return_and_field_facts_with_stats(module, file_idx, tables, out);
}

#[allow(clippy::too_many_lines)]
fn collect_file_return_and_field_facts_with_stats(
    module: &[Stmt],
    file_idx: usize,
    tables: &ModuleTypeInputs<'_>,
    out: &mut CollectedReturnFieldOutputs<'_>,
) -> usize {
    let src_is_test = crate::linkers::tests::is_test_path(&tables.files[file_idx]);
    let mut pass2_steps = 0usize;
    let mut type_scopes = vec![TypeScopeFrame::module_for_with_steps(
        module,
        file_idx,
        tables,
        &mut pass2_steps,
    )];
    let (mod_dec_scope, _) = DecoratorScopeInfo::collect_raw(
        module,
        false,
        &[],
        Some(DecoratorEvalEnv {
            type_scopes: &type_scopes,
            file_idx,
            tables,
        }),
        &mut pass2_steps,
    );
    let mut dec_scopes = vec![mod_dec_scope];
    for stmt in module {
        match &stmt.kind {
            StmtKind::FunctionDef(def) => {
                let tp: HashSet<String> = def
                    .type_params
                    .iter()
                    .map(|p| p.name.clone())
                    .filter(|n| !n.is_empty())
                    .collect();
                let ret = def.returns.as_ref().and_then(|r| {
                    py_single_type_expr(r, &tp).map(|ast_ty| {
                        let resolved = resolve_ast_type_in_scopes(
                            &ast_ty,
                            file_idx,
                            src_is_test,
                            &type_scopes,
                            tables,
                        );
                        finalize_return_source(resolved, tables)
                    })
                });
                let unique_ret = ret.as_ref().map(|t| {
                    t.adapt_for_caller(usize::MAX, tables.file_modules)
                        .with_source(ReceiverTypeSource::Guessed)
                });
                merge_opt_type(out.file_func_returns, def.name.clone(), ret);
                merge_opt_type(out.unique_func_returns, def.name.clone(), unique_ret);
            }
            StmtKind::ClassDef(cls) => {
                let mut cls_tp: HashSet<String> = cls
                    .type_params
                    .iter()
                    .map(|p| p.name.clone())
                    .filter(|n| !n.is_empty())
                    .collect();
                let cls_type_scope = TypeScopeFrame::class_for(
                    &cls.body,
                    file_idx,
                    tables,
                    &type_scopes,
                    &mut pass2_steps,
                );
                type_scopes.push(cls_type_scope);
                DecoratorScopeInfo::push_for_class(
                    &cls.body,
                    &mut dec_scopes,
                    DecoratorEvalEnv {
                        type_scopes: &type_scopes,
                        file_idx,
                        tables,
                    },
                    &mut pass2_steps,
                );
                for inner in &cls.body {
                    match &inner.kind {
                        StmtKind::AnnAssign {
                            target, annotation, ..
                        } => {
                            if let ExprKind::Name { id, .. } = &target.kind
                                && let Some(ast_ty) = py_single_type_expr(annotation, &cls_tp)
                            {
                                let ty = resolve_ast_type_in_scopes(
                                    &ast_ty,
                                    file_idx,
                                    src_is_test,
                                    &type_scopes,
                                    tables,
                                );
                                merge_opt_type(
                                    out.file_class_field_types,
                                    (cls.name.clone(), id.clone()),
                                    Some(ty),
                                );
                            }
                        }
                        StmtKind::FunctionDef(m) => {
                            let prev_tp = cls_tp.clone();
                            for p in &m.type_params {
                                if !p.name.is_empty() {
                                    cls_tp.insert(p.name.clone());
                                }
                            }
                            let ret = m.returns.as_ref().and_then(|r| {
                                py_single_type_expr(r, &cls_tp).map(|ast_ty| {
                                    let resolved = resolve_ast_type_in_scopes(
                                        &ast_ty,
                                        file_idx,
                                        src_is_test,
                                        &type_scopes,
                                        tables,
                                    );
                                    finalize_return_source(resolved, tables)
                                })
                            });
                            merge_opt_type(
                                out.file_class_method_returns,
                                (cls.name.clone(), m.name.clone()),
                                ret,
                            );
                            let mut param_types: HashMap<String, PyType> = HashMap::new();
                            for arg in m
                                .args
                                .posonlyargs
                                .iter()
                                .chain(&m.args.args)
                                .chain(&m.args.kwonlyargs)
                            {
                                if let Some(ann) = &arg.annotation
                                    && let Some(ast_ty) = py_single_type_expr(ann, &cls_tp)
                                {
                                    let ty = resolve_ast_type_in_scopes(
                                        &ast_ty,
                                        file_idx,
                                        src_is_test,
                                        &type_scopes,
                                        tables,
                                    );
                                    param_types.insert(arg.name.clone(), ty);
                                }
                            }
                            let tracks_self_fields = can_seed_method_self_cls(
                                m,
                                &dec_scopes,
                                DecoratorEvalEnv {
                                    type_scopes: &type_scopes,
                                    file_idx,
                                    tables,
                                },
                            ) && first_positional_param(&m.args)
                                .is_some_and(|a| a.name == "self");
                            if tracks_self_fields {
                                type_scopes
                                    .push(TypeScopeFrame::function_for(&m.body, file_idx, tables));
                                let mut stack: Vec<&Stmt> = m.body.iter().collect();
                                while let Some(s) = stack.pop() {
                                    match &s.kind {
                                        StmtKind::AnnAssign {
                                            target, annotation, ..
                                        } => {
                                            if let ExprKind::Attribute { value, attr, .. } =
                                                &target.kind
                                                && matches!(&value.kind, ExprKind::Name { id, .. } if id == "self")
                                                && let Some(ast_ty) =
                                                    py_single_type_expr(annotation, &cls_tp)
                                            {
                                                let ty = resolve_ast_type_in_scopes(
                                                    &ast_ty,
                                                    file_idx,
                                                    src_is_test,
                                                    &type_scopes,
                                                    tables,
                                                );
                                                merge_opt_type(
                                                    out.file_class_field_types,
                                                    (cls.name.clone(), attr.clone()),
                                                    Some(ty),
                                                );
                                            }
                                        }
                                        StmtKind::Assign { targets, value } => {
                                            let inferred = match &value.kind {
                                                ExprKind::Name { id, .. } => {
                                                    param_types.get(id).cloned()
                                                }
                                                ExprKind::Call { func, .. } => resolve_ctor_type(
                                                    func,
                                                    file_idx,
                                                    src_is_test,
                                                    &type_scopes,
                                                    tables,
                                                ),
                                                _ => None,
                                            };
                                            if let Some(ty) = inferred {
                                                for t in targets {
                                                    if let ExprKind::Attribute {
                                                        value, attr, ..
                                                    } = &t.kind
                                                        && matches!(&value.kind, ExprKind::Name { id, .. } if id == "self")
                                                    {
                                                        merge_opt_type(
                                                            out.file_class_field_types,
                                                            (cls.name.clone(), attr.clone()),
                                                            Some(ty.clone()),
                                                        );
                                                    }
                                                }
                                            }
                                        }
                                        StmtKind::If { body, orelse, .. }
                                        | StmtKind::For { body, orelse, .. }
                                        | StmtKind::While { body, orelse, .. } => {
                                            stack.extend(body.iter());
                                            stack.extend(orelse.iter());
                                        }
                                        StmtKind::With { body, .. } => stack.extend(body.iter()),
                                        StmtKind::Try {
                                            body,
                                            handlers,
                                            orelse,
                                            finalbody,
                                        } => {
                                            stack.extend(body.iter());
                                            for h in handlers {
                                                stack.extend(h.body.iter());
                                            }
                                            stack.extend(orelse.iter());
                                            stack.extend(finalbody.iter());
                                        }
                                        _ => {}
                                    }
                                }
                                type_scopes.pop();
                            }
                            cls_tp = prev_tp;
                        }
                        _ => {}
                    }
                }
                type_scopes.pop();
                dec_scopes.pop();
            }
            _ => {}
        }
    }
    for (name, binding) in &type_scopes[0].bindings {
        if matches!(binding, ScopeTypeBinding::Rebound) {
            out.file_func_returns.remove(name.as_str());
            out.unique_func_returns.remove(name.as_str());
        }
    }
    pass2_steps
}

/// Add receiver, `receiver_type` (`PB6`), and function/type-param local flags
/// (`PB7`) under `ParseOptions::ekg_v2()` (`enhanced_graph == true`).
pub(super) fn add_enhanced(
    module: &[Stmt],
    result: &mut ParseResult,
    ctx: &EnhancedFactsContext<'_>,
) {
    let _ = add_enhanced_with_stats(module, result, ctx);
}

#[allow(clippy::too_many_lines)]
fn run_enhanced_walker(
    module: &[Stmt],
    result: &mut ParseResult,
    ctx: &EnhancedFactsContext<'_>,
) -> (usize, usize) {
    let mut global_masked = HashSet::new();
    collect_all_global_decls(module, &mut global_masked);
    let mut class_scope_steps = 0usize;
    let type_scopes = vec![TypeScopeFrame::module_for_with_steps(
        module,
        ctx.file_index,
        ctx.tables,
        &mut class_scope_steps,
    )];
    let (mod_dec_scope, _) = DecoratorScopeInfo::collect_raw(
        module,
        false,
        &[],
        Some(DecoratorEvalEnv {
            type_scopes: &type_scopes,
            file_idx: ctx.file_index,
            tables: ctx.tables,
        }),
        &mut class_scope_steps,
    );
    let decorator_scopes = vec![mod_dec_scope];
    let mut walker = EnhancedFactsWalker {
        ctx,
        type_params: Vec::new(),
        class_stack: Vec::new(),
        type_scopes,
        decorator_scopes,
        scopes: vec![PyScope {
            is_function: false,
            is_class: false,
            is_comprehension: false,
            non_local_decls: HashSet::new(),
            explicit_globals: HashSet::new(),
            nested_fn_defs: HashSet::new(),
            local_bindings: HashSet::new(),
            var_types: HashMap::new(),
            masked_vars: global_masked,
        }],
        closure_mask_counts: HashMap::new(),
        assigned_scan_steps: 0,
        class_scope_steps,
        calls: HashMap::new(),
        assigned: HashMap::new(),
        local_refs: HashSet::new(),
    };
    walker.visit_stmts(module);

    for relationship in &mut result.relationships {
        if relationship.relationship_type == RelationshipType::References {
            if let Some(range) = relationship.source_range
                && walker.local_refs.contains(&(
                    range.start.line,
                    range.start.column,
                    relationship.target_symbol.clone(),
                ))
            {
                relationship
                    .annotations
                    .insert("local".to_owned(), Value::Bool(true));
            }
            continue;
        }
        if !matches!(
            relationship.relationship_type,
            RelationshipType::Calls | RelationshipType::Creates
        ) {
            continue;
        }
        let Some(range) = relationship.source_range else {
            continue;
        };
        let key = (
            range.start.line,
            range.start.column,
            range.end.line,
            range.end.column,
            relationship.target_symbol.as_str(),
        );
        let Some(recorded) = walker.calls.get(&key) else {
            continue;
        };
        let (kind, detail) = &recorded.receiver;
        relationship
            .annotations
            .insert("receiver".to_owned(), Value::String((*kind).to_owned()));
        if let Some((field, value)) = detail {
            relationship
                .annotations
                .insert((*field).to_owned(), Value::String(value.clone()));
        }
        if let Some(recv_type) = &recorded.receiver_type {
            if recv_type.is_ambiguous {
                relationship
                    .annotations
                    .insert("receiver_type_ambiguous".to_owned(), Value::Bool(true));
                if !recv_type.short.is_empty() {
                    relationship.annotations.insert(
                        "receiver_type_short".to_owned(),
                        Value::String(recv_type.short.clone()),
                    );
                }
            } else {
                relationship.annotations.insert(
                    "receiver_type".to_owned(),
                    Value::String(recv_type.qualified.clone()),
                );
                relationship.annotations.insert(
                    "receiver_type_short".to_owned(),
                    Value::String(recv_type.short.clone()),
                );
                relationship.annotations.insert(
                    "receiver_type_source".to_owned(),
                    Value::String(recv_type.source.as_str().to_owned()),
                );
            }
        }
        if recorded.is_local {
            relationship
                .annotations
                .insert("local".to_owned(), Value::Bool(true));
        }
    }

    for symbol in &mut result.symbols {
        if !matches!(
            symbol.symbol_type,
            SymbolType::Variable | SymbolType::Constant
        ) {
            continue;
        }
        if let Some(from) = walker
            .assigned
            .get(&(symbol.range.start.line, symbol.range.start.column))
        {
            symbol
                .metadata
                .insert("assigned_from".to_owned(), Value::String(from.clone()));
        }
    }
    (walker.assigned_scan_steps, walker.class_scope_steps)
}

pub(super) fn add_enhanced_with_stats(
    module: &[Stmt],
    result: &mut ParseResult,
    ctx: &EnhancedFactsContext<'_>,
) -> usize {
    run_enhanced_walker(module, result, ctx).0
}

/// The name the engine records for a call: the function's name, or the
/// attribute's.
fn called_name(func: &Expr) -> Option<&str> {
    match &func.kind {
        ExprKind::Name { id, .. } => Some(id.as_str()),
        ExprKind::Attribute { attr, .. } => Some(attr.as_str()),
        _ => None,
    }
    .filter(|name| !name.is_empty())
}

fn receiver(func: &Expr) -> Receiver {
    let ExprKind::Attribute { value, .. } = &func.kind else {
        return ("none", None);
    };
    match &value.kind {
        ExprKind::Name { id, .. } if id == "self" => ("self", None),
        ExprKind::Name { id, .. } if id == "cls" => ("cls", None),
        ExprKind::Name { id, .. } => ("name", Some(("receiver_name", id.clone()))),
        ExprKind::Call { func: inner, .. } if matches!(&inner.kind, ExprKind::Name { id, .. } if id == "super") => {
            ("super", None)
        }
        ExprKind::Call { .. } => ("call", None),
        ExprKind::Subscript { .. } => ("subscript", None),
        ExprKind::Attribute { .. } => match dotted(value) {
            Some(path) => ("attribute", Some(("receiver_path", path))),
            None => ("other", None),
        },
        _ => ("other", None),
    }
}

/// `a.b.c` as written, or `None` when the chain does not end at a name.
fn dotted(expr: &Expr) -> Option<String> {
    let mut parts = Vec::new();
    let mut current = expr;
    loop {
        match &current.kind {
            ExprKind::Attribute { value, attr, .. } => {
                parts.push(attr.as_str());
                current = value;
            }
            ExprKind::Name { id, .. } => {
                parts.push(id.as_str());
                break;
            }
            _ => return None,
        }
    }
    parts.reverse();
    Some(parts.join("."))
}

/// A name assigned from a call: its target's position → the callee as
/// written.
fn record_assignment(stmt: &Stmt, assigned: &mut HashMap<(u32, u32), String>) {
    let (targets, value): (Vec<&Expr>, &Expr) = match &stmt.kind {
        StmtKind::Assign { targets, value } => (targets.iter().collect(), value),
        StmtKind::AnnAssign {
            target,
            value: Some(value),
            ..
        } => (vec![target], value),
        _ => return,
    };
    let ExprKind::Call { func, .. } = &value.kind else {
        return;
    };
    let Some(callee) = dotted(func) else {
        return;
    };
    for target in targets {
        if let ExprKind::Name { .. } = &target.kind {
            assigned.insert((target.loc.line, target.loc.col), callee.clone());
        }
    }
}

#[cfg(test)]
mod tests {
    use crate::model::{ParseResult, RelationshipType};
    use crate::{ParseOptions, Sources, parser_for};
    use serde_json::{Value, json};
    use std::collections::BTreeMap;

    /// The shapes behind the code-calls corpus's receiver gaps: calls whose
    /// receiver, not their name, decides the target.
    const SERVICE: &str = "\
from . import changeset as cs


class Base:
    def to_json(self):
        return {}


class Store(Base):
    def __init__(self, cap):
        super().__init__()
        self._rows = {}

    def get(self, key):
        return self._rows.get(key)

    def to_json(self):
        return super().to_json()

    def find(self, session):
        query = session.query(Store)
        rows = session.get(Store, 1)
        query.update({'a': 1})
        changed: dict = cs.diff(rows, {})
        return self.get(1), make().run(), changed[0].keys(), helper()


def helper():
    return Store(3)


def make():
    return Store(1)
";

    fn parse(options: ParseOptions) -> ParseResult {
        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let files = BTreeMap::from([("pkg/service.py".to_owned(), SERVICE.as_bytes())]);
        let paths = vec!["pkg/service.py".to_owned()];
        let mut results = parser.parse_with(&paths, Sources::Memory(&files), options);
        results
            .remove("pkg/service.py")
            .unwrap_or_else(|| unreachable!("parsed"))
    }

    /// `(source, target, receiver, receiver_name or receiver_path)` of every
    /// call and creation.
    fn receivers(result: &ParseResult) -> Vec<(String, String, Value, Value)> {
        let mut out: Vec<(String, String, Value, Value)> = result
            .relationships
            .iter()
            .filter(|r| {
                matches!(
                    r.relationship_type,
                    RelationshipType::Calls | RelationshipType::Creates
                )
            })
            .map(|r| {
                let detail = r
                    .annotations
                    .get("receiver_name")
                    .or_else(|| r.annotations.get("receiver_path"))
                    .cloned()
                    .unwrap_or(Value::Null);
                (
                    r.source_symbol.clone(),
                    r.target_symbol.clone(),
                    r.annotations
                        .get("receiver")
                        .cloned()
                        .unwrap_or(Value::Null),
                    detail,
                )
            })
            .collect();
        out.sort_by(|a, b| format!("{a:?}").cmp(&format!("{b:?}")));
        out.dedup();
        out
    }

    #[test]
    fn calls_carry_their_receiver() {
        let got = receivers(&parse(ParseOptions::default().with_call_receivers()));
        let want = |s: &str, t: &str, r: &str, d: Value| (s.to_owned(), t.to_owned(), json!(r), d);
        for expected in [
            want("__init__", "__init__", "super", Value::Null),
            want("to_json", "to_json", "super", Value::Null),
            want("get", "get", "attribute", json!("self._rows")),
            want("find", "query", "name", json!("session")),
            want("find", "get", "name", json!("session")),
            want("find", "update", "name", json!("query")),
            want("find", "diff", "name", json!("cs")),
            want("find", "get", "self", Value::Null),
            want("find", "run", "call", Value::Null),
            want("find", "keys", "subscript", Value::Null),
            want("find", "helper", "none", Value::Null),
            want("find", "make", "none", Value::Null),
        ] {
            assert!(got.contains(&expected), "{expected:?} not in {got:#?}");
        }
        // A class called is a creation; its receiver is recorded too.
        assert!(
            got.iter()
                .any(|(s, t, r, _)| s == "helper" && t == "Store" && r == "none"),
            "{got:#?}"
        );
        assert!(
            got.iter().all(|(_, _, r, _)| !r.is_null()),
            "every call has a receiver: {got:#?}"
        );
    }

    #[test]
    fn locals_carry_what_they_were_assigned_from() {
        let result = parse(ParseOptions::default().with_call_receivers());
        let local = |name: &str| {
            result
                .symbols
                .iter()
                .find(|s| {
                    s.name == name && s.parent_symbol.as_deref() == Some("service.Store.find")
                })
                .unwrap_or_else(|| panic!("no local {name}: {:?}", result.symbols))
        };
        assert_eq!(
            local("query").metadata.get("assigned_from"),
            Some(&json!("session.query"))
        );
        assert_eq!(
            local("rows").metadata.get("assigned_from"),
            Some(&json!("session.get"))
        );
        assert_eq!(
            local("changed").metadata.get("assigned_from"),
            Some(&json!("cs.diff"))
        );
        assert_eq!(
            local("changed").return_type.as_deref(),
            Some("dict"),
            "the declared type"
        );
    }

    /// Off by default: the Python engine's output, with no fact added.
    #[test]
    fn off_by_default_adds_nothing() {
        let plain = parse(ParseOptions::default());
        assert!(
            plain
                .relationships
                .iter()
                .all(|r| !r.annotations.contains_key("receiver")),
            "no receiver without the option"
        );
        assert!(
            plain
                .symbols
                .iter()
                .all(|s| !s.metadata.contains_key("assigned_from")),
            "no assigned_from without the option"
        );
        let with = parse(ParseOptions::default().with_call_receivers());
        assert_eq!(plain.symbols.len(), with.symbols.len());
        assert_eq!(plain.relationships.len(), with.relationships.len());
    }

    #[test]
    fn closure_rebind_and_loop_masking_preserved() {
        let closure_src = "\
class Store:
    def get(self): pass

def outer(flag):
    s = Store()
    def before_rebind():
        return s.get()
    s = flag()
    def after_rebind():
        return s.get()
    t = Store()
    def stable():
        return t.get()
    u = Store()
    for _ in range(2):
        def in_loop():
            return u.get()
        u = flag()
    return before_rebind, after_rebind, stable
";
        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let closure_files = BTreeMap::from([("closure.py".to_owned(), closure_src.as_bytes())]);
        let closure_paths = vec!["closure.py".to_owned()];
        let closure_res = parser.parse_with(
            &closure_paths,
            Sources::Memory(&closure_files),
            ParseOptions::ekg_v2(),
        );
        let closure_f = &closure_res["closure.py"];
        let recv_ty_in = |fn_name: &str| {
            closure_f
                .relationships
                .iter()
                .find(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_symbol.ends_with(fn_name)
                        && r.target_symbol.rsplit('.').next() == Some("get")
                })
                .unwrap_or_else(|| {
                    panic!(
                        "missing .get call inside {fn_name}: {:?}",
                        closure_f.relationships
                    )
                })
                .annotations
                .get("receiver_type")
                .and_then(Value::as_str)
                .map(str::to_owned)
        };
        assert_eq!(
            recv_ty_in("before_rebind"),
            None,
            "captured variable reassigned later in outer block must stay masked"
        );
        assert_eq!(
            recv_ty_in("after_rebind"),
            None,
            "captured variable reassigned by untyped call must have no receiver_type"
        );
        assert_eq!(
            recv_ty_in("stable").as_deref(),
            Some("Store"),
            "non-reassigned variable in closure must keep receiver_type"
        );
        assert_eq!(
            recv_ty_in("in_loop"),
            None,
            "captured variable reassigned inside enclosing loop must stay masked"
        );
    }

    fn measure_add_enhanced_steps_with_kind(
        path: &str,
        src: &str,
        class_names: std::collections::HashSet<String>,
    ) -> (usize, usize) {
        use super::super::lower;
        use std::collections::{HashMap, HashSet};

        let module =
            lower::parse_module(src).unwrap_or_else(|e| panic!("lower {path}: {}", e.message));
        let mut res = ParseResult::new(path, "python");
        let files = vec![path.to_owned()];
        let file_modules = vec![super::super::canonical_py_module(path)];
        let file_classes = vec![class_names];
        let file_scope_imports = vec![HashMap::new()];
        let abs_mod_to_files = HashMap::new();
        let file_decorator_defs = vec![HashSet::new()];
        let file_sm_callables = vec![HashSet::new()];
        let file_star_imports = vec![HashMap::new()];
        let file_star_exports = vec![HashSet::new()];
        let file_has_unresolved_star = vec![false];
        let tables = super::ModuleTypeInputs {
            files: &files,
            file_modules: &file_modules,
            file_classes: &file_classes,
            file_scope_imports: &file_scope_imports,
            abs_mod_to_files: &abs_mod_to_files,
            file_decorator_defs: &file_decorator_defs,
            file_sm_callables: &file_sm_callables,
            file_star_imports: &file_star_imports,
            file_star_exports: &file_star_exports,
            file_has_unresolved_star: &file_has_unresolved_star,
        };
        let empty_imports = HashMap::new();
        let empty_func_rets: Vec<HashMap<String, Option<super::PyType>>> = vec![HashMap::new()];
        let empty_opt_map: HashMap<String, Option<super::PyType>> = HashMap::new();
        let empty_pair_rets: Vec<HashMap<(String, String), Option<super::PyType>>> =
            vec![HashMap::new()];
        let empty_bases: Vec<HashMap<String, Vec<super::PyType>>> = vec![HashMap::new()];
        let ctx = super::EnhancedFactsContext {
            file_index: 0,
            src_is_test: false,
            tables: &tables,
            resolved_imports: &empty_imports,
            all_file_func_returns: &empty_func_rets,
            unique_func_returns: &empty_opt_map,
            all_file_class_method_returns: &empty_pair_rets,
            all_file_class_field_types: &empty_pair_rets,
            all_file_class_bases: &empty_bases,
        };
        let mut pass2_file_func_returns = HashMap::new();
        let mut pass2_unique_func_returns = HashMap::new();
        let mut pass2_method_returns = HashMap::new();
        let mut pass2_field_types = HashMap::new();
        let mut pass2_out = super::CollectedReturnFieldOutputs {
            file_func_returns: &mut pass2_file_func_returns,
            unique_func_returns: &mut pass2_unique_func_returns,
            file_class_method_returns: &mut pass2_method_returns,
            file_class_field_types: &mut pass2_field_types,
        };
        let pass2_steps = super::collect_file_return_and_field_facts_with_stats(
            &module,
            0,
            &tables,
            &mut pass2_out,
        );
        let (assigned_steps, pass3_class_steps) =
            super::run_enhanced_walker(&module, &mut res, &ctx);
        (assigned_steps, pass2_steps + pass3_class_steps)
    }

    fn measure_add_enhanced_steps(path: &str, src: &str) -> usize {
        measure_add_enhanced_steps_with_kind(path, src, std::collections::HashSet::new()).0
    }

    fn measure_classes_scaling_pair(
        src_4k: &str,
        src_8k: &str,
        steps_4k: usize,
        steps_8k: usize,
    ) -> (ParseResult, ParseResult) {
        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let dep = "class Helper:\n    def help(self):\n        return 1\n";
        let run_full = |src: &str| {
            let files = BTreeMap::from([
                ("dep.py".to_owned(), dep.as_bytes()),
                ("models.py".to_owned(), src.as_bytes()),
            ]);
            let paths = vec!["dep.py".to_owned(), "models.py".to_owned()];
            let t0 = std::time::Instant::now();
            let parsed = parser.parse_with(&paths, Sources::Memory(&files), ParseOptions::ekg_v2());
            let ms = u64::try_from(t0.elapsed().as_millis()).unwrap_or(u64::MAX);
            (parsed, ms)
        };
        let mut with_imp_4k = String::from("from dep import Helper\n");
        with_imp_4k.push_str(src_4k);
        let mut with_imp_8k = String::from("from dep import Helper\n");
        with_imp_8k.push_str(src_8k);
        let (max_runs, ratio_tenths_limit, ceiling_ms, fast_ratio_tenths, fast_ms) =
            if cfg!(debug_assertions) {
                (2usize, 35_u64, 25_000_u64, 32_u64, 15_000_u64)
            } else {
                (3usize, 35_u64, 10_000_u64, 28_u64, 5_000_u64)
            };
        let mut min_4k = u64::MAX;
        let mut min_8k = u64::MAX;
        let mut last_parsed_4k = None;
        let mut last_parsed_8k = None;
        for _ in 0..max_runs {
            let (p4, t4) = run_full(&with_imp_4k);
            let (p8, t8) = run_full(&with_imp_8k);
            min_4k = min_4k.min(t4);
            min_8k = min_8k.min(t8);
            last_parsed_4k = Some(p4);
            last_parsed_8k = Some(p8);
            if min_8k * 10 <= min_4k.max(1) * fast_ratio_tenths && min_8k < fast_ms {
                break;
            }
        }
        let ratio_hundredths = (min_8k * 100) / min_4k.max(1);
        eprintln!(
            "many_classes_per_file_scale_linearly: 4k={min_4k} ms (steps={steps_4k}), 8k={min_8k} ms (steps={steps_8k}), ratio={}.{:#02}x",
            ratio_hundredths / 100,
            ratio_hundredths % 100
        );
        assert!(
            min_8k < ceiling_ms && min_8k * 10 <= min_4k.max(1) * ratio_tenths_limit,
            "8k/4k class scaling exceeded bound: 4k={min_4k} ms, 8k={min_8k} ms, ratio_limit={}.{:#01}x, ceiling={ceiling_ms} ms",
            ratio_tenths_limit / 10,
            ratio_tenths_limit % 10
        );
        (
            last_parsed_4k.unwrap_or_else(|| unreachable!("parsed_4k"))["models.py"].clone(),
            last_parsed_8k.unwrap_or_else(|| unreachable!("parsed_8k"))["models.py"].clone(),
        )
    }

    #[test]
    fn many_classes_per_file_scale_linearly() {
        use std::collections::HashSet;
        use std::fmt::Write as _;

        let make_classes = |count: usize| {
            let mut src = String::with_capacity(count * 120);
            src.push_str("def dec(fn):\n    return fn\n\n");
            let mut names = HashSet::with_capacity(count);
            for i in 0..count {
                let name = format!("Model{i}");
                let dec = if i % 2 == 0 { "@dec\n    " } else { "" };
                let inner_cls = if i % 4 == 0 {
                    "    class Meta:\n        pass\n"
                } else {
                    ""
                };
                let _ = writeln!(
                    src,
                    "class {name}:\n{inner_cls}    attr = 1\n    {dec}def run(self):\n        me = self\n        return me.step()\n    def step(self):\n        return 1\n"
                );
                names.insert(name);
            }
            (src, names)
        };
        let (src_4k, names_4k) = make_classes(4_000);
        let (src_8k, names_8k) = make_classes(8_000);
        let steps_4k = measure_add_enhanced_steps_with_kind("models.py", &src_4k, names_4k).1;
        let steps_8k = measure_add_enhanced_steps_with_kind("models.py", &src_8k, names_8k).1;
        assert!(
            steps_8k * 10 >= steps_4k * 19 && steps_8k * 10 <= steps_4k * 21,
            "8k/4k class-scope scan steps must scale ~2.0x linearly: 4k={steps_4k}, 8k={steps_8k}"
        );

        let (parsed_4k, big) = measure_classes_scaling_pair(&src_4k, &src_8k, steps_4k, steps_8k);
        assert!(
            parsed_4k.errors.is_empty(),
            "4k class errors: {:?}",
            parsed_4k.errors
        );
        assert!(big.errors.is_empty(), "8k class errors: {:?}", big.errors);
        let self_calls = big
            .relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == "me.step"
                    && r.annotations
                        .get("receiver_type_source")
                        .and_then(Value::as_str)
                        == Some("self")
            })
            .count();
        assert_eq!(self_calls, 8_000);
    }

    #[test]
    fn tail_assigned_mask_scales_linearly() {
        use std::fmt::Write as _;

        // Deterministic O(n) step-count scaling across 10k vs 20k functions.
        let make_mod = |count: usize| {
            let mut src = String::with_capacity(count * 36);
            for i in 0..count {
                let _ = writeln!(src, "def f_{i}(a):\n    x = 1\n    return x");
            }
            src
        };
        let measure_steps = |count: usize| {
            let src = make_mod(count);
            measure_add_enhanced_steps("scale.py", &src)
        };
        let steps_10k = measure_steps(10_000);
        let steps_20k = measure_steps(20_000);
        assert!(
            steps_10k > 0 && steps_10k <= 40_000,
            "10k functions must scan in linear steps (<= 40_000), got {steps_10k}"
        );
        assert!(
            steps_20k <= 80_000,
            "20k functions must scan in linear steps (<= 80_000), got {steps_20k}"
        );
        assert!(
            steps_20k * 10 >= steps_10k * 19 && steps_20k * 10 <= steps_10k * 21,
            "20k/10k scan steps must scale ~2.0x linearly: 10k={steps_10k}, 20k={steps_20k}"
        );

        // End-to-end ekg_v2 parse of 20k functions succeeds with all symbols intact.
        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let src_20k = make_mod(20_000);
        let files_20k = BTreeMap::from([("big.py".to_owned(), src_20k.as_bytes())]);
        let paths_20k = vec!["big.py".to_owned()];
        let parsed_20k = parser.parse_with(
            &paths_20k,
            Sources::Memory(&files_20k),
            ParseOptions::ekg_v2(),
        );
        let big = &parsed_20k["big.py"];
        assert!(
            big.errors.is_empty(),
            "20k ekg_v2 parse errors: {:?}",
            big.errors
        );
        assert!(
            big.symbols.len() >= 20_000,
            "expected >= 20_000 symbols, got {}",
            big.symbols.len()
        );
    }

    fn measure_flat_scaling_pair(src_50k: &str, src_200k: &str) -> BTreeMap<String, ParseResult> {
        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let base_src = "class Base:\n    pass\n";
        let run_full = |src: &str| {
            let files = BTreeMap::from([
                ("pkg/base.py".to_owned(), base_src.as_bytes()),
                ("pkg/big.py".to_owned(), src.as_bytes()),
            ]);
            let paths = vec!["pkg/base.py".to_owned(), "pkg/big.py".to_owned()];
            let t0 = std::time::Instant::now();
            let parsed = parser.parse_with(&paths, Sources::Memory(&files), ParseOptions::ekg_v2());
            let ms = u64::try_from(t0.elapsed().as_millis()).unwrap_or(u64::MAX);
            (parsed, ms)
        };
        let (max_runs, ratio_tenths_limit, ceiling_ms, fast_ratio_tenths, fast_ms) =
            if cfg!(debug_assertions) {
                (2usize, 65_u64, 20_000_u64, 55_u64, 12_000_u64)
            } else {
                (3usize, 60_u64, 5_000_u64, 52_u64, 3_000_u64)
            };
        let mut min_50k = u64::MAX;
        let mut min_200k = u64::MAX;
        let mut last_parsed_200k = None;
        for _ in 0..max_runs {
            let (_p50, t50) = run_full(src_50k);
            let (p200, t200) = run_full(src_200k);
            min_50k = min_50k.min(t50);
            min_200k = min_200k.min(t200);
            last_parsed_200k = Some(p200);
            if min_200k * 10 <= min_50k.max(1) * fast_ratio_tenths && min_200k < fast_ms {
                break;
            }
        }
        let ratio_hundredths = (min_200k * 100) / min_50k.max(1);
        eprintln!(
            "flat_assignments_200k_scale_linearly: 50k={min_50k} ms, 200,001={min_200k} ms, ratio={}.{:#02}x",
            ratio_hundredths / 100,
            ratio_hundredths % 100
        );
        assert!(
            min_200k < ceiling_ms && min_200k * 10 <= min_50k.max(1) * ratio_tenths_limit,
            "200k/50k flat assignment scaling exceeded bound: 50k={min_50k} ms, 200k={min_200k} ms, ratio_limit={}.{:#01}x, ceiling={ceiling_ms} ms",
            ratio_tenths_limit / 10,
            ratio_tenths_limit % 10
        );
        last_parsed_200k.unwrap_or_else(|| unreachable!("parsed_200k"))
    }

    #[test]
    fn flat_assignments_200k_scale_linearly() {
        use std::fmt::Write as _;

        let make_flat = |count: usize| {
            let mut src = String::with_capacity(count * 16);
            for i in 0..count {
                let _ = writeln!(src, "C{i} = {i}");
            }
            src
        };
        let measure_steps = |count: usize| {
            let src = make_flat(count);
            measure_add_enhanced_steps("flat.py", &src)
        };
        let steps_100k = measure_steps(100_000);
        let steps_200k = measure_steps(200_001);
        assert_eq!(
            steps_100k, 99_999,
            "100k flat assignments must scan in linear steps (99_999), got {steps_100k}"
        );
        assert_eq!(
            steps_200k, 200_000,
            "200,001 flat assignments must scan in linear steps (200_000), got {steps_200k}"
        );
        assert!(
            steps_200k * 10 >= steps_100k * 19 && steps_200k * 10 <= steps_100k * 21,
            "200k/100k scan steps must scale ~2.0x linearly: 100k={steps_100k}, 200k={steps_200k}"
        );

        let src_50k = make_flat(50_000);
        let big_src = make_flat(200_001);
        let parsed = measure_flat_scaling_pair(&src_50k, &big_src);
        let big = &parsed["pkg/big.py"];
        assert!(
            big.errors.is_empty(),
            "200,001 flat ekg_v2 parse errors: {:?}",
            big.errors
        );
        assert_eq!(
            big.symbols.len(),
            200_001,
            "expected 200,001 symbols, got {}",
            big.symbols.len()
        );

        let contracted = crate::contract::contract_repository(&parsed);
        assert_eq!(
            contracted.nodes.len(),
            200_002,
            "contract_repository must preserve Base + 200,001 constants"
        );
    }

    #[test]
    fn try_body_tail_and_finally_closure_masking() {
        let src = "\
class Store:
    def get(self): pass

def outer(flag, cond):
    try:
        s = Store()
        def in_try_body():
            return s.get()
        s = flag()
        fin = Store()
        def masked_by_finally():
            return fin.get()
        exc = Store()
        def masked_by_except():
            return exc.get()
        inv = Store()
        def keeps_invariant():
            return inv.get()
        if cond:
            raise ValueError()
    except ValueError:
        exc = flag()
        ex_fin = Store()
        def in_except_before_finally():
            return ex_fin.get()
    finally:
        fin = flag()
        ex_fin = flag()
";
        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let files = BTreeMap::from([("try_mask.py".to_owned(), src.as_bytes())]);
        let paths = vec!["try_mask.py".to_owned()];
        let res = parser.parse_with(&paths, Sources::Memory(&files), ParseOptions::ekg_v2());
        let file = &res["try_mask.py"];
        let recv_ty = |fn_name: &str| {
            file.relationships
                .iter()
                .find(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_symbol.rsplit('.').next() == Some(fn_name)
                        && r.target_symbol.rsplit('.').next() == Some("get")
                })
                .unwrap_or_else(|| panic!("missing .get in {fn_name}: {:?}", file.relationships))
                .annotations
                .get("receiver_type")
                .and_then(Value::as_str)
                .map(str::to_owned)
        };
        assert_eq!(recv_ty("in_try_body"), None);
        assert_eq!(recv_ty("masked_by_finally"), None);
        assert_eq!(recv_ty("masked_by_except"), None);
        assert_eq!(recv_ty("in_except_before_finally"), None);
        assert_eq!(recv_ty("keeps_invariant").as_deref(), Some("Store"));
    }

    /// Verifies linear scaling and contraction on two inline synthetic shapes:
    /// 1. `flat_bare.py` (120,003 lines): 20,000 top-level `def f_{i}(a)` functions,
    ///    each containing a bare `Store()` call, a nested `def g()` closure reading `s`,
    ///    and a trailing `s = a` rebind.
    /// 2. `long_try.py` (20,010 lines): 1 outer function with `for -> if -> try`
    ///    holding 15,001 statements (20,001 lines) in `try:`, 5,000 nested `def h{j}()`
    ///    closures, and 5,001 bare `Store()` calls.
    #[test]
    fn bare_calls_20k_and_nested_try_shapes_scale_linearly() {
        use std::fmt::Write as _;

        let parser = parser_for("python").unwrap_or_else(|| unreachable!("python"));
        let mut flat_src = String::with_capacity(20_000 * 64);
        flat_src.push_str("class Store:\n    def get(self): return self\n\n");
        for i in 0..20_000 {
            let _ = writeln!(
                flat_src,
                "def f_{i}(a):\n    s = Store()\n    def g():\n        return s.get()\n    s = a\n    return g"
            );
        }
        let flat_files = BTreeMap::from([("flat_bare.py".to_owned(), flat_src.as_bytes())]);
        let flat_paths = vec!["flat_bare.py".to_owned()];
        let flat_res = parser.parse_with(
            &flat_paths,
            Sources::Memory(&flat_files),
            ParseOptions::ekg_v2(),
        );
        let flat_f = &flat_res["flat_bare.py"];
        assert!(flat_f.errors.is_empty(), "flat errors: {:?}", flat_f.errors);
        assert_eq!(
            flat_f
                .relationships
                .iter()
                .filter(|r| r.relationship_type == RelationshipType::Creates
                    && r.target_symbol == "Store")
                .count(),
            20_000
        );

        let mut long_src = String::with_capacity(5_000 * 72);
        long_src.push_str(
            "class Store:\n    def get(self): return self\n\ndef outer(a):\n    for k in range(2):\n        if a:\n            try:\n                v0 = Store()\n",
        );
        for j in 1..=5_000 {
            let prev = j - 1;
            let _ = writeln!(
                long_src,
                "                v{j} = Store()\n                def h{j}():\n                    return v{prev}.get()\n                v{prev} = a"
            );
        }
        long_src.push_str("            except Exception:\n                pass\n");
        let long_files = BTreeMap::from([("long_try.py".to_owned(), long_src.as_bytes())]);
        let long_paths = vec!["long_try.py".to_owned()];
        let long_res = parser.parse_with(
            &long_paths,
            Sources::Memory(&long_files),
            ParseOptions::ekg_v2(),
        );
        let long_f = &long_res["long_try.py"];
        assert!(long_f.errors.is_empty(), "long errors: {:?}", long_f.errors);
        let h1_get = long_f
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "h1"
                    && r.target_symbol.rsplit('.').next() == Some("get")
            })
            .expect("missing v0.get inside h1");
        assert_eq!(h1_get.annotations.get("receiver_type"), None);
        let flat_contract = crate::contract::contract_repository(&flat_res);
        assert!(flat_contract.nodes.len() >= 20_000);
        let long_contract = crate::contract::contract_repository(&long_res);
        assert!(long_contract.nodes.len() >= 5_000);
    }
}
