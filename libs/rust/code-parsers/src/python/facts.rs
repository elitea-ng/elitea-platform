//! Facts the Python engine does not record, added with
//! [`crate::ParseOptions::call_receivers`] after the cross-file pass.
//!
//! - Every `calls` and `creates` relationship gets its receiver, as
//!   annotations:
//!   - `receiver`: `none` (`f()`), `self`, `cls`, `super` (`super().f()`),
//!     `name` (`x.f()`, with `receiver_name` `x`), `attribute` (`self.rows.get()`,
//!     with `receiver_path` `self.rows`), `call` (`make().f()`), `subscript`
//!     (`items[0].f()`) or `other`.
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

use super::ast::{self, Expr, ExprKind, Node, Stmt, StmtKind};
use crate::model::{ParseResult, RelationshipType, SymbolType};
use serde_json::Value;
use std::collections::HashMap;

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
}
