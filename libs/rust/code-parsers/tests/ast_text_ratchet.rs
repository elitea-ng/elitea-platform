//! Audit guard §3c: AST-based ratchet over string-method call sites (both
//! method syntax `x.method()` and UFCS `str::*`/`String::*`/`Node::*`),
//! `start_byte`/`end_byte`, and range slicing across `src/**/*.rs` (excluding
//! `tests.rs`, `src/linkers/**` which match literal HTTP/SQL/event/FFI values,
//! `#[cfg(test)]` items, and `#[test]` items).
//!
//! Every matched `(file, fn, pattern)` group must appear in
//! `tests/ast_text_allowlist.toml` with a `class` (`A-ident`, `A-preproc-body`,
//! `A-literal`, `A-path`, or `B-tracked`), a specific one-sentence `reason`
//! (reused at most 12 times across entries), a verified existing `test` name in
//! the crate, and `issue` (`#<digits>`) when `class == "B-tracked"`.
//! Per-file `B-tracked` totals must stay `<= [b_tracked_ceilings]`.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};
use tree_sitter::{Node, Parser};

const VALID_CLASSES: &[&str] = &[
    "A-ident",
    "A-preproc-body",
    "A-literal",
    "A-path",
    "B-tracked",
];

#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord)]
struct GroupKey {
    file: String,
    fn_name: String,
    pattern: String,
}

#[derive(Debug, Clone)]
struct HitGroup {
    count: usize,
    first_line: usize,
    sample: String,
}

#[derive(Debug, Clone)]
struct AllowEntry {
    file: String,
    fn_name: String,
    pattern: String,
    max_hits: usize,
    class: String,
    reason: String,
    test: String,
    issue: Option<String>,
}

#[derive(Debug, Default)]
struct Allowlist {
    b_tracked_ceilings: BTreeMap<String, usize>,
    entries: Vec<AllowEntry>,
}

fn slice_node<'a>(src: &'a str, node: Node<'_>) -> &'a str {
    src.get(node.start_byte()..node.end_byte()).unwrap_or("")
}

fn collect_rs_files(dir: &Path, out: &mut Vec<PathBuf>) {
    let Ok(entries) = fs::read_dir(dir) else {
        return;
    };
    let mut paths: Vec<PathBuf> = entries.filter_map(|e| e.ok().map(|x| x.path())).collect();
    paths.sort();
    for path in paths {
        if path.is_dir() {
            collect_rs_files(&path, out);
        } else if path.extension().and_then(|e| e.to_str()) == Some("rs") {
            out.push(path);
        }
    }
}

fn is_audited_method(method: &str) -> bool {
    matches!(
        method,
        "starts_with"
            | "ends_with"
            | "contains"
            | "find"
            | "rfind"
            | "chars"
            | "char_indices"
            | "bytes"
            | "as_bytes"
            | "to_lowercase"
            | "to_ascii_lowercase"
            | "to_uppercase"
            | "to_ascii_uppercase"
            | "eq_ignore_ascii_case"
            | "lines"
            | "matches"
            | "start_byte"
            | "end_byte"
    ) || method.starts_with("split")
        || method.starts_with("rsplit")
        || method.starts_with("trim")
        || method.starts_with("strip_")
        || method.starts_with("replace")
}

fn is_range_index_expr(node: Node<'_>) -> bool {
    let mut cur = node.walk();
    let index_node = node
        .child_by_field_name("index")
        .or_else(|| node.named_children(&mut cur).nth(1));
    index_node.is_some_and(|idx| idx.kind().contains("range"))
}

fn is_range_get_call(call: Node<'_>, method: &str) -> bool {
    if !matches!(method, "get" | "get_unchecked") {
        return false;
    }
    let Some(args) = call.child_by_field_name("arguments") else {
        return false;
    };
    let mut cur = args.walk();
    args.named_children(&mut cur)
        .any(|arg| arg.kind().contains("range"))
}

