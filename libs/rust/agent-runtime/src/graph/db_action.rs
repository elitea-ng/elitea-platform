//! Admitted DB Action pipeline node (`type: db`) contract, typed parameter
//! binding, dialect-aware SQL admission, frozen snapshot verification, and
//! deterministic identity derivation (T-5E, step 5e-3).
//!
//! This module performs no network I/O and compiles with or without the
//! `toolkit-sql` feature. Live PostgreSQL/MySQL execution with sqlx `.bind()`
//! and `elitea-egress-guard` lives in `toolkits::families::sql::client`.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

use chrono::{DateTime, NaiveDate, Utc};
use elitea_object_ids::{
    ActionRuleId, ApplicationId, ApplicationVersionId, ConfigurationId, ProjectId,
};
use ring::digest;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use thiserror::Error;
use uuid::Uuid;
use zeroize::Zeroizing;

use super::PIPELINE_YAML_BUDGET;
use super::yaml::{valid_graph_id, valid_output_key};
use crate::bounded_yaml;
use crate::canonical;

/// Node YAML schema `$id`.
pub const DB_ACTION_NODE_SCHEMA: &str = "elitea.pipeline.db-node.v1";
/// Start-time frozen snapshot schema version (matches Go `dbaction.SnapshotSchema`).
pub const DB_ACTION_SNAPSHOT_SCHEMA: &str = "elitea.runtime.db-action-snapshot.v1";
/// Admin-authored rule schema version (matches Go `dbaction.RuleSchema`).
pub const DB_ACTION_RULE_SCHEMA: &str = "elitea.runtime.db-action-rule.v1";

/// Named bounds matching T-5E §3.5, Go `pipelinelimits/db_nodes.go`, and Web.
pub const MAX_DB_RAW_NODE_BYTES: usize = 64 * 1_024;
pub const MAX_DB_STATEMENTS: usize = 16;
pub const MAX_DB_STATEMENT_BYTES: usize = 64 * 1_024;
pub const MAX_DB_PARAMS_PER_STATEMENT: usize = 100;
pub const MAX_DB_SCALAR_PARAM_BYTES: usize = 64 * 1_024;
pub const MAX_DB_NUMERIC_BYTES: usize = 1_024;
pub const MAX_DB_NUMERIC_EXPONENT: i32 = 16_383;
pub const MAX_DB_JSON_PARAM_BYTES: usize = 4 * 1_024 * 1_024;
pub const MAX_DB_JSON_PARAM_ELEMENTS: usize = 10_000;
pub const MAX_DB_JSON_PARAM_DEPTH: usize = 32;
pub const MAX_DB_JSON_PARAM_NODES: usize = 256_000;
pub const MAX_DB_INLINE_ROWS: usize = 1_000;
pub const MAX_DB_ARTIFACT_ROWS: usize = 100_000;
pub const MAX_DB_ARTIFACT_BYTES: usize = 32 * 1_024 * 1_024;
pub const MAX_DB_INLINE_OUTPUT_BYTES: usize = 512 * 1_024;
pub const DB_STATEMENT_TIMEOUT_MS: u64 = 30_000;
pub const DB_WRITE_TRANSACTION_TIMEOUT_MS: u64 = 120_000;
pub const DB_LOCK_TIMEOUT_MS: u64 = 5_000;
pub const DB_IDLE_IN_TRANSACTION_TIMEOUT_MS: u64 = 30_000;
pub const DB_CONNECT_TIMEOUT_MS: u64 = 10_000;
pub const MAX_DB_CONNECTIONS_PER_EXECUTION: usize = 4;
pub const MAX_DB_CONNECTIONS_PER_WORKER: usize = 32;
pub const DB_RECONCILE_SESSION_WAIT_MS: u64 = 60_000;
pub const MAX_DB_RULE_NAME_BYTES: usize = 128;
pub const MAX_DB_DATABASE_NAME_BYTES: usize = 128;
pub const MAX_DB_MARKER_TABLE_BYTES: usize = 128;
pub const MAX_DB_RULES_PER_PROJECT: usize = 256;
pub const MAX_DB_INPUT_KEYS: usize = 64;
pub const MAX_DB_SQL_HOST_BYTES: usize = 253;
pub const MAX_DB_SQL_USERNAME_BYTES: usize = 256;
pub const MAX_DB_SQL_PASSWORD_BYTES: usize = 16 * 1_024;
const MAX_DOLLAR_TAG_BYTES: usize = 63;

const CONFIG_DIGEST_DOMAIN: &[u8] = b"elitea.graph.db.config.v1\0";
const STATEMENTS_DIGEST_DOMAIN: &[u8] = b"elitea.db.statements.v1\0";
const PARAMS_DIGEST_DOMAIN: &[u8] = b"elitea.db.params.v1\0";
const ACTIVATION_DOMAIN: &[u8] = b"elitea.graph.db.activation.v1\0";
const EFFECT_V1_DOMAIN: &[u8] = b"elitea.db.effect.v1\0";
const RULE_POLICY_DOMAIN: &[u8] = b"elitea.db.rule.v1\0";
const FROZEN_RULE_BINDING_DOMAIN: &[u8] = b"elitea.runtime.db-frozen-rule.v1\0";

/// Supported SQL dialects (T-5E §6).
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum DbActionDialect {
    Postgres,
    #[serde(rename = "mysql")]
    MySql,
}

impl DbActionDialect {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Postgres => "postgres",
            Self::MySql => "mysql",
        }
    }

    #[must_use]
    pub const fn default_port(self) -> u16 {
        match self {
            Self::Postgres => 5432,
            Self::MySql => 3306,
        }
    }
}

/// Supported DB action execution modes (T-5E §3.1).
#[derive(Clone, Copy, Debug, Default, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum DbActionMode {
    #[default]
    Read,
    Write,
}

impl DbActionMode {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Read => "read",
            Self::Write => "write",
        }
    }
}

/// Supported typed bind parameter types (T-5E §3.1).
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum DbParamType {
    Text,
    Int8,
    Numeric,
    Bool,
    Timestamptz,
    Date,
    Uuid,
    Json,
}

impl DbParamType {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Text => "text",
            Self::Int8 => "int8",
            Self::Numeric => "numeric",
            Self::Bool => "bool",
            Self::Timestamptz => "timestamptz",
            Self::Date => "date",
            Self::Uuid => "uuid",
            Self::Json => "json",
        }
    }
}

/// Result projection modes (T-5E §3.1).
#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum DbResultMode {
    Rows,
    FirstRow,
    Scalar,
    Artifact,
    AffectedCounts,
}

impl DbResultMode {
    #[must_use]
    pub const fn mode_name(self) -> &'static str {
        match self {
            Self::Rows => "rows",
            Self::FirstRow => "first_row",
            Self::Scalar => "scalar",
            Self::Artifact => "artifact",
            Self::AffectedCounts => "affected_counts",
        }
    }
}

/// Safe-field-only structured logging record (never carries SQL, params, rows,
/// host, or credentials).
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct DbActionLogFields<'a> {
    pub rule: &'a str,
    pub rows: u64,
    pub bytes: u64,
    pub duration_ms: u64,
    pub digest: &'a str,
}

/// Closed error vocabulary for DB node execution.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum DbActionError {
    PolicyDenied,
    InvalidInput,
    InvalidConfiguration,
    EgressRefused,
    Authentication,
    Authorization,
    NotFound,
    MarkerTableMissing,
    ResultTooLarge,
    StatementTimeout,
    DependencyUnavailable,
    InvalidResponse,
    UnsupportedType,
    Cancelled,
    UnknownOutcome,
}

impl DbActionError {
    #[must_use]
    pub const fn wire_code(self) -> &'static str {
        match self {
            Self::PolicyDenied => "policy_denied",
            Self::InvalidInput => "invalid_input",
            Self::InvalidConfiguration => "db.configuration.invalid",
            Self::EgressRefused => "db.egress.refused",
            Self::Authentication => "db.authentication.failed",
            Self::Authorization => "db.authorization.failed",
            Self::NotFound => "db.database.not_found",
            Self::MarkerTableMissing => "db.marker_table_missing",
            Self::ResultTooLarge => "db.result_too_large",
            Self::StatementTimeout => "statement_timeout",
            Self::DependencyUnavailable => "db.unavailable",
            Self::InvalidResponse => "db.response.invalid",
            Self::UnsupportedType => "db.column_type.unsupported",
            Self::Cancelled => "db.cancelled",
            Self::UnknownOutcome => "uncertain/reconciliation_required",
        }
    }
}

