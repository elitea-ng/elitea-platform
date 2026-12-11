//! Lexical `.proto` gRPC contracts + tree-sitter scoped HTTP/gRPC route
//! and client linker (zero regex; ignores `.json`/`.yaml` & comments).

use crate::grammar_for;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use tree_sitter::Node;

const MAX_API_AST_NODES: usize = 200_000;
const MAX_CONTRACT_BYTES: usize = 2 * 1024 * 1024;
const MAX_EXPR_EVAL_DEPTH: usize = 64;
/// Fan-out cap for pairing endpoints on any single API contract surface.
pub const MAX_API_CONTRACT_FANOUT: usize = 64;

/// Returns `true` if `path` is a `.proto` IDL file.
#[must_use]
pub fn is_proto_file(path: &str) -> bool {
    path.to_ascii_lowercase().ends_with(".proto")
}

/// Returns `true` if `path` is a GraphQL schema file (`.graphql` / `.gql`).
#[must_use]
pub fn is_graphql_file(path: &str) -> bool {
    std::path::Path::new(path)
        .extension()
        .is_some_and(|ext| ext.eq_ignore_ascii_case("graphql") || ext.eq_ignore_ascii_case("gql"))
}

fn is_test_source_path(path: &str) -> bool {
    let lower = path.to_ascii_lowercase();
    if lower.starts_with("tests/")
        || lower.starts_with("test/")
        || lower.contains("/tests/")
        || lower.contains("/test/")
        || lower.contains("/__tests__/")
        || lower.contains("/spec/")
    {
        return true;
    }
    let orig_file = path.rsplit('/').next().unwrap_or(path);
    let orig_stem = orig_file.rsplit_once('.').map_or(orig_file, |(s, _)| s);
    if orig_stem.ends_with("Test") || orig_stem.ends_with("Tests") {
        return true;
    }
    let lower_file = lower.rsplit('/').next().unwrap_or(&lower);
    if lower_file.contains(".test.") || lower_file.contains(".spec.") {
        return true;
    }
    let stem = lower_file.rsplit_once('.').map_or(lower_file, |(s, _)| s);
    stem.starts_with("test_")
        || stem.starts_with("test-")
        || stem.ends_with("_test")
        || stem.ends_with("-test")
}

/// Strip a leading `/api` or `/rest` (and optional `/v1`, `/v2beta`, ...) gateway prefix.
#[must_use]
pub fn strip_api_gateway_prefix(path: &str) -> Option<String> {
    let rest = path
        .strip_prefix("/api/")
        .or_else(|| path.strip_prefix("/rest/"))?;
    let mut parts = rest.splitn(2, '/');
    let first = parts.next().unwrap_or("");
    let trimmed =
        if first.starts_with('v') && first.len() >= 2 && first.as_bytes()[1].is_ascii_digit() {
            parts.next().unwrap_or("")
        } else {
            rest
        };
    let candidate = format!("/{trimmed}");
    canonicalize_http_path(&candidate).filter(|c| c != path && c != "/")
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
                || seg.bytes().all(|b| b.is_ascii_digit())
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
    let bounded = &text[..text.floor_char_boundary(text.len().min(MAX_CONTRACT_BYTES))];
    let bytes = bounded.as_bytes();
    let mut i = 0_usize;
    let mut line = 1_u32;
    let mut out = Vec::new();
    while i < bytes.len() && out.len() < MAX_API_AST_NODES {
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
        out.push((bounded[start..i].to_owned(), line));
    }
    out
}

