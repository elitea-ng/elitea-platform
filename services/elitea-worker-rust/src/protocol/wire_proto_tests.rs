// The scanner's field table (`field_rule`) must say the same as the proto
// files. A proto field the table lacks makes the worker refuse the whole
// signed command; a table entry without a proto field admits bytes no schema
// defines. This test reads the `.proto` text and compares both ways: field
// number, wire type, repeated, and membership of the capability oneof.

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

use super::{Schema, field_rule};

// The table is probed for the field numbers 1 to this value.
const MAX_FIELD: u32 = 1024;

// A difference that is on purpose: (message, field number, reason). The field
// is skipped in both directions. Keep this list empty unless a reason is real.
const DELIBERATE_DIFFERENCES: &[(&str, u32, &str)] = &[];

// Every table of the scanner and the proto message it stands for.
const MESSAGES: &[(Schema, &str)] = &[
    (
        Schema::SignedCommandEnvelope,
        "SignedWorkerCommandEnvelopeV1",
    ),
    (Schema::Digest, "DigestV1"),
    (Schema::WorkerCommand, "WorkerCommandV1"),
    (
        Schema::InputBundleReference,
        "ExecutionInputBundleReferenceV1",
    ),
    (Schema::AgentExecutionCommand, "AgentExecutionCommandV1"),
    (
        Schema::ToolkitExecuteReadCommand,
        "ToolkitExecuteReadCommandV1",
    ),
    (Schema::ToolkitCallToolCommand, "ToolkitCallToolCommandV1"),
    (
        Schema::ToolkitAvailableToolsCommand,
        "ToolkitAvailableToolsCommandV1",
    ),
    (
        Schema::ConfigurationValidationCommand,
        "ConfigurationValidationCommandV1",
    ),
    (Schema::IndexIngestCommand, "IndexIngestCommandV1"),
    (Schema::IndexIngestInputBinding, "IndexIngestInputBindingV1"),
    (Schema::ToolkitExecuteReadInput, "ToolkitExecuteReadInputV1"),
    (Schema::NodeEvent, "NodeEventV1"),
    (
        Schema::SecurityContextReference,
        "ExecutionSecurityContextReferenceV1",
    ),
    (Schema::SecurityContext, "ExecutionSecurityContextV1"),
    (Schema::CallerContext, "CallerContextV1"),
    (Schema::ActorLink, "ActorLinkV1"),
    (
        Schema::GovernedCredentialReference,
        "GovernedCredentialReferenceV1",
    ),
    (Schema::WorkerEgressPolicy, "WorkerEgressPolicyV1"),
    (Schema::WorkerDelegationPolicy, "WorkerDelegationPolicyV1"),
    (Schema::WorkerDelegationGrant, "WorkerDelegationGrantV1"),
    (Schema::WorkerPrincipalBound, "WorkerPrincipalBoundV1"),
    (Schema::WorkerPrincipalToolkit, "WorkerPrincipalToolkitV1"),
    (Schema::WorkerApprovalPolicy, "WorkerApprovalPolicyV1"),
    (Schema::WorkerRunCaps, "WorkerRunCapsV1"),
    (Schema::WorkerOutputContracts, "WorkerOutputContractsV1"),
    (Schema::WorkerContentControls, "WorkerContentControlsV1"),
    (Schema::RootBudgetEnvelope, "RootBudgetEnvelopeV1"),
    (Schema::WorkerCodePackages, "WorkerCodePackagesV1"),
    (Schema::WorkerRunOrigin, "WorkerRunOriginV1"),
    #[cfg(feature = "sandbox-supervisor")]
    (Schema::SandboxGrant, "SandboxJobGrantClaimsV1"),
    #[cfg(feature = "sandbox-supervisor")]
    (
        Schema::CompiledSnapshotGrant,
        "RustCompiledSnapshotGrantClaimsV1",
    ),
    #[cfg(feature = "sandbox-supervisor")]
    (Schema::OriginalCodeVisitAccess, "OriginalCodeVisitAccessV1"),
    #[cfg(feature = "sandbox-supervisor")]
    (Schema::OriginalCodeVisitReference, "OriginalCodeVisitRefV1"),
];