impl fmt::Display for DbActionError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self {
            Self::PolicyDenied => "the DB action is refused by platform policy",
            Self::InvalidInput => "the DB action input or statement is invalid",
            Self::InvalidConfiguration => "the DB action configuration is invalid",
            Self::EgressRefused => "database egress to the configured address is not allowed",
            Self::Authentication => "database authentication failed",
            Self::Authorization => "the database did not authorize the operation",
            Self::NotFound => "the configured database was not found",
            Self::MarkerTableMissing => {
                "the configured effect marker table does not exist in the target database"
            }
            Self::ResultTooLarge => "the database result exceeds the approved row or byte limit",
            Self::StatementTimeout => "the database statement timed out",
            Self::DependencyUnavailable => "the database is unavailable",
            Self::InvalidResponse => "the database returned an invalid response",
            Self::UnsupportedType => "a database column type is unsupported",
            Self::Cancelled => "the database operation was cancelled",
            Self::UnknownOutcome => {
                "the database write outcome is uncertain and requires reconciliation"
            }
        })
    }
}

impl std::error::Error for DbActionError {}

/// Typed node-definition parsing and admission failure.
#[derive(Debug, Error)]
pub enum DbActionConfigurationError {
    #[error("the DB action node exceeds its size or count bound")]
    ResourceExhausted,
    #[error("the DB action node YAML is malformed")]
    MalformedYaml {
        #[source]
        source: serde_yaml_ng::Error,
    },
    #[error("the DB action node is invalid: {0}")]
    Invalid(&'static str),
}

/// Typed SQL lexical/placeholder admission failure.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum DbSqlLexError {
    Invalid,
    ResourceExhausted,
    MultipleStatements,
    TransactionControl,
    PlaceholderMismatch,
    ReadOnlyViolation,
    DisallowedStatement,
}

/// One typed parameter binding: `{from: state_key, type: DbParamType}`.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct DbParamBinding {
    pub from: String,
    #[serde(rename = "type")]
    pub param_type: DbParamType,
}

/// One frozen SQL statement and its ordered typed parameter bindings.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct DbStatementDefinition {
    pub sql: String,
    pub params: Vec<DbParamBinding>,
}

/// Result projection contract of one DB node.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct DbResultContract {
    pub mode: DbResultMode,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub max_rows: Option<usize>,
}

