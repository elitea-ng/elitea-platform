//! AST-backed message-broker, typed integration-event, and NoSQL/MongoDB
//! datastore linker (zero regex; ignores comments).
//!
//! * **Topics / Streams (`topic:<subject>`)**: NATS, Kafka, `RabbitMQ`, Redis
//!   Pub/Sub & Streams publish <-> subscribe links.
//! * **Typed Integration Events (`event:<snake_stem>`)**: `OrderStartedIntegrationEvent`
//!   publishers <-> `IIntegrationEventHandler<OrderStartedIntegrationEvent>` /
//!   `@EventListener` handlers.
//! * **MongoDB / Document Collections (`collection:<name>`)**: `Reads` / `Writes`
//!   from callables to `SymbolType::Contract` collection nodes.

use crate::grammar_for;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use tree_sitter::Node;

const MAX_EVENTS_AST_NODES: usize = 200_000;
/// Fan-out cap on any single broker topic or typed integration event.
pub const MAX_EVENT_FANOUT: usize = 64;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum PubSubRole {
    Publisher,
    Subscriber,
}

#[derive(Debug, Clone)]
struct EventHit {
    contract_key: String,
    contract_kind: &'static str,
    file_path: String,
    language: String,
    callable: String,
    line: u32,
    role: PubSubRole,
}

fn to_snake_event_name(class_name: &str) -> String {
    let base = class_name
        .strip_suffix("IntegrationEvent")
        .or_else(|| class_name.strip_suffix("DomainEvent"))
        .or_else(|| class_name.strip_suffix("Event"))
        .unwrap_or(class_name);
    super::orm::to_snake_case(base)
}

fn enclosing_callable_name(res: &ParseResult, line: u32, file_path: &str) -> String {
    let mut best: Option<(u32, String)> = None;
    for sym in &res.symbols {
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor
        ) && sym.range.start.line <= line
            && line <= sym.range.end.line
        {
            let span = sym.range.end.line.saturating_sub(sym.range.start.line);
            if best.as_ref().is_none_or(|(b, _)| span < *b) {
                best = Some((span, sym.qualified_name()));
            }
        }
    }
    best.map_or_else(|| own_stem(file_path), |(_, q)| q)
}

fn own_stem(path: &str) -> String {
    let f = path.rsplit('/').next().unwrap_or(path);
    f.rsplit_once('.').map_or(f, |(s, _)| s).to_owned()
}

fn first_string_arg(node: Node<'_>, source: &str) -> Option<String> {
    let mut stack = vec![node];
    let mut count = 0_usize;
    while let Some(n) = stack.pop() {
        count += 1;
        if count > 48 {
            break;
        }
        if matches!(
            n.kind(),
            "string"
                | "string_literal"
                | "interpreted_string_literal"
                | "template_string"
                | "raw_string_literal"
        ) && let Some(raw) = crate::visit_support::raw_node_text_opt(source, n)
        {
            let val = raw.trim().trim_matches(|c| matches!(c, '"' | '\'' | '`'));
            if !val.is_empty() && !val.contains("${") {
                return Some(val.to_owned());
            }
        }
        let mut c = n.walk();
        let kids: Vec<Node<'_>> = n.children(&mut c).collect();
        for ch in kids.into_iter().rev() {
            stack.push(ch);
        }
    }
    None
}

type MongoAccess = (String, String, RelationshipType, u32, String);