fn ufcs_audited_pattern(scoped_node: Node<'_>, src: &str) -> Option<String> {
    let path_node = scoped_node.child_by_field_name("path")?;
    let name = scoped_node
        .child_by_field_name("name")
        .map(|n| slice_node(src, n))?;
    let path_txt = slice_node(src, path_node).trim();
    let trimmed =
        path_txt.trim_matches(|c: char| matches!(c, '<' | '>' | '&' | '*') || c.is_whitespace());
    let last_seg = trimmed.rsplit("::").next().unwrap_or(trimmed).trim();
    if matches!(last_seg, "str" | "String") {
        if matches!(name, "get" | "get_unchecked") {
            return Some("range_slice".to_owned());
        }
        if is_audited_method(name) {
            return Some(name.to_owned());
        }
    } else if last_seg == "Node"
        && matches!(name, "start_byte" | "end_byte" | "byte_range" | "utf8_text")
    {
        return Some(name.to_owned());
    }
    None
}

fn is_upper_snake_ident(s: &str) -> bool {
    !s.is_empty()
        && s.bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
}

fn contains_non_string_receiver(recv: Node<'_>, src: &str) -> bool {
    match recv.kind() {
        "array_expression" | "range_expression" => true,
        "reference_expression" | "parenthesized_expression" => {
            let mut cur = recv.walk();
            recv.named_children(&mut cur)
                .any(|c| contains_non_string_receiver(c, src))
        }
        "identifier" => is_upper_snake_ident(slice_node(src, recv)),
        _ => false,
    }
}

fn is_iterator_find_call(call: Node<'_>, method: &str, src: &str) -> bool {
    if !matches!(method, "find" | "rfind") {
        return false;
    }
    let Some(args) = call.child_by_field_name("arguments") else {
        return false;
    };
    let mut cur = args.walk();
    args.named_children(&mut cur).next().is_some_and(|arg| {
        arg.kind() == "closure_expression"
            || (arg.kind() == "scoped_identifier" && slice_node(src, arg).ends_with("is_named"))
    })
}

fn attr_has_test_or_cfg_test(attr_item: Node<'_>, src: &str) -> bool {
    let mut cur = attr_item.walk();
    for child in attr_item.named_children(&mut cur) {
        if child.kind() != "attribute" {
            continue;
        }
        let mut acur = child.walk();
        let named: Vec<Node<'_>> = child.named_children(&mut acur).collect();
        let Some(head) = named.first() else {
            continue;
        };
        let head_txt = slice_node(src, *head);
        if head_txt == "test" {
            return true;
        }
        if head_txt == "cfg"
            && let Some(tt) = named.iter().find(|n| n.kind() == "token_tree")
        {
            let mut tcur = tt.walk();
            let tokens: Vec<Node<'_>> = tt.named_children(&mut tcur).collect();
            if tokens.len() == 1 && slice_node(src, tokens[0]) == "test" {
                return true;
            }
        }
    }
    false
}

fn is_rust_item_kind(kind: &str) -> bool {
    matches!(
        kind,
        "mod_item"
            | "function_item"
            | "impl_item"
            | "trait_item"
            | "struct_item"
            | "enum_item"
            | "const_item"
            | "static_item"
            | "type_item"
            | "use_declaration"
            | "macro_invocation"
            | "extern_crate_declaration"
    )
}

const FORBIDDEN_SQL_AST_TEXT_HELPERS: &[&str] = &[
    "find_token_icase",
    "find_word_icase",
    "has_if_exists_tokens",
    "bytes_starts_with_icase",
    "find_child_recursive",
    "has_kw_in_subtree",
];