/// Validated `type: db` node definition (`elitea.pipeline.db-node.v1`).
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct DbActionNodeDefinition {
    id: String,
    operation: String,
    mode: DbActionMode,
    statements: Vec<DbStatementDefinition>,
    result: DbResultContract,
    input_keys: Vec<String>,
    output: Vec<String>,
    transition: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawDbNode {
    id: String,
    #[serde(rename = "type")]
    node_type: String,
    operation: String,
    #[serde(default)]
    mode: DbActionMode,
    statements: Vec<RawDbStatement>,
    result: Option<RawDbResult>,
    #[serde(default)]
    input: Vec<String>,
    output: Vec<String>,
    transition: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawDbStatement {
    sql: String,
    #[serde(default)]
    params: Vec<RawDbParam>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawDbParam {
    from: String,
    #[serde(rename = "type")]
    param_type: DbParamType,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawDbResult {
    mode: DbResultMode,
    max_rows: Option<u64>,
}

impl DbActionNodeDefinition {
    /// Parse and validate one `type: db` node from bounded YAML.
    pub fn from_yaml(yaml: &str) -> Result<Self, DbActionConfigurationError> {
        if yaml.is_empty() || yaml.len() > MAX_DB_RAW_NODE_BYTES {
            return Err(DbActionConfigurationError::ResourceExhausted);
        }
        let value = bounded_yaml::from_str_as_yaml_error::<serde_yaml_ng::Value>(
            yaml,
            PIPELINE_YAML_BUDGET,
        )
        .map_err(|source| DbActionConfigurationError::MalformedYaml { source })?;
        reject_merge_keys(&value)?;
        let raw: RawDbNode = serde_yaml_ng::from_value(value)
            .map_err(|source| DbActionConfigurationError::MalformedYaml { source })?;
        Self::from_raw(raw)
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Keep all T-5E §3.5 DB node admission bounds checked together in one pass."
    )]
    fn from_raw(raw: RawDbNode) -> Result<Self, DbActionConfigurationError> {
        if raw.node_type != "db" {
            return Err(DbActionConfigurationError::Invalid(
                "the DB node type must be 'db'",
            ));
        }
        if !valid_graph_id(&raw.id) {
            return Err(DbActionConfigurationError::Invalid(
                "the DB node ID is malformed",
            ));
        }
        if !valid_rule_name(&raw.operation) {
            return Err(DbActionConfigurationError::Invalid(
                "the DB node operation name is malformed",
            ));
        }
        if raw.output.len() != 1 || !valid_db_output_key(&raw.output[0]) {
            return Err(DbActionConfigurationError::Invalid(
                "the DB node must declare exactly one valid output key",
            ));
        }
        if raw
            .transition
            .as_deref()
            .is_some_and(|target| target != "END" && !valid_graph_id(target))
        {
            return Err(DbActionConfigurationError::Invalid(
                "the DB node transition is malformed",
            ));
        }
        if raw.input.len() > MAX_DB_INPUT_KEYS {
            return Err(DbActionConfigurationError::ResourceExhausted);
        }
        let mut input_set = BTreeSet::new();
        for key in &raw.input {
            if !valid_output_key(key) || !input_set.insert(key.clone()) {
                return Err(DbActionConfigurationError::Invalid(
                    "the DB node input keys must be unique valid state identifiers",
                ));
            }
        }
        if raw.statements.is_empty() {
            return Err(DbActionConfigurationError::Invalid(
                "the DB node must declare at least one statement",
            ));
        }
        match raw.mode {
            DbActionMode::Read if raw.statements.len() != 1 => {
                return Err(DbActionConfigurationError::Invalid(
                    "a read-mode DB node must declare exactly one statement",
                ));
            }
            DbActionMode::Write if raw.statements.len() > MAX_DB_STATEMENTS => {
                return Err(DbActionConfigurationError::ResourceExhausted);
            }
            _ => {}
        }

        let mut statements = Vec::with_capacity(raw.statements.len());
        for stmt in raw.statements {
            if stmt.sql.len() > MAX_DB_STATEMENT_BYTES {
                return Err(DbActionConfigurationError::ResourceExhausted);
            }
            if stmt.sql.trim().is_empty()
                || stmt
                    .sql
                    .bytes()
                    .any(|b| b == 0 || (b.is_ascii_control() && !b"\t\n\r".contains(&b)))
            {
                return Err(DbActionConfigurationError::Invalid(
                    "the DB statement SQL is empty or contains disallowed control characters",
                ));
            }
            if stmt.params.len() > MAX_DB_PARAMS_PER_STATEMENT {
                return Err(DbActionConfigurationError::ResourceExhausted);
            }
            let mut params = Vec::with_capacity(stmt.params.len());
            for param in stmt.params {
                if !valid_output_key(&param.from) {
                    return Err(DbActionConfigurationError::Invalid(
                        "every DB parameter 'from' must be a valid state identifier",
                    ));
                }
                input_set.insert(param.from.clone());
                params.push(DbParamBinding {
                    from: param.from,
                    param_type: param.param_type,
                });
            }
            statements.push(DbStatementDefinition {
                sql: stmt.sql,
                params,
            });
        }

        let result = parse_result_contract(raw.mode, raw.result)?;

        Ok(Self {
            id: raw.id,
            operation: raw.operation,
            mode: raw.mode,
            statements,
            result,
            input_keys: input_set.into_iter().collect(),
            output: raw.output,
            transition: raw.transition,
        })
    }

    #[must_use]
    pub fn id(&self) -> &str {
        &self.id
    }

    #[must_use]
    pub fn operation(&self) -> &str {
        &self.operation
    }

    #[must_use]
    pub const fn mode(&self) -> DbActionMode {
        self.mode
    }

    #[must_use]
    pub fn statements(&self) -> &[DbStatementDefinition] {
        &self.statements
    }

    #[must_use]
    pub const fn result(&self) -> &DbResultContract {
        &self.result
    }

    #[must_use]
    pub fn input_keys(&self) -> &[String] {
        &self.input_keys
    }

    #[must_use]
    pub fn output_keys(&self) -> &[String] {
        &self.output
    }

    #[must_use]
    pub fn output_key(&self) -> &str {
        &self.output[0]
    }

    #[must_use]
    pub fn transition(&self) -> Option<&str> {
        self.transition.as_deref()
    }

    /// Validate every statement in this node against the resolved rule's dialect
    /// and mode.
    pub fn validate_against_dialect(
        &self,
        dialect: DbActionDialect,
        rule_mode: DbActionMode,
    ) -> Result<(), DbActionError> {
        if self.mode == DbActionMode::Write && rule_mode != DbActionMode::Write {
            return Err(DbActionError::PolicyDenied);
        }
        for stmt in &self.statements {
            admit_db_statement(&stmt.sql, dialect, self.mode, stmt.params.len()).map_err(
                |error| match error {
                    DbSqlLexError::ReadOnlyViolation | DbSqlLexError::DisallowedStatement => {
                        DbActionError::PolicyDenied
                    }
                    DbSqlLexError::ResourceExhausted
                    | DbSqlLexError::Invalid
                    | DbSqlLexError::MultipleStatements
                    | DbSqlLexError::TransactionControl
                    | DbSqlLexError::PlaceholderMismatch => DbActionError::InvalidInput,
                },
            )?;
        }
        Ok(())
    }

    /// Canonical statements digest (`elitea.db.statements.v1\0`).
    #[must_use]
    pub fn statements_digest(&self) -> [u8; 32] {
        let mut ctx = digest::Context::new(&digest::SHA256);
        ctx.update(STATEMENTS_DIGEST_DOMAIN);
        let wire = canonical::to_vec(&serde_json::json!({
            "operation": self.operation,
            "mode": self.mode,
            "statements": self.statements,
            "result": self.result,
        }))
        .unwrap_or_default();
        ctx.update(&(wire.len() as u64).to_be_bytes());
        ctx.update(&wire);
        finish_sha256(ctx)
    }

    /// Deterministic configuration digest (`elitea.graph.db.config.v1\0`).
    #[must_use]
    pub fn config_digest(&self) -> [u8; 32] {
        let mut ctx = digest::Context::new(&digest::SHA256);
        ctx.update(CONFIG_DIGEST_DOMAIN);
        let wire = canonical::to_vec(&serde_json::json!({
            "id": self.id,
            "operation": self.operation,
            "mode": self.mode,
            "statements": self.statements,
            "result": self.result,
            "input": self.input_keys,
            "output": self.output,
            "transition": self.transition,
        }))
        .unwrap_or_default();
        ctx.update(&(wire.len() as u64).to_be_bytes());
        ctx.update(&wire);
        finish_sha256(ctx)
    }

    /// Resolve and strictly type-check every parameter binding across all
    /// statements from checkpointed pipeline state.
    pub fn resolve_bound_params(
        &self,
        state: &BTreeMap<String, Value>,
    ) -> Result<Vec<Vec<BoundDbParam>>, DbActionError> {
        let mut out = Vec::with_capacity(self.statements.len());
        for stmt in &self.statements {
            let mut bound = Vec::with_capacity(stmt.params.len());
            for param in &stmt.params {
                let raw = state.get(&param.from).ok_or(DbActionError::InvalidInput)?;
                bound.push(bind_param_value(param.param_type, raw)?);
            }
            out.push(bound);
        }
        Ok(out)
    }
}

/// Strictly typed, bound parameter value. Never interpolated into SQL text.
#[derive(Clone, Debug, Eq, PartialEq)]
pub enum BoundDbParam {
    Text(Option<String>),
    Int8(Option<i64>),
    /// Exact decimal text validated without floating-point coercion.
    Numeric(Option<String>),
    Bool(Option<bool>),
    Timestamptz(Option<DateTime<Utc>>),
    Date(Option<NaiveDate>),
    Uuid(Option<Uuid>),
    Json(Option<Value>),
}

impl BoundDbParam {
    fn encode_for_digest(&self, ctx: &mut digest::Context) {
        let (tag, payload): (&[u8], Vec<u8>) = match self {
            Self::Text(None) => (b"text:null", Vec::new()),
            Self::Text(Some(v)) => (b"text:some", v.as_bytes().to_vec()),
            Self::Int8(None) => (b"int8:null", Vec::new()),
            Self::Int8(Some(v)) => (b"int8:some", v.to_be_bytes().to_vec()),
            Self::Numeric(None) => (b"numeric:null", Vec::new()),
            Self::Numeric(Some(v)) => (b"numeric:some", v.as_bytes().to_vec()),
            Self::Bool(None) => (b"bool:null", Vec::new()),
            Self::Bool(Some(v)) => (b"bool:some", vec![u8::from(*v)]),
            Self::Timestamptz(None) => (b"timestamptz:null", Vec::new()),
            Self::Timestamptz(Some(v)) => (
                b"timestamptz:some",
                v.to_rfc3339_opts(chrono::SecondsFormat::Nanos, true)
                    .into_bytes(),
            ),
            Self::Date(None) => (b"date:null", Vec::new()),
            Self::Date(Some(v)) => (b"date:some", v.format("%Y-%m-%d").to_string().into_bytes()),
            Self::Uuid(None) => (b"uuid:null", Vec::new()),
            Self::Uuid(Some(v)) => (b"uuid:some", v.as_bytes().to_vec()),
            Self::Json(None) => (b"json:null", Vec::new()),
            Self::Json(Some(v)) => (b"json:some", canonical::to_vec(v).unwrap_or_default()),
        };
        ctx.update(&(tag.len() as u64).to_be_bytes());
        ctx.update(tag);
        ctx.update(&(payload.len() as u64).to_be_bytes());
        ctx.update(&payload);
    }
}

/// Compute the canonical digest of all bound parameters across all statements.
#[must_use]
pub fn params_digest(bound: &[Vec<BoundDbParam>]) -> [u8; 32] {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(PARAMS_DIGEST_DOMAIN);
    ctx.update(&(bound.len() as u64).to_be_bytes());
    for stmt_params in bound {
        ctx.update(&(stmt_params.len() as u64).to_be_bytes());
        for param in stmt_params {
            param.encode_for_digest(&mut ctx);
        }
    }
    finish_sha256(ctx)
}

/// Compute deterministic activation id for one DB node visit (64-char lowercase hex).
#[must_use]
pub fn db_activation_id(
    thread_id: &str,
    node_id: &str,
    step: u64,
    binding_digest: &[u8; 32],
) -> String {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(ACTIVATION_DOMAIN);
    for part in [thread_id.as_bytes(), node_id.as_bytes()] {
        ctx.update(&(part.len() as u64).to_be_bytes());
        ctx.update(part);
    }
    ctx.update(&step.to_be_bytes());
    ctx.update(binding_digest);
    encode_hex(&finish_sha256(ctx))
}

/// Compute deterministic `effect_id = H(execution, generation, activation,
/// statements_digest, params_digest)` (T-5E §3.3).
#[must_use]
pub fn db_effect_id(
    execution_id: &str,
    generation: u64,
    activation_id: &str,
    statements_digest: &[u8; 32],
    params_digest: &[u8; 32],
) -> [u8; 32] {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(EFFECT_V1_DOMAIN);
    ctx.update(&(execution_id.len() as u64).to_be_bytes());
    ctx.update(execution_id.as_bytes());
    ctx.update(&generation.to_be_bytes());
    ctx.update(&(activation_id.len() as u64).to_be_bytes());
    ctx.update(activation_id.as_bytes());
    ctx.update(statements_digest);
    ctx.update(params_digest);
    finish_sha256(ctx)
}

#[must_use]
pub fn db_effect_id_hex(effect_id: &[u8; 32]) -> String {
    encode_hex(effect_id)
}

/// Bind one JSON state value to a typed DB parameter without silent coercion.
pub fn bind_param_value(
    param_type: DbParamType,
    raw: &Value,
) -> Result<BoundDbParam, DbActionError> {
    if raw.is_null() {
        return Ok(match param_type {
            DbParamType::Text => BoundDbParam::Text(None),
            DbParamType::Int8 => BoundDbParam::Int8(None),
            DbParamType::Numeric => BoundDbParam::Numeric(None),
            DbParamType::Bool => BoundDbParam::Bool(None),
            DbParamType::Timestamptz => BoundDbParam::Timestamptz(None),
            DbParamType::Date => BoundDbParam::Date(None),
            DbParamType::Uuid => BoundDbParam::Uuid(None),
            DbParamType::Json => BoundDbParam::Json(None),
        });
    }
    match param_type {
        DbParamType::Text => {
            let text = raw.as_str().ok_or(DbActionError::InvalidInput)?;
            if text.len() > MAX_DB_SCALAR_PARAM_BYTES || text.contains('\0') {
                return Err(DbActionError::InvalidInput);
            }
            Ok(BoundDbParam::Text(Some(text.to_owned())))
        }
        DbParamType::Int8 => {
            let n = raw.as_i64().ok_or(DbActionError::InvalidInput)?;
            Ok(BoundDbParam::Int8(Some(n)))
        }
        DbParamType::Numeric => {
            let text = match raw {
                Value::String(s) => s.as_str().to_owned(),
                Value::Number(n) => {
                    // Accept exact integers only; refuse floats so numeric exactness
                    // to the cent is never lost through f64.
                    if let Some(i) = n.as_i64() {
                        i.to_string()
                    } else if let Some(u) = n.as_u64() {
                        u.to_string()
                    } else {
                        return Err(DbActionError::InvalidInput);
                    }
                }
                _ => return Err(DbActionError::InvalidInput),
            };
            validate_exact_decimal(&text)?;
            Ok(BoundDbParam::Numeric(Some(text)))
        }
        DbParamType::Bool => {
            let b = raw.as_bool().ok_or(DbActionError::InvalidInput)?;
            Ok(BoundDbParam::Bool(Some(b)))
        }
        DbParamType::Timestamptz => {
            let text = raw.as_str().ok_or(DbActionError::InvalidInput)?;
            if text.len() > 64 {
                return Err(DbActionError::InvalidInput);
            }
            let parsed = DateTime::parse_from_rfc3339(text)
                .map_err(|_| DbActionError::InvalidInput)?
                .with_timezone(&Utc);
            Ok(BoundDbParam::Timestamptz(Some(parsed)))
        }
        DbParamType::Date => {
            let text = raw.as_str().ok_or(DbActionError::InvalidInput)?;
            if text.len() != 10 {
                return Err(DbActionError::InvalidInput);
            }
            let parsed = NaiveDate::parse_from_str(text, "%Y-%m-%d")
                .map_err(|_| DbActionError::InvalidInput)?;
            Ok(BoundDbParam::Date(Some(parsed)))
        }
        DbParamType::Uuid => {
            let text = raw.as_str().ok_or(DbActionError::InvalidInput)?;
            if text.len() > 64 {
                return Err(DbActionError::InvalidInput);
            }
            let parsed = Uuid::parse_str(text).map_err(|_| DbActionError::InvalidInput)?;
            Ok(BoundDbParam::Uuid(Some(parsed)))
        }
        DbParamType::Json => {
            let parsed = match raw {
                Value::String(s) => {
                    if s.len() > MAX_DB_JSON_PARAM_BYTES || s.contains('\0') {
                        return Err(DbActionError::InvalidInput);
                    }
                    serde_json::from_str::<Value>(s).map_err(|_| DbActionError::InvalidInput)?
                }
                other => other.clone(),
            };
            validate_json_param(&parsed)?;
            Ok(BoundDbParam::Json(Some(parsed)))
        }
    }
}

/// Exact decimal grammar: `[+-]?(\d+(\.\d+)?|\.\d+)([eE][+-]?\d+)?` (bounded to
/// `MAX_DB_NUMERIC_BYTES` and exponent magnitude `<= MAX_DB_NUMERIC_EXPONENT`,
/// no whitespace, no NaN/Inf).
fn validate_exact_decimal(text: &str) -> Result<(), DbActionError> {
    if text.is_empty() || text.len() > MAX_DB_NUMERIC_BYTES {
        return Err(DbActionError::InvalidInput);
    }
    let bytes = text.as_bytes();
    let mut i = 0;
    if matches!(bytes.get(i), Some(b'+' | b'-')) {
        i += 1;
    }
    let int_start = i;
    while bytes.get(i).is_some_and(u8::is_ascii_digit) {
        i += 1;
    }
    let has_int = i > int_start;
    let mut has_frac = false;
    if bytes.get(i) == Some(&b'.') {
        i += 1;
        let frac_start = i;
        while bytes.get(i).is_some_and(u8::is_ascii_digit) {
            i += 1;
        }
        has_frac = i > frac_start;
        if !has_frac {
            return Err(DbActionError::InvalidInput);
        }
    }
    if !has_int && !has_frac {
        return Err(DbActionError::InvalidInput);
    }
    if matches!(bytes.get(i), Some(b'e' | b'E')) {
        i += 1;
        if matches!(bytes.get(i), Some(b'+' | b'-')) {
            i += 1;
        }
        let exp_start = i;
        let mut exp_magnitude = 0_i32;
        while let Some(&digit) = bytes.get(i).filter(|b| b.is_ascii_digit()) {
            exp_magnitude = exp_magnitude
                .checked_mul(10)
                .and_then(|v| v.checked_add(i32::from(digit - b'0')))
                .ok_or(DbActionError::InvalidInput)?;
            if exp_magnitude > MAX_DB_NUMERIC_EXPONENT {
                return Err(DbActionError::InvalidInput);
            }
            i += 1;
        }
        if i == exp_start {
            return Err(DbActionError::InvalidInput);
        }
    }
    if i != bytes.len() {
        return Err(DbActionError::InvalidInput);
    }
    Ok(())
}

fn validate_json_param(value: &Value) -> Result<(), DbActionError> {
    if let Value::Array(items) = value
        && items.len() > MAX_DB_JSON_PARAM_ELEMENTS
    {
        return Err(DbActionError::InvalidInput);
    }
    let mut nodes = 0usize;
    validate_json_shape(value, 0, &mut nodes)?;
    let encoded = serde_json::to_vec(value).map_err(|_| DbActionError::InvalidInput)?;
    if encoded.len() > MAX_DB_JSON_PARAM_BYTES {
        return Err(DbActionError::InvalidInput);
    }
    Ok(())
}

fn validate_json_shape(
    value: &Value,
    depth: usize,
    nodes: &mut usize,
) -> Result<(), DbActionError> {
    if depth > MAX_DB_JSON_PARAM_DEPTH {
        return Err(DbActionError::InvalidInput);
    }
    *nodes = nodes.checked_add(1).ok_or(DbActionError::InvalidInput)?;
    if *nodes > MAX_DB_JSON_PARAM_NODES {
        return Err(DbActionError::InvalidInput);
    }
    match value {
        Value::String(s) if s.contains('\0') => Err(DbActionError::InvalidInput),
        Value::Array(items) => {
            for item in items {
                validate_json_shape(item, depth + 1, nodes)?;
            }
            Ok(())
        }
        Value::Object(map) => {
            for (k, v) in map {
                if k.contains('\0') {
                    return Err(DbActionError::InvalidInput);
                }
                validate_json_shape(v, depth + 1, nodes)?;
            }
            Ok(())
        }
        _ => Ok(()),
    }
}

/// Dialect-aware single-statement SQL lexical admission for DB nodes:
/// - enforces `<= 64 KiB`, single statement, no NUL/control chars, no `/*!`/`/*+`
/// - refuses explicit transaction/session control
/// - counts placeholders outside quotes/comments/dollar-quotes:
///   - Postgres: `$1..$n` distinct set must equal `1..=param_count`
///   - MySQL: `?` total count must equal `param_count`
/// - in `read` mode, refuses DML/DDL early (safety net; real authority is
///   `BEGIN READ ONLY` / `START TRANSACTION READ ONLY`)
pub fn admit_db_statement(
    sql: &str,
    dialect: DbActionDialect,
    mode: DbActionMode,
    param_count: usize,
) -> Result<(), DbSqlLexError> {
    admit_db_statement_with_options(sql, dialect, mode, param_count, true)
}

/// Internal helper that also supports the test-only read-only lexer bypass seam
/// (T-5E §5: prove the database's `READ ONLY` transaction rejects DML even when
/// classification is bypassed).
pub fn admit_db_statement_with_options(
    sql: &str,
    dialect: DbActionDialect,
    mode: DbActionMode,
    param_count: usize,
    enforce_read_only_lex: bool,
) -> Result<(), DbSqlLexError> {
    if sql.len() > MAX_DB_STATEMENT_BYTES {
        return Err(DbSqlLexError::ResourceExhausted);
    }
    if sql.is_empty()
        || sql
            .bytes()
            .any(|b| b == 0 || (b.is_ascii_control() && !b"\t\n\r".contains(&b)))
    {
        return Err(DbSqlLexError::Invalid);
    }

    let bytes = sql.as_bytes();
    let mut cursor = 0usize;
    let mut has_token = false;
    let mut terminal_semicolon = false;
    let mut first_keyword: Option<String> = None;
    let mut prev_was_dot = false;
    let mut prev_keyword: Option<String> = None;
    let mut pg_indices: BTreeSet<usize> = BTreeSet::new();
    let mut mysql_placeholders = 0usize;
    let mut read_only_violation = false;
    let mut write_forbidden_violation = false;

    while cursor < bytes.len() {
        let byte = bytes[cursor];
        if byte.is_ascii_whitespace() {
            cursor += 1;
            continue;
        }
        if starts_with(bytes, cursor, b"--") {
            cursor = skip_line_comment(bytes, cursor + 2);
            continue;
        }
        if dialect == DbActionDialect::MySql && byte == b'#' {
            cursor = skip_line_comment(bytes, cursor + 1);
            continue;
        }
        if starts_with(bytes, cursor, b"/*") {
            if bytes
                .get(cursor + 2)
                .is_some_and(|next| matches!(next, b'!' | b'+'))
            {
                return Err(DbSqlLexError::Invalid);
            }
            cursor = skip_block_comment(bytes, cursor + 2, dialect)?;
            continue;
        }
        if terminal_semicolon {
            return Err(DbSqlLexError::MultipleStatements);
        }
        if byte == b';' {
            if !has_token {
                return Err(DbSqlLexError::Invalid);
            }
            terminal_semicolon = true;
            cursor += 1;
            continue;
        }
        if dialect == DbActionDialect::Postgres
            && matches!(byte, b'e' | b'E')
            && bytes.get(cursor + 1) == Some(&b'\'')
        {
            cursor = skip_quoted(bytes, cursor + 2, b'\'', BackslashMode::Escape)?;
            has_token = true;
            prev_was_dot = false;
            prev_keyword = None;
            continue;
        }
        if dialect == DbActionDialect::Postgres
            && matches!(byte, b'u' | b'U')
            && bytes.get(cursor + 1) == Some(&b'&')
            && bytes.get(cursor + 2) == Some(&b'"')
        {
            cursor = skip_quoted(bytes, cursor + 3, b'"', BackslashMode::Literal)?;
            has_token = true;
            prev_was_dot = false;
            prev_keyword = None;
            continue;
        }
        if byte == b'\'' {
            let backslash = if dialect == DbActionDialect::MySql {
                BackslashMode::Escape
            } else {
                BackslashMode::Literal
            };
            cursor = skip_quoted(bytes, cursor + 1, b'\'', backslash)?;
            has_token = true;
            prev_was_dot = false;
            prev_keyword = None;
            continue;
        }
        if byte == b'"' {
            let backslash = if dialect == DbActionDialect::MySql {
                BackslashMode::Escape
            } else {
                BackslashMode::Literal
            };
            cursor = skip_quoted(bytes, cursor + 1, b'"', backslash)?;
            has_token = true;
            prev_was_dot = false;
            prev_keyword = None;
            continue;
        }
        if dialect == DbActionDialect::MySql && byte == b'`' {
            cursor = skip_quoted(bytes, cursor + 1, b'`', BackslashMode::Literal)?;
            has_token = true;
            prev_was_dot = false;
            prev_keyword = None;
            continue;
        }
        if dialect == DbActionDialect::Postgres && byte == b'$' {
            if let Some((delimiter, next)) = dollar_delimiter(bytes, cursor)? {
                cursor = skip_dollar_quoted(bytes, next, delimiter)?;
                has_token = true;
                prev_was_dot = false;
                prev_keyword = None;
                continue;
            }
            if bytes.get(cursor + 1).is_some_and(u8::is_ascii_digit) {
                let start = cursor + 1;
                let mut end = start;
                while bytes.get(end).is_some_and(u8::is_ascii_digit) {
                    end += 1;
                }
                if bytes.get(end).is_some_and(|b| is_identifier_continue(*b)) {
                    return Err(DbSqlLexError::Invalid);
                }
                let index = sql[start..end]
                    .parse::<usize>()
                    .map_err(|_| DbSqlLexError::Invalid)?;
                if index == 0 || index > MAX_DB_PARAMS_PER_STATEMENT {
                    return Err(DbSqlLexError::PlaceholderMismatch);
                }
                pg_indices.insert(index);
                cursor = end;
                has_token = true;
                prev_was_dot = false;
                prev_keyword = None;
                continue;
            }
        }
        if dialect == DbActionDialect::MySql && byte == b'?' {
            mysql_placeholders = mysql_placeholders
                .checked_add(1)
                .ok_or(DbSqlLexError::ResourceExhausted)?;
            cursor += 1;
            has_token = true;
            prev_was_dot = false;
            prev_keyword = None;
            continue;
        }
        if is_identifier_start(byte) {
            let start = cursor;
            cursor += 1;
            while cursor < bytes.len() && is_identifier_continue(bytes[cursor]) {
                cursor += 1;
            }
            let lower = sql[start..cursor].to_ascii_lowercase();
            if first_keyword.is_none() {
                first_keyword = Some(lower.clone());
            }
            if !prev_was_dot {
                if mode == DbActionMode::Read && enforce_read_only_lex {
                    if is_dml_or_ddl_keyword(&lower)
                        && (lower == "call" || !next_non_ws_is(bytes, cursor, b'('))
                    {
                        read_only_violation = true;
                    }
                    if prev_keyword.as_deref() == Some("for")
                        && matches!(lower.as_str(), "update" | "share" | "no" | "key")
                    {
                        read_only_violation = true;
                    }
                    if prev_keyword.as_deref() == Some("into")
                        && matches!(lower.as_str(), "outfile" | "dumpfile")
                    {
                        read_only_violation = true;
                    }
                } else if mode == DbActionMode::Write {
                    if is_write_forbidden_keyword(&lower)
                        && (lower == "call" || !next_non_ws_is(bytes, cursor, b'('))
                    {
                        write_forbidden_violation = true;
                    }
                    if prev_keyword.as_deref() == Some("into")
                        && matches!(lower.as_str(), "outfile" | "dumpfile")
                    {
                        write_forbidden_violation = true;
                    }
                }
            }
            prev_keyword = Some(lower);
            prev_was_dot = false;
            has_token = true;
            continue;
        }

        prev_was_dot = byte == b'.';
        if byte != b'.' {
            prev_keyword = None;
        }
        has_token = true;
        cursor += 1;
    }

    if !has_token {
        return Err(DbSqlLexError::Invalid);
    }
    let Some(first) = first_keyword.as_deref() else {
        return Err(DbSqlLexError::Invalid);
    };
    if is_transaction_or_session_control(first) {
        return Err(DbSqlLexError::TransactionControl);
    }
    if mode == DbActionMode::Read
        && enforce_read_only_lex
        && (read_only_violation || !matches!(first, "select" | "with" | "values" | "table"))
    {
        return Err(DbSqlLexError::ReadOnlyViolation);
    }
    if mode == DbActionMode::Write
        && (write_forbidden_violation
            || !matches!(
                first,
                "insert" | "update" | "delete" | "merge" | "replace" | "with"
            ))
    {
        return Err(DbSqlLexError::DisallowedStatement);
    }
    match dialect {
        DbActionDialect::Postgres => {
            if pg_indices.len() != param_count {
                return Err(DbSqlLexError::PlaceholderMismatch);
            }
            for expected in 1..=param_count {
                if !pg_indices.contains(&expected) {
                    return Err(DbSqlLexError::PlaceholderMismatch);
                }
            }
        }
        DbActionDialect::MySql => {
            if mysql_placeholders != param_count {
                return Err(DbSqlLexError::PlaceholderMismatch);
            }
        }
    }
    Ok(())
}

/// Start-time frozen DB action snapshot (`elitea.runtime.db-action-snapshot.v1`),
/// materialized for the claimed Worker by Main's `CurrentConfigurationsMaterializer`.
#[derive(Clone)]
pub struct DbActionFrozenSnapshotV1 {
    project_id: ProjectId,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    rules: BTreeMap<String, DbActionFrozenRuleV1>,
}

impl fmt::Debug for DbActionFrozenSnapshotV1 {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("DbActionFrozenSnapshotV1")
            .field("project_id", &self.project_id)
            .field("application_id", &self.application_id)
            .field("version_id", &self.version_id)
            .field("rule_count", &self.rules.len())
            .finish()
    }
}

/// One verified, claim-materialized DB action rule. Password is stored in
/// `Zeroizing<String>` and redacted in `Debug`.
#[derive(Clone)]
pub struct DbActionFrozenRuleV1 {
    name: String,
    rule_id: ActionRuleId,
    revision: i64,
    dialect: DbActionDialect,
    database_name: String,
    mode: DbActionMode,
    marker_table: Option<String>,
    configuration_id: ConfigurationId,
    host: String,
    port: u16,
    username: String,
    password: Zeroizing<String>,
    policy_digest: String,
    binding_digest: String,
}

impl fmt::Debug for DbActionFrozenRuleV1 {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("DbActionFrozenRuleV1")
            .field("name", &self.name)
            .field("rule_id", &self.rule_id)
            .field("revision", &self.revision)
            .field("dialect", &self.dialect)
            .field("mode", &self.mode)
            .field("password", &"[REDACTED]")
            .finish_non_exhaustive()
    }
}

impl DbActionFrozenRuleV1 {
    #[must_use]
    pub fn name(&self) -> &str {
        &self.name
    }

    #[must_use]
    pub const fn rule_id(&self) -> ActionRuleId {
        self.rule_id
    }

    #[must_use]
    pub const fn revision(&self) -> i64 {
        self.revision
    }

    #[must_use]
    pub const fn dialect(&self) -> DbActionDialect {
        self.dialect
    }

    #[must_use]
    pub fn database_name(&self) -> &str {
        &self.database_name
    }

    #[must_use]
    pub const fn mode(&self) -> DbActionMode {
        self.mode
    }

    #[must_use]
    pub fn marker_table(&self) -> Option<&str> {
        self.marker_table.as_deref()
    }

    #[must_use]
    pub const fn configuration_id(&self) -> ConfigurationId {
        self.configuration_id
    }

    #[must_use]
    pub fn host(&self) -> &str {
        &self.host
    }

    #[must_use]
    pub const fn port(&self) -> u16 {
        self.port
    }

    #[must_use]
    pub fn username(&self) -> &str {
        &self.username
    }

    #[must_use]
    pub fn password(&self) -> &str {
        &self.password
    }

    #[must_use]
    pub fn policy_digest(&self) -> &str {
        &self.policy_digest
    }

    #[must_use]
    pub fn binding_digest(&self) -> &str {
        &self.binding_digest
    }

    #[must_use]
    pub fn binding_digest_bytes(&self) -> Option<[u8; 32]> {
        decode_hex_32(&self.binding_digest)
    }

    /// Build a `sql_configuration` settings map compatible with
    /// `SqlToolkitConfig::parse`.
    #[must_use]
    pub fn to_sql_toolkit_settings(&self) -> Map<String, Value> {
        let mut sql_cfg = Map::new();
        sql_cfg.insert("host".to_owned(), Value::String(self.host.clone()));
        sql_cfg.insert("port".to_owned(), Value::Number(self.port.into()));
        sql_cfg.insert("username".to_owned(), Value::String(self.username.clone()));
        sql_cfg.insert(
            "password".to_owned(),
            Value::String((*self.password).clone()),
        );
        let mut root = Map::new();
        root.insert(
            "dialect".to_owned(),
            Value::String(self.dialect.as_str().to_owned()),
        );
        root.insert(
            "database_name".to_owned(),
            Value::String(self.database_name.clone()),
        );
        root.insert("sql_configuration".to_owned(), Value::Object(sql_cfg));
        root
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawFrozenSnapshot {
    schema_version: String,
    project_id: ProjectId,
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    rules: Vec<RawFrozenRule>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawFrozenRule {
    name: String,
    rule_id: ActionRuleId,
    revision: i64,
    dialect: DbActionDialect,
    database_name: String,
    mode: DbActionMode,
    #[serde(default)]
    marker_table: Option<String>,
    configuration_id: ConfigurationId,
    sql_configuration: Map<String, Value>,
    policy_digest: String,
    binding_digest: String,
}

impl DbActionFrozenSnapshotV1 {
    /// Strictly parse and cryptographically verify `db_action_snapshot`
    /// (`PolicyDigest` and `BindingDigest` match Go `dbaction/snapshot.go`).
    pub fn from_value(value: &Value) -> Result<Self, DbActionError> {
        let raw: RawFrozenSnapshot =
            serde_json::from_value(value.clone()).map_err(|_| DbActionError::PolicyDenied)?;
        if raw.schema_version != DB_ACTION_SNAPSHOT_SCHEMA
            || !raw.project_id.is_valid()
            || !raw.application_id.is_valid()
            || !raw.version_id.is_valid()
            || raw.rules.is_empty()
            || raw.rules.len() > MAX_DB_RULES_PER_PROJECT
        {
            return Err(DbActionError::PolicyDenied);
        }

        let mut rules = BTreeMap::new();
        for rule in raw.rules {
            if !valid_rule_name(&rule.name)
                || !rule.rule_id.is_valid()
                || rule.revision <= 0
                || !rule.configuration_id.is_valid()
                || !valid_database_name(&rule.database_name)
                || !valid_hex_64(&rule.policy_digest)
                || !valid_hex_64(&rule.binding_digest)
                || rules.contains_key(&rule.name)
            {
                return Err(DbActionError::PolicyDenied);
            }
            let marker_table = match (rule.mode, rule.marker_table.as_deref()) {
                (DbActionMode::Read, None | Some("")) => None,
                (DbActionMode::Write, Some(table)) if valid_marker_table(table) => {
                    Some(table.to_owned())
                }
                (DbActionMode::Read, Some(_)) | (DbActionMode::Write, _) => {
                    return Err(DbActionError::PolicyDenied);
                }
            };
            let expected_policy = compute_rule_policy_digest(
                rule.rule_id,
                raw.project_id,
                rule.revision,
                &rule.name,
                rule.configuration_id,
                rule.dialect,
                &rule.database_name,
                rule.mode,
                marker_table.as_deref().unwrap_or(""),
            );
            if rule.policy_digest != expected_policy {
                return Err(DbActionError::PolicyDenied);
            }
            let expected_binding = compute_frozen_rule_binding_digest(
                raw.application_id,
                raw.version_id,
                raw.project_id,
                &rule.name,
                rule.rule_id,
                rule.revision,
                &rule.policy_digest,
                rule.configuration_id,
            );
            if rule.binding_digest != expected_binding {
                return Err(DbActionError::PolicyDenied);
            }
            let (host, port, username, password) =
                parse_materialized_sql_config(rule.dialect, &rule.sql_configuration)?;
            rules.insert(
                rule.name.clone(),
                DbActionFrozenRuleV1 {
                    name: rule.name,
                    rule_id: rule.rule_id,
                    revision: rule.revision,
                    dialect: rule.dialect,
                    database_name: rule.database_name,
                    mode: rule.mode,
                    marker_table,
                    configuration_id: rule.configuration_id,
                    host,
                    port,
                    username,
                    password,
                    policy_digest: rule.policy_digest,
                    binding_digest: rule.binding_digest,
                },
            );
        }

        Ok(Self {
            project_id: raw.project_id,
            application_id: raw.application_id,
            version_id: raw.version_id,
            rules,
        })
    }

    #[must_use]
    pub const fn project_id(&self) -> ProjectId {
        self.project_id
    }

    #[must_use]
    pub const fn application_id(&self) -> ApplicationId {
        self.application_id
    }

    #[must_use]
    pub const fn version_id(&self) -> ApplicationVersionId {
        self.version_id
    }

    #[must_use]
    pub fn rule(&self, name: &str) -> Option<&DbActionFrozenRuleV1> {
        self.rules.get(name)
    }

    /// Verify that this frozen snapshot matches the claimed execution scope
    /// (`project_id`, `application_id`, `version_id`).
    pub fn verify_scope(
        &self,
        project_id: ProjectId,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
    ) -> Result<(), DbActionError> {
        if self.project_id != project_id
            || self.application_id != application_id
            || self.version_id != version_id
        {
            return Err(DbActionError::PolicyDenied);
        }
        Ok(())
    }

    /// Verify a DB node against its frozen rule (existence, mode ceiling,
    /// dialect SQL admission).
    pub fn resolve_for_node(
        &self,
        node: &DbActionNodeDefinition,
    ) -> Result<&DbActionFrozenRuleV1, DbActionError> {
        let rule = self
            .rules
            .get(node.operation())
            .ok_or(DbActionError::PolicyDenied)?;
        node.validate_against_dialect(rule.dialect(), rule.mode())?;
        Ok(rule)
    }

    /// Construct a verified snapshot directly in tests.
    #[cfg(any(test, feature = "test-support"))]
    #[allow(
        clippy::too_many_arguments,
        reason = "Test fixture constructor mirroring all frozen snapshot fields."
    )]
    #[must_use]
    pub fn from_test_rule(
        project_id: ProjectId,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
        name: &str,
        dialect: DbActionDialect,
        database_name: &str,
        mode: DbActionMode,
        marker_table: Option<&str>,
        host: &str,
        port: u16,
        username: &str,
        password: &str,
    ) -> Self {
        let rule_id = ActionRuleId::from_uuid(uuid::Uuid::from_u128(1));
        let revision = 1_i64;
        let configuration_id = ConfigurationId::from_uuid(uuid::Uuid::from_u128(1));
        let policy_digest = compute_rule_policy_digest(
            rule_id,
            project_id,
            revision,
            name,
            configuration_id,
            dialect,
            database_name,
            mode,
            marker_table.unwrap_or(""),
        );
        let binding_digest = compute_frozen_rule_binding_digest(
            application_id,
            version_id,
            project_id,
            name,
            rule_id,
            revision,
            &policy_digest,
            configuration_id,
        );
        let mut rules = BTreeMap::new();
        rules.insert(
            name.to_owned(),
            DbActionFrozenRuleV1 {
                name: name.to_owned(),
                rule_id,
                revision,
                dialect,
                database_name: database_name.to_owned(),
                mode,
                marker_table: marker_table.map(ToOwned::to_owned),
                configuration_id,
                host: host.to_owned(),
                port,
                username: username.to_owned(),
                password: Zeroizing::new(password.to_owned()),
                policy_digest,
                binding_digest,
            },
        );
        Self {
            project_id,
            application_id,
            version_id,
            rules,
        }
    }
}

/// Safe SQL identifier validation for `marker_table` (`table` or `schema.table`).
#[must_use]
pub fn valid_marker_table(value: &str) -> bool {
    if value.is_empty() || value.len() > MAX_DB_MARKER_TABLE_BYTES {
        return false;
    }
    let mut parts = value.split('.');
    let Some(first) = parts.next() else {
        return false;
    };
    if !valid_sql_ident_segment(first) {
        return false;
    }
    match (parts.next(), parts.next()) {
        (None, _) => true,
        (Some(second), None) => valid_sql_ident_segment(second),
        (Some(_), Some(_)) => false,
    }
}

/// Quote a validated `marker_table` identifier for the target dialect.
pub fn quote_marker_table(
    marker_table: &str,
    dialect: DbActionDialect,
) -> Result<String, DbActionError> {
    if !valid_marker_table(marker_table) {
        return Err(DbActionError::PolicyDenied);
    }
    let quote = match dialect {
        DbActionDialect::Postgres => '"',
        DbActionDialect::MySql => '`',
    };
    let quoted = marker_table
        .split('.')
        .map(|part| format!("{quote}{part}{quote}"))
        .collect::<Vec<_>>()
        .join(".");
    Ok(quoted)
}

#[must_use]
pub fn valid_rule_name(name: &str) -> bool {
    if name.is_empty() || name.len() > MAX_DB_RULE_NAME_BYTES {
        return false;
    }
    name.split('.').all(|segment| {
        let mut chars = segment.bytes();
        let Some(first) = chars.next() else {
            return false;
        };
        first.is_ascii_lowercase()
            && chars.all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
    })
}

fn valid_database_name(value: &str) -> bool {
    if value.is_empty() || value.len() > MAX_DB_DATABASE_NAME_BYTES {
        return false;
    }
    let mut bytes = value.bytes();
    let Some(first) = bytes.next() else {
        return false;
    };
    (first.is_ascii_alphanumeric() || first == b'_')
        && bytes.all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'$' | b'-'))
}

