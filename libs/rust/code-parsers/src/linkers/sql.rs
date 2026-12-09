//! Lexical SQL DDL extractor and AST string-literal query linker (zero regex).

use crate::grammar_for;
use crate::model::{
    ParseResult, Position, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType,
};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use tree_sitter::Node;

/// Hard bound on input SQL bytes per file.
pub const MAX_SQL_BYTES: usize = 2 * 1024 * 1024;
/// Hard bound on tokens scanned per SQL file/literal.
pub const MAX_SQL_TOKENS: usize = 200_000;
/// Hard bound on AST nodes visited per code file when scanning string literals.
pub const MAX_LITERAL_AST_NODES: usize = 200_000;

/// Returns `true` if `path` has a `.sql` or `.ddl` extension.
#[must_use]
pub fn is_sql_file(path: &str) -> bool {
    std::path::Path::new(path)
        .extension()
        .is_some_and(|ext| ext.eq_ignore_ascii_case("sql") || ext.eq_ignore_ascii_case("ddl"))
}

#[derive(Debug, Clone, PartialEq, Eq)]
enum TokKind {
    Word(String),
    Ident(String),
    StringLit(String),
    Symbol(char),
}

#[derive(Debug, Clone)]
struct Tok {
    kind: TokKind,
    line: u32,
}

impl Tok {
    fn upper(&self) -> Option<&str> {
        match &self.kind {
            TokKind::Word(w) => Some(w.as_str()),
            TokKind::Ident(_) | TokKind::StringLit(_) | TokKind::Symbol(_) => None,
        }
    }

    fn as_ident(&self) -> Option<&str> {
        match &self.kind {
            TokKind::Word(w) | TokKind::Ident(w) => Some(w.as_str()),
            TokKind::StringLit(_) | TokKind::Symbol(_) => None,
        }
    }

    fn is_sym(&self, c: char) -> bool {
        matches!(self.kind, TokKind::Symbol(ch) if ch == c)
    }

    fn is_kw(&self, kw: &str) -> bool {
        self.upper().is_some_and(|w| w.eq_ignore_ascii_case(kw))
    }
}