fn is_bare_ident_unwrap_or_arg(call: Node<'_>, src: &str) -> bool {
    let Some(args) = call.child_by_field_name("arguments") else {
        return false;
    };
    let mut cur = args.walk();
    let Some(first_arg) = args.named_children(&mut cur).next() else {
        return false;
    };
    first_arg.kind() == "identifier"
        && slice_node(src, first_arg)
            .bytes()
            .next()
            .is_some_and(|b| b.is_ascii_lowercase())
}

fn check_forbidden_sql_ast_helper(
    node: Node<'_>,
    src: &str,
    rel_file: &str,
    forbidden_hits: &mut Vec<String>,
) {
    if matches!(rel_file, "sql_ast/tsql.rs" | "sql_ast/postgres.rs") && node.kind() == "identifier"
    {
        let ident = slice_node(src, node);
        if FORBIDDEN_SQL_AST_TEXT_HELPERS.contains(&ident) {
            forbidden_hits.push(format!(
                "FORBIDDEN_SQL_AST_TEXT_HELPER\t{rel_file}:{}:{ident}",
                node.start_position().row + 1
            ));
        }
    }
}

fn match_audited_pattern(node: Node<'_>, src: &str, rel_file: &str) -> Option<String> {
    if node.kind() == "index_expression" && is_range_index_expr(node) {
        Some("range_slice".to_owned())
    } else if node.kind() == "call_expression"
        && let Some(func) = node.child_by_field_name("function")
    {
        match func.kind() {
            "field_expression" => func
                .child_by_field_name("field")
                .map(|f| slice_node(src, f))
                .and_then(|m| {
                    if is_range_get_call(node, m) {
                        Some("range_slice".to_owned())
                    } else if matches!(rel_file, "sql_ast/tsql.rs" | "sql_ast/postgres.rs")
                        && m == "named_child"
                    {
                        Some("ast_named_child".to_owned())
                    } else if matches!(rel_file, "sql_ast/tsql.rs" | "sql_ast/postgres.rs")
                        && m == "unwrap_or"
                        && is_bare_ident_unwrap_or_arg(node, src)
                    {
                        Some("ast_node_unwrap_or".to_owned())
                    } else if is_audited_method(m)
                        && !is_iterator_find_call(node, m, src)
                        && (m != "contains"
                            || !func
                                .child_by_field_name("value")
                                .is_some_and(|recv| contains_non_string_receiver(recv, src)))
                    {
                        Some(m.to_owned())
                    } else {
                        None
                    }
                }),
            "scoped_identifier" => {
                let txt = slice_node(src, func);
                if txt == "Regex::new" || txt.ends_with("::Regex::new") {
                    Some("Regex::new".to_owned())
                } else {
                    ufcs_audited_pattern(func, src)
                }
            }
            _ => None,
        }
    } else if node.kind() == "scoped_identifier"
        && !node.parent().is_some_and(|p| {
            p.kind() == "call_expression"
                && p.child_by_field_name("function")
                    .is_some_and(|f| f.id() == node.id())
        })
    {
        ufcs_audited_pattern(node, src)
    } else {
        None
    }
}

fn scan_ast_node(
    node: Node<'_>,
    src: &str,
    rel_file: &str,
    enclosing_fn: Option<&str>,
    groups: &mut BTreeMap<GroupKey, HitGroup>,
    forbidden_hits: &mut Vec<String>,
) {
    check_forbidden_sql_ast_helper(node, src, rel_file, forbidden_hits);
    if let Some(pattern) = match_audited_pattern(node, src, rel_file) {
        let line = node.start_position().row + 1;
        let raw_sample = slice_node(src, node).replace('\n', " ");
        let sample: String = raw_sample.chars().take(100).collect();
        let key = GroupKey {
            file: rel_file.to_owned(),
            fn_name: enclosing_fn.unwrap_or("<module>").to_owned(),
            pattern,
        };
        let entry = groups.entry(key).or_insert(HitGroup {
            count: 0,
            first_line: line,
            sample,
        });
        entry.count += 1;
    }

    let next_fn = if node.kind() == "function_item" {
        node.child_by_field_name("name")
            .map(|n| slice_node(src, n))
            .or(enclosing_fn)
    } else {
        enclosing_fn
    };

    let mut skip_next_item = false;
    let mut cur = node.walk();
    for child in node.children(&mut cur) {
        if child.kind() == "attribute_item" {
            if attr_has_test_or_cfg_test(child, src) {
                skip_next_item = true;
            }
            continue;
        }
        if matches!(child.kind(), "line_comment" | "block_comment") {
            continue;
        }
        if is_rust_item_kind(child.kind()) {
            let skip = skip_next_item;
            skip_next_item = false;
            if skip {
                continue;
            }
        } else if child.is_named() {
            skip_next_item = false;
        }
        scan_ast_node(child, src, rel_file, next_fn, groups, forbidden_hits);
    }
}

