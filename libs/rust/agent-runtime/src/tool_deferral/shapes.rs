//! How a call of `call_tool` is read (ADR-0073).
//!
//! Smaller models write the call in shapes the definition does not show: the
//! group of the index in front of the name, the name inside the arguments,
//! quote characters around names, keys and values, numbers as text. Each
//! shape is read here, before the policy, the approval and the dispatch, so
//! that all of them see the final name and arguments. The history keeps the
//! call as the model wrote it. A name that is only similar is never run: it
//! is refused with the nearest names.

use super::{
    CALL_TOOL, Refusal, ToolPlan, check_arguments, decode_arguments, is_control_tool, tokens_of,
};
use serde_json::{Map, Number, Value, json};

/// The quote characters a model puts around a name, key or value.
const QUOTES: [char; 3] = ['"', '\'', '`'];
/// The deepest schema or value this reads.
const DEPTH: usize = 8;
/// The most nearest names a refusal gives.
const NEAREST: usize = 3;
/// The most a definition in a refusal may cost (decision 4 of the ADR).
const DEFINITION_TOKENS: u64 = 700;

/// `raw` without blanks and surrounding quote characters, and whether any
/// quotes were there.
pub(super) fn unquoted(raw: &str) -> (String, bool) {
    let mut text = raw.trim();
    let mut quoted = false;
    loop {
        let inner = if text.len() >= 4 && text.starts_with("\\\"") && text.ends_with("\\\"") {
            Some(&text[2..text.len() - 2])
        } else {
            let mut chars = text.chars();
            match (chars.next(), chars.next_back()) {
                (Some(first), Some(last)) if first == last && QUOTES.contains(&first) => {
                    Some(&text[first.len_utf8()..text.len() - last.len_utf8()])
                }
                _ => None,
            }
        };
        match inner {
            Some(inner) => {
                text = inner.trim();
                quoted = true;
            }
            None => return (text.to_owned(), quoted),
        }
    }
}

/// A call of `call_tool` read: the tool, its arguments as the model wrote
/// them (not yet checked), and whether the model quoted names or keys.
pub(super) struct Located {
    pub(super) name: String,
    pub(super) arguments: Value,
    pub(super) quoted: bool,
}

impl ToolPlan {
    /// The tool a written name means: the name as it is, else without
    /// quotes, else `<group>:<tool>` when that group holds that tool.
    fn resolve_name(&self, raw: &str) -> Option<(String, bool)> {
        if self.knows(raw) {
            return Some((raw.to_owned(), false));
        }
        let (clean, quoted) = unquoted(raw);
        if self.knows(&clean) {
            return Some((clean, quoted));
        }
        for (at, _) in clean.match_indices(':') {
            let (group, tool) = (clean[..at].trim(), clean[at + 1..].trim());
            if self.knows(tool) && self.groups.get(tool).is_some_and(|held| held == group) {
                return Some((tool.to_owned(), quoted));
            }
        }
        None
    }

    /// The tool and the arguments of one call of `call_tool`.
    pub(super) fn locate(&self, args: &Value) -> Result<Located, Refusal> {
        let outer = args
            .get("name")
            .and_then(Value::as_str)
            .filter(|name| !name.trim().is_empty());
        let Some(raw) = outer else {
            return self.locate_inside(args);
        };
        if is_control_tool(&unquoted(raw).0) {
            return Err(Refusal::NotDeferred(unquoted(raw).0));
        }
        let Some((name, quoted)) = self.resolve_name(raw) else {
            return Err(Refusal::Unknown(raw.to_owned()));
        };
        let arguments = decode_arguments(args.get("arguments"))
            .map_err(|reason| Refusal::BadArguments(name.clone(), reason))?;
        Ok(Located {
            name,
            arguments,
            quoted,
        })
    }

