//! Lexical `.proto` gRPC contracts + tree-sitter scoped HTTP/gRPC route
//! and client linker (zero regex; ignores `.json`/`.yaml` & comments).

use crate::grammar_for;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use tree_sitter::Node;

const MAX_API_AST_NODES: usize = 200_000;

/// Returns `true` if `path` is a `.proto` IDL file.
#[must_use]
pub fn is_proto_file(path: &str) -> bool {
    path.to_ascii_lowercase().ends_with(".proto")
}

/// Normalize REST path templates across frameworks (`:id`, `{user_id}`,
/// `<int:id>`, `${id}` -> `{}`) and trim trailing slashes.
#[must_use]
pub fn canonicalize_http_path(raw: &str) -> Option<String> {
    let trimmed = raw.trim().split(['?', '#']).next().unwrap_or("");
    // Ignore full external hosts; strip protocol+host if localhost or keep path.
    let path = if let Some(pos) = trimmed.find("://") {
        let after = &trimmed[pos + 3..];
        let slash = after.find('/')?;
        &after[slash..]
    } else {
        trimmed
    };
    if !path.starts_with('/') {
        return None;
    }
    let segs: Vec<String> = path
        .split('/')
        .filter(|s| !s.is_empty())
        .map(|seg| {
            if seg.starts_with(':')
                || (seg.starts_with('{') && seg.ends_with('}'))
                || (seg.starts_with('<') && seg.ends_with('>'))
                || (seg.starts_with("${") && seg.ends_with('}'))
            {
                "{}".to_owned()
            } else {
                seg.to_owned()
            }
        })
        .collect();
    if segs.is_empty() {
        Some("/".to_owned())
    } else {
        Some(format!("/{}", segs.join("/")))
    }
}

fn join_paths(prefix: &str, sub: &str) -> Option<String> {
    let p = prefix.trim().trim_end_matches('/');
    let s = sub.trim();
    if p.is_empty() {
        return canonicalize_http_path(s);
    }
    let combined = if s.is_empty() || s == "/" {
        p.to_owned()
    } else if s.starts_with('/') {
        format!("{p}{s}")
    } else {
        format!("{p}/{s}")
    };
    canonicalize_http_path(&combined)
}

/// Parse `.proto` files via lexical block scanning (ignoring comments & strings).
#[must_use]
pub fn parse_proto_contracts(file_path: &str, text: &str) -> ParseResult {
    let mut result = ParseResult::new(file_path, "protobuf");
    let tokens = tokenize_proto(text);
    let mut package = String::new();
    let mut i = 0_usize;

    while i < tokens.len() {
        let (tok, line) = &tokens[i];
        if tok == "package"
            && let Some((pkg, _)) = tokens.get(i + 1)
        {
            pkg.trim_end_matches(';').clone_into(&mut package);
            i += 2;
            continue;
        }
        if tok == "service"
            && let Some((svc, svc_line)) = tokens.get(i + 1)
            && tokens.get(i + 2).is_some_and(|(t, _)| t == "{")
        {
            let svc_name = svc.clone();
            let mut depth = 1_usize;
            let mut j = i + 3;
            while j < tokens.len() && depth > 0 {
                let (inner, rpc_line) = &tokens[j];
                if inner == "{" {
                    depth += 1;
                } else if inner == "}" {
                    depth = depth.saturating_sub(1);
                } else if depth == 1
                    && inner == "rpc"
                    && let Some((rpc_name, _)) = tokens.get(j + 1)
                {
                    let rpc_clean = rpc_name.split('(').next().unwrap_or(rpc_name).trim();
                    let key = if package.is_empty() {
                        format!("grpc:{svc_name}/{rpc_clean}")
                    } else {
                        format!("grpc:{package}.{svc_name}/{rpc_clean}")
                    };
                    let mut sym = Symbol::new(
                        key.clone(),
                        SymbolType::Contract,
                        Scope::Global,
                        Range::new(*rpc_line, 0, *rpc_line, 0),
                        file_path,
                    );
                    sym.full_name = Some(key);
                    sym.parent_symbol = Some(format!("{svc_name}@{svc_line}"));
                    result.symbols.push(sym);
                }
                j += 1;
            }
            let _ = line;
            i = j;
            continue;
        }
        i += 1;
    }

    result
}