fn valid_sql_ident_segment(segment: &str) -> bool {
    if segment.is_empty() || segment.len() > 63 {
        return false;
    }
    let mut bytes = segment.bytes();
    let Some(first) = bytes.next() else {
        return false;
    };
    (first.is_ascii_alphabetic() || first == b'_')
        && bytes.all(|b| b.is_ascii_alphanumeric() || b == b'_')
}

fn valid_db_output_key(key: &str) -> bool {
    valid_output_key(key)
        && !matches!(
            key,
            "input"
                | "messages"
                | "output"
                | "result"
                | "router_output"
                | "elitea_response"
                | "printer_output"
                | "state_types"
                | "context_info"
                | "hitl_decisions"
                | "hitl_interrupt"
                | "parallel_tasks"
                | "_pipeline_blocked"
                | "session_id"
                | "thread_id"
                | "execution_finished"
                | "chat_history"
                | "node_errors"
        )
        && !key.starts_with("__elitea_")
}

fn parse_result_contract(
    mode: DbActionMode,
    raw: Option<RawDbResult>,
) -> Result<DbResultContract, DbActionConfigurationError> {
    let contract = match raw {
        None => match mode {
            DbActionMode::Read => DbResultContract {
                mode: DbResultMode::Rows,
                max_rows: None,
            },
            DbActionMode::Write => DbResultContract {
                mode: DbResultMode::AffectedCounts,
                max_rows: None,
            },
        },
        Some(r) => {
            let max_rows = match r.max_rows {
                None => None,
                Some(n) => Some(usize::try_from(n).map_err(|_| {
                    DbActionConfigurationError::Invalid("result.max_rows is out of bounds")
                })?),
            };
            DbResultContract {
                mode: r.mode,
                max_rows,
            }
        }
    };
    match (mode, contract.mode) {
        (DbActionMode::Read, DbResultMode::Rows) => {
            if contract
                .max_rows
                .is_some_and(|n| n == 0 || n > MAX_DB_INLINE_ROWS)
            {
                return Err(DbActionConfigurationError::ResourceExhausted);
            }
        }
        (DbActionMode::Read, DbResultMode::Artifact) => {
            return Err(DbActionConfigurationError::Invalid(
                "read-mode result.mode 'artifact' is not supported yet; use rows, first_row, or scalar",
            ));
        }
        (DbActionMode::Read, DbResultMode::FirstRow | DbResultMode::Scalar) => {
            if contract.max_rows.is_some() {
                return Err(DbActionConfigurationError::Invalid(
                    "result.max_rows is only permitted for 'rows' result mode",
                ));
            }
        }
        (DbActionMode::Read, DbResultMode::AffectedCounts) => {
            return Err(DbActionConfigurationError::Invalid(
                "read-mode DB nodes cannot use result mode 'affected_counts'",
            ));
        }
        (DbActionMode::Write, DbResultMode::AffectedCounts) => {
            if contract.max_rows.is_some() {
                return Err(DbActionConfigurationError::Invalid(
                    "write-mode DB nodes cannot specify result.max_rows",
                ));
            }
        }
        (DbActionMode::Write, _) => {
            return Err(DbActionConfigurationError::Invalid(
                "write-mode DB nodes must use result mode 'affected_counts'",
            ));
        }
    }
    Ok(contract)
}

