//! AST/metadata-backed ORM model to `SqlTable` / `SqlView` linker.
//!
//! Unlike `DeepWiki`'s legacy regex linker (which failed on rich Python & Java
//! parser symbols because their source wasn't duplicated into `source_text`
//! attributes), [`link_orm_models`] reads symbol annotations/metadata/inheritance
//! AND inspects exact class/struct lines from `source_texts`.

use crate::model::{ParseResult, Relationship, RelationshipType, Symbol, SymbolType};
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap};

/// Convert `CamelCase` / `APIKey` -> `camel_case` / `api_key`.
#[must_use]
pub fn to_snake_case(name: &str) -> String {
    let chars: Vec<char> = name.chars().collect();
    let mut out = String::with_capacity(name.len() + 4);
    for (i, &c) in chars.iter().enumerate() {
        if i > 0 {
            let prev = chars[i - 1];
            let next = chars.get(i + 1).copied();
            if (prev.is_ascii_lowercase() && c.is_ascii_uppercase())
                || (prev.is_ascii_uppercase()
                    && c.is_ascii_uppercase()
                    && next.is_some_and(|c| c.is_ascii_lowercase()))
            {
                out.push('_');
            }
        }
        out.push(c);
    }
    out.to_ascii_lowercase()
}

fn slice_symbol_text<'a>(sym: &Symbol, file_text: Option<&'a String>) -> Option<&'a str> {
    let text = file_text?;
    let start = usize::try_from(sym.range.start.line.saturating_sub(1)).ok()?;
    let end = usize::try_from(sym.range.end.line.max(sym.range.start.line)).ok()?;
    let mut offset = 0_usize;
    let mut byte_start = None;
    let mut byte_end = text.len();
    for (idx, line) in text.split_inclusive('\n').enumerate() {
        if idx == start {
            byte_start = Some(offset);
        }
        offset += line.len();
        if idx + 1 >= end {
            byte_end = offset;
            break;
        }
    }
    byte_start.and_then(|s| text.get(s..byte_end))
}

fn extract_quoted_attr_value(snippet: &str, key: &str) -> Option<String> {
    let pos = snippet.find(key)?;
    let rest = &snippet[pos + key.len()..];
    // Look within next 80 bytes (clamped to valid UTF-8 boundary) for `"ident"` or `'ident'`.
    let bound = rest.floor_char_boundary(rest.len().min(80));
    let window = &rest[..bound];
    let quote_pos = window.find(['"', '\''])?;
    let q = window.as_bytes()[quote_pos] as char;
    let after = &window[quote_pos + 1..];
    let end_pos = after.find(q)?;
    let val = after[..end_pos].trim();
    if val.is_empty() {
        None
    } else {
        Some(val.to_ascii_lowercase())
    }
}

fn is_orm_model(language: &str, sym: &Symbol, snippet: &str) -> bool {
    let meta_str = Value::Object(sym.metadata.clone()).to_string();
    match language.to_ascii_lowercase().as_str() {
        "python" => {
            matches!(sym.symbol_type, SymbolType::Class | SymbolType::Struct)
                && (snippet.contains("__tablename__")
                    || snippet.contains("mapped_column(")
                    || snippet.contains("Column(")
                    || snippet.contains("models.Model")
                    || meta_str.contains("Base")
                    || meta_str.contains("Model"))
        }
        "java" | "kotlin" | "typescript" => {
            matches!(sym.symbol_type, SymbolType::Class | SymbolType::Struct)
                && (snippet.contains("@Entity")
                    || snippet.contains("@Table")
                    || meta_str.contains("Entity"))
        }
        "csharp" => {
            (matches!(sym.symbol_type, SymbolType::Class | SymbolType::Struct)
                && (snippet.contains("[Table(")
                    || snippet.contains(".ToTable(")
                    || snippet.contains("IEntityTypeConfiguration")
                    || meta_str.contains("Table")))
                || (matches!(sym.symbol_type, SymbolType::Field | SymbolType::Property)
                    && (snippet.contains("DbSet<")
                        || sym
                            .return_type
                            .as_deref()
                            .is_some_and(|rt| rt.contains("DbSet<"))))
        }
        "go" => {
            (matches!(sym.symbol_type, SymbolType::Struct) && snippet.contains("gorm:"))
                || (sym.symbol_type == SymbolType::Method
                    && sym.name == "TableName"
                    && sym.parent_symbol.is_some())
        }
        "rust" => {
            matches!(sym.symbol_type, SymbolType::Class | SymbolType::Struct)
                && (snippet.contains("FromRow") || snippet.contains("sqlx::"))
        }
        _ => false,
    }
}