    /// No outer name: the call may sit inside the arguments. Only a name that
    /// is a tool of this request is taken, so that a tool with a parameter
    /// called `name` is never misread.
    fn locate_inside(&self, args: &Value) -> Result<Located, Refusal> {
        let inner = decode_arguments(args.get("arguments")).map_err(|_| Refusal::NoName)?;
        let object = inner.as_object().ok_or(Refusal::NoName)?;
        let raw = object
            .get("name")
            .and_then(Value::as_str)
            .ok_or(Refusal::NoName)?;
        let (name, quoted) = self.resolve_name(raw).ok_or(Refusal::NoName)?;
        let arguments = match object.get("arguments") {
            Some(own) => decode_arguments(Some(own))
                .map_err(|reason| Refusal::BadArguments(name.clone(), reason))?,
            None => Value::Object(
                object
                    .iter()
                    .filter(|(key, _)| key.as_str() != "name")
                    .map(|(key, value)| (key.clone(), value.clone()))
                    .collect(),
            ),
        };
        Ok(Located {
            name,
            arguments,
            quoted,
        })
    }

    /// The arguments as the tool's definition declares them.
    pub(super) fn normalized(&self, located: Located) -> Value {
        let declaration = self.declarations.get(&located.name).unwrap_or(&Value::Null);
        let Some(parameters) = declaration.get("parameters") else {
            return located.arguments;
        };
        let quoted = located.quoted || has_quoted_key(&located.arguments, 0);
        normalize(parameters, parameters, located.arguments, quoted, 0)
    }

    /// Up to three names of this request that look like `raw`, nearest first.
    fn nearest(&self, raw: &str) -> Vec<(usize, String)> {
        let written = unquoted(raw).0;
        let target = written
            .rsplit(':')
            .next()
            .unwrap_or_default()
            .trim()
            .to_lowercase();
        if target.is_empty() {
            return Vec::new();
        }
        let allowed = (target.chars().count() / 3).max(2);
        let mut found: Vec<(usize, String)> = self
            .declarations
            .keys()
            .filter(|name| self.knows(name))
            .filter_map(|name| {
                let lower = name.to_lowercase();
                let mut distance = edit_distance(&lower, &target);
                if target.len() >= 4 && (lower.contains(&target) || target.contains(&lower)) {
                    distance = distance.min(1);
                }
                (distance <= allowed).then(|| (distance, name.clone()))
            })
            .collect();
        found.sort();
        found.truncate(NEAREST);
        found
    }

    /// The refusal of a name that is no tool of this request: the nearest
    /// names, and the definition when one of them is clearly the one meant.
    pub(super) fn unknown_name_answer(&self, raw: &str) -> Value {
        let near = self.nearest(raw);
        if near.is_empty() {
            return json!({
                "error": "there is no tool with this name",
                "hint": "Nothing ran. Use a name from the index, alone, spelled exactly.",
            });
        }
        let mut answer = json!({
            "error": "there is no tool with this name",
            "did_you_mean": near.iter().map(|(_, name)| name).collect::<Vec<_>>(),
            "hint": "Nothing ran. Call it again with one of these names, alone.",
        });
        let clear = near[0].0 <= 2 && near.get(1).is_none_or(|next| next.0 >= near[0].0 + 2);
        if clear {
            let name = &near[0].1;
            let declaration = self.declarations.get(name).unwrap_or(&Value::Null);
            if tokens_of(name, declaration) <= DEFINITION_TOKENS {
                answer["definition"] = self.definition(name);
            }
        }
        answer
    }

    /// What to say to a call that has no name at all.
    pub(super) fn missing_name_answer() -> Value {
        json!({
            "error": "call_tool needs a name",
            "hint": format!(
                "Nothing ran. Call {CALL_TOOL} with name (the tool's name alone) and arguments (an object with its values) as two separate fields."
            ),
        })
    }
}

/// Edit distance of two names.
fn edit_distance(left: &str, right: &str) -> usize {
    let right: Vec<char> = right.chars().collect();
    let mut row: Vec<usize> = (0..=right.len()).collect();
    for (at, a) in left.chars().enumerate() {
        let mut previous = row[0];
        row[0] = at + 1;
        for (index, b) in right.iter().enumerate() {
            let held = row[index + 1];
            row[index + 1] = if a == *b {
                previous
            } else {
                1 + previous.min(held).min(row[index])
            };
            previous = held;
        }
    }
    row[right.len()]
}