fn reject_merge_keys(value: &serde_yaml_ng::Value) -> Result<(), DbActionConfigurationError> {
    match value {
        serde_yaml_ng::Value::Mapping(map) => {
            for (k, v) in map {
                if k.as_str() == Some("<<") {
                    return Err(DbActionConfigurationError::Invalid(
                        "YAML merge keys are not allowed on DB nodes",
                    ));
                }
                reject_merge_keys(v)?;
            }
        }
        serde_yaml_ng::Value::Sequence(items) => {
            for item in items {
                reject_merge_keys(item)?;
            }
        }
        _ => {}
    }
    Ok(())
}

#[allow(
    clippy::too_many_arguments,
    reason = "Matches Go dbaction.Rule.PolicyWire canonical field set."
)]
fn compute_rule_policy_digest(
    rule_id: ActionRuleId,
    project_id: ProjectId,
    revision: i64,
    name: &str,
    configuration_id: ConfigurationId,
    dialect: DbActionDialect,
    database_name: &str,
    mode: DbActionMode,
    marker_table: &str,
) -> String {
    let mut fields = Map::new();
    fields.insert(
        "configuration_id".to_owned(),
        Value::String(configuration_id.to_string()),
    );
    fields.insert(
        "database_name".to_owned(),
        Value::String(database_name.to_owned()),
    );
    fields.insert(
        "dialect".to_owned(),
        Value::String(dialect.as_str().to_owned()),
    );
    fields.insert("enabled".to_owned(), Value::Bool(true));
    fields.insert("id".to_owned(), Value::String(rule_id.to_string()));
    fields.insert(
        "marker_table".to_owned(),
        Value::String(marker_table.to_owned()),
    );
    fields.insert("mode".to_owned(), Value::String(mode.as_str().to_owned()));
    fields.insert("name".to_owned(), Value::String(name.to_owned()));
    fields.insert(
        "project_id".to_owned(),
        Value::String(project_id.to_string()),
    );
    fields.insert("revision".to_owned(), Value::Number(revision.into()));
    fields.insert(
        "schema_version".to_owned(),
        Value::String(DB_ACTION_RULE_SCHEMA.to_owned()),
    );
    let wire = canonical::to_vec(&Value::Object(fields)).unwrap_or_default();
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(RULE_POLICY_DOMAIN);
    ctx.update(&wire);
    encode_hex(&finish_sha256(ctx))
}