fn collect_test_names_ast(node: Node<'_>, src: &str, out: &mut BTreeSet<String>) {
    let mut next_is_test = false;
    let mut cur = node.walk();
    for child in node.children(&mut cur) {
        if child.kind() == "attribute_item" {
            if attr_has_test_or_cfg_test(child, src) {
                // Only `#[test]` or `#[...::test]` marks an actual runnable test fn.
                let txt = slice_node(src, child);
                if !txt.contains("cfg(") {
                    next_is_test = true;
                }
            }
            continue;
        }
        if matches!(child.kind(), "line_comment" | "block_comment") {
            continue;
        }
        if child.kind() == "function_item" {
            if next_is_test && let Some(name) = child.child_by_field_name("name") {
                out.insert(slice_node(src, name).to_owned());
            }
            next_is_test = false;
        } else if is_rust_item_kind(child.kind()) {
            next_is_test = false;
        }
        collect_test_names_ast(child, src, out);
    }
}

fn discover_all_tests(manifest_dir: &Path) -> BTreeSet<String> {
    let mut files = Vec::new();
    collect_rs_files(&manifest_dir.join("src"), &mut files);
    collect_rs_files(&manifest_dir.join("tests"), &mut files);

    let mut parser = Parser::new();
    parser
        .set_language(&tree_sitter_rust::LANGUAGE.into())
        .expect("rust grammar");
    let mut names = BTreeSet::new();
    for path in files {
        let src = fs::read_to_string(&path).expect("read rs for test discovery");
        let tree = parser.parse(&src, None).expect("parse rs for tests");
        collect_test_names_ast(tree.root_node(), &src, &mut names);
    }
    names
}

fn strip_toml_comment(line: &str) -> &str {
    let mut in_quotes = false;
    let mut escaped = false;
    for (idx, ch) in line.char_indices() {
        if escaped {
            escaped = false;
            continue;
        }
        if in_quotes && ch == '\\' {
            escaped = true;
            continue;
        }
        if ch == '"' {
            in_quotes = !in_quotes;
        } else if !in_quotes && ch == '#' {
            return &line[..idx];
        }
    }
    line
}

fn unescape_toml_string(raw: &str, line_no: usize) -> String {
    let trimmed = raw.trim();
    assert!(
        trimmed.starts_with('"') && trimmed.ends_with('"') && trimmed.len() >= 2,
        "allowlist line {line_no}: expected quoted TOML string, got {trimmed:?}"
    );
    let inner = &trimmed[1..trimmed.len() - 1];
    let mut out = String::with_capacity(inner.len());
    let mut chars = inner.chars();
    while let Some(ch) = chars.next() {
        if ch == '\\' {
            match chars.next() {
                Some('"') => out.push('"'),
                Some('\\') => out.push('\\'),
                Some('n') => out.push('\n'),
                Some('r') => out.push('\r'),
                Some('t') => out.push('\t'),
                Some(other) => panic!("allowlist line {line_no}: unsupported escape \\{other}"),
                None => panic!("allowlist line {line_no}: trailing backslash in string"),
            }
        } else {
            out.push(ch);
        }
    }
    out
}