fn quoted_form(text: &str) -> Option<&str> {
    let mut chars = text.chars();
    let (first, last) = (chars.next()?, chars.next_back()?);
    (first == last && QUOTES.contains(&first))
        .then(|| &text[first.len_utf8()..text.len() - last.len_utf8()])
}

fn has_quoted_key(value: &Value, depth: usize) -> bool {
    if depth > DEPTH {
        return false;
    }
    match value {
        Value::Object(map) => map
            .iter()
            .any(|(key, inner)| quoted_form(key).is_some() || has_quoted_key(inner, depth + 1)),
        Value::Array(items) => items.iter().any(|item| has_quoted_key(item, depth + 1)),
        _ => false,
    }
}

/// The schema a `$ref` points at inside the tool's own parameters.
fn resolved<'a>(root: &'a Value, schema: &'a Value) -> &'a Value {
    schema
        .get("$ref")
        .and_then(Value::as_str)
        .and_then(|reference| reference.strip_prefix('#'))
        .and_then(|pointer| root.pointer(pointer))
        .unwrap_or(schema)
}

fn declared_types(schema: &Value) -> Vec<&str> {
    match schema.get("type") {
        Some(Value::String(kind)) => vec![kind.as_str()],
        Some(Value::Array(kinds)) => kinds.iter().filter_map(Value::as_str).collect(),
        _ => Vec::new(),
    }
}

/// The value read by the declared schema; what cannot be read is left as it
/// is, for the normal check to refuse.
fn normalize(root: &Value, schema: &Value, value: Value, quoted: bool, depth: usize) -> Value {
    if depth > DEPTH {
        return value;
    }
    let schema = resolved(root, schema);
    let branches = ["anyOf", "oneOf"]
        .iter()
        .find_map(|key| schema.get(*key).and_then(Value::as_array));
    if let Some(branches) = branches {
        return one_reading(root, branches, value, quoted, depth);
    }
    match value {
        Value::String(text) => normalize_text(root, schema, text, quoted, depth),
        Value::Object(map) => normalize_object(root, schema, map, quoted, depth),
        Value::Array(items) => {
            let item_schema = schema.get("items").unwrap_or(&Value::Null);
            Value::Array(
                items
                    .into_iter()
                    .map(|item| normalize(root, item_schema, item, quoted, depth + 1))
                    .collect(),
            )
        }
        other => other,
    }
}

fn normalize_object(
    root: &Value,
    schema: &Value,
    map: Map<String, Value>,
    quoted: bool,
    depth: usize,
) -> Value {
    let properties = schema.get("properties").and_then(Value::as_object);
    let mut out = Map::new();
    for (key, value) in map {
        // A quoted key is read only when the key inside is declared and the
        // quoted one is not.
        let read = quoted_form(&key)
            .filter(|inner| {
                properties
                    .is_some_and(|known| known.contains_key(*inner) && !known.contains_key(&key))
            })
            .map_or(key.clone(), str::to_owned);
        let own = properties
            .and_then(|known| known.get(&read))
            .or_else(|| {
                schema
                    .get("additionalProperties")
                    .filter(|rule| rule.is_object())
            })
            .unwrap_or(&Value::Null);
        let value = normalize(root, own, value, quoted, depth + 1);
        out.entry(read).or_insert(value);
    }
    Value::Object(out)
}

fn normalize_text(root: &Value, schema: &Value, text: String, quoted: bool, depth: usize) -> Value {
    // Quotes around a value are taken off only in a call that quoted its name
    // or a key too: elsewhere they may be meant.
    let stripped = quoted_form(&text).filter(|_| quoted).map(str::to_owned);
    let text = stripped.unwrap_or(text);
    let types = declared_types(schema);
    if types.is_empty() || types.contains(&"string") {
        return Value::String(text);
    }
    let reads: Vec<Value> = types
        .iter()
        .filter_map(|kind| read_text(root, schema, kind, &text, quoted, depth))
        .collect();
    match reads.as_slice() {
        [only] => only.clone(),
        _ => Value::String(text),
    }
}