#[allow(clippy::too_many_lines, reason = "SQL lexical tokenizer state machine")]
fn tokenize_sql(text: &str) -> Vec<Tok> {
    let bounded = if text.len() > MAX_SQL_BYTES {
        &text[..text.floor_char_boundary(MAX_SQL_BYTES)]
    } else {
        text
    };
    let bytes = bounded.as_bytes();
    let mut i = 0_usize;
    let mut line = 1_u32;
    let mut out = Vec::new();

    while i < bytes.len() && out.len() < MAX_SQL_TOKENS {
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
        // Line comment `--`
        if b == b'-' && i + 1 < bytes.len() && bytes[i + 1] == b'-' {
            i += 2;
            while i < bytes.len() && bytes[i] != b'\n' {
                i += 1;
            }
            continue;
        }
        // Block comment `/* ... */`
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
        // Single-quoted string literal
        if b == b'\'' {
            let start_line = line;
            let start = i + 1;
            i += 1;
            let mut val = String::new();
            while i < bytes.len() {
                if bytes[i] == b'\n' {
                    line = line.saturating_add(1);
                }
                if bytes[i] == b'\'' {
                    if i + 1 < bytes.len() && bytes[i + 1] == b'\'' {
                        val.push('\'');
                        i += 2;
                        continue;
                    }
                    let slice = &bounded[start..i];
                    if val.is_empty() {
                        slice.clone_into(&mut val);
                    }
                    i += 1;
                    break;
                }
                if !val.is_empty() {
                    val.push(bytes[i] as char);
                }
                i += 1;
            }
            out.push(Tok {
                kind: TokKind::StringLit(val),
                line: start_line,
            });
            continue;
        }
        // PostgreSQL dollar-quoted body `$$...$$` or `$tag$...$tag$`
        if b == b'$' {
            let mut j = i + 1;
            while j < bytes.len() && (bytes[j].is_ascii_alphanumeric() || bytes[j] == b'_') {
                j += 1;
            }
            if j < bytes.len() && bytes[j] == b'$' {
                let tag = &bytes[i..=j];
                let start_line = line;
                i = j + 1;
                while i + tag.len() <= bytes.len() && &bytes[i..i + tag.len()] != tag {
                    if bytes[i] == b'\n' {
                        line = line.saturating_add(1);
                    }
                    i += 1;
                }
                i = (i + tag.len()).min(bytes.len());
                out.push(Tok {
                    kind: TokKind::Word("DOLLAR_BODY".to_owned()),
                    line: start_line,
                });
                continue;
            }
        }
        // Quoted identifiers `"foo"` or `` `foo` `` or `[foo]`
        if b == b'"' || b == b'`' || b == b'[' {
            let close = if b == b'[' { b']' } else { b };
            let start_line = line;
            i += 1;
            let start = i;
            while i < bytes.len() && bytes[i] != close {
                if bytes[i] == b'\n' {
                    line = line.saturating_add(1);
                }
                i += 1;
            }
            let ident = bounded[start..i].to_owned();
            if i < bytes.len() {
                i += 1;
            }
            out.push(Tok {
                kind: TokKind::Ident(ident),
                line: start_line,
            });
            continue;
        }
        // Unquoted word/identifier
        if b.is_ascii_alphanumeric() || b == b'_' {
            let start_line = line;
            let start = i;
            i += 1;
            while i < bytes.len() && (bytes[i].is_ascii_alphanumeric() || bytes[i] == b'_') {
                i += 1;
            }
            out.push(Tok {
                kind: TokKind::Word(bounded[start..i].to_owned()),
                line: start_line,
            });
            continue;
        }
        // Punctuation
        out.push(Tok {
            kind: TokKind::Symbol(b as char),
            line,
        });
        i += 1;
    }
    out
}

fn split_statements(tokens: &[Tok]) -> Vec<&[Tok]> {
    let mut stmts = Vec::new();
    let mut start = 0_usize;
    for (idx, tok) in tokens.iter().enumerate() {
        if tok.is_sym(';') {
            if idx > start {
                stmts.push(&tokens[start..idx]);
            }
            start = idx + 1;
        }
    }
    if start < tokens.len() {
        stmts.push(&tokens[start..]);
    }
    stmts
}

/// Read an optionally schema-qualified identifier `[schema.]name`, returning
/// `(normalized_full, schema_opt, bare_name, next_index)`.
fn read_qualified_name(
    tokens: &[Tok],
    mut idx: usize,
) -> Option<(String, Option<String>, String, usize)> {
    let first = tokens.get(idx)?.as_ident()?.to_owned();
    idx += 1;
    if tokens.get(idx).is_some_and(|t| t.is_sym('.'))
        && let Some(second) = tokens.get(idx + 1).and_then(Tok::as_ident)
    {
        let schema = normalize_sql_ident(&first);
        let bare = normalize_sql_ident(second);
        return Some((format!("{schema}.{bare}"), Some(schema), bare, idx + 2));
    }
    let bare = normalize_sql_ident(&first);
    Some((bare.clone(), None, bare, idx))
}

fn normalize_sql_ident(raw: &str) -> String {
    raw.trim_matches(|c| matches!(c, '"' | '`' | '[' | ']'))
        .to_ascii_lowercase()
}

fn skip_if_not_exists(tokens: &[Tok], mut idx: usize) -> usize {
    if tokens.get(idx).is_some_and(|t| t.is_kw("IF"))
        && tokens.get(idx + 1).is_some_and(|t| t.is_kw("NOT"))
        && tokens.get(idx + 2).is_some_and(|t| t.is_kw("EXISTS"))
    {
        idx += 3;
    } else if tokens.get(idx).is_some_and(|t| t.is_kw("IF"))
        && tokens.get(idx + 1).is_some_and(|t| t.is_kw("EXISTS"))
    {
        idx += 2;
    }
    idx
}