#[derive(Default)]
struct PendingAllow {
    file: Option<String>,
    fn_name: Option<String>,
    pattern: Option<String>,
    max_hits: Option<usize>,
    class: Option<String>,
    reason: Option<String>,
    test: Option<String>,
    issue: Option<String>,
}

impl PendingAllow {
    fn build(self, block_idx: usize) -> AllowEntry {
        let missing = |k: &str| panic!("[[allow]] #{block_idx}: missing `{k}`");
        AllowEntry {
            file: self.file.unwrap_or_else(|| missing("file")),
            fn_name: self.fn_name.unwrap_or_else(|| missing("fn")),
            pattern: self.pattern.unwrap_or_else(|| missing("pattern")),
            max_hits: self
                .max_hits
                .unwrap_or_else(|| panic!("[[allow]] #{block_idx}: missing `max_hits`")),
            class: self.class.unwrap_or_else(|| missing("class")),
            reason: self.reason.unwrap_or_else(|| missing("reason")),
            test: self.test.unwrap_or_else(|| missing("test")),
            issue: self.issue,
        }
    }
}

fn parse_allowlist(path: &Path) -> Allowlist {
    #[derive(Copy, Clone, PartialEq, Eq)]
    enum Section {
        None,
        Ceilings,
        Allow,
    }
    let content = fs::read_to_string(path).expect("read ast_text_allowlist.toml");
    let mut out = Allowlist::default();
    let mut section = Section::None;
    let mut pending: Option<PendingAllow> = None;
    let mut block_idx = 0usize;

    for (idx, raw_line) in content.lines().enumerate() {
        let line_no = idx + 1;
        let line = strip_toml_comment(raw_line).trim();
        if line.is_empty() {
            continue;
        }
        if line == "[b_tracked_ceilings]" {
            if let Some(prev) = pending.take() {
                out.entries.push(prev.build(block_idx));
            }
            section = Section::Ceilings;
            continue;
        }
        if line == "[[allow]]" {
            if let Some(prev) = pending.take() {
                out.entries.push(prev.build(block_idx));
            }
            block_idx += 1;
            pending = Some(PendingAllow::default());
            section = Section::Allow;
            continue;
        }
        assert!(
            !line.starts_with('['),
            "allowlist line {line_no}: unexpected section header {line}"
        );
        let (raw_k, raw_v) = line
            .split_once('=')
            .unwrap_or_else(|| panic!("allowlist line {line_no}: expected key = value: {line}"));
        let key_raw = raw_k.trim();
        let val_raw = raw_v.trim();

        match section {
            Section::None => panic!("allowlist line {line_no}: key outside section: {line}"),
            Section::Ceilings => {
                let k = unescape_toml_string(key_raw, line_no);
                let v: usize = val_raw
                    .parse()
                    .unwrap_or_else(|_| panic!("allowlist line {line_no}: invalid int {val_raw}"));
                assert!(
                    out.b_tracked_ceilings.insert(k.clone(), v).is_none(),
                    "duplicate ceiling for {k}"
                );
            }
            Section::Allow => {
                let cur = pending.as_mut().expect("pending [[allow]]");
                match key_raw {
                    "file" => cur.file = Some(unescape_toml_string(val_raw, line_no)),
                    "fn" => cur.fn_name = Some(unescape_toml_string(val_raw, line_no)),
                    "pattern" => cur.pattern = Some(unescape_toml_string(val_raw, line_no)),
                    "max_hits" => {
                        let v: usize = val_raw.parse().unwrap_or_else(|_| {
                            panic!("allowlist line {line_no}: invalid max_hits {val_raw}")
                        });
                        cur.max_hits = Some(v);
                    }
                    "class" => cur.class = Some(unescape_toml_string(val_raw, line_no)),
                    "reason" => cur.reason = Some(unescape_toml_string(val_raw, line_no)),
                    "test" => cur.test = Some(unescape_toml_string(val_raw, line_no)),
                    "issue" => cur.issue = Some(unescape_toml_string(val_raw, line_no)),
                    other => panic!("allowlist line {line_no}: unknown key `{other}`"),
                }
            }
        }
    }
    if let Some(prev) = pending.take() {
        out.entries.push(prev.build(block_idx));
    }
    out
}