/// The text as a value of `kind`, only when it is exactly such a value.
fn read_text(
    root: &Value,
    schema: &Value,
    kind: &str,
    text: &str,
    quoted: bool,
    depth: usize,
) -> Option<Value> {
    match kind {
        "integer" => whole_number(text).map(Value::Number),
        "number" => whole_number(text)
            .or_else(|| decimal(text))
            .map(Value::Number),
        "boolean" => match text {
            "true" => Some(Value::Bool(true)),
            "false" => Some(Value::Bool(false)),
            _ => None,
        },
        "object" | "array" => {
            let parsed: Value = serde_json::from_str(text.trim()).ok()?;
            let right = if kind == "object" {
                parsed.is_object()
            } else {
                parsed.is_array()
            };
            right.then(|| normalize(root, schema, parsed, quoted, depth + 1))
        }
        _ => None,
    }
}

fn whole_number(text: &str) -> Option<Number> {
    let digits = text.strip_prefix('-').unwrap_or(text);
    let canonical = !digits.is_empty()
        && digits.bytes().all(|byte| byte.is_ascii_digit())
        && (digits == "0" || !digits.starts_with('0'))
        && text != "-0";
    if !canonical {
        return None;
    }
    text.parse::<i64>()
        .map(Number::from)
        .ok()
        .or_else(|| text.parse::<u64>().map(Number::from).ok())
}

fn decimal(text: &str) -> Option<Number> {
    let (whole, fraction) = text.strip_prefix('-').unwrap_or(text).split_once('.')?;
    let digits = |part: &str| !part.is_empty() && part.bytes().all(|byte| byte.is_ascii_digit());
    if !digits(whole) || !digits(fraction) {
        return None;
    }
    text.parse::<f64>().ok().and_then(Number::from_f64)
}

/// `anyOf` and `oneOf`: a value one of the branches already accepts is left
/// alone; otherwise the reading is taken only when exactly one fits.
fn one_reading(
    root: &Value,
    branches: &[Value],
    value: Value,
    quoted: bool,
    depth: usize,
) -> Value {
    if branches.iter().any(|branch| accepts(root, branch, &value)) {
        return value;
    }
    let mut readings: Vec<Value> = Vec::new();
    for branch in branches {
        let read = normalize(root, branch, value.clone(), quoted, depth + 1);
        if read != value && accepts(root, branch, &read) && !readings.contains(&read) {
            readings.push(read);
        }
    }
    match readings.as_slice() {
        [only] => only.clone(),
        _ => value,
    }
}

/// Whether the JSON type of `value` is one the schema allows.
fn accepts(root: &Value, schema: &Value, value: &Value) -> bool {
    let schema = resolved(root, schema);
    let types = declared_types(schema);
    types.is_empty()
        || types.iter().any(|kind| match (*kind, value) {
            ("null", Value::Null)
            | ("string", Value::String(_))
            | ("boolean", Value::Bool(_))
            | ("number", Value::Number(_))
            | ("object", Value::Object(_))
            | ("array", Value::Array(_)) => true,
            ("integer", Value::Number(number)) => {
                number.is_i64()
                    || number.is_u64()
                    || number.as_f64().is_some_and(|float| float.fract() == 0.0)
            }
            _ => false,
        })
}

impl ToolPlan {
    /// The whole reading of one `call_tool` call: the tool, and its
    /// arguments read by the definition and checked against it.
    pub(super) fn read_call(&self, args: &Value) -> Result<(String, Value), Refusal> {
        let located = self.locate(args)?;
        let name = located.name.clone();
        let arguments = self.normalized(located);
        let declaration = self.declarations.get(&name).unwrap_or(&Value::Null);
        check_arguments(declaration, &arguments)
            .map_err(|reason| Refusal::BadArguments(name.clone(), reason))?;
        Ok((name, arguments))
    }
}

#[cfg(test)]
#[path = "shapes_tests.rs"]
mod tests;