fn matching_paren(tokens: &[Tok], open_idx: usize) -> usize {
    let mut depth = 0_usize;
    for (i, tok) in tokens.iter().enumerate().skip(open_idx) {
        if tok.is_sym('(') {
            depth += 1;
        } else if tok.is_sym(')') {
            depth = depth.saturating_sub(1);
            if depth == 0 {
                return i;
            }
        }
    }
    tokens.len().saturating_sub(1)
}

fn split_top_level_commas(tokens: &[Tok]) -> Vec<&[Tok]> {
    let mut parts = Vec::new();
    let mut start = 0_usize;
    let mut depth = 0_usize;
    for (i, tok) in tokens.iter().enumerate() {
        if tok.is_sym('(') {
            depth += 1;
        } else if tok.is_sym(')') {
            depth = depth.saturating_sub(1);
        } else if depth == 0 && tok.is_sym(',') {
            if i > start {
                parts.push(&tokens[start..i]);
            }
            start = i + 1;
        }
    }
    if start < tokens.len() {
        parts.push(&tokens[start..]);
    }
    parts
}

fn make_range(start_line: u32, end_line: u32) -> Range {
    Range {
        start: Position {
            line: start_line.max(1),
            column: 0,
        },
        end: Position {
            line: end_line.max(start_line.max(1)),
            column: 0,
        },
    }
}