#[test]
#[allow(clippy::too_many_lines)]
fn ast_text_ratchet() {
    let manifest_dir = Path::new(env!("CARGO_MANIFEST_DIR"));
    let src_dir = manifest_dir.join("src");
    let allowlist_path = manifest_dir.join("tests/ast_text_allowlist.toml");
    let allowlist = parse_allowlist(&allowlist_path);
    let known_tests = discover_all_tests(manifest_dir);

    let mut parser = Parser::new();
    parser
        .set_language(&tree_sitter_rust::LANGUAGE.into())
        .expect("rust grammar");

    let mut observed: BTreeMap<GroupKey, HitGroup> = BTreeMap::new();
    let mut errors = Vec::new();
    let mut files = Vec::new();
    collect_rs_files(&src_dir, &mut files);
    for file in files {
        if file.file_name().and_then(|n| n.to_str()) == Some("tests.rs") {
            continue;
        }
        let rel_file = file
            .strip_prefix(&src_dir)
            .expect("under src")
            .to_string_lossy()
            .replace('\\', "/");
        if rel_file.starts_with("linkers/") {
            continue;
        }
        let src = fs::read_to_string(&file).expect("read parser source");
        if rel_file != "visit_support.rs" {
            if src.contains("allow(clippy::disallowed_methods)") {
                errors.push(format!(
                    "FORBIDDEN_ALLOW_DISALLOWED_METHODS\t{rel_file} (only visit_support.rs may bypass clippy::disallowed_methods)"
                ));
            }
            if src.contains(".start_byte()..") {
                errors.push(format!(
                    "FORBIDDEN_START_BYTE_RANGE\t{rel_file} (route byte slicing through visit_support)"
                ));
            }
        }
        let tree = parser.parse(&src, None).expect("parse rust file");
        scan_ast_node(
            tree.root_node(),
            &src,
            &rel_file,
            None,
            &mut observed,
            &mut errors,
        );
    }

    let mut by_key: BTreeMap<GroupKey, &AllowEntry> = BTreeMap::new();
    let mut reason_counts: BTreeMap<&str, usize> = BTreeMap::new();
    for entry in &allowlist.entries {
        if !VALID_CLASSES.contains(&entry.class.as_str()) {
            errors.push(format!(
                "invalid class {:?} on ({}, {}, {})",
                entry.class, entry.file, entry.fn_name, entry.pattern
            ));
        }
        if entry.max_hits == 0 {
            errors.push(format!(
                "max_hits must be >= 1 on ({}, {}, {})",
                entry.file, entry.fn_name, entry.pattern
            ));
        }
        let reason_trimmed = entry.reason.trim();
        if reason_trimmed.is_empty() {
            errors.push(format!(
                "empty reason on ({}, {}, {})",
                entry.file, entry.fn_name, entry.pattern
            ));
        } else {
            *reason_counts.entry(reason_trimmed).or_insert(0) += 1;
        }
        let reason_lower = entry.reason.to_ascii_lowercase();
        if entry.class != "B-tracked"
            && (reason_lower.contains("name-ending")
                || reason_lower.contains("macro suffix")
                || reason_lower.contains("all_caps"))
        {
            errors.push(format!(
                "audit §3c forbids macro name-suffix allowlist rules: ({}, {}, {}) -> {:?}",
                entry.file, entry.fn_name, entry.pattern, entry.reason
            ));
        }
        if !known_tests.contains(&entry.test) {
            errors.push(format!(
                "unknown test {:?} referenced by ({}, {}, {})",
                entry.test, entry.file, entry.fn_name, entry.pattern
            ));
        }
        if entry.class == "B-tracked" {
            if matches!(
                entry.file.as_str(),
                "sql_ast/tsql.rs" | "sql_ast/postgres.rs"
            ) {
                errors.push(format!(
                    "FORBIDDEN_SQL_AST_B_TRACKED\t{}\t{}\t{}",
                    entry.file, entry.fn_name, entry.pattern
                ));
            }
            let valid_issue = entry.issue.as_deref().is_some_and(|s| {
                let t = s.trim();
                t.strip_prefix('#')
                    .is_some_and(|n| !n.is_empty() && n.bytes().all(|b| b.is_ascii_digit()))
            });
            if !valid_issue {
                errors.push(format!(
                    "B-tracked entry missing `#<issue>` reference: ({}, {}, {}) -> {:?}",
                    entry.file, entry.fn_name, entry.pattern, entry.issue
                ));
            }
        } else if entry.issue.is_some() {
            errors.push(format!(
                "non-B-tracked entry should not carry `issue`: ({}, {}, {})",
                entry.file, entry.fn_name, entry.pattern
            ));
        }
        let key = GroupKey {
            file: entry.file.clone(),
            fn_name: entry.fn_name.clone(),
            pattern: entry.pattern.clone(),
        };
        if by_key.insert(key.clone(), entry).is_some() {
            errors.push(format!(
                "duplicate [[allow]] entry for ({}, {}, {})",
                key.file, key.fn_name, key.pattern
            ));
        }
    }
    for (reason, count) in reason_counts {
        if count > 12 {
            errors.push(format!(
                "TEMPLATE_REASON_OVERUSED\tcount={count}\treason={reason:?}"
            ));
        }
    }

    let mut b_counts_by_file: BTreeMap<&str, usize> = BTreeMap::new();
    for (key, hit) in &observed {
        let Some(entry) = by_key.get(key) else {
            errors.push(format!(
                "MISSING\t{}\t{}\t{}\t{}\t{}\t{}",
                key.file, key.fn_name, key.pattern, hit.count, hit.first_line, hit.sample
            ));
            continue;
        };
        if hit.count > entry.max_hits {
            errors.push(format!(
                "RATCHET_EXCEEDED\t{}\t{}\t{}\tactual={}\tmax_hits={}\tline={}",
                key.file, key.fn_name, key.pattern, hit.count, entry.max_hits, hit.first_line
            ));
        } else if entry.class != "B-tracked" && hit.count != entry.max_hits {
            errors.push(format!(
                "EXACT_MISMATCH\t{}\t{}\t{}\tactual={}\tmax_hits={}",
                key.file, key.fn_name, key.pattern, hit.count, entry.max_hits
            ));
        }
        if entry.class == "B-tracked" {
            *b_counts_by_file.entry(&entry.file).or_insert(0) += hit.count;
        }
    }

    for (key, entry) in &by_key {
        if !observed.contains_key(key) {
            errors.push(format!(
                "STALE_ALLOW\t{}\t{}\t{}\t(class={}, max_hits={})",
                key.file, key.fn_name, key.pattern, entry.class, entry.max_hits
            ));
        }
    }

    for (file, &count) in &b_counts_by_file {
        let Some(&ceiling) = allowlist.b_tracked_ceilings.get(*file) else {
            errors.push(format!(
                "MISSING_B_CEILING\t{file}\tactual={count} (add to [b_tracked_ceilings])"
            ));
            continue;
        };
        if count > ceiling {
            errors.push(format!(
                "B_CEILING_EXCEEDED\t{file}\tactual={count}\tceiling={ceiling}"
            ));
        }
    }

    assert!(
        errors.is_empty(),
        "ast_text_ratchet violations ({}):\n{}",
        errors.len(),
        errors.join("\n")
    );
}