#[allow(
    clippy::too_many_lines,
    reason = "tree-sitter broker pub/sub and MongoDB collection extraction"
)]
fn extract_broker_and_mongo_hits(
    file_path: &str,
    text: &str,
    res: &ParseResult,
    grammar: &tree_sitter::Language,
) -> (Vec<EventHit>, Vec<MongoAccess>) {
    let mut parser = tree_sitter::Parser::new();
    if parser.set_language(grammar).is_err() {
        return (Vec::new(), Vec::new());
    }
    let Some(tree) = parser.parse(text, None) else {
        return (Vec::new(), Vec::new());
    };

    // Track local `col = db.collection("orders")` or `var col = db.GetCollection<T>("orders")`
    let mut col_vars: HashMap<String, String> = HashMap::new();
    let mut events = Vec::new();
    let mut mongo_accesses = Vec::new();

    let mut nodes: Vec<Node<'_>> = Vec::new();
    let mut stack = vec![tree.root_node()];
    let mut visited = 0_usize;
    while let Some(n) = stack.pop() {
        visited += 1;
        if visited > MAX_EVENTS_AST_NODES {
            break;
        }
        if n.kind().contains("comment") {
            continue;
        }
        if matches!(
            n.kind(),
            "call_expression"
                | "call"
                | "invocation_expression"
                | "method_invocation"
                | "decorator"
                | "marker_annotation"
                | "annotation"
                | "variable_declarator"
                | "assignment"
                | "short_var_declaration"
        ) {
            nodes.push(n);
        }
        let mut c = n.walk();
        for ch in n.children(&mut c) {
            stack.push(ch);
        }
    }
    nodes.sort_by_key(Node::start_byte);

    for n in nodes {
        let line = u32::try_from(n.start_position().row).unwrap_or(0) + 1;
        let kind = n.kind();
        if matches!(
            kind,
            "variable_declarator" | "assignment" | "short_var_declaration"
        ) {
            let raw = crate::visit_support::raw_node_text(text, n);
            if (raw.contains("collection(") || raw.contains("GetCollection"))
                && let Some(col_name) = first_string_arg(n, text)
            {
                let mut c = n.walk();
                if let Some(lhs) = n.named_children(&mut c).next()
                    && let Some(vname) = crate::visit_support::raw_node_text_opt(text, lhs)
                {
                    let clean = vname.trim().to_owned();
                    if !clean.is_empty() && !clean.contains(' ') {
                        col_vars.insert(clean, col_name);
                    }
                }
            }
            continue;
        }
        if matches!(kind, "decorator" | "marker_annotation" | "annotation") {
            let raw = crate::visit_support::raw_node_text(text, n);
            let lower = raw.to_ascii_lowercase();
            if (lower.contains("kafkalistener") || lower.contains("rabbitlistener"))
                && let Some(topic) = first_string_arg(n, text)
            {
                let callable = enclosing_callable_name(res, line + 1, file_path);
                events.push(EventHit {
                    contract_key: format!("topic:{topic}"),
                    contract_kind: "broker_topic",
                    file_path: file_path.to_owned(),
                    language: res.language.clone(),
                    callable,
                    line,
                    role: PubSubRole::Subscriber,
                });
            }
            continue;
        }

        // Call expressions
        let raw = crate::visit_support::raw_node_text(text, n);
        let mut c = n.walk();
        let kids: Vec<Node<'_>> = n.children(&mut c).collect();
        let Some(callee_node) = kids.first() else {
            continue;
        };
        let callee = crate::visit_support::raw_node_text(text, *callee_node);
        let lower_callee = callee.to_ascii_lowercase();
        let last_seg = lower_callee.rsplit('.').next().unwrap_or("");
        let args_node = kids
            .iter()
            .find(|k| matches!(k.kind(), "arguments" | "argument_list"))
            .copied()
            .unwrap_or(n);

        let topic_role = if matches!(last_seg, "publish" | "basic_publish" | "produce" | "xadd")
            || (last_seg == "send"
                && (lower_callee.contains("kafka")
                    || lower_callee.contains("producer")
                    || lower_callee.contains("bus")))
        {
            Some(PubSubRole::Publisher)
        } else if matches!(
            last_seg,
            "subscribe" | "queuesubscribe" | "queue_subscribe" | "basic_consume" | "xreadgroup"
        ) {
            Some(PubSubRole::Subscriber)
        } else {
            None
        };
        if let Some(role) = topic_role
            && let Some(topic) = first_string_arg(args_node, text)
            && !topic.starts_with('/')
        {
            let callable = enclosing_callable_name(res, line, file_path);
            events.push(EventHit {
                contract_key: format!("topic:{topic}"),
                contract_kind: "broker_topic",
                file_path: file_path.to_owned(),
                language: res.language.clone(),
                callable,
                line,
                role,
            });
        }

        // MongoDB operations: direct chained (`collection("orders").insertOne(...)`) or via var
        let mongo_op = if matches!(
            last_seg,
            "find" | "findone" | "find_one" | "countdocuments" | "aggregate"
        ) {
            Some(RelationshipType::Reads)
        } else if matches!(
            last_seg,
            "insertone"
                | "insert_one"
                | "insertmany"
                | "insert_many"
                | "updateone"
                | "update_one"
                | "updatemany"
                | "deleteone"
                | "delete_one"
                | "replaceone"
                | "findoneandupdate"
        ) {
            Some(RelationshipType::Writes)
        } else {
            None
        };
        if let Some(op_rel) = mongo_op {
            let mut target_col: Option<String> = None;
            let recv_prefix = callee.rsplit_once('.').map_or("", |(l, _)| l.trim());
            if let Some(col) = col_vars.get(recv_prefix) {
                target_col = Some(col.clone());
            } else if (raw.contains("collection(") || raw.contains("GetCollection"))
                && let Some(col) = first_string_arg(callee_node.to_owned(), text)
            {
                target_col = Some(col);
            }
            if let Some(col_name) = target_col {
                let callable = enclosing_callable_name(res, line, file_path);
                mongo_accesses.push((
                    file_path.to_owned(),
                    callable,
                    op_rel,
                    line,
                    format!("collection:{col_name}"),
                ));
            }
        }
    }

    (events, mongo_accesses)
}

