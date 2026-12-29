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
    CALL_TOOL, Refusal, ToolPlan, check_arguments, decode_arguments, escape, is_control_tool,
    noted_name, tokens_of,
};
use serde_json::{Map, Number, Value, json};

/// The quote characters a model puts around a name, key or value.
const QUOTES: [char; 3] = ['"', '\'', '`'];
/// The deepest schema or value this reads.
const DEPTH: usize = 8;
/// The most nearest names a refusal gives.
const NEAREST: usize = 3;
/// The most a definition in a refusal may cost (decision 4 of the ADR).
pub(super) const DEFINITION_TOKENS: u64 = 700;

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

/// A call of `call_tool` read: the tool, and its arguments as the model wrote
/// them (not yet checked).
pub(super) struct Located {
    pub(super) name: String,
    pub(super) arguments: Value,
}

/// The longest name looked at: a longer one is unknown at once, before any
/// search or edit distance.
const MAX_NAME_CHARS: usize = 200;

impl ToolPlan {
    /// The tool a written name means: the name as it is, else without
    /// quotes, else `<group>:<tool>` when that group holds that tool.
    fn resolve_name(&self, raw: &str) -> Option<String> {
        if raw.chars().count() > MAX_NAME_CHARS {
            return None;
        }
        if self.knows(raw) {
            return Some(raw.to_owned());
        }
        let (clean, _) = unquoted(raw);
        if self.knows(&clean) {
            return Some(clean);
        }
        self.tool_of_grouped_name(&clean)
    }