#[allow(
    clippy::too_many_arguments,
    reason = "Matches Go dbaction.FrozenRuleBindingDigest exact framing."
)]
fn compute_frozen_rule_binding_digest(
    application_id: ApplicationId,
    version_id: ApplicationVersionId,
    project_id: ProjectId,
    rule_name: &str,
    rule_id: ActionRuleId,
    revision: i64,
    policy_digest: &str,
    configuration_id: ConfigurationId,
) -> String {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(FROZEN_RULE_BINDING_DOMAIN);
    let (application_str, version_str) = (application_id.to_string(), version_id.to_string());
    let project_str = project_id.to_string();
    let rule_id_str = rule_id.to_string();
    let rev_str = revision.to_string();
    let cfg_str = configuration_id.to_string();
    for part in [
        application_str.as_str(),
        version_str.as_str(),
        project_str.as_str(),
        rule_name,
        rule_id_str.as_str(),
        rev_str.as_str(),
        policy_digest,
        cfg_str.as_str(),
    ] {
        ctx.update(&(part.len() as u64).to_be_bytes());
        ctx.update(part.as_bytes());
    }
    encode_hex(&finish_sha256(ctx))
}

fn parse_materialized_sql_config(
    dialect: DbActionDialect,
    cfg: &Map<String, Value>,
) -> Result<(String, u16, String, Zeroizing<String>), DbActionError> {
    if let Some(raw_dialect) = cfg.get("dialect")
        && !raw_dialect.is_null()
    {
        let text = raw_dialect.as_str().ok_or(DbActionError::PolicyDenied)?;
        if text.trim() != dialect.as_str() {
            return Err(DbActionError::PolicyDenied);
        }
    }
    let host = cfg
        .get("host")
        .and_then(Value::as_str)
        .ok_or(DbActionError::PolicyDenied)?;
    if host.is_empty()
        || host.len() > MAX_DB_SQL_HOST_BYTES
        || host != host.trim()
        || host.chars().any(char::is_control)
        || host.contains("{{secret.")
        || !valid_sql_host(host)
    {
        return Err(DbActionError::PolicyDenied);
    }
    let port = match cfg.get("port") {
        None | Some(Value::Null) => dialect.default_port(),
        Some(Value::Number(n)) => {
            let p = n.as_u64().ok_or(DbActionError::PolicyDenied)?;
            u16::try_from(p)
                .ok()
                .filter(|p| *p != 0)
                .ok_or(DbActionError::PolicyDenied)?
        }
        Some(_) => return Err(DbActionError::PolicyDenied),
    };
    let username = cfg
        .get("username")
        .and_then(Value::as_str)
        .ok_or(DbActionError::PolicyDenied)?;
    if username.trim().is_empty()
        || username.len() > MAX_DB_SQL_USERNAME_BYTES
        || username.chars().any(char::is_control)
        || username.contains("{{secret.")
    {
        return Err(DbActionError::PolicyDenied);
    }
    let password = cfg
        .get("password")
        .and_then(Value::as_str)
        .ok_or(DbActionError::PolicyDenied)?;
    if password.is_empty()
        || password.len() > MAX_DB_SQL_PASSWORD_BYTES
        || password.contains('\0')
        || password.contains("{{secret.")
    {
        return Err(DbActionError::PolicyDenied);
    }
    Ok((
        host.to_owned(),
        port,
        username.to_owned(),
        Zeroizing::new(password.to_owned()),
    ))
}