fn ef_core_dbset_entity(sym: &Symbol, snippet: &str) -> Option<String> {
    let haystack = sym
        .return_type
        .as_deref()
        .filter(|rt| rt.contains("DbSet<"))
        .unwrap_or(snippet);
    let start = haystack.find("DbSet<")?;
    let rest = &haystack[start + 6..];
    let end = rest.find('>')?;
    let inner = rest[..end].trim().rsplit('.').next().unwrap_or("").trim();
    (!inner.is_empty()).then(|| inner.to_owned())
}

fn push_plural_forms(base: &str, out: &mut Vec<String>) {
    if base.is_empty() {
        return;
    }
    if !out.contains(&base.to_owned()) {
        out.push(base.to_owned());
    }
    let plural_s = format!("{base}s");
    if !out.contains(&plural_s) {
        out.push(plural_s);
    }
    if let Some(stem) = base.strip_suffix('y')
        && !stem.is_empty()
    {
        let ies = format!("{stem}ies");
        if !out.contains(&ies) {
            out.push(ies);
        }
    }
}

fn candidate_tables(class_name: &str, snippet: &str) -> Vec<String> {
    let mut out = Vec::new();
    for marker in [
        "__tablename__",
        "db_table",
        "@Table",
        "[Table(",
        ".ToTable(",
    ] {
        if let Some(explicit) = extract_quoted_attr_value(snippet, marker)
            && !out.contains(&explicit)
        {
            out.push(explicit);
        }
    }
    if snippet.contains("TableName()")
        && let Some(explicit) = extract_quoted_attr_value(snippet, "return")
        && !out.contains(&explicit)
    {
        out.push(explicit);
    }
    let snake = to_snake_case(class_name);
    push_plural_forms(&snake, &mut out);
    let stripped = class_name
        .strip_suffix("Model")
        .or_else(|| class_name.strip_suffix("Entity"))
        .or_else(|| class_name.strip_suffix("EntityTypeConfiguration"))
        .or_else(|| class_name.strip_suffix("Configuration"))
        .or_else(|| class_name.strip_suffix("Row"))
        .map(to_snake_case);
    if let Some(s) = stripped {
        push_plural_forms(&s, &mut out);
    }
    out
}