fn tokenize_proto(text: &str) -> Vec<(String, u32)> {
    let bytes = text.as_bytes();
    let mut i = 0_usize;
    let mut line = 1_u32;
    let mut out = Vec::new();
    while i < bytes.len() {
        let b = bytes[i];
        if b == b'\n' {
            line = line.saturating_add(1);
            i += 1;
            continue;
        }
        if b.is_ascii_whitespace() {
            i += 1;
            continue;
        }
        if b == b'/' && i + 1 < bytes.len() && bytes[i + 1] == b'/' {
            while i < bytes.len() && bytes[i] != b'\n' {
                i += 1;
            }
            continue;
        }
        if b == b'/' && i + 1 < bytes.len() && bytes[i + 1] == b'*' {
            i += 2;
            while i + 1 < bytes.len() && !(bytes[i] == b'*' && bytes[i + 1] == b'/') {
                if bytes[i] == b'\n' {
                    line = line.saturating_add(1);
                }
                i += 1;
            }
            i = (i + 2).min(bytes.len());
            continue;
        }
        if b == b'"' || b == b'\'' {
            let q = b;
            i += 1;
            while i < bytes.len() && bytes[i] != q {
                if bytes[i] == b'\\' {
                    i += 1;
                }
                if i < bytes.len() && bytes[i] == b'\n' {
                    line = line.saturating_add(1);
                }
                i += 1;
            }
            i = (i + 1).min(bytes.len());
            continue;
        }
        if b == b'{' || b == b'}' {
            out.push(((b as char).to_string(), line));
            i += 1;
            continue;
        }
        let start = i;
        while i < bytes.len()
            && !bytes[i].is_ascii_whitespace()
            && bytes[i] != b'{'
            && bytes[i] != b'}'
        {
            i += 1;
        }
        out.push((text[start..i].to_owned(), line));
    }
    out
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum SurfaceRole {
    Server,
    Client,
}

#[derive(Debug, Clone)]
struct SurfaceHit {
    surface_key: String, // e.g. "http:POST /api/v1/sources"
    method: String,
    path: String,
    role: SurfaceRole,
    callable_symbol: String,
    line: u32,
}

fn strip_delimiters(raw: &str) -> &str {
    let s = raw.trim();
    s.trim_matches(|c| matches!(c, '"' | '\'' | '`'))
}

fn eval_string_expr(
    node: Node<'_>,
    source: &str,
    consts: &HashMap<String, String>,
) -> Option<String> {
    match node.kind() {
        "string" | "string_literal" | "interpreted_string_literal" | "template_string" => {
            let mut s = strip_delimiters(source.get(node.byte_range())?).to_owned();
            // Collapse JS `${expr}` inside template literals into `{}`.
            while let Some(start) = s.find("${") {
                if let Some(end_rel) = s[start..].find('}') {
                    s.replace_range(start..=start + end_rel, "{}");
                } else {
                    break;
                }
            }
            Some(s)
        }
        "identifier" => {
            let name = source.get(node.byte_range())?;
            consts.get(name).cloned()
        }
        "expression_list" => {
            let mut cursor = node.walk();
            let first = node.named_children(&mut cursor).next()?;
            eval_string_expr(first, source, consts)
        }
        "binary_expression" => {
            let mut cursor = node.walk();
            let kids: Vec<Node<'_>> = node.children(&mut cursor).collect();
            if kids.len() >= 3 && source.get(kids[1].byte_range()) == Some("+") {
                let left = eval_string_expr(kids[0], source, consts)?;
                if let Some(right) = eval_string_expr(kids[2], source, consts) {
                    return Some(format!("{left}{right}"));
                }
                if left.starts_with('/') {
                    return Some(format!("{left}{{}}"));
                }
            }
            None
        }
        _ => None,
    }
}

fn extract_const_strings(root: Node<'_>, source: &str) -> HashMap<String, String> {
    let mut consts = HashMap::new();
    let mut stack = vec![root];
    let mut visited = 0_usize;
    while let Some(node) = stack.pop() {
        visited += 1;
        if visited > MAX_API_AST_NODES {
            break;
        }
        if matches!(
            node.kind(),
            "variable_declarator" | "assignment" | "const_spec" | "const_item" | "static_item"
        ) {
            let mut cursor = node.walk();
            let kids: Vec<Node<'_>> = node.named_children(&mut cursor).collect();
            if kids.len() >= 2
                && let Some(ident) = kids[0]
                    .kind()
                    .eq("identifier")
                    .then(|| source.get(kids[0].byte_range()))
                    .flatten()
                && let Some(val) = kids
                    .last()
                    .and_then(|v| eval_string_expr(*v, source, &HashMap::new()))
                && val.starts_with('/')
            {
                consts.insert(ident.to_owned(), val);
            }
        }
        let mut cursor = node.walk();
        for child in node.children(&mut cursor) {
            stack.push(child);
        }
    }
    consts
}

fn collect_string_args(
    args_node: Node<'_>,
    source: &str,
    consts: &HashMap<String, String>,
) -> Vec<String> {
    let mut out = Vec::new();
    let mut stack = vec![args_node];
    let mut count = 0_usize;
    while let Some(n) = stack.pop() {
        count += 1;
        if count > 64 {
            break;
        }
        if let Some(s) = eval_string_expr(n, source, consts) {
            out.push(s);
            continue;
        }
        let mut cursor = n.walk();
        let kids: Vec<Node<'_>> = n.children(&mut cursor).collect();
        for child in kids.into_iter().rev() {
            stack.push(child);
        }
    }
    out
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
    best.map_or_else(|| own_stem(file_path), |(_, name)| name)
}

fn own_stem(path: &str) -> String {
    let f = path.rsplit('/').next().unwrap_or(path);
    f.rsplit_once('.').map_or(f, |(s, _)| s).to_owned()
}

#[allow(
    clippy::too_many_lines,
    reason = "tree-sitter HTTP server/client extraction"
)]
fn extract_file_http_surfaces(file_path: &str, text: &str, res: &ParseResult) -> Vec<SurfaceHit> {
    // Never treat `.json` / `.yaml` / `.md` / `.sql` / `.proto` as code routes!
    let Some(grammar) = grammar_for(&res.language, file_path) else {
        return Vec::new();
    };
    let mut parser = tree_sitter::Parser::new();
    if parser.set_language(&grammar).is_err() {
        return Vec::new();
    }
    let Some(tree) = parser.parse(text, None) else {
        return Vec::new();
    };
    let root = tree.root_node();
    let consts = extract_const_strings(root, text);

    // Detect file-level router/controller prefix (`APIRouter(prefix="/v1")`, `@RequestMapping("/v1")`, `@Controller("v1")`).
    let mut router_prefix = String::new();
    let mut hits = Vec::new();
    let mut stack = vec![root];
    let mut visited = 0_usize;
    let mut pre_scan = Vec::new();

    while let Some(node) = stack.pop() {
        visited += 1;
        if visited > MAX_API_AST_NODES {
            break;
        }
        let kind = node.kind();
        if kind.contains("comment") {
            continue;
        }
        if matches!(
            kind,
            "call_expression" | "call" | "invocation_expression" | "method_invocation"
        ) {
            pre_scan.push((node, false));
        } else if matches!(kind, "decorator" | "marker_annotation" | "annotation") {
            pre_scan.push((node, true));
        }
        let mut cursor = node.walk();
        for child in node.children(&mut cursor) {
            stack.push(child);
        }
    }
    // Sort top-to-bottom by source offset so router prefixes apply before routes.
    pre_scan.sort_by_key(|(n, _)| n.start_byte());

    for (node, is_decorator) in &pre_scan {
        let raw = text.get(node.byte_range()).unwrap_or("");
        let line = u32::try_from(node.start_position().row).unwrap_or(0) + 1;

        if *is_decorator {
            let lower = raw.to_ascii_lowercase();
            let args = collect_string_args(*node, text, &consts);
            if lower.contains("requestmapping") || lower.contains("controller(") {
                if let Some(p) = args.first()
                    && p.starts_with('/')
                {
                    router_prefix.clone_from(p);
                }
                continue;
            }
            let method = if lower.contains(".get(") || lower.contains("getmapping") {
                Some("GET")
            } else if lower.contains(".post(") || lower.contains("postmapping") {
                Some("POST")
            } else if lower.contains(".put(") || lower.contains("putmapping") {
                Some("PUT")
            } else if lower.contains(".delete(") || lower.contains("deletemapping") {
                Some("DELETE")
            } else if lower.contains(".patch(") || lower.contains("patchmapping") {
                Some("PATCH")
            } else {
                None
            };
            if let (Some(method), Some(path_raw)) = (method, args.first())
                && let Some(norm) = join_paths(&router_prefix, path_raw)
            {
                let callable = enclosing_callable_name(res, line + 1, file_path);
                hits.push(SurfaceHit {
                    surface_key: format!("http:{method} {norm}"),
                    method: method.to_owned(),
                    path: norm,
                    role: SurfaceRole::Server,
                    callable_symbol: callable,
                    line,
                });
            }
            continue;
        }

        // Call expressions: detect APIRouter prefix or server route registration or HTTP client fetch/axios/requests.
        let mut cursor = node.walk();
        let children: Vec<Node<'_>> = node.children(&mut cursor).collect();
        let Some(callee_node) = children.first() else {
            continue;
        };
        let callee = text.get(callee_node.byte_range()).unwrap_or("");
        let lower_callee = callee.to_ascii_lowercase();
        let args_node = children
            .iter()
            .find(|c| matches!(c.kind(), "arguments" | "argument_list"))
            .copied()
            .unwrap_or(*node);
        let str_args = collect_string_args(args_node, text, &consts);

        if callee.ends_with("APIRouter")
            && let Some(p) = str_args.iter().find(|s| s.starts_with('/'))
        {
            router_prefix.clone_from(p);
            continue;
        }

        // Server route calls: `router.get("/path", ...)`, `r.Post("/path", ...)`, `.route("/path", post(...))`
        let last_seg = lower_callee
            .rsplit('.')
            .next()
            .unwrap_or(lower_callee.as_str());
        let is_client_pkg = lower_callee.contains("requests.")
            || lower_callee.contains("axios.")
            || lower_callee.contains("httpx.")
            || lower_callee.contains("http.");
        let server_method = if lower_callee.contains('.') && !is_client_pkg {
            match last_seg {
                "get" => Some("GET"),
                "post" => Some("POST"),
                "put" => Some("PUT"),
                "delete" => Some("DELETE"),
                "handlefunc" | "route" => Some("ANY"),
                _ => None,
            }
        } else {
            None
        };

        if let Some(m) = server_method
            && let Some(p) = str_args.first()
            && let Some(norm) = join_paths(&router_prefix, p)
        {
            let method = if m == "ANY" && raw.to_ascii_lowercase().contains("post(") {
                "POST"
            } else if m == "ANY" && raw.to_ascii_lowercase().contains("get(") {
                "GET"
            } else {
                m
            };
            let callable = enclosing_callable_name(res, line, file_path);
            hits.push(SurfaceHit {
                surface_key: format!("http:{method} {norm}"),
                method: method.to_owned(),
                path: norm,
                role: SurfaceRole::Server,
                callable_symbol: callable,
                line,
            });
            continue;
        }

        // Client HTTP calls: `fetch("/path")`, `axios.post("/path")`, `requests.post(...)`, `client.get(...)`
        let client_method = if last_seg == "fetch" {
            let lower_raw = raw.to_ascii_lowercase();
            if lower_raw.contains("post") {
                Some("POST")
            } else if lower_raw.contains("put") {
                Some("PUT")
            } else if lower_raw.contains("delete") {
                Some("DELETE")
            } else if lower_raw.contains("patch") {
                Some("PATCH")
            } else {
                Some("GET")
            }
        } else if lower_callee.starts_with("axios.")
            || lower_callee.starts_with("requests.")
            || lower_callee.starts_with("httpx.")
            || matches!(last_seg, "get" | "post" | "put" | "delete")
        {
            match last_seg {
                "post" => Some("POST"),
                "put" => Some("PUT"),
                "delete" => Some("DELETE"),
                "get" => Some("GET"),
                _ => None,
            }
        } else {
            None
        };

        if let Some(method) = client_method
            && let Some(p) = str_args.first()
            && let Some(norm) = canonicalize_http_path(p)
        {
            let callable = enclosing_callable_name(res, line, file_path);
            hits.push(SurfaceHit {
                surface_key: format!("http:{method} {norm}"),
                method: method.to_owned(),
                path: norm,
                role: SurfaceRole::Client,
                callable_symbol: callable,
                line,
            });
        }
    }

    hits
}