fn extract_handler_classes(res: &ParseResult, text: Option<&str>) -> HashMap<String, String> {
    let mut handler_classes = HashMap::new();
    let file_lines: Vec<&str> = text.map_or_else(Vec::new, |t| t.lines().collect());
    for sym in &res.symbols {
        if matches!(sym.symbol_type, SymbolType::Class | SymbolType::Struct) {
            let fallback = usize::try_from(sym.range.start.line.saturating_sub(1))
                .ok()
                .and_then(|idx| file_lines.get(idx).copied())
                .unwrap_or("");
            let header = sym
                .source_text
                .as_deref()
                .and_then(|s| s.lines().next())
                .unwrap_or(fallback);
            for pat in ["IntegrationEventHandler<", "DomainEventHandler<"] {
                if let Some(pos) = header.find(pat) {
                    let after = &header[pos + pat.len()..];
                    if let Some(end_gt) = after.find('>') {
                        let evt = after[..end_gt]
                            .trim()
                            .rsplit('.')
                            .next()
                            .unwrap_or("")
                            .trim()
                            .to_owned();
                        if !evt.is_empty() {
                            handler_classes.insert(sym.name.clone(), evt);
                        }
                    }
                }
            }
        }
    }
    handler_classes
}

fn collect_typed_integration_events(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> Vec<EventHit> {
    let mut hits = Vec::new();
    for (file_path, res) in results {
        let mut handler_classes =
            extract_handler_classes(res, source_texts.get(file_path).map(String::as_str));
        for rel in &res.relationships {
            if matches!(
                rel.relationship_type,
                RelationshipType::Inheritance | RelationshipType::Implementation
            ) && (rel.target_symbol.contains("IntegrationEventHandler")
                || rel.target_symbol.contains("DomainEventHandler"))
                && let Some(start_lt) = rel.target_symbol.find('<')
                && let Some(end_gt) = rel.target_symbol.rfind('>')
                && start_lt < end_gt
                && let Some(inner) = rel.target_symbol.get(start_lt + 1..end_gt)
            {
                let evt = inner.trim().rsplit('.').next().unwrap_or("").to_owned();
                if !evt.is_empty() {
                    let cls = rel
                        .source_symbol
                        .rsplit('.')
                        .next()
                        .unwrap_or(&rel.source_symbol)
                        .to_owned();
                    handler_classes.insert(cls, evt);
                }
            }
            if matches!(rel.relationship_type, RelationshipType::Creates)
                && (rel.target_symbol.ends_with("IntegrationEvent")
                    || rel.target_symbol.ends_with("DomainEvent"))
            {
                let bare_evt = rel
                    .target_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&rel.target_symbol);
                let slug = to_snake_event_name(bare_evt);
                if !slug.is_empty() {
                    hits.push(EventHit {
                        contract_key: format!("event:{slug}"),
                        contract_kind: "integration_event",
                        file_path: file_path.clone(),
                        language: res.language.clone(),
                        callable: rel.source_symbol.clone(),
                        line: rel.source_range.map_or(1, |r| r.start.line),
                        role: PubSubRole::Publisher,
                    });
                }
            }
        }
        if !handler_classes.is_empty() {
            for sym in &res.symbols {
                if matches!(sym.symbol_type, SymbolType::Method)
                    && (sym.name == "Handle" || sym.name == "HandleAsync" || sym.name == "consume")
                    && let Some(parent) = sym.parent_symbol.as_deref()
                {
                    let pbare = parent.rsplit('.').next().unwrap_or(parent);
                    if let Some(evt) = handler_classes.get(pbare) {
                        let slug = to_snake_event_name(evt);
                        if !slug.is_empty() {
                            hits.push(EventHit {
                                contract_key: format!("event:{slug}"),
                                contract_kind: "integration_event",
                                file_path: file_path.clone(),
                                language: res.language.clone(),
                                callable: sym.qualified_name(),
                                line: sym.range.start.line,
                                role: PubSubRole::Subscriber,
                            });
                        }
                    }
                }
            }
        }
        // Parameter/annotation based handlers (e.g. def handle(event: OrderStartedIntegrationEvent))
        for sym in &res.symbols {
            if matches!(sym.symbol_type, SymbolType::Function | SymbolType::Method) {
                for pty in &sym.parameter_types {
                    let clean = pty.rsplit('.').next().unwrap_or(pty).trim();
                    if clean.ends_with("IntegrationEvent") || clean.ends_with("DomainEvent") {
                        let slug = to_snake_event_name(clean);
                        if !slug.is_empty() {
                            hits.push(EventHit {
                                contract_key: format!("event:{slug}"),
                                contract_kind: "integration_event",
                                file_path: file_path.clone(),
                                language: res.language.clone(),
                                callable: sym.qualified_name(),
                                line: sym.range.start.line,
                                role: PubSubRole::Subscriber,
                            });
                        }
                    }
                }
            }
        }
    }
    hits
}