    /// The tool a `<group>:<tool>` name means: only when that group is the one
    /// that holds that tool in this request, as the index prints it (the group
    /// may itself hold colons). A tool of another group, or a group that holds
    /// nothing, is no match. One rule for `call_tool` and for a call that is
    /// made by the name.
    #[must_use]
    pub fn tool_of_grouped_name(&self, raw: &str) -> Option<String> {
        if raw.chars().count() > MAX_NAME_CHARS {
            return None;
        }
        let (clean, _) = unquoted(raw);
        for (at, _) in clean.match_indices(':') {
            let (group, tool) = (clean[..at].trim(), clean[at + 1..].trim());
            if self.knows(tool)
                && self
                    .groups
                    .get(tool)
                    .is_some_and(|held| held == group || escape(held) == group)
            {
                return Some(tool.to_owned());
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
        let Some(name) = self.resolve_name(raw) else {
            return Err(Refusal::Unknown(raw.to_owned()));
        };
        let arguments = call_arguments(args, &name)?;
        Ok(Located { name, arguments })
    }

    /// Whether every tool of the request is in the list the model sees (no
    /// index, no `call_tool`): then each text of ours sends the model to the
    /// tool by its own name. This is the one place that decides the wording.
    pub(super) fn is_direct(&self) -> bool {
        self.deferred.is_empty()
    }

    /// What to do next after a call that did not run, for `tool` when there is
    /// one: the same words everywhere, in the way the surface calls tools.
    pub(super) fn call_again(&self, tool: Option<&str>) -> String {
        match (self.is_direct(), tool) {
            (true, Some(tool)) => format!("Call {} again, by its own name.", noted_name(tool)),
            (true, None) => "Call the tool you mean by its own name.".to_owned(),
            (false, Some(_)) => "Call it again with arguments that fit.".to_owned(),
            (false, None) => String::new(),
        }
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
        let name = self.resolve_name(raw).ok_or(Refusal::NoName)?;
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
        Ok(Located { name, arguments })
    }

    /// The arguments as the tool's definition declares them.
    pub(super) fn normalized(&self, located: Located) -> Value {
        let declaration = self.declarations.get(&located.name).unwrap_or(&Value::Null);
        let Some(parameters) = declaration.get("parameters") else {
            return located.arguments;
        };
        normalize(parameters, parameters, located.arguments, false, 0)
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
        if target.is_empty() || target.chars().count() > MAX_NAME_CHARS {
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
                "hint": if self.is_direct() {
                    "Nothing ran. Call a tool of your tool list by its own name, spelled exactly."
                } else {
                    "Nothing ran. Use a name from the index, alone, spelled exactly."
                },
            });
        }
        let mut answer = json!({
            "error": "there is no tool with this name",
            "did_you_mean": near.iter().map(|(_, name)| name).collect::<Vec<_>>(),
            "hint": if self.is_direct() {
                "Nothing ran. Call one of these tools by its own name."
            } else {
                "Nothing ran. Call it again with one of these names, alone."
            },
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

    /// The answer to a call that has no name. A request that sends every
    /// definition says to call the tool by its own name; otherwise it names
    /// up to three tools whose parameters the arguments fit best (the one that
    /// fits exactly, when there is one), because a small model that left the
    /// name out repeats the call as it is when it is only told to give one.
    pub(super) fn missing_name_answer_for(&self, args: &Value) -> Value {
        if self.deferred.is_empty() {
            return json!({
                "error": "no tool name was given",
                "hint": "Nothing ran. Call the tool by its own name: it is in your tool list.",
            });
        }
        let mut answer = Self::missing_name_answer();
        let fits = self.best_fitting(args);
        match fits.as_slice() {
            [] => {}
            [(true, only), rest @ ..] if rest.iter().all(|(exact, _)| !exact) => {
                answer["hint"] = json!(format!(
                    "Nothing ran. These arguments fit {only}: call {CALL_TOOL} again with name \"{only}\" and the same arguments."
                ));
            }
            many => {
                let names: Vec<&str> = many.iter().map(|(_, name)| name.as_str()).collect();
                answer["hint"] = json!(format!(
                    "Nothing ran. These arguments look like those of {}: call {CALL_TOOL} again with name (one of them, alone) and arguments (an object).",
                    names.join(", ")
                ));
            }
        }
        answer
    }

    /// Up to three deferred tools of this request that the call's `arguments`
    /// fit best, best first, each with whether the fit is exact (every key is
    /// declared and every required one is there). A tool that declares none
    /// of the keys is no candidate.
    fn best_fitting(&self, args: &Value) -> Vec<(bool, String)> {
        let Ok(arguments) = decode_arguments(args.get("arguments")) else {
            return Vec::new();
        };
        let Some(keys) = arguments.as_object().filter(|keys| !keys.is_empty()) else {
            return Vec::new();
        };
        let mut ranked: Vec<(usize, usize, usize, String)> = Vec::new();
        for (name, declaration) in &self.declarations {
            if !self.knows(name) || !self.is_deferred(name) {
                continue;
            }
            let Some(parameters) = declaration.get("parameters") else {
                continue;
            };
            let declared = parameters.get("properties").and_then(Value::as_object);
            let matched = declared.map_or(0, |declared| {
                keys.keys()
                    .filter(|key| declared.contains_key(*key))
                    .count()
            });
            if matched == 0 {
                continue;
            }
            let missing =
                parameters
                    .get("required")
                    .and_then(Value::as_array)
                    .map_or(0, |required| {
                        required
                            .iter()
                            .filter_map(Value::as_str)
                            .filter(|key| !keys.contains_key(*key))
                            .count()
                    });
            ranked.push((
                keys.len() - matched,
                missing,
                usize::MAX - matched,
                name.clone(),
            ));
        }
        ranked.sort();
        ranked.truncate(3);
        ranked
            .into_iter()
            .map(|(unknown, missing, _, name)| (unknown == 0 && missing == 0, name))
            .collect()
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

/// The keys under which a model puts the arguments of `call_tool` that the
/// definition calls `arguments`.
const ARGUMENT_ALIASES: [&str; 4] = ["args", "input", "parameters", "params"];

fn is_blank(value: &Value) -> bool {
    match value {
        Value::Null => true,
        Value::Object(map) => map.is_empty(),
        Value::String(text) => text.trim().is_empty(),
        _ => false,
    }
}

/// The arguments of one call of `call_tool` for `name`. They stand in
/// `arguments`; when that is missing or empty and exactly one other key is
/// beside `name`, called `args`, `input`, `parameters` or `params`, they are
/// read from it. Any other key is refused and named, so that the model is
/// never told only that a value it sent is missing.
fn call_arguments(args: &Value, name: &str) -> Result<Value, Refusal> {
    let bad = |reason: String| Refusal::BadArguments(name.to_owned(), reason);
    let own = decode_arguments(args.get("arguments")).map_err(bad)?;
    let others: Vec<(&String, &Value)> = args
        .as_object()
        .into_iter()
        .flatten()
        .filter(|(key, _)| key.as_str() != "name" && key.as_str() != "arguments")
        .collect();
    let (aliases, strangers): (Vec<_>, Vec<_>) = others
        .into_iter()
        .partition(|(key, _)| ARGUMENT_ALIASES.contains(&key.as_str()));
    if !is_blank(&own) {
        for (key, value) in aliases {
            let read = decode_arguments(Some(value)).map_err(bad)?;
            if !is_blank(&read) && read != own {
                return Err(bad(format!(
                    "`arguments` and `{}` both hold values and they differ: put the arguments in `arguments` only",
                    noted_name(key)
                )));
            }
        }
        return Ok(own);
    }
    match (aliases.as_slice(), strangers.as_slice()) {
        ([], []) => Ok(own),
        ([(_, value)], []) => decode_arguments(Some(value)).map_err(bad),
        (_, []) => Err(bad(
            "put the arguments in `arguments` only: they stand under more than one key".to_owned(),
        )),
        (_, strangers) => {
            let keys: Vec<String> = strangers
                .iter()
                .map(|(key, _)| format!("`{}`", noted_name(key)))
                .collect();
            Err(bad(format!(
                "put the arguments in `arguments`; {} {} not read",
                keys.join(", "),
                if keys.len() == 1 { "is" } else { "are" }
            )))
        }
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

/// The first key of `arguments` that the schema of the tool does not declare,
/// when it declares properties and does not allow others: no
/// `additionalProperties` of `true` or of a schema, and no
/// `patternProperties`.
fn undeclared_key(declaration: &Value, arguments: &Value) -> Option<String> {
    let parameters = declaration.get("parameters")?;
    let properties = parameters.get("properties")?.as_object()?;
    if properties.is_empty()
        || parameters.get("patternProperties").is_some()
        || matches!(
            parameters.get("additionalProperties"),
            Some(Value::Bool(true) | Value::Object(_))
        )
    {
        return None;
    }
    arguments
        .as_object()?
        .keys()
        .find(|key| !properties.contains_key(*key))
        .cloned()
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
/// is, for the normal check to refuse. `key_quoted`: the key of this very value
/// was written in quotes.
fn normalize(root: &Value, schema: &Value, value: Value, key_quoted: bool, depth: usize) -> Value {
    if depth > DEPTH {
        return value;
    }
    let schema = resolved(root, schema);
    let branches = ["anyOf", "oneOf"]
        .iter()
        .find_map(|key| schema.get(*key).and_then(Value::as_array));
    if let Some(branches) = branches {
        return one_reading(root, branches, value, key_quoted, depth);
    }
    match value {
        Value::String(text) => normalize_text(root, schema, text, key_quoted, depth),
        Value::Object(map) => normalize_object(root, schema, map, depth),
        Value::Array(items) => {
            let item_schema = schema.get("items").unwrap_or(&Value::Null);
            Value::Array(
                items
                    .into_iter()
                    .map(|item| normalize(root, item_schema, item, false, depth + 1))
                    .collect(),
            )
        }
        other => other,
    }
}

fn normalize_object(root: &Value, schema: &Value, map: Map<String, Value>, depth: usize) -> Value {
    let properties = schema.get("properties").and_then(Value::as_object);
    let mut out = Map::new();
    for (key, value) in map {
        // A quoted key is read only when the key inside is declared and the
        // quoted one is not.
        let inside = quoted_form(&key).filter(|inner| {
            properties.is_some_and(|known| known.contains_key(*inner) && !known.contains_key(&key))
        });
        let read = inside.map_or(key.clone(), str::to_owned);
        let own = properties
            .and_then(|known| known.get(&read))
            .or_else(|| {
                schema
                    .get("additionalProperties")
                    .filter(|rule| rule.is_object())
            })
            .unwrap_or(&Value::Null);
        let value = normalize(root, own, value, inside.is_some(), depth + 1);
        out.entry(read).or_insert(value);
    }
    Value::Object(out)
}

fn normalize_text(
    root: &Value,
    schema: &Value,
    text: String,
    key_quoted: bool,
    depth: usize,
) -> Value {
    let types = declared_types(schema);
    if types.is_empty() || types.contains(&"string") {
        // A plain string is left as written: its quotes may be meant. Only the
        // value of a quoted key (`{"\"key\"": "\"delta\""}`) loses them.
        let stripped = quoted_form(&text).filter(|_| key_quoted).map(str::to_owned);
        return Value::String(stripped.unwrap_or(text));
    }
    // The text is no text of the schema: it is read as written, and failing
    // that without its quotes, so the unquoted one has to fit where the
    // written one does not.
    let read = |candidate: &str| single_reading(root, schema, &types, candidate, depth);
    if let Some(value) = read(&text) {
        return value;
    }
    if let Some(value) = quoted_form(&text).and_then(read) {
        return value;
    }
    Value::String(text)
}

/// The text as a value of the one declared type it is exactly a value of.
fn single_reading(
    root: &Value,
    schema: &Value,
    types: &[&str],
    text: &str,
    depth: usize,
) -> Option<Value> {
    let reads: Vec<Value> = types
        .iter()
        .filter_map(|kind| read_text(root, schema, kind, text, depth))
        .collect();
    match reads.as_slice() {
        [only] => Some(only.clone()),
        _ => None,
    }
}

/// The text as a value of `kind`, only when it is exactly such a value.
fn read_text(root: &Value, schema: &Value, kind: &str, text: &str, depth: usize) -> Option<Value> {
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
            right.then(|| normalize(root, schema, parsed, false, depth + 1))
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
    key_quoted: bool,
    depth: usize,
) -> Value {
    if branches.iter().any(|branch| accepts(root, branch, &value)) {
        return value;
    }
    let mut readings: Vec<Value> = Vec::new();
    for branch in branches {
        let read = normalize(root, branch, value.clone(), key_quoted, depth + 1);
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
    pub(super) fn read_call(
        &self,
        args: &Value,
        is_read: &dyn Fn(&str) -> bool,
    ) -> Result<(String, Value), Refusal> {
        let located = self.locate(args)?;
        let name = located.name.clone();
        let arguments = self.normalized(located);
        let declaration = self.declarations.get(&name).unwrap_or(&Value::Null);
        check_arguments(declaration, &arguments)
            .map_err(|reason| Refusal::BadArguments(name.clone(), reason))?;
        // A deferred tool whose definition the run has not seen: guessed
        // argument names and values the definition rules out are refused with
        // the definition.
        if self.is_deferred(&name) && !is_read(&name) {
            if let Some(key) = undeclared_key(declaration, &arguments) {
                return Err(Refusal::BadArguments(
                    name,
                    format!(
                        "{} is not an argument of it (its definition is below)",
                        noted_name(&key)
                    ),
                ));
            }
            if judgeable(declaration)
                && let Err(reason) = check_enums(declaration, &arguments)
            {
                return Err(Refusal::BadArguments(name, reason));
            }
        }
        Ok((name, arguments))
    }

    /// A deferred tool called by its own name, with a definition the run has
    /// not seen: the `call_tool` arguments that stand for the call when its
    /// arguments do not fit the definition (the same reading as a `call_tool`
    /// call of the tool). A schema that cannot be judged, and a tool whose
    /// definition was read, are never refused here.
    pub(super) fn refusal_of_direct(
        &self,
        name: &str,
        args: &Value,
        is_read: &dyn Fn(&str) -> bool,
    ) -> Option<Value> {
        if !self.is_deferred(name) || is_read(name) {
            return None;
        }
        let declaration = self.declarations.get(name)?;
        if !judgeable(declaration) {
            return None;
        }
        let wrapped = json!({"name": name, "arguments": args});
        self.read_call(&wrapped, is_read)
            .is_err()
            .then_some(wrapped)
    }
}

/// Whether a tool's parameters can be read with plain rules: no `anyOf`,
/// `oneOf`, `allOf`, `not` or `$ref` at the top. What cannot be judged is
/// never refused.
fn judgeable(declaration: &Value) -> bool {
    declaration.get("parameters").is_none_or(|parameters| {
        ["anyOf", "oneOf", "allOf", "not", "$ref"]
            .iter()
            .all(|key| parameters.get(*key).is_none())
    })
}

/// The values of a declared `enum` at the top of the arguments: each given
/// value is one of them (text compared without regard to case).
fn check_enums(declaration: &Value, arguments: &Value) -> Result<(), String> {
    let Some(properties) = declaration
        .get("parameters")
        .and_then(|parameters| parameters.get("properties"))
        .and_then(Value::as_object)
    else {
        return Ok(());
    };
    let Some(object) = arguments.as_object() else {
        return Ok(());
    };
    for (key, value) in object {
        let Some(allowed) = properties
            .get(key)
            .filter(|schema| schema.get("anyOf").is_none() && schema.get("$ref").is_none())
            .and_then(|schema| schema.get("enum"))
            .and_then(Value::as_array)
        else {
            continue;
        };
        let fits = value.is_null()
            || allowed.iter().any(|one| {
                one == value
                    || matches!((one, value), (Value::String(a), Value::String(b)) if a.eq_ignore_ascii_case(b.trim()))
            });
        if !fits {
            let list: Vec<String> = allowed
                .iter()
                .take(12)
                .map(|one| one.as_str().map_or_else(|| one.to_string(), str::to_owned))
                .collect();
            return Err(format!(
                "{} must be one of {}",
                noted_name(key),
                list.join(", ")
            ));
        }
    }
    Ok(())
}

#[cfg(test)]
#[path = "shapes_tests.rs"]
mod tests;