/// Parse `.graphql` / `.gql` schema files lexically into `gql:<root>.<field>` contracts.
#[must_use]
pub fn parse_graphql_contracts(file_path: &str, text: &str) -> ParseResult {
    let mut result = ParseResult::new(file_path, "graphql");
    let tokens = tokenize_proto(text);
    let mut i = 0_usize;
    while i < tokens.len() {
        let (tok, _) = &tokens[i];
        if (tok == "type" || tok == "extend")
            && let Some(op_idx) =
                if tok == "extend" && tokens.get(i + 1).is_some_and(|(t, _)| t == "type") {
                    Some(i + 2)
                } else if tok == "type" {
                    Some(i + 1)
                } else {
                    None
                }
            && let Some((root_name, root_line)) = tokens.get(op_idx)
            && matches!(root_name.as_str(), "Query" | "Mutation" | "Subscription")
            && let Some(open_rel) = tokens[op_idx..].iter().take(6).position(|(t, _)| t == "{")
        {
            let root_lower = root_name.to_ascii_lowercase();
            let mut j = op_idx + open_rel + 1;
            let mut depth = 1_usize;
            let mut prev_line = 0_u32;
            while j < tokens.len() && depth > 0 {
                let (t, ln) = &tokens[j];
                if t == "{" {
                    depth += 1;
                } else if t == "}" {
                    depth = depth.saturating_sub(1);
                } else if depth == 1 && *ln != prev_line {
                    let fname = t.split(['(', ':', '!']).next().unwrap_or("").trim();
                    if !fname.is_empty()
                        && fname.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
                        && !matches!(fname, "implements" | "type")
                    {
                        let key = format!("gql:{root_lower}.{fname}");
                        let mut sym = Symbol::new(
                            key.clone(),
                            SymbolType::Contract,
                            Scope::Global,
                            Range::new(*ln, 0, *ln, 0),
                            file_path,
                        );
                        sym.full_name = Some(key);
                        sym.parent_symbol = Some(format!("{root_name}@{root_line}"));
                        result.symbols.push(sym);
                    }
                    prev_line = *ln;
                }
                j += 1;
            }
            i = j;
            continue;
        }
        i += 1;
    }
    result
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
    depth: usize,
) -> Option<String> {
    if depth >= MAX_EXPR_EVAL_DEPTH {
        return None;
    }
    match node.kind() {
        "string" | "string_literal" | "interpreted_string_literal" | "template_string" => {
            let raw = crate::visit_support::literal(source, node);
            let mut s = strip_delimiters(raw).to_owned();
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
            let name = crate::visit_support::ident(source, node)?;
            consts.get(name).cloned()
        }
        "expression_list" => {
            let mut cursor = node.walk();
            let first = node.named_children(&mut cursor).next()?;
            eval_string_expr(first, source, consts, depth + 1)
        }
        "binary_expression" => {
            let mut cursor = node.walk();
            let kids: Vec<Node<'_>> = node.children(&mut cursor).collect();
            if kids.len() >= 3
                && crate::visit_support::raw_node_text_opt(source, kids[1]) == Some("+")
            {
                let left = eval_string_expr(kids[0], source, consts, depth + 1)?;
                if let Some(right) = eval_string_expr(kids[2], source, consts, depth + 1) {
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
                    .then(|| crate::visit_support::ident(source, kids[0]))
                    .flatten()
                && let Some(val) = kids
                    .last()
                    .and_then(|v| eval_string_expr(*v, source, &HashMap::new(), 0))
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
        if let Some(s) = eval_string_expr(n, source, consts, 0) {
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
    if crate::limits::tree_depth(root) > crate::limits::MAX_TREE_DEPTH {
        return Vec::new();
    }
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
            continue;
        }
        let mut cursor = node.walk();
        for child in node.children(&mut cursor) {
            stack.push(child);
        }
    }
    // Sort top-to-bottom by source offset so router prefixes apply before routes.
    pre_scan.sort_by_key(|(n, _)| n.start_byte());

    for (node, is_decorator) in &pre_scan {
        let raw = crate::visit_support::raw_node_text(text, *node);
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
        let callee = crate::visit_support::raw_node_text(text, *callee_node);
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

        // Skip generic `.get`/`.post` inside non-controller code unless it looks like a route registration;
        // detect OpenAPI request options `{ method: 'GET', url: '/api/...' }` inside `call_expression` arguments.
        if let Some(opt_obj) = find_request_options(args_node, text, &consts) {
            let (m, p) = opt_obj;
            if let Some(norm) = canonicalize_http_path(&p) {
                let callable = enclosing_callable_name(res, line, file_path);
                hits.push(SurfaceHit {
                    surface_key: format!("http:{m} {norm}"),
                    method: m,
                    path: norm,
                    role: SurfaceRole::Client,
                    callable_symbol: callable,
                    line,
                });
                continue;
            }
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

    // Also inspect GraphQL `gql\`query { ... }\`` / `mutation { ... }` template strings.
    if text.contains("query ")
        || text.contains("query{")
        || text.contains("mutation ")
        || text.contains("mutation{")
    {
        for sym in &res.symbols {
            if !matches!(
                sym.symbol_type,
                SymbolType::Function | SymbolType::Method | SymbolType::Constructor
            ) {
                continue;
            }
            let qual = sym.qualified_name();
            if let Some(src) = sym.source_text.as_deref() {
                for (op_kw, root) in [("query", "query"), ("mutation", "mutation")] {
                    let mut scan_from = 0_usize;
                    while let Some(rel_pos) = src[scan_from..].find(op_kw) {
                        let pos = scan_from + rel_pos;
                        scan_from = pos + op_kw.len();
                        let prev_ok = pos == 0
                            || !src.as_bytes()[pos - 1].is_ascii_alphanumeric()
                                && src.as_bytes()[pos - 1] != b'_';
                        if !prev_ok {
                            continue;
                        }
                        let after = src[pos + op_kw.len()..].trim_start();
                        if !after.starts_with('{') {
                            continue;
                        }
                        if let Some(brace) = src[pos..].find('{')
                            && let Some(end_brace) = src[pos + brace + 1..].find('}')
                        {
                            let inner = &src[pos + brace + 1..pos + brace + 1 + end_brace];
                            for tok in inner.split(|c: char| !c.is_ascii_alphanumeric() && c != '_')
                            {
                                if !tok.is_empty()
                                    && tok.chars().next().is_some_and(|c| c.is_ascii_lowercase())
                                {
                                    hits.push(SurfaceHit {
                                        surface_key: format!("gql:{root}.{tok}"),
                                        method: root.to_owned(),
                                        path: tok.to_owned(),
                                        role: SurfaceRole::Client,
                                        callable_symbol: qual.clone(),
                                        line: sym.range.start.line,
                                    });
                                    break;
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    hits
}

fn find_request_options(
    args_node: Node<'_>,
    source: &str,
    consts: &HashMap<String, String>,
) -> Option<(String, String)> {
    let mut stack = vec![args_node];
    let mut count = 0_usize;
    while let Some(n) = stack.pop() {
        count += 1;
        if count > 48 {
            break;
        }
        if n.kind() == "object" {
            let mut method: Option<String> = None;
            let mut url: Option<String> = None;
            let mut c = n.walk();
            for pair in n.children(&mut c) {
                if pair.kind() == "pair" {
                    let mut pc = pair.walk();
                    let kv: Vec<Node<'_>> = pair.named_children(&mut pc).collect();
                    if kv.len() >= 2
                        && let Some(k) = crate::visit_support::raw_node_text_opt(source, kv[0])
                    {
                        let k_clean = k.trim().trim_matches(|ch| matches!(ch, '"' | '\''));
                        if k_clean == "method"
                            && let Some(v) = eval_string_expr(kv[1], source, consts, 0)
                        {
                            let up = v.trim().to_ascii_uppercase();
                            if matches!(up.as_str(), "GET" | "POST" | "PUT" | "DELETE" | "PATCH") {
                                method = Some(up);
                            }
                        } else if (k_clean == "url" || k_clean == "path")
                            && let Some(v) = eval_string_expr(kv[1], source, consts, 0)
                            && v.starts_with('/')
                        {
                            url = Some(v);
                        }
                    }
                }
            }
            if let (Some(m), Some(u)) = (method, url) {
                return Some((m, u));
            }
        }
        let mut c = n.walk();
        for ch in n.children(&mut c) {
            stack.push(ch);
        }
    }
    None
}

fn detect_flask_plugin_name(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> String {
    for (path, text) in source_texts {
        if path == "metadata.json" || path.ends_with("/metadata.json") {
            for line in text.lines() {
                if let Some(pos) = line.find("\"name\"")
                    && let Some(val) = line[pos + 6..].split('"').nth(1)
                    && !val.is_empty()
                    && val
                        .chars()
                        .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-')
                {
                    return val.to_owned();
                }
            }
        }
    }
    let _ = results;
    String::new()
}

fn extract_flask_methodview_surfaces(
    file_path: &str,
    text: &str,
    res: &ParseResult,
    plugin_name: &str,
) -> Vec<SurfaceHit> {
    if res.language != "python" || !(text.contains("APIBase") || text.contains("MethodView")) {
        return Vec::new();
    }
    let norm_path = format!("/{}", file_path.trim_start_matches('/'));
    let Some(api_pos) = norm_path.find("/api/") else {
        return Vec::new();
    };
    let Some(base_no_ext) = norm_path[api_pos..].strip_suffix(".py") else {
        return Vec::new();
    };
    let mut bases = vec![base_no_ext.to_owned()];
    if !plugin_name.is_empty()
        && let Some(idx) = base_no_ext.find("/api/v")
        && let Some(slash) = base_no_ext[idx + 5..].find('/')
    {
        let split_at = idx + 5 + slash;
        let head = &base_no_ext[..split_at];
        let tail = &base_no_ext[split_at + 1..];
        if !tail.starts_with(&format!("{plugin_name}/")) {
            bases.push(format!("{head}/{plugin_name}/{tail}"));
        }
    }
    let mut suffixes = Vec::new();
    if let Some(pos) = text.find("url_params")
        && let Some(open) = text[pos..].find('[')
        && let Some(close) = text[pos + open..].find(']')
    {
        let body = &text[pos + open + 1..pos + open + close];
        for raw in body.split(',') {
            let tok = raw.trim().trim_matches(|c| matches!(c, '"' | '\'' | '/'));
            if !tok.is_empty() {
                suffixes.push(format!("/{tok}"));
            }
        }
    }
    if suffixes.is_empty() {
        suffixes.push(String::new());
    }
    let mut hits = Vec::new();
    for sym in &res.symbols {
        if sym.symbol_type == SymbolType::Method
            && matches!(
                sym.name.to_ascii_uppercase().as_str(),
                "GET" | "POST" | "PUT" | "PATCH" | "DELETE"
            )
        {
            let m = sym.name.to_ascii_uppercase();
            for b in &bases {
                for s in &suffixes {
                    let raw = format!("{b}{s}");
                    if let Some(norm) = canonicalize_http_path(&raw) {
                        hits.push(SurfaceHit {
                            surface_key: format!("http:{m} {norm}"),
                            method: m.clone(),
                            path: norm,
                            role: SurfaceRole::Server,
                            callable_symbol: sym.qualified_name(),
                            line: sym.range.start.line,
                        });
                    }
                }
            }
        }
    }
    hits
}

fn snake_to_pascal(s: &str) -> String {
    s.split('_')
        .filter(|w| !w.is_empty())
        .map(|w| {
            let mut ch = w.chars();
            match ch.next() {
                Some(first) => format!("{}{}", first.to_ascii_uppercase(), ch.as_str()),
                None => String::new(),
            }
        })
        .collect()
}

fn upper_first(s: &str) -> String {
    let mut ch = s.chars();
    match ch.next() {
        Some(first) => format!("{}{}", first.to_ascii_uppercase(), ch.as_str()),
        None => String::new(),
    }
}

#[allow(
    clippy::too_many_lines,
    reason = "multi-language gRPC server/client AST and symbol extractor"
)]
fn extract_grpc_code_surfaces(
    _file_path: &str,
    text: &str,
    res: &ParseResult,
    proto_short_to_full: &HashMap<(String, String), String>,
) -> Vec<SurfaceHit> {
    let mut hits = Vec::new();
    let lang = res.language.as_str();
    let resolve_key = |svc: &str, rpc: &str| -> String {
        let short_svc = svc.rsplit('.').next().unwrap_or(svc);
        proto_short_to_full
            .get(&(short_svc.to_owned(), rpc.to_owned()))
            .cloned()
            .unwrap_or_else(|| format!("grpc:{short_svc}/{rpc}"))
    };

    // 1. Server implementations via Inheritance / Implementation (or Python unresolved Servicer base) edges
    let mut server_svc_by_class: HashMap<String, String> = HashMap::new();
    for rel in &res.relationships {
        if matches!(
            rel.relationship_type,
            RelationshipType::Inheritance | RelationshipType::Implementation
        ) || (lang == "python"
            && rel.relationship_type == RelationshipType::References
            && rel.target_symbol.ends_with("Servicer"))
        {
            let tgt = rel.target_symbol.as_str();
            let svc = if let Some(h) = tgt.strip_suffix("Servicer") {
                h.rsplit('.').next().unwrap_or(h).to_owned()
            } else if let Some(h) = tgt.strip_suffix("Base") {
                let short = h.rsplit('.').next().unwrap_or(h);
                if short != "API"
                    && !short.is_empty()
                    && (proto_short_to_full.keys().any(|(s, _)| s == short)
                        || lang == "csharp"
                        || short.ends_with("Grpc"))
                {
                    short.to_owned()
                } else {
                    String::new()
                }
            } else if let Some(pos) = tgt.find("Grpc.") {
                tgt[..pos].rsplit('.').next().unwrap_or("").to_owned()
            } else if let Some(h) = tgt.strip_suffix("::Service") {
                h.rsplit("::").next().unwrap_or(h).to_owned()
            } else if let Some(h) = tgt.strip_suffix("Server") {
                h.rsplit('.').next().unwrap_or(h).to_owned()
            } else if lang == "rust" && rel.source_symbol.to_ascii_lowercase().contains("grpc") {
                tgt.rsplit('.').next().unwrap_or(tgt).to_owned()
            } else {
                String::new()
            };
            if !svc.is_empty() {
                let cls = rel
                    .source_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&rel.source_symbol)
                    .to_owned();
                server_svc_by_class.insert(cls, svc);
            }
        }
    }
    if lang == "python" {
        for sym in &res.symbols {
            if sym.symbol_type == SymbolType::Class
                && let Some(svc) = sym.name.strip_suffix("Servicer")
            {
                server_svc_by_class.insert(sym.name.clone(), svc.to_owned());
            }
        }
    }
    for sym in &res.symbols {
        if sym.symbol_type == SymbolType::Method
            && let Some(parent) = sym.parent_symbol.as_deref()
        {
            let pbare = parent.rsplit('.').next().unwrap_or(parent);
            if let Some(svc) = server_svc_by_class.get(pbare)
                && !sym.name.starts_with('_')
            {
                let rpc = if lang == "rust" {
                    snake_to_pascal(&sym.name)
                } else {
                    upper_first(&sym.name)
                };
                let key = resolve_key(svc, &rpc);
                hits.push(SurfaceHit {
                    surface_key: key,
                    method: "GRPC".to_owned(),
                    path: format!("{svc}/{rpc}"),
                    role: SurfaceRole::Server,
                    callable_symbol: sym.qualified_name(),
                    line: sym.range.start.line,
                });
            }
        }
    }

    // 2. Client stubs: fields / parameters / locals / calls ending in Client or Stub
    let mut client_fields: HashMap<String, String> = HashMap::new();
    for sym in &res.symbols {
        if matches!(
            sym.symbol_type,
            SymbolType::Field | SymbolType::Property | SymbolType::Parameter | SymbolType::Variable
        ) && let Some(rt) = sym.return_type.as_deref()
        {
            let clean = rt.trim().rsplit('.').next().unwrap_or(rt);
            if let Some(svc) = clean
                .strip_suffix("Client")
                .or_else(|| clean.strip_suffix("BlockingStub"))
                .or_else(|| clean.strip_suffix("Stub"))
            {
                let clean_svc = svc.strip_suffix("Service").unwrap_or(svc);
                if !clean_svc.is_empty()
                    && clean_svc
                        .chars()
                        .next()
                        .is_some_and(|c| c.is_ascii_uppercase())
                {
                    client_fields.insert(sym.name.clone(), clean_svc.to_owned());
                }
            }
        }
    }
    if text.contains("Client") || text.contains("Stub") {
        for rel in &res.relationships {
            if rel.relationship_type == RelationshipType::Calls
                && let Some((recv, meth)) = rel.target_symbol.rsplit_once('.')
            {
                let recv_svc = rel
                    .annotations
                    .get("receiver_type")
                    .and_then(Value::as_str)
                    .and_then(|rt| {
                        rt.rsplit('.')
                            .next()
                            .unwrap_or(rt)
                            .strip_suffix("Client")
                            .or_else(|| {
                                rt.rsplit('.')
                                    .next()
                                    .unwrap_or(rt)
                                    .strip_suffix("BlockingStub")
                            })
                            .or_else(|| rt.rsplit('.').next().unwrap_or(rt).strip_suffix("Stub"))
                    })
                    .map(str::to_owned)
                    .or_else(|| client_fields.get(recv.trim_start_matches('_')).cloned())
                    .or_else(|| client_fields.get(recv).cloned());
                if let Some(svc) = recv_svc.filter(|s| !s.is_empty()) {
                    let clean_m = meth.strip_suffix("Async").unwrap_or(meth);
                    let rpc = if lang == "rust" {
                        snake_to_pascal(clean_m)
                    } else {
                        upper_first(clean_m)
                    };
                    let key = resolve_key(&svc, &rpc);
                    hits.push(SurfaceHit {
                        surface_key: key,
                        method: "GRPC".to_owned(),
                        path: format!("{svc}/{rpc}"),
                        role: SurfaceRole::Client,
                        callable_symbol: rel.source_symbol.clone(),
                        line: rel.source_range.map_or(1, |r| r.start.line),
                    });
                }
            }
        }
    }
    hits
}

fn extract_aspnet_surfaces(file_path: &str, text: &str, res: &ParseResult) -> Vec<SurfaceHit> {
    if res.language != "csharp"
        || !(text.contains("[Http")
            || text.contains("[Route")
            || text.contains("MapGet")
            || text.contains("MapPost")
            || text.contains("MapGroup"))
    {
        return Vec::new();
    }
    let lines: Vec<&str> = text.lines().collect();
    let mut ctrl_prefix = String::new();
    let mut hits = Vec::new();
    for sym in &res.symbols {
        let base_idx = usize::try_from(sym.range.start.line.saturating_sub(1))
            .unwrap_or(0)
            .min(lines.len());
        let mut attr_start = base_idx;
        let min_back = base_idx.saturating_sub(3);
        while attr_start > min_back && lines[attr_start - 1].trim_start().starts_with('[') {
            attr_start -= 1;
        }
        let max_end = usize::try_from(sym.range.end.line)
            .unwrap_or(0)
            .min(lines.len())
            .max(attr_start);

        if sym.symbol_type == SymbolType::Class {
            ctrl_prefix.clear();
            if let Some(ctrl_stem) = sym.name.strip_suffix("Controller") {
                for ln in &lines[attr_start..max_end] {
                    if let Some(pos) = ln.find("[Route(")
                        && let Some(raw_r) = ln[pos..].split('"').nth(1)
                    {
                        let replaced =
                            raw_r.replace("[controller]", &ctrl_stem.to_ascii_lowercase());
                        if let Some(norm) = canonicalize_http_path(&format!(
                            "/{}",
                            replaced.trim_start_matches('/')
                        )) {
                            ctrl_prefix = norm;
                        }
                    }
                    if !ln.trim_start().starts_with('[') && ln.contains('{') {
                        break;
                    }
                }
            }
        }
        if sym.symbol_type == SymbolType::Method {
            for ln in &lines[attr_start..max_end] {
                for (attr, method) in [
                    ("[HttpGet", "GET"),
                    ("[HttpPost", "POST"),
                    ("[HttpPut", "PUT"),
                    ("[HttpDelete", "DELETE"),
                    ("[HttpPatch", "PATCH"),
                ] {
                    if let Some(pos) = ln.find(attr) {
                        let sub = ln[pos..].split('"').nth(1).unwrap_or("");
                        if let Some(norm) = join_paths(&ctrl_prefix, sub) {
                            hits.push(SurfaceHit {
                                surface_key: format!("http:{method} {norm}"),
                                method: method.to_owned(),
                                path: norm,
                                role: SurfaceRole::Server,
                                callable_symbol: sym.qualified_name(),
                                line: sym.range.start.line,
                            });
                        }
                    }
                }
                if !ln.trim_start().starts_with('[')
                    && (ln.contains('{') || ln.contains("=>") || ln.contains(';'))
                {
                    break;
                }
            }
        }
    }
    let _ = file_path;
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
    let mut proto_short_to_full: HashMap<(String, String), String> = HashMap::new();
    let plugin_name = detect_flask_plugin_name(results, source_texts);

    // Index already-parsed `.proto` and `.graphql` contract nodes first.
    for (file_path, res) in results {
        for sym in &res.symbols {
            if sym.symbol_type == SymbolType::Contract {
                contract_symbols.insert(sym.name.clone(), (file_path.clone(), sym.clone()));
                if let Some(rest) = sym.name.strip_prefix("grpc:")
                    && let Some((full_svc, rpc)) = rest.split_once('/')
                {
                    let short_svc = full_svc.rsplit('.').next().unwrap_or(full_svc);
                    proto_short_to_full
                        .entry((short_svc.to_owned(), rpc.to_owned()))
                        .or_insert_with(|| sym.name.clone());
                }
            }
        }
    }

    for (file_path, res) in results {
        let Some(text) = source_texts.get(file_path) else {
            continue;
        };
        if res.language == "sql" || res.language == "protobuf" || res.language == "graphql" {
            continue;
        }
        let mut all_hits = extract_file_http_surfaces(file_path, text, res);
        all_hits.extend(extract_flask_methodview_surfaces(
            file_path,
            text,
            res,
            &plugin_name,
        ));
        all_hits.extend(extract_aspnet_surfaces(file_path, text, res));
        all_hits.extend(extract_grpc_code_surfaces(
            file_path,
            text,
            res,
            &proto_short_to_full,
        ));
        for hit in all_hits {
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

    // Gateway-stripped HTTP alias index (`http:POST /users/me` <-> `http:POST /api/v1/users/me`)
    let mut servers_by_http_key: HashMap<String, Vec<RouteEndpoint>> = HashMap::new();
    for (key, endpoints) in &by_key {
        if key.starts_with("http:") {
            for ep in endpoints {
                if ep.4 == SurfaceRole::Server {
                    servers_by_http_key
                        .entry(key.clone())
                        .or_default()
                        .push(ep.clone());
                }
            }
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
        let mut seen_ep: BTreeSet<(String, String, bool)> = BTreeSet::new();
        let mut server_emitted = 0_usize;
        let mut client_emitted = 0_usize;
        for ep in endpoints {
            let is_srv = ep.4 == SurfaceRole::Server;
            if !seen_ep.insert((ep.0.clone(), ep.2.clone(), is_srv)) {
                continue;
            }
            if is_srv {
                if server_emitted >= MAX_API_CONTRACT_FANOUT {
                    continue;
                }
                server_emitted += 1;
                servers.push(ep);
            } else {
                if client_emitted >= MAX_API_CONTRACT_FANOUT {
                    continue;
                }
                client_emitted += 1;
                clients.push(ep);
            }
            let rel_type = if is_srv {
                RelationshipType::Defines
            } else {
                RelationshipType::Consumes
            };
            let mut r = Relationship::new(ep.2.clone(), key.clone(), rel_type, ep.0.clone());
            r.target_file = Some(contract_file.clone());
            r.source_range = Some(Range::new(ep.3, 0, ep.3, 0));
            rels.push(r);
        }
        // Also match HTTP clients against `ANY` server handlers and gateway `/api/v1`-stripped routes.
        if let (Some(method_str), Some(path_str)) = (
            csym.metadata.get("method").and_then(Value::as_str),
            csym.metadata.get("path").and_then(Value::as_str),
        ) {
            let mut seen_servers: BTreeSet<(String, String)> =
                servers.iter().map(|s| (s.0.clone(), s.2.clone())).collect();
            let stripped = strip_api_gateway_prefix(path_str);
            let stripped_key = stripped
                .as_ref()
                .map(|st| format!("http:{method_str} {st}"));
            let extra_lists = [
                servers_by_any_path.get(path_str),
                stripped_key
                    .as_ref()
                    .and_then(|k| servers_by_http_key.get(k)),
                stripped.as_ref().and_then(|st| servers_by_any_path.get(st)),
            ];
            for list in extra_lists.into_iter().flatten() {
                for s in list {
                    if servers.len() >= MAX_API_CONTRACT_FANOUT {
                        break;
                    }
                    if seen_servers.insert((s.0.clone(), s.2.clone())) {
                        servers.push(s);
                    }
                }
            }
        }
        // Pair each non-test client -> server directly (test callers belong on `Consumes` / `tested_by`).
        for c in clients.iter().take(MAX_API_CONTRACT_FANOUT) {
            if is_test_source_path(&c.0) {
                continue;
            }
            for s in servers.iter().take(MAX_API_CONTRACT_FANOUT) {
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
                let is_cross_lang = c.1 != s.1;
                r.annotations = Map::from_iter([
                    ("cross_language".to_owned(), Value::Bool(is_cross_lang)),
                    ("cross_concern".to_owned(), Value::Bool(true)),
                    ("via_contract".to_owned(), Value::String(key.clone())),
                ]);
                rels.push(r);
                if is_cross_lang {
                    cross_count += 1;
                }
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