/// Parse a `.sql` / `.ddl` file using our lexical SQL tokenizer (no regex).
#[must_use]
#[allow(clippy::too_many_lines, reason = "DDL statement extraction pass")]
pub fn parse_sql_ddl(file_path: &str, text: &str) -> ParseResult {
    let tokens = tokenize_sql(text);
    let mut result = ParseResult::new(file_path, "sql");
    let mut fk_edges: Vec<(String, String, u32)> = Vec::new();
    let mut view_refs: Vec<(String, String, u32)> = Vec::new();
    let mut trigger_edges: Vec<(String, String, u32)> = Vec::new();

    for stmt in split_statements(&tokens) {
        if stmt.is_empty() {
            continue;
        }
        let start_line = stmt.first().map_or(1, |t| t.line);
        let end_line = stmt.last().map_or(start_line, |t| t.line);

        if stmt[0].is_kw("CREATE") {
            let mut idx = 1;
            if stmt.get(idx).is_some_and(|t| t.is_kw("OR"))
                && stmt.get(idx + 1).is_some_and(|t| t.is_kw("REPLACE"))
            {
                idx += 2;
            }
            // Optional modifiers (UNIQUE, GLOBAL/LOCAL, TEMP/TEMPORARY, UNLOGGED, MATERIALIZED, CONSTRAINT)
            while let Some(t) = stmt.get(idx) {
                if t.is_kw("UNIQUE")
                    || t.is_kw("GLOBAL")
                    || t.is_kw("LOCAL")
                    || t.is_kw("TEMP")
                    || t.is_kw("TEMPORARY")
                    || t.is_kw("UNLOGGED")
                    || t.is_kw("MATERIALIZED")
                    || t.is_kw("CONSTRAINT")
                {
                    idx += 1;
                } else {
                    break;
                }
            }
            let Some(kind_tok) = stmt.get(idx) else {
                continue;
            };
            if kind_tok.is_kw("SCHEMA") {
                idx = skip_if_not_exists(stmt, idx + 1);
                if stmt.get(idx).is_some_and(|t| t.is_kw("AUTHORIZATION")) {
                    idx += 2;
                }
                if let Some((full, _, bare, _)) = read_qualified_name(stmt, idx) {
                    let mut sym = Symbol::new(
                        bare,
                        SymbolType::SqlSchema,
                        Scope::Global,
                        make_range(start_line, end_line),
                        file_path,
                    );
                    sym.full_name = Some(full);
                    result.symbols.push(sym);
                }
            } else if kind_tok.is_kw("TABLE") {
                idx = skip_if_not_exists(stmt, idx + 1);
                let Some((table_full, schema_opt, table_bare, after_name)) =
                    read_qualified_name(stmt, idx)
                else {
                    continue;
                };
                let mut sym = Symbol::new(
                    table_bare,
                    SymbolType::SqlTable,
                    Scope::Global,
                    make_range(start_line, end_line),
                    file_path,
                );
                sym.parent_symbol = schema_opt;
                sym.full_name = Some(table_full.clone());
                result.symbols.push(sym);

                if let Some(open) = stmt.iter().position(|t| t.is_sym('('))
                    && open >= after_name
                {
                    let close = matching_paren(stmt, open);
                    let body = &stmt[open + 1..close];
                    for item in split_top_level_commas(body) {
                        if item.is_empty() {
                            continue;
                        }
                        let item_line = item[0].line;
                        let is_constraint = item[0].is_kw("CONSTRAINT")
                            || item[0].is_kw("PRIMARY")
                            || item[0].is_kw("FOREIGN")
                            || item[0].is_kw("UNIQUE")
                            || item[0].is_kw("CHECK")
                            || item[0].is_kw("EXCLUDE");
                        if !is_constraint && let Some(col_raw) = item[0].as_ident() {
                            let col_name = normalize_sql_ident(col_raw);
                            let col_full = format!("{table_full}.{col_name}");
                            let mut csym = Symbol::new(
                                col_name,
                                SymbolType::SqlColumn,
                                Scope::Class,
                                make_range(item_line, item_line),
                                file_path,
                            );
                            csym.parent_symbol = Some(table_full.clone());
                            csym.full_name = Some(col_full.clone());
                            result.symbols.push(csym);
                            let mut def_rel = Relationship::new(
                                table_full.clone(),
                                col_full,
                                RelationshipType::Defines,
                                file_path,
                            );
                            def_rel.source_range = Some(make_range(item_line, item_line));
                            result.relationships.push(def_rel);
                        }
                        // Inline or table-level REFERENCES <target_table>
                        for pos in 0..item.len() {
                            if item[pos].is_kw("REFERENCES")
                                && let Some((target_full, _, _, _)) =
                                    read_qualified_name(item, pos + 1)
                            {
                                fk_edges.push((table_full.clone(), target_full, item[pos].line));
                            }
                        }
                    }
                }
            } else if kind_tok.is_kw("VIEW") {
                idx = skip_if_not_exists(stmt, idx + 1);
                let Some((view_full, schema_opt, view_bare, after_name)) =
                    read_qualified_name(stmt, idx)
                else {
                    continue;
                };
                let mut sym = Symbol::new(
                    view_bare,
                    SymbolType::SqlView,
                    Scope::Global,
                    make_range(start_line, end_line),
                    file_path,
                );
                sym.parent_symbol = schema_opt;
                sym.full_name = Some(view_full.clone());
                result.symbols.push(sym);

                if let Some(as_idx) = stmt[after_name..].iter().position(|t| t.is_kw("AS")) {
                    let query = &stmt[after_name + as_idx + 1..];
                    for (tbl, _) in extract_query_tables(query) {
                        view_refs.push((view_full.clone(), tbl, start_line));
                    }
                }
            } else if kind_tok.is_kw("INDEX") {
                idx = skip_if_not_exists(stmt, idx + 1);
                if stmt.get(idx).is_some_and(|t| t.is_kw("CONCURRENTLY")) {
                    idx += 1;
                }
                idx = skip_if_not_exists(stmt, idx);
                let Some((idx_full, _, idx_bare, after_name)) = read_qualified_name(stmt, idx)
                else {
                    continue;
                };
                let on_pos = stmt[after_name..].iter().position(|t| t.is_kw("ON"));
                let table_name = on_pos.and_then(|p| {
                    let mut k = after_name + p + 1;
                    if stmt.get(k).is_some_and(|t| t.is_kw("ONLY")) {
                        k += 1;
                    }
                    read_qualified_name(stmt, k).map(|(full, _, _, _)| full)
                });
                let mut sym = Symbol::new(
                    idx_bare,
                    SymbolType::SqlIndex,
                    Scope::Class,
                    make_range(start_line, end_line),
                    file_path,
                );
                sym.parent_symbol.clone_from(&table_name);
                sym.full_name = Some(idx_full.clone());
                result.symbols.push(sym);
                if let Some(tbl) = table_name {
                    let mut rel =
                        Relationship::new(tbl, idx_full, RelationshipType::Defines, file_path);
                    rel.source_range = Some(make_range(start_line, end_line));
                    result.relationships.push(rel);
                }
            } else if kind_tok.is_kw("TRIGGER") {
                let Some((trig_full, _, trig_bare, after_name)) =
                    read_qualified_name(stmt, idx + 1)
                else {
                    continue;
                };
                let table_name = stmt[after_name..]
                    .iter()
                    .position(|t| t.is_kw("ON"))
                    .and_then(|p| {
                        read_qualified_name(stmt, after_name + p + 1).map(|(full, _, _, _)| full)
                    });
                let mut sym = Symbol::new(
                    trig_bare,
                    SymbolType::SqlTrigger,
                    Scope::Global,
                    make_range(start_line, end_line),
                    file_path,
                );
                sym.parent_symbol.clone_from(&table_name);
                sym.full_name = Some(trig_full.clone());
                result.symbols.push(sym);
                if let Some(tbl) = table_name {
                    trigger_edges.push((trig_full, tbl, start_line));
                }
            } else if (kind_tok.is_kw("FUNCTION") || kind_tok.is_kw("PROCEDURE"))
                && let Some((fn_full, schema_opt, fn_bare, _)) = read_qualified_name(stmt, idx + 1)
            {
                let mut sym = Symbol::new(
                    fn_bare,
                    SymbolType::SqlFunction,
                    Scope::Global,
                    make_range(start_line, end_line),
                    file_path,
                );
                sym.parent_symbol = schema_opt;
                sym.full_name = Some(fn_full);
                result.symbols.push(sym);
            }
        } else if stmt[0].is_kw("ALTER") && stmt.get(1).is_some_and(|t| t.is_kw("TABLE")) {
            let mut idx = 2;
            if stmt.get(idx).is_some_and(|t| t.is_kw("ONLY")) {
                idx += 1;
            }
            if let Some((table_full, _, _, after_name)) = read_qualified_name(stmt, idx) {
                for pos in after_name..stmt.len() {
                    if stmt[pos].is_kw("REFERENCES")
                        && let Some((target_full, _, _, _)) = read_qualified_name(stmt, pos + 1)
                    {
                        fk_edges.push((table_full.clone(), target_full, stmt[pos].line));
                    }
                }
            }
        }
    }

    for (src, dst, ln) in fk_edges {
        let mut rel = Relationship::new(src, dst, RelationshipType::References, file_path);
        rel.source_range = Some(make_range(ln, ln));
        rel.annotations.insert(
            "sql_relation".to_owned(),
            Value::String("foreign_key".to_owned()),
        );
        result.relationships.push(rel);
    }
    for (view, tbl, ln) in view_refs {
        let mut rel = Relationship::new(view, tbl, RelationshipType::References, file_path);
        rel.source_range = Some(make_range(ln, ln));
        rel.annotations.insert(
            "sql_relation".to_owned(),
            Value::String("view_source".to_owned()),
        );
        result.relationships.push(rel);
    }
    for (trig, tbl, ln) in trigger_edges {
        let mut rel = Relationship::new(trig, tbl, RelationshipType::TriggeredBy, file_path);
        rel.source_range = Some(make_range(ln, ln));
        result.relationships.push(rel);
    }

    result
}