fn valid_sql_host(value: &str) -> bool {
    if value.parse::<std::net::IpAddr>().is_ok() {
        return true;
    }
    if value.is_empty() || value.ends_with('.') {
        return false;
    }
    value.split('.').all(|label| {
        !label.is_empty()
            && label.len() <= 63
            && !label.starts_with('-')
            && !label.ends_with('-')
            && label
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-')
    })
}

fn valid_hex_64(value: &str) -> bool {
    value.len() == 64
        && value
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn decode_hex_32(value: &str) -> Option<[u8; 32]> {
    if !valid_hex_64(value) {
        return None;
    }
    let mut out = [0_u8; 32];
    for (index, byte) in out.iter_mut().enumerate() {
        let pair = value.get(index * 2..index * 2 + 2)?;
        *byte = u8::from_str_radix(pair, 16).ok()?;
    }
    Some(out)
}

fn encode_hex(bytes: &[u8; 32]) -> String {
    use std::fmt::Write;
    let mut out = String::with_capacity(64);
    for byte in bytes {
        let _ = write!(out, "{byte:02x}");
    }
    out
}

fn finish_sha256(ctx: digest::Context) -> [u8; 32] {
    let mut out = [0_u8; 32];
    out.copy_from_slice(ctx.finish().as_ref());
    out
}

// ── SQL lexical helpers (mirrors SQL/lexer.rs) ───────────────────────────────

#[derive(Clone, Copy, Eq, PartialEq)]
enum BackslashMode {
    Literal,
    Escape,
}

fn skip_line_comment(bytes: &[u8], mut cursor: usize) -> usize {
    while cursor < bytes.len() && !matches!(bytes[cursor], b'\n' | b'\r') {
        cursor += 1;
    }
    cursor
}

fn skip_block_comment(
    bytes: &[u8],
    mut cursor: usize,
    dialect: DbActionDialect,
) -> Result<usize, DbSqlLexError> {
    let mut depth = 1usize;
    while cursor < bytes.len() {
        if starts_with(bytes, cursor, b"*/") {
            depth -= 1;
            cursor += 2;
            if depth == 0 {
                return Ok(cursor);
            }
            continue;
        }
        if dialect == DbActionDialect::Postgres && starts_with(bytes, cursor, b"/*") {
            depth = depth.checked_add(1).ok_or(DbSqlLexError::Invalid)?;
            cursor += 2;
            continue;
        }
        cursor += 1;
    }
    Err(DbSqlLexError::Invalid)
}

fn skip_quoted(
    bytes: &[u8],
    mut cursor: usize,
    quote: u8,
    backslash: BackslashMode,
) -> Result<usize, DbSqlLexError> {
    while cursor < bytes.len() {
        match bytes[cursor] {
            b'\\' if backslash == BackslashMode::Escape => {
                if cursor + 1 >= bytes.len() {
                    return Err(DbSqlLexError::Invalid);
                }
                cursor += 2;
            }
            byte if byte == quote => {
                if bytes.get(cursor + 1) == Some(&quote) {
                    cursor += 2;
                } else {
                    return Ok(cursor + 1);
                }
            }
            _ => cursor += 1,
        }
    }
    Err(DbSqlLexError::Invalid)
}

fn dollar_delimiter(bytes: &[u8], start: usize) -> Result<Option<(&[u8], usize)>, DbSqlLexError> {
    let mut cursor = start + 1;
    if bytes.get(cursor) == Some(&b'$') {
        return Ok(Some((&bytes[start..=cursor], cursor + 1)));
    }
    if !bytes
        .get(cursor)
        .is_some_and(|byte| is_identifier_start(*byte))
    {
        return Ok(None);
    }
    cursor += 1;
    while bytes
        .get(cursor)
        .is_some_and(|byte| byte.is_ascii_alphanumeric() || *byte == b'_')
    {
        if cursor - start > MAX_DOLLAR_TAG_BYTES {
            return Err(DbSqlLexError::ResourceExhausted);
        }
        cursor += 1;
    }
    if bytes.get(cursor) != Some(&b'$') {
        return Ok(None);
    }
    Ok(Some((&bytes[start..=cursor], cursor + 1)))
}

fn skip_dollar_quoted(
    bytes: &[u8],
    mut cursor: usize,
    delimiter: &[u8],
) -> Result<usize, DbSqlLexError> {
    while cursor < bytes.len() {
        if bytes[cursor..].starts_with(delimiter) {
            return Ok(cursor + delimiter.len());
        }
        cursor += 1;
    }
    Err(DbSqlLexError::Invalid)
}

fn is_transaction_or_session_control(value: &str) -> bool {
    matches!(
        value,
        "begin"
            | "commit"
            | "rollback"
            | "savepoint"
            | "release"
            | "start"
            | "set"
            | "reset"
            | "discard"
            | "xa"
            | "use"
            | "lock"
            | "unlock"
            | "prepare"
            | "deallocate"
    )
}

fn is_dml_or_ddl_keyword(value: &str) -> bool {
    matches!(
        value,
        "insert"
            | "update"
            | "delete"
            | "merge"
            | "replace"
            | "create"
            | "alter"
            | "drop"
            | "truncate"
            | "grant"
            | "revoke"
            | "copy"
            | "call"
            | "do"
            | "execute"
            | "xa"
            | "shutdown"
            | "install"
            | "uninstall"
            | "flush"
            | "vacuum"
            | "reindex"
            | "cluster"
            | "refresh"
            | "rename"
            | "load"
    )
}

fn is_write_forbidden_keyword(value: &str) -> bool {
    matches!(
        value,
        "create"
            | "alter"
            | "drop"
            | "truncate"
            | "rename"
            | "grant"
            | "revoke"
            | "vacuum"
            | "reindex"
            | "cluster"
            | "refresh"
            | "copy"
            | "load"
            | "call"
            | "execute"
            | "xa"
            | "shutdown"
            | "install"
            | "uninstall"
            | "flush"
    )
}

fn next_non_ws_is(bytes: &[u8], mut cursor: usize, expected: u8) -> bool {
    while cursor < bytes.len() && bytes[cursor].is_ascii_whitespace() {
        cursor += 1;
    }
    bytes.get(cursor) == Some(&expected)
}

const fn is_identifier_start(byte: u8) -> bool {
    byte.is_ascii_alphabetic() || matches!(byte, b'_' | b'@')
}

const fn is_identifier_continue(byte: u8) -> bool {
    is_identifier_start(byte) || byte.is_ascii_digit() || byte == b'$'
}

fn starts_with(bytes: &[u8], cursor: usize, needle: &[u8]) -> bool {
    bytes
        .get(cursor..)
        .is_some_and(|rest| rest.starts_with(needle))
}

#[cfg(test)]
#[path = "db_action_tests.rs"]
mod tests;