struct ProtoField {
    name: String,
    wire_type: u8,
    repeated: bool,
    in_oneof: bool,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Block {
    Message,
    Oneof,
    Other,
}

fn proto_texts() -> Vec<String> {
    let directory = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../libs/proto/elitea/runtime/v1")
        .canonicalize()
        .expect("the proto directory");
    let mut paths: Vec<PathBuf> = std::fs::read_dir(directory)
        .expect("the proto directory is readable")
        .map(|entry| entry.expect("a proto directory entry").path())
        .filter(|path| {
            path.extension()
                .is_some_and(|extension| extension == "proto")
        })
        .collect();
    paths.sort();
    paths
        .iter()
        .map(|path| strip_comments(&std::fs::read_to_string(path).expect("a proto file")))
        .collect()
}

// Line comments go first: a comment may hold `/*` or a quote.
fn strip_comments(text: &str) -> String {
    let without_lines: Vec<&str> = text
        .lines()
        .map(|line| line.split("//").next().unwrap_or_default())
        .collect();
    let joined = without_lines.join("\n");
    let mut result = String::new();
    let mut rest = joined.as_str();
    while let Some(start) = rest.find("/*") {
        result.push_str(&rest[..start]);
        rest = rest[start..]
            .find("*/")
            .map_or("", |end| &rest[start + end + 2..]);
    }
    result.push_str(rest);
    result
}

fn enum_names(texts: &[String]) -> BTreeSet<String> {
    let mut names = BTreeSet::new();
    for text in texts {
        let words: Vec<&str> = text.split_whitespace().collect();
        for pair in words.windows(2) {
            if pair[0] == "enum" {
                names.insert(pair[1].trim_end_matches('{').to_owned());
            }
        }
    }
    names
}

fn proto_wire_type(type_name: &str, enums: &BTreeSet<String>) -> u8 {
    if enums.contains(type_name) {
        return 0;
    }
    match type_name {
        "int32" | "int64" | "uint32" | "uint64" | "sint32" | "sint64" | "bool" => 0,
        "fixed64" | "sfixed64" | "double" => 1,
        "fixed32" | "sfixed32" | "float" => 5,
        // string, bytes and every message type
        _ => 2,
    }
}

// One statement such as `repeated string allow = 2;`. Reserved ranges, options
// and anything else without a field number give None.
fn parse_field(
    statement: &str,
    enums: &BTreeSet<String>,
    in_oneof: bool,
) -> Option<(u32, ProtoField)> {
    let (declaration, rest) = statement.split_once('=')?;
    let number = rest.split('[').next()?.trim().parse::<u32>().ok()?;
    let mut words: Vec<&str> = declaration.split_whitespace().collect();
    if words.first() == Some(&"option") {
        return None;
    }
    let name = words.pop()?.to_owned();
    let mut repeated = words.contains(&"repeated");
    let type_name = words
        .iter()
        .find(|word| !matches!(**word, "repeated" | "optional"))?;
    let mut wire_type = proto_wire_type(type_name, enums);
    if declaration.contains("map<") {
        repeated = true;
        wire_type = 2;
    }
    if repeated && wire_type != 2 {
        // A repeated number is packed: one length-delimited field.
        wire_type = 2;
    }
    Some((
        number,
        ProtoField {
            name,
            wire_type,
            repeated,
            in_oneof,
        },
    ))
}

// The body that follows `message <name> {`, in the one file that holds it.
fn message_body<'a>(texts: &'a [String], message: &str) -> &'a str {
    let header = format!("message {message} {{");
    let mut found = texts.iter().filter_map(|text| {
        text.match_indices(&header)
            .find(|(index, _)| {
                text[..*index]
                    .chars()
                    .last()
                    .is_none_or(char::is_whitespace)
            })
            .map(|(index, _)| &text[index + header.len()..])
    });
    let body = found
        .next()
        .unwrap_or_else(|| panic!("message {message} is in no proto file"));
    assert!(
        found.next().is_none(),
        "message {message} is in two proto files"
    );
    body
}