/// Table reference extracted from a SQL DML statement (`Reads` or `Writes`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum SqlAccess {
    Reads,
    Writes,
}

fn extract_query_tables(tokens: &[Tok]) -> Vec<(String, SqlAccess)> {
    let mut out = Vec::new();
    let cte_names: BTreeSet<String> = {
        let mut set = BTreeSet::new();
        if tokens.first().is_some_and(|t| t.is_kw("WITH")) {
            for i in 1..tokens.len() {
                if tokens.get(i + 1).is_some_and(|t| t.is_kw("AS"))
                    && tokens.get(i + 2).is_some_and(|t| t.is_sym('('))
                    && let Some(name) = tokens[i].as_ident()
                {
                    set.insert(normalize_sql_ident(name));
                }
            }
        }
        set
    };

    for i in 0..tokens.len() {
        let access = if tokens[i].is_kw("FROM") || tokens[i].is_kw("JOIN") {
            // Skip `DELETE FROM`: DELETE FROM handles Writes right below.
            if i > 0 && tokens[i - 1].is_kw("DELETE") {
                continue;
            }
            Some((SqlAccess::Reads, i + 1))
        } else if tokens[i].is_kw("INSERT") && tokens.get(i + 1).is_some_and(|t| t.is_kw("INTO")) {
            Some((SqlAccess::Writes, i + 2))
        } else if tokens[i].is_kw("UPDATE") {
            let mut k = i + 1;
            if tokens.get(k).is_some_and(|t| t.is_kw("ONLY")) {
                k += 1;
            }
            Some((SqlAccess::Writes, k))
        } else if tokens[i].is_kw("DELETE") && tokens.get(i + 1).is_some_and(|t| t.is_kw("FROM")) {
            Some((SqlAccess::Writes, i + 2))
        } else {
            None
        };
        if let Some((kind, next_idx)) = access
            && let Some((full, _, bare, _)) = read_qualified_name(tokens, next_idx)
            && !cte_names.contains(&bare)
            && !is_sql_keyword(&bare)
        {
            out.push((full, kind));
        }
    }
    out
}