type SurfaceKeyIndex = BTreeMap<String, Vec<(String, String, String, u32, SurfaceRole)>>;
type RouteEndpoint = (String, String, String, u32, SurfaceRole);

/// Extract HTTP & gRPC contracts, `Defines` / `Consumes` edges to contracts,
/// and direct cross-language caller -> server handler links.
#[must_use]
#[allow(clippy::too_many_lines, reason = "cross-language API contract linker")]
pub fn link_api_surfaces(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> (Vec<(String, Symbol)>, Vec<Relationship>, usize) {
    let mut by_key: SurfaceKeyIndex = BTreeMap::new();
    let mut servers_by_any_path: HashMap<String, Vec<RouteEndpoint>> = HashMap::new();
    let mut contract_symbols: BTreeMap<String, (String, Symbol)> = BTreeMap::new();

    // Index already-parsed `.proto` contract nodes.
    for (file_path, res) in results {
        for sym in &res.symbols {
            if sym.symbol_type == SymbolType::Contract {
                contract_symbols.insert(sym.name.clone(), (file_path.clone(), sym.clone()));
            }
        }
        let Some(text) = source_texts.get(file_path) else {
            continue;
        };
        if res.language == "sql" || res.language == "protobuf" {
            continue;
        }
        for hit in extract_file_http_surfaces(file_path, text, res) {
            contract_symbols
                .entry(hit.surface_key.clone())
                .or_insert_with(|| {
                    let mut csym = Symbol::new(
                        hit.surface_key.clone(),
                        SymbolType::Contract,
                        Scope::Global,
                        Range::new(hit.line, 0, hit.line, 0),
                        file_path,
                    );
                    csym.full_name = Some(hit.surface_key.clone());
                    csym.metadata
                        .insert("method".to_owned(), Value::String(hit.method.clone()));
                    csym.metadata
                        .insert("path".to_owned(), Value::String(hit.path.clone()));
                    (file_path.clone(), csym)
                });
            let ep = (
                file_path.clone(),
                res.language.clone(),
                hit.callable_symbol,
                hit.line,
                hit.role,
            );
            if hit.role == SurfaceRole::Server && hit.method == "ANY" {
                servers_by_any_path
                    .entry(hit.path)
                    .or_default()
                    .push(ep.clone());
            }
            by_key.entry(hit.surface_key).or_default().push(ep);
        }
    }

    let mut rels = Vec::new();
    let mut cross_count = 0_usize;
    let mut seen_cross: BTreeSet<(String, String, String, String)> = BTreeSet::new();

    for (key, endpoints) in &by_key {
        let Some((contract_file, csym)) = contract_symbols.get(key) else {
            continue;
        };
        let mut servers: Vec<&RouteEndpoint> = Vec::new();
        let mut clients: Vec<&RouteEndpoint> = Vec::new();
        for ep in endpoints {
            let rel_type = match ep.4 {
                SurfaceRole::Server => {
                    servers.push(ep);
                    RelationshipType::Defines
                }
                SurfaceRole::Client => {
                    clients.push(ep);
                    RelationshipType::Consumes
                }
            };
            let mut r = Relationship::new(ep.2.clone(), key.clone(), rel_type, ep.0.clone());
            r.target_file = Some(contract_file.clone());
            r.source_range = Some(Range::new(ep.3, 0, ep.3, 0));
            rels.push(r);
        }
        // Also match HTTP clients against `ANY` server handlers on the same canonical path (e.g. Go `HandleFunc`).
        if let Some(path_str) = csym.metadata.get("path").and_then(Value::as_str)
            && let Some(any_servers) = servers_by_any_path.get(path_str)
        {
            for s in any_servers {
                if !servers
                    .iter()
                    .any(|existing| existing.0 == s.0 && existing.2 == s.2)
                {
                    servers.push(s);
                }
            }
        }
        // Pair each client -> server directly as cross-language Calls + contract metadata.
        for c in &clients {
            for s in &servers {
                if c.0 == s.0
                    || !seen_cross.insert((c.0.clone(), c.2.clone(), s.0.clone(), s.2.clone()))
                {
                    continue;
                }
                let mut r = Relationship::new(
                    c.2.clone(),
                    s.2.clone(),
                    RelationshipType::Calls,
                    c.0.clone(),
                );
                r.target_file = Some(s.0.clone());
                r.source_range = Some(Range::new(c.3, 0, c.3, 0));
                r.annotations = Map::from_iter([
                    ("cross_language".to_owned(), Value::Bool(true)),
                    ("via_contract".to_owned(), Value::String(key.clone())),
                ]);
                rels.push(r);
                cross_count += 1;
            }
        }
    }

    let contracts: Vec<(String, Symbol)> = contract_symbols.into_values().collect();
    (contracts, rels, cross_count)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{LanguageParser, ParseOptions, python::PythonParser, typescript::TypeScriptParser};

    #[test]
    fn canonicalizes_http_paths_uniformly() {
        assert_eq!(
            canonicalize_http_path("/api/v1/users/:userId/orders?limit=10").as_deref(),
            Some("/api/v1/users/{}/orders")
        );
        assert_eq!(
            canonicalize_http_path("/api/v1/users/{id}/orders").as_deref(),
            Some("/api/v1/users/{}/orders")
        );
        assert_eq!(canonicalize_http_path("relative/path"), None);
    }

    #[test]
    fn links_ts_fetch_client_to_python_router_endpoint_with_prefix() {
        let py_path = "/virtual/api/orders.py".to_owned();
        let ts_path = "/virtual/web/client.ts".to_owned();
        let py_src = "router = APIRouter(prefix='/api/v1')\n@router.post('/orders/{id}')\ndef create_order(id):\n    return id\n";
        let ts_src = "const BASE = '/api/v1';\nexport async function submitOrder(id: string) {\n  return fetch(BASE + '/orders/' + id, { method: 'POST' });\n}\n";

        let mut sources = BTreeMap::new();
        sources.insert(py_path.clone(), py_src.as_bytes());
        sources.insert(ts_path.clone(), ts_src.as_bytes());

        let py_res = PythonParser.parse_with(
            std::slice::from_ref(&py_path),
            crate::Sources::Memory(&sources),
            ParseOptions::ekg_v2(),
        );
        let ts_res = TypeScriptParser.parse_with(
            std::slice::from_ref(&ts_path),
            crate::Sources::Memory(&sources),
            ParseOptions::ekg_v2(),
        );

        let mut results = BTreeMap::new();
        results.extend(py_res);
        results.extend(ts_res);

        let mut texts = BTreeMap::new();
        texts.insert(py_path.clone(), py_src.to_owned());
        texts.insert(ts_path.clone(), ts_src.to_owned());

        let (contracts, rels, cross) = link_api_surfaces(&results, &texts);
        assert!(
            cross >= 1,
            "expected TS->Python cross-language link, rels={rels:?}"
        );
        assert!(
            contracts
                .iter()
                .any(|(_, s)| s.name.starts_with("http:POST /api/v1/orders")),
            "expected canonical POST /api/v1/orders contract"
        );
    }

    #[test]
    fn proto_parser_extracts_grpc_contracts_and_ignores_comments() {
        let proto = r#"
        syntax = "proto3";
        package elitea.engine.v1;
        // service FakeService { rpc Ignored(Req) returns (Resp); }
        service GraphService {
          rpc SearchNodes(SearchReq) returns (SearchResp);
        }
        "#;
        let parsed = parse_proto_contracts("proto/engine.proto", proto);
        let names: Vec<&str> = parsed.symbols.iter().map(|s| s.name.as_str()).collect();
        assert_eq!(names, ["grpc:elitea.engine.v1.GraphService/SearchNodes"]);
    }
}