// The fields declared directly in the message or in its oneof groups; nested
// messages and enums are skipped.
fn message_fields(
    texts: &[String],
    enums: &BTreeSet<String>,
    message: &str,
) -> BTreeMap<u32, ProtoField> {
    let mut stack = vec![Block::Message];
    let mut statement = String::new();
    let mut fields = BTreeMap::new();
    for character in message_body(texts, message).chars() {
        match character {
            '{' => {
                let is_oneof = statement.split_whitespace().next() == Some("oneof");
                stack.push(if is_oneof { Block::Oneof } else { Block::Other });
                statement.clear();
            }
            '}' => {
                stack.pop();
                statement.clear();
                if stack.is_empty() {
                    break;
                }
            }
            ';' => {
                let top = stack.last().copied();
                if matches!(top, Some(Block::Message | Block::Oneof))
                    && let Some((number, field)) =
                        parse_field(&statement, enums, top == Some(Block::Oneof))
                {
                    assert!(
                        fields.insert(number, field).is_none(),
                        "message {message} declares field {number} twice"
                    );
                }
                statement.clear();
            }
            _ => statement.push(character),
        }
    }
    fields
}

fn is_deliberate(message: &str, number: u32) -> bool {
    DELIBERATE_DIFFERENCES
        .iter()
        .any(|(name, field, _)| *name == message && *field == number)
}

fn compare(
    schema: Schema,
    message: &str,
    fields: &BTreeMap<u32, ProtoField>,
    problems: &mut Vec<String>,
) {
    for (&number, field) in fields {
        let name = &field.name;
        if number > MAX_FIELD {
            problems.push(format!(
                "{message} field {number} ({name}) is above {MAX_FIELD}, which this test does not probe"
            ));
            continue;
        }
        if is_deliberate(message, number) {
            continue;
        }
        let Some(rule) = field_rule(schema, number) else {
            problems.push(format!(
                "{message} field {number} ({name}) is in the proto file but not in the table"
            ));
            continue;
        };
        if rule.wire_type != field.wire_type {
            problems.push(format!(
                "{message} field {number} ({name}) has wire type {} in the table and {} in the proto file",
                rule.wire_type, field.wire_type
            ));
        }
        if rule.repeated != field.repeated {
            problems.push(format!(
                "{message} field {number} ({name}) is repeated={} in the table and repeated={} in the proto file",
                rule.repeated, field.repeated
            ));
        }
        if rule.oneof.is_some() != field.in_oneof {
            problems.push(format!(
                "{message} field {number} ({name}) is in the capability oneof={} in the table and oneof={} in the proto file",
                rule.oneof.is_some(),
                field.in_oneof
            ));
        }
    }
    for number in 1..=MAX_FIELD {
        if field_rule(schema, number).is_some()
            && !fields.contains_key(&number)
            && !is_deliberate(message, number)
        {
            problems.push(format!(
                "{message} field {number} is in the table but not in the proto file"
            ));
        }
    }
}

#[test]
fn the_field_table_equals_the_proto_files() {
    let texts = proto_texts();
    let enums = enum_names(&texts);
    let mut problems = Vec::new();
    for &(schema, message) in MESSAGES {
        compare(
            schema,
            message,
            &message_fields(&texts, &enums, message),
            &mut problems,
        );
    }
    assert!(
        problems.is_empty(),
        "the field table in wire.rs and the proto files differ:\n{}",
        problems.join("\n")
    );
}

#[test]
fn the_proto_reader_sees_what_the_comparison_relies_on() {
    let texts = proto_texts();
    let enums = enum_names(&texts);
    let command = message_fields(&texts, &enums, "WorkerCommandV1");
    // An enum is a varint, a oneof member is marked, a reserved number is absent.
    assert!(command.get(&4).is_some_and(|field| field.wire_type == 0));
    assert!(command.get(&36).is_some_and(|field| field.in_oneof));
    assert!(command.get(&65).is_some_and(|field| !field.in_oneof));
    assert!(!command.contains_key(&15));
    let context = message_fields(&texts, &enums, "ExecutionSecurityContextV1");
    assert!(context.get(&15).is_some_and(|field| field.repeated));
    // A field that begins with the word option is still a field.
    let event = message_fields(&texts, &enums, "NodeEventV1");
    assert!(event.contains_key(&2));
}