fn is_sql_keyword(word: &str) -> bool {
    matches!(
        word,
        "select" | "where" | "values" | "set" | "into" | "from" | "join" | "only" | "lateral"
    )
}

fn is_string_literal_kind(kind: &str) -> bool {
    matches!(
        kind,
        "string_literal"
            | "raw_string_literal"
            | "interpreted_string_literal"
            | "string"
            | "string_content"
            | "template_string"
            | "verbatim_string_literal"
            | "multiline_string_literal"
    )
}

fn strip_string_delimiters(raw: &str) -> &str {
    let s = raw.trim();
    if let Some(rest) = s
        .strip_prefix("\"\"\"")
        .and_then(|x| x.strip_suffix("\"\"\""))
    {
        return rest;
    }
    if let Some(rest) = s.strip_prefix("'''").and_then(|x| x.strip_suffix("'''")) {
        return rest;
    }
    if let Some(rest) = s.strip_prefix("r#\"").and_then(|x| x.strip_suffix("\"#")) {
        return rest;
    }
    if let Some(rest) = s.strip_prefix("r\"").and_then(|x| x.strip_suffix('"')) {
        return rest;
    }
    s.trim_matches(|c| matches!(c, '"' | '\'' | '`'))
}

fn enclosing_callable<'a>(symbols: &'a [Symbol], line: u32) -> Option<&'a Symbol> {
    let mut best: Option<(u32, &'a Symbol)> = None;
    for sym in symbols {
        if !matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor
        ) {
            continue;
        }
        if sym.range.start.line <= line && line <= sym.range.end.line {
            let span = sym.range.end.line.saturating_sub(sym.range.start.line);
            if best.is_none_or(|(b, _)| span < b) {
                best = Some((span, sym));
            }
        }
    }
    best.map(|(_, sym)| sym)
}