/// Extract broker topic, typed integration event, and MongoDB collection contracts & links.
#[must_use]
#[allow(
    clippy::too_many_lines,
    reason = "broker/event/NoSQL linker coordinator"
)]
pub fn link_event_and_nosql_surfaces(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> (Vec<(String, Symbol)>, Vec<Relationship>, usize) {
    let mut by_key: BTreeMap<String, Vec<EventHit>> = BTreeMap::new();
    let mut mongo_hits: Vec<(String, String, RelationshipType, u32, String)> = Vec::new();

    for hit in collect_typed_integration_events(results, source_texts) {
        by_key
            .entry(hit.contract_key.clone())
            .or_default()
            .push(hit);
    }

    for (file_path, res) in results {
        let Some(text) = source_texts.get(file_path) else {
            continue;
        };
        if !(text.contains("Publish")
            || text.contains("publish")
            || text.contains("Subscribe")
            || text.contains("subscribe")
            || text.contains("KafkaListener")
            || text.contains("RabbitListener")
            || text.contains("produce")
            || text.contains("collection(")
            || text.contains("GetCollection")
            || text.contains("xadd"))
        {
            continue;
        }
        let Some(grammar) = grammar_for(&res.language, file_path) else {
            continue;
        };
        let (evts, m_hits) = extract_broker_and_mongo_hits(file_path, text, res, &grammar);
        for hit in evts {
            by_key
                .entry(hit.contract_key.clone())
                .or_default()
                .push(hit);
        }
        mongo_hits.extend(m_hits);
    }

    let mut contracts: BTreeMap<String, (String, Symbol)> = BTreeMap::new();
    let mut rels = Vec::new();
    let mut cross_count = 0_usize;
    let mut seen_cross: BTreeSet<(String, String, String, String)> = BTreeSet::new();

    for (key, hits) in &by_key {
        let mut pubs = Vec::new();
        let mut subs = Vec::new();
        let mut seen_ep = BTreeSet::new();
        for h in hits {
            if !seen_ep.insert((
                h.file_path.clone(),
                h.callable.clone(),
                h.role == PubSubRole::Publisher,
            )) {
                continue;
            }
            match h.role {
                PubSubRole::Publisher => pubs.push(h),
                PubSubRole::Subscriber => subs.push(h),
            }
        }
        if pubs.is_empty() && subs.is_empty() {
            continue;
        }
        let anchor = pubs.first().or_else(|| subs.first()).copied();
        let Some(anchor) = anchor else {
            continue;
        };
        contracts.entry(key.clone()).or_insert_with(|| {
            let mut s = Symbol::new(
                key.clone(),
                SymbolType::Contract,
                Scope::Global,
                Range::new(anchor.line, 0, anchor.line, 0),
                &anchor.file_path,
            );
            s.full_name = Some(key.clone());
            s.metadata.insert(
                "contract_kind".to_owned(),
                Value::String(anchor.contract_kind.to_owned()),
            );
            (anchor.file_path.clone(), s)
        });

        for ep in pubs.iter().chain(subs.iter()).take(MAX_EVENT_FANOUT) {
            let rel_type = if ep.role == PubSubRole::Publisher {
                RelationshipType::Defines
            } else {
                RelationshipType::Consumes
            };
            let mut r =
                Relationship::new(ep.callable.clone(), key.clone(), rel_type, &ep.file_path);
            r.target_file = Some(anchor.file_path.clone());
            r.source_range = Some(Range::new(ep.line, 0, ep.line, 0));
            r.annotations.insert(
                "role".to_owned(),
                Value::String(if ep.role == PubSubRole::Publisher {
                    "publisher".to_owned()
                } else {
                    "subscriber".to_owned()
                }),
            );
            rels.push(r);
        }

        for p in pubs.iter().take(MAX_EVENT_FANOUT) {
            for s in subs.iter().take(MAX_EVENT_FANOUT) {
                if p.file_path == s.file_path
                    || !seen_cross.insert((
                        p.file_path.clone(),
                        p.callable.clone(),
                        s.file_path.clone(),
                        s.callable.clone(),
                    ))
                {
                    continue;
                }
                let mut r = Relationship::new(
                    p.callable.clone(),
                    s.callable.clone(),
                    RelationshipType::Calls,
                    &p.file_path,
                );
                r.target_file = Some(s.file_path.clone());
                r.source_range = Some(Range::new(p.line, 0, p.line, 0));
                r.annotations = Map::from_iter([
                    (
                        "cross_language".to_owned(),
                        Value::Bool(p.language != s.language),
                    ),
                    ("cross_concern".to_owned(), Value::Bool(true)),
                    ("via_contract".to_owned(), Value::String(key.clone())),
                    (
                        "link_kind".to_owned(),
                        Value::String(anchor.contract_kind.to_owned()),
                    ),
                ]);
                rels.push(r);
                if p.language != s.language {
                    cross_count += 1;
                }
            }
        }
    }

    for (file_path, callable, rel_type, line, col_key) in mongo_hits {
        let anchor_file = contracts
            .entry(col_key.clone())
            .or_insert_with(|| {
                let mut s = Symbol::new(
                    col_key.clone(),
                    SymbolType::Contract,
                    Scope::Global,
                    Range::new(line, 0, line, 0),
                    &file_path,
                );
                s.full_name = Some(col_key.clone());
                s.metadata.insert(
                    "contract_kind".to_owned(),
                    Value::String("mongodb_collection".to_owned()),
                );
                (file_path.clone(), s)
            })
            .0
            .clone();
        let mut r = Relationship::new(callable, col_key, rel_type, &file_path);
        r.target_file = Some(anchor_file);
        r.source_range = Some(Range::new(line, 0, line, 0));
        r.annotations.insert(
            "link_source".to_owned(),
            Value::String("mongodb_ast".to_owned()),
        );
        rels.push(r);
    }

    (contracts.into_values().collect(), rels, cross_count)
}