/// Link ORM model classes/structs to matching `SqlTable` / `SqlView` symbols.
#[must_use]
pub fn link_orm_models(
    results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> Vec<Relationship> {
    let mut tables: HashMap<String, Vec<(&str, String)>> = HashMap::new();
    for (file_path, res) in results {
        for sym in &res.symbols {
            if matches!(sym.symbol_type, SymbolType::SqlTable | SymbolType::SqlView) {
                tables
                    .entry(sym.name.to_ascii_lowercase())
                    .or_default()
                    .push((file_path.as_str(), sym.qualified_name()));
                tables
                    .entry(sym.qualified_name().to_ascii_lowercase())
                    .or_default()
                    .push((file_path.as_str(), sym.qualified_name()));
            }
        }
    }
    if tables.is_empty() {
        return Vec::new();
    }

    let mut out = Vec::new();
    let mut seen: BTreeSet<(String, String, String)> = BTreeSet::new();

    for (file_path, res) in results {
        let file_text = source_texts.get(file_path);
        for sym in &res.symbols {
            let owned_text;
            let snippet = if let Some(s) = sym.source_text.as_deref() {
                s
            } else if let Some(s) = slice_symbol_text(sym, file_text) {
                s
            } else {
                owned_text = String::new();
                &owned_text
            };
            if !is_orm_model(&res.language, sym, snippet) {
                continue;
            }
            let model_name = ef_core_dbset_entity(sym, snippet).unwrap_or_else(|| {
                if sym.symbol_type == SymbolType::Method && sym.name == "TableName" {
                    sym.parent_symbol
                        .clone()
                        .unwrap_or_else(|| sym.name.clone())
                } else {
                    sym.name.clone()
                }
            });
            let src_qual = if sym.symbol_type == SymbolType::Method && sym.name == "TableName" {
                sym.parent_symbol
                    .clone()
                    .unwrap_or_else(|| sym.qualified_name())
            } else {
                sym.qualified_name()
            };
            for cand in candidate_tables(&model_name, snippet) {
                let Some(hits) = tables.get(&cand) else {
                    continue;
                };
                for (target_file, target_qual) in hits {
                    if !seen.insert((file_path.clone(), src_qual.clone(), target_qual.clone())) {
                        continue;
                    }
                    let mut rel = Relationship::new(
                        src_qual.clone(),
                        target_qual.clone(),
                        RelationshipType::References,
                        file_path,
                    );
                    rel.target_file = Some((*target_file).to_owned());
                    rel.source_range = Some(sym.range);
                    rel.annotations = Map::from_iter([
                        (
                            "link_kind".to_owned(),
                            Value::String("models_table".to_owned()),
                        ),
                        ("matched_table".to_owned(), Value::String(cand.clone())),
                    ]);
                    out.push(rel);
                }
                break;
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::linkers::sql::parse_sql_ddl;
    use crate::model::{Range, Scope};

    #[test]
    fn links_python_and_rust_orm_models_to_sql_tables() {
        let mut results = BTreeMap::new();
        let mut texts = BTreeMap::new();

        let ddl =
            "CREATE TABLE customer_orders (id UUID PRIMARY KEY); CREATE TABLE items (id INT);";
        results.insert(
            "migrations/001.sql".to_owned(),
            parse_sql_ddl("migrations/001.sql", ddl),
        );
        texts.insert("migrations/001.sql".to_owned(), ddl.to_owned());

        let py_src = "class OrderEntity(Base):\n    __tablename__ = 'customer_orders'\n";
        let mut py_res = ParseResult::new("models/order.py", "python");
        let mut py_cls = Symbol::new(
            "OrderEntity",
            SymbolType::Class,
            Scope::Class,
            Range::new(1, 0, 2, 38),
            "models/order.py",
        );
        py_cls.full_name = Some("OrderEntity".to_owned());
        py_res.symbols.push(py_cls);
        results.insert("models/order.py".to_owned(), py_res);
        texts.insert("models/order.py".to_owned(), py_src.to_owned());

        let rs_src = "#[derive(sqlx::FromRow)]\npub struct ItemRow { pub id: i32 }\n";
        let mut rs_res = ParseResult::new("src/item.rs", "rust");
        let mut rs_st = Symbol::new(
            "ItemRow",
            SymbolType::Struct,
            Scope::Class,
            Range::new(1, 0, 2, 30),
            "src/item.rs",
        );
        rs_st.full_name = Some("ItemRow".to_owned());
        rs_st.source_text = Some(rs_src.to_owned());
        rs_res.symbols.push(rs_st);
        results.insert("src/item.rs".to_owned(), rs_res);
        texts.insert("src/item.rs".to_owned(), rs_src.to_owned());

        let rels = link_orm_models(&results, &texts);
        assert!(
            rels.iter()
                .any(|r| r.source_symbol == "OrderEntity" && r.target_symbol == "customer_orders")
        );
        assert!(
            rels.iter()
                .any(|r| r.source_symbol == "ItemRow" && r.target_symbol == "items")
        );
    }
}