/// Inspect tree-sitter string-literal AST nodes (ignoring comments) inside
/// code files to emit `Reads` / `Writes` edges from callables to parsed SQL
/// tables and views.
#[must_use]
pub fn extract_embedded_sql_links(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> Vec<Relationship> {
    // Index known SqlTable & SqlView symbols by bare & qualified lowercase name.
    let mut table_index: HashMap<String, Vec<(String, String)>> = HashMap::new();
    for (file_path, res) in results {
        for sym in &res.symbols {
            if !matches!(sym.symbol_type, SymbolType::SqlTable | SymbolType::SqlView) {
                continue;
            }
            let qual = sym.qualified_name();
            table_index
                .entry(qual.to_ascii_lowercase())
                .or_default()
                .push((file_path.clone(), qual.clone()));
            table_index
                .entry(sym.name.to_ascii_lowercase())
                .or_default()
                .push((file_path.clone(), qual));
        }
    }
    if table_index.is_empty() {
        return Vec::new();
    }

    let mut out = Vec::new();
    let mut seen: BTreeSet<(String, String, String, RelationshipType)> = BTreeSet::new();

    for (file_path, res) in results {
        if res.language == "sql" {
            continue;
        }
        let Some(text) = source_texts.get(file_path) else {
            continue;
        };
        let Some(grammar) = grammar_for(&res.language, file_path) else {
            continue;
        };
        let mut parser = tree_sitter::Parser::new();
        if parser.set_language(&grammar).is_err() {
            continue;
        }
        let Some(tree) = parser.parse(text, None) else {
            continue;
        };
        let mut literals: Vec<(u32, String)> = Vec::new();
        collect_string_literals(tree.root_node(), text, &mut literals);

        for (line, lit) in literals {
            let tokens = tokenize_sql(&lit);
            if !tokens.iter().any(|t| {
                t.is_kw("SELECT") || t.is_kw("INSERT") || t.is_kw("UPDATE") || t.is_kw("DELETE")
            }) {
                continue;
            }
            let accesses = extract_query_tables(&tokens);
            if accesses.is_empty() {
                continue;
            }
            let source_symbol = enclosing_callable(&res.symbols, line)
                .map_or_else(|| own_stem(file_path), Symbol::qualified_name);

            for (tbl_name, access) in accesses {
                let bare = tbl_name.rsplit('.').next().unwrap_or(&tbl_name);
                let Some(targets) = table_index.get(&tbl_name).or_else(|| table_index.get(bare))
                else {
                    continue;
                };
                if targets.len() > 2 {
                    continue;
                }
                let rel_type = match access {
                    SqlAccess::Reads => RelationshipType::Reads,
                    SqlAccess::Writes => RelationshipType::Writes,
                };
                for (target_file, target_qual) in targets {
                    if !seen.insert((
                        file_path.clone(),
                        source_symbol.clone(),
                        target_qual.clone(),
                        rel_type,
                    )) {
                        continue;
                    }
                    let mut rel = Relationship::new(
                        source_symbol.clone(),
                        target_qual.clone(),
                        rel_type,
                        file_path,
                    );
                    rel.target_file = Some(target_file.clone());
                    rel.source_range = Some(make_range(line, line));
                    rel.annotations = Map::from_iter([(
                        "link_source".to_owned(),
                        Value::String("sql_literal_ast".to_owned()),
                    )]);
                    out.push(rel);
                }
            }
        }
    }

    out
}

fn own_stem(path: &str) -> String {
    let f = path.rsplit('/').next().unwrap_or(path);
    f.rsplit_once('.').map_or(f, |(s, _)| s).to_owned()
}

fn collect_string_literals(root: Node<'_>, source: &str, out: &mut Vec<(u32, String)>) {
    let mut stack = vec![root];
    let mut visited = 0_usize;
    while let Some(node) = stack.pop() {
        visited += 1;
        if visited > MAX_LITERAL_AST_NODES {
            break;
        }
        let kind = node.kind();
        if kind.contains("comment") {
            continue;
        }
        if is_string_literal_kind(kind) {
            if let Some(raw) = source.get(node.byte_range()) {
                let inner = strip_string_delimiters(raw);
                if inner.len() >= 12 {
                    let line = u32::try_from(node.start_position().row).unwrap_or(0) + 1;
                    out.push((line, inner.to_owned()));
                }
            }
            continue;
        }
        let mut cursor = node.walk();
        for child in node.children(&mut cursor) {
            stack.push(child);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn lexical_sql_ddl_extracts_tables_views_foreign_keys_and_ignores_comments() {
        let ddl = r"
        -- CREATE TABLE fake_in_comment (id INT);
        /* CREATE TABLE also_ignored (id INT); */
        CREATE SCHEMA ekg;
        CREATE TABLE ekg.users (
            id UUID PRIMARY KEY,
            org_id UUID REFERENCES ekg.orgs(id)
        );
        CREATE TABLE ekg.orgs (
            id UUID PRIMARY KEY
        );
        CREATE VIEW ekg.active_users AS
            SELECT u.id FROM ekg.users u JOIN ekg.orgs o ON u.org_id = o.id;
        ";
        let parsed = parse_sql_ddl("migrations/001.sql", ddl);
        let tables: Vec<&str> = parsed
            .symbols
            .iter()
            .filter(|s| s.symbol_type == SymbolType::SqlTable)
            .map(|s| s.full_name.as_deref().unwrap_or(""))
            .collect();
        assert_eq!(tables, ["ekg.users", "ekg.orgs"]);
        assert!(
            parsed
                .relationships
                .iter()
                .any(|r| r.source_symbol == "ekg.users"
                    && r.target_symbol == "ekg.orgs"
                    && r.relationship_type == RelationshipType::References)
        );
        assert!(
            parsed
                .relationships
                .iter()
                .any(|r| r.source_symbol == "ekg.active_users"
                    && r.target_symbol == "ekg.users"
                    && r.relationship_type == RelationshipType::References)
        );
    }

    #[test]
    fn embedded_sql_ast_links_reads_and_writes_and_skips_comments() {
        let mut results = BTreeMap::new();
        let mut texts = BTreeMap::new();

        let ddl = "CREATE TABLE orders (id INT PRIMARY KEY);";
        results.insert(
            "migrations/001.sql".to_owned(),
            parse_sql_ddl("migrations/001.sql", ddl),
        );
        texts.insert("migrations/001.sql".to_owned(), ddl.to_owned());

        let rust_code = r#"
pub fn save_order() {
    // SELECT * FROM orders -- comment must be ignored!
    let _q = "INSERT INTO orders (id) VALUES ($1)";
}
"#;
        let mut rust_res = ParseResult::new("src/repo.rs", "rust");
        let mut fn_sym = Symbol::new(
            "save_order",
            SymbolType::Function,
            Scope::Global,
            Range::new(2, 0, 5, 1),
            "src/repo.rs",
        );
        fn_sym.full_name = Some("save_order".to_owned());
        rust_res.symbols.push(fn_sym);
        results.insert("src/repo.rs".to_owned(), rust_res);
        texts.insert("src/repo.rs".to_owned(), rust_code.to_owned());

        let links = extract_embedded_sql_links(&results, &texts);
        assert_eq!(links.len(), 1);
        assert_eq!(links[0].source_symbol, "save_order");
        assert_eq!(links[0].target_symbol, "orders");
        assert_eq!(links[0].relationship_type, RelationshipType::Writes);
    }
}
