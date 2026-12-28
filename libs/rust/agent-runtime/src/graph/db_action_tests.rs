use std::collections::BTreeMap;
use std::fmt::Write as _;

use serde_json::{Value, json};

use super::*;

#[test]
fn parses_all_four_etl_yaml_db_nodes_and_validates_against_dialects() {
    let etl_dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../scripts/acceptance/etl/pipelines");
    let cases = [
        (
            "bronze_ingest.yaml",
            vec![(
                "land_bronze",
                DbActionDialect::Postgres,
                DbActionMode::Write,
            )],
        ),
        (
            "load_postgres.yaml",
            vec![
                ("stage", DbActionDialect::Postgres, DbActionMode::Write),
                ("merge_fact", DbActionDialect::Postgres, DbActionMode::Write),
                (
                    "gold_aggregates",
                    DbActionDialect::Postgres,
                    DbActionMode::Write,
                ),
                ("read_totals", DbActionDialect::Postgres, DbActionMode::Read),
            ],
        ),
        (
            "load_mysql.yaml",
            vec![
                ("stage", DbActionDialect::MySql, DbActionMode::Write),
                ("merge_fact", DbActionDialect::MySql, DbActionMode::Write),
                (
                    "gold_aggregates",
                    DbActionDialect::MySql,
                    DbActionMode::Write,
                ),
                ("read_totals", DbActionDialect::MySql, DbActionMode::Read),
            ],
        ),
        (
            "gold_build.yaml",
            vec![
                (
                    "reconcile_pg",
                    DbActionDialect::Postgres,
                    DbActionMode::Read,
                ),
                ("reconcile_my", DbActionDialect::MySql, DbActionMode::Read),
            ],
        ),
    ];

    for (file, expected_nodes) in cases {
        let raw = std::fs::read_to_string(etl_dir.join(file)).expect("read ETL fixture");
        let doc: serde_yaml_ng::Value =
            crate::bounded_yaml::from_str(&raw, crate::graph::PIPELINE_YAML_BUDGET)
                .expect("parse YAML");
        let nodes = doc["nodes"].as_sequence().expect("nodes seq");
        let mut matched = 0usize;
        for (node_id, dialect, mode) in expected_nodes {
            let raw_node = nodes
                .iter()
                .find(|entry| entry["id"].as_str() == Some(node_id))
                .expect("expected DB node");
            let encoded = serde_yaml_ng::to_string(raw_node).expect("re-encode node");
            let def = DbActionNodeDefinition::from_yaml(&encoded).expect("valid DB node");
            assert_eq!(def.id(), node_id);
            assert_eq!(def.mode(), mode);
            def.validate_against_dialect(dialect, mode)
                .unwrap_or_else(|err| panic!("{file}:{node_id} failed dialect check: {err}"));
            matched += 1;
        }
        assert!(matched > 0);
    }
}

#[test]
fn rejects_unknown_fields_credentials_and_merge_keys() {
    for forbidden in [
        "host: db.internal",
        "port: 5432",
        "username: admin",
        "password: secret",
        "connection_string: postgres://x",
        "configuration_id: 12",
        "url: https://example.com",
        "dialect: postgres",
        "marker_table: elitea_effects",
    ] {
        let yaml = format!(
            "id: n1\ntype: db\noperation: warehouse.read\n{forbidden}\nstatements:\n  - sql: SELECT 1\noutput: [rows]\n"
        );
        assert!(
            DbActionNodeDefinition::from_yaml(&yaml).is_err(),
            "forbidden field should be refused: {forbidden}"
        );
    }

    let merge_yaml = "\
base: &base
  operation: warehouse.read
id: n1
type: db
<<: *base
statements:
  - sql: SELECT 1
output: [rows]
";
    assert!(DbActionNodeDefinition::from_yaml(merge_yaml).is_err());
}

#[test]
fn enforces_statement_param_and_yaml_limits_at_boundary_and_plus_one() {
    // Statements 16 ok, 17 refused.
    let make_write = |count: usize| {
        let mut yaml = String::from(
            "id: w1\ntype: db\noperation: warehouse.write\nmode: write\nstatements:\n",
        );
        for i in 0..count {
            let _ = writeln!(yaml, "  - sql: INSERT INTO t(a) VALUES ({i})");
        }
        yaml.push_str("result:\n  mode: affected_counts\noutput: [res]\n");
        yaml
    };
    assert!(DbActionNodeDefinition::from_yaml(&make_write(MAX_DB_STATEMENTS)).is_ok());
    assert!(matches!(
        DbActionNodeDefinition::from_yaml(&make_write(MAX_DB_STATEMENTS + 1)),
        Err(DbActionConfigurationError::ResourceExhausted)
    ));

    // Read mode requires exactly 1 statement.
    let read_two = "\
id: r1
type: db
operation: warehouse.read
mode: read
statements:
  - sql: SELECT 1
  - sql: SELECT 2
output: [res]
";
    assert!(DbActionNodeDefinition::from_yaml(read_two).is_err());

    // Params 100 ok, 101 refused.
    let make_params = |count: usize| {
        let mut yaml = String::from(
            "id: r1\ntype: db\noperation: warehouse.read\nmode: read\nstatements:\n  - sql: SELECT 1\n    params:\n",
        );
        for _ in 0..count {
            yaml.push_str("      - {from: k, type: text}\n");
        }
        yaml.push_str("output: [res]\n");
        yaml
    };
    assert!(DbActionNodeDefinition::from_yaml(&make_params(MAX_DB_PARAMS_PER_STATEMENT)).is_ok());
    assert!(matches!(
        DbActionNodeDefinition::from_yaml(&make_params(MAX_DB_PARAMS_PER_STATEMENT + 1)),
        Err(DbActionConfigurationError::ResourceExhausted)
    ));

    // Inline max_rows 1000 ok, 1001 refused; artifact mode explicitly refused until upload transport is wired.
    let rows_at = "id: r1\ntype: db\noperation: warehouse.read\nstatements:\n  - sql: SELECT 1\nresult: {mode: rows, max_rows: 1000}\noutput: [res]\n";
    let rows_over = "id: r1\ntype: db\noperation: warehouse.read\nstatements:\n  - sql: SELECT 1\nresult: {mode: rows, max_rows: 1001}\noutput: [res]\n";
    assert!(DbActionNodeDefinition::from_yaml(rows_at).is_ok());
    assert!(matches!(
        DbActionNodeDefinition::from_yaml(rows_over),
        Err(DbActionConfigurationError::ResourceExhausted)
    ));

    let art_at = "id: r1\ntype: db\noperation: warehouse.read\nstatements:\n  - sql: SELECT 1\nresult: {mode: artifact, max_rows: 100000}\noutput: [res]\n";
    assert!(matches!(
        DbActionNodeDefinition::from_yaml(art_at),
        Err(DbActionConfigurationError::Invalid(_))
    ));

    // Raw YAML > 64 KiB refused.
    let huge = format!(
        "id: r1\ntype: db\noperation: warehouse.read\nstatements:\n  - sql: \"SELECT '{}'\"\noutput: [res]\n",
        "a".repeat(MAX_DB_RAW_NODE_BYTES)
    );
    assert!(matches!(
        DbActionNodeDefinition::from_yaml(&huge),
        Err(DbActionConfigurationError::ResourceExhausted)
    ));
}

#[test]
fn dialect_aware_placeholder_counter_and_read_only_lexer() {
    // PG reused placeholder $1 counts as 1 distinct param; placeholders inside quotes/comments/dollar-quotes are ignored.
    assert_eq!(
        admit_db_statement(
            "SELECT '$2', $$ $3 $$, /* $4 /* $5 */ */ col FROM t WHERE a = $1 AND b = $1 -- $6\n",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            1
        ),
        Ok(())
    );
    // PG gap ($2 without $1) refused.
    assert_eq!(
        admit_db_statement(
            "SELECT * FROM t WHERE a = $2",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            1
        ),
        Err(DbSqlLexError::PlaceholderMismatch)
    );
    // PG $0 refused.
    assert_eq!(
        admit_db_statement(
            "SELECT * FROM t WHERE a = $0",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            1
        ),
        Err(DbSqlLexError::PlaceholderMismatch)
    );
    // MySQL ? placeholders inside strings, backticks, and # / -- / /* */ comments ignored.
    assert_eq!(
        admit_db_statement(
            "SELECT '?', `col?`, /* ? */ col FROM t WHERE a = ? AND b = ? # ?\n",
            DbActionDialect::MySql,
            DbActionMode::Read,
            2
        ),
        Ok(())
    );
    assert_eq!(
        admit_db_statement(
            "SELECT * FROM t WHERE a = ?",
            DbActionDialect::MySql,
            DbActionMode::Read,
            2
        ),
        Err(DbSqlLexError::PlaceholderMismatch)
    );

    // Multi-statement & transaction control refused.
    assert_eq!(
        admit_db_statement(
            "SELECT 1; DROP TABLE t",
            DbActionDialect::Postgres,
            DbActionMode::Write,
            0
        ),
        Err(DbSqlLexError::MultipleStatements)
    );
    assert_eq!(
        admit_db_statement("BEGIN", DbActionDialect::Postgres, DbActionMode::Write, 0),
        Err(DbSqlLexError::TransactionControl)
    );

    // Read-mode early DML/DDL refusal.
    for sql in [
        "UPDATE t SET a = $1",
        "INSERT INTO t VALUES ($1)",
        "DELETE FROM t WHERE id = $1",
        "DROP TABLE t",
        "WITH d AS (DELETE FROM t WHERE id = $1 RETURNING *) SELECT * FROM d",
        "SELECT * FROM t WHERE id = $1 FOR UPDATE",
    ] {
        let count = usize::from(sql.contains("$1"));
        assert_eq!(
            admit_db_statement(sql, DbActionDialect::Postgres, DbActionMode::Read, count),
            Err(DbSqlLexError::ReadOnlyViolation),
            "expected read-only violation for: {sql}"
        );
    }

    // Test-only bypass seam admits UPDATE for read-only-transaction DB enforcement proof.
    assert_eq!(
        admit_db_statement_with_options(
            "UPDATE t SET a = $1",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            1,
            false
        ),
        Ok(())
    );
}

#[test]
fn typed_param_binding_enforces_exact_types_bounds_and_injection_safety() {
    // Scalar text 64 KiB ok, +1 refused, NUL refused.
    let at_limit = "x".repeat(MAX_DB_SCALAR_PARAM_BYTES);
    let over_limit = "x".repeat(MAX_DB_SCALAR_PARAM_BYTES + 1);
    assert!(bind_param_value(DbParamType::Text, &Value::String(at_limit)).is_ok());
    assert_eq!(
        bind_param_value(DbParamType::Text, &Value::String(over_limit)),
        Err(DbActionError::InvalidInput)
    );
    assert_eq!(
        bind_param_value(DbParamType::Text, &json!("bad\0text")),
        Err(DbActionError::InvalidInput)
    );

    // Injection payloads stay verbatim text data.
    for payload in [
        "'; DROP TABLE t;--",
        "$1",
        "?",
        "a\\b\\'c",
        "\u{2018}quote\u{2019}",
        "/* comment */",
        "0x414243",
    ] {
        assert_eq!(
            bind_param_value(DbParamType::Text, &json!(payload)),
            Ok(BoundDbParam::Text(Some(payload.to_owned())))
        );
    }

    // Numeric exact decimal, refuses floats/NaN/non-decimal.
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!("12345678901234.56")),
        Ok(BoundDbParam::Numeric(Some("12345678901234.56".to_owned())))
    );
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!(42)),
        Ok(BoundDbParam::Numeric(Some("42".to_owned())))
    );
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!(12.34)),
        Err(DbActionError::InvalidInput)
    );
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!("NaN")),
        Err(DbActionError::InvalidInput)
    );

    // Int8 refuses string/float.
    assert_eq!(
        bind_param_value(DbParamType::Int8, &json!(99)),
        Ok(BoundDbParam::Int8(Some(99)))
    );
    assert_eq!(
        bind_param_value(DbParamType::Int8, &json!("99")),
        Err(DbActionError::InvalidInput)
    );

    // Bool, Date, Timestamptz, Uuid.
    assert_eq!(
        bind_param_value(DbParamType::Bool, &json!(true)),
        Ok(BoundDbParam::Bool(Some(true)))
    );
    assert!(bind_param_value(DbParamType::Date, &json!("2026-11-29")).is_ok());
    assert!(bind_param_value(DbParamType::Date, &json!("2026-13-40")).is_err());
    assert!(bind_param_value(DbParamType::Timestamptz, &json!("2026-11-29T12:00:00Z")).is_ok());
    assert!(
        bind_param_value(
            DbParamType::Uuid,
            &json!("550e8400-e29b-41d4-a716-446655440000")
        )
        .is_ok()
    );

    // JSON element cap 10,000 ok, 10,001 refused.
    let ten_k = Value::Array(vec![json!(1); MAX_DB_JSON_PARAM_ELEMENTS]);
    let ten_k_plus_one = Value::Array(vec![json!(1); MAX_DB_JSON_PARAM_ELEMENTS + 1]);
    assert!(bind_param_value(DbParamType::Json, &ten_k).is_ok());
    assert_eq!(
        bind_param_value(DbParamType::Json, &ten_k_plus_one),
        Err(DbActionError::InvalidInput)
    );

    // JSON byte cap 4 MiB ok, +1 refused.
    let big_ok = Value::String(format!("\"{}\"", "a".repeat(MAX_DB_JSON_PARAM_BYTES - 2)));
    let big_over = Value::String(format!("\"{}\"", "a".repeat(MAX_DB_JSON_PARAM_BYTES - 1)));
    assert!(bind_param_value(DbParamType::Json, &big_ok).is_ok());
    assert_eq!(
        bind_param_value(DbParamType::Json, &big_over),
        Err(DbActionError::InvalidInput)
    );
}

#[test]
#[allow(
    clippy::too_many_lines,
    reason = "Tests digest verification, redaction, tampering, effect IDs, and scope checks together."
)]
fn frozen_snapshot_verifies_digests_redacts_secrets_and_rejects_tampering() {
    let policy_digest = compute_rule_policy_digest(
        ActionRuleId::from_test_number(7),
        ProjectId::from_test_number(42),
        3,
        "warehouse.load",
        ConfigurationId::from_test_number(11),
        DbActionDialect::Postgres,
        "warehouse",
        DbActionMode::Write,
        "etl.elitea_effects",
    );
    let binding_digest = compute_frozen_rule_binding_digest(
        ApplicationId::from_test_number(100),
        ApplicationVersionId::from_test_number(200),
        ProjectId::from_test_number(42),
        "warehouse.load",
        ActionRuleId::from_test_number(7),
        3,
        &policy_digest,
        ConfigurationId::from_test_number(11),
    );
    let sentinel_pw = "SENTINEL_DB_SECRET_991122";
    let snapshot_json = json!({
        "schema_version": DB_ACTION_SNAPSHOT_SCHEMA,
        "project_id": ProjectId::from_test_number(42).to_string(),
        "application_id": ApplicationId::from_test_number(100).to_string(),
        "version_id": ApplicationVersionId::from_test_number(200).to_string(),
        "rules": [{
            "name": "warehouse.load",
            "rule_id": ActionRuleId::from_test_number(7).to_string(),
            "revision": 3,
            "dialect": "postgres",
            "database_name": "warehouse",
            "mode": "write",
            "marker_table": "etl.elitea_effects",
            "configuration_id": ConfigurationId::from_test_number(11).to_string(),
            "sql_configuration": {
                "host": "db.example.com",
                "port": 5432,
                "username": "etl_loader",
                "password": sentinel_pw
            },
            "policy_digest": policy_digest,
            "binding_digest": binding_digest
        }]
    });

    let snap = DbActionFrozenSnapshotV1::from_value(&snapshot_json).expect("valid snapshot");
    let rule = snap.rule("warehouse.load").expect("rule present");
    let debug_str = format!("{snap:?} {rule:?}");
    assert!(!debug_str.contains(sentinel_pw));
    assert!(!debug_str.contains("db.example.com"));
    assert!(!debug_str.contains("etl_loader"));

    // Tampering with mode or marker_table fails closed.
    let mut tampered = snapshot_json.clone();
    tampered["rules"][0]["marker_table"] = json!("evil_table");
    assert_eq!(
        DbActionFrozenSnapshotV1::from_value(&tampered).err(),
        Some(DbActionError::PolicyDenied)
    );

    // Unresolved vault secret reference in password fails closed.
    let mut unsealed = snapshot_json.clone();
    unsealed["rules"][0]["sql_configuration"]["password"] = json!("{{secret.db_pw}}");
    assert_eq!(
        DbActionFrozenSnapshotV1::from_value(&unsealed).err(),
        Some(DbActionError::PolicyDenied)
    );

    // Deterministic effect_id changes when params change.
    let def = DbActionNodeDefinition::from_yaml(
        "id: w1\ntype: db\noperation: warehouse.load\nmode: write\nstatements:\n  - sql: INSERT INTO t VALUES ($1)\n    params: [{from: v, type: text}]\nresult: {mode: affected_counts}\noutput: [out]\n",
    )
    .expect("node");
    let b1 = def
        .resolve_bound_params(&BTreeMap::from([("v".to_owned(), json!("a"))]))
        .expect("b1");
    let b2 = def
        .resolve_bound_params(&BTreeMap::from([("v".to_owned(), json!("b"))]))
        .expect("b2");
    let e1 = db_effect_id(
        "exec1",
        1,
        "act1",
        &def.statements_digest(),
        &params_digest(&b1),
    );
    let e2 = db_effect_id(
        "exec1",
        1,
        "act1",
        &def.statements_digest(),
        &params_digest(&b2),
    );
    assert_ne!(e1, e2);

    // Scope verification matches exact (project_id, application_id, version_id) and refuses mismatches.
    assert_eq!(
        snap.verify_scope(
            ProjectId::from_test_number(42),
            ApplicationId::from_test_number(100),
            ApplicationVersionId::from_test_number(200)
        ),
        Ok(())
    );
    assert_eq!(
        snap.verify_scope(
            ProjectId::from_test_number(43),
            ApplicationId::from_test_number(100),
            ApplicationVersionId::from_test_number(200)
        ),
        Err(DbActionError::PolicyDenied)
    );
    assert_eq!(
        snap.verify_scope(
            ProjectId::from_test_number(42),
            ApplicationId::from_test_number(101),
            ApplicationVersionId::from_test_number(200)
        ),
        Err(DbActionError::PolicyDenied)
    );
    assert_eq!(
        snap.verify_scope(
            ProjectId::from_test_number(42),
            ApplicationId::from_test_number(100),
            ApplicationVersionId::from_test_number(201)
        ),
        Err(DbActionError::PolicyDenied)
    );
}

#[test]
fn lexer_and_write_mode_refuse_quote_desync_ddl_and_server_commands() {
    // Backslash inside MySQL backtick or PG U&"..." does not escape the closing quote.
    assert_eq!(
        admit_db_statement(
            "SELECT `a\\`; DROP TABLE users -- `",
            DbActionDialect::MySql,
            DbActionMode::Read,
            0,
        ),
        Err(DbSqlLexError::MultipleStatements)
    );
    assert_eq!(
        admit_db_statement(
            "SELECT U&\"a\\\"; DROP TABLE users -- \"",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            0,
        ),
        Err(DbSqlLexError::MultipleStatements)
    );

    // Write mode refuses DDL, file/server/procedural commands, and INTO OUTFILE/DUMPFILE.
    for (dialect, sql) in [
        (DbActionDialect::Postgres, "DROP TABLE users"),
        (DbActionDialect::Postgres, "TRUNCATE TABLE users"),
        (DbActionDialect::Postgres, "CREATE TABLE x (id int)"),
        (
            DbActionDialect::Postgres,
            "ALTER TABLE users ADD COLUMN x int",
        ),
        (DbActionDialect::Postgres, "GRANT ALL ON users TO public"),
        (DbActionDialect::Postgres, "COPY users TO PROGRAM 'id'"),
        (DbActionDialect::Postgres, "DO $$ BEGIN PERFORM 1; END $$"),
        (DbActionDialect::Postgres, "CALL my_proc()"),
        (DbActionDialect::Postgres, "EXECUTE my_plan"),
        (
            DbActionDialect::MySql,
            "LOAD DATA INFILE '/etc/passwd' INTO TABLE t",
        ),
        (
            DbActionDialect::MySql,
            "WITH x AS (SELECT 1) SELECT * FROM x INTO OUTFILE '/tmp/pwn'",
        ),
        (
            DbActionDialect::MySql,
            "WITH x AS (SELECT 1) SELECT * FROM x INTO DUMPFILE '/tmp/pwn'",
        ),
        (DbActionDialect::MySql, "FLUSH PRIVILEGES"),
        (DbActionDialect::MySql, "SHUTDOWN"),
    ] {
        assert_eq!(
            admit_db_statement(sql, dialect, DbActionMode::Write, 0),
            Err(DbSqlLexError::DisallowedStatement),
            "expected write-mode refusal for: {sql}"
        );
    }

    // PG upsert ON CONFLICT DO UPDATE SET / DO NOTHING remains admitted in write mode.
    assert_eq!(
        admit_db_statement(
            "INSERT INTO t (id, v) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v",
            DbActionDialect::Postgres,
            DbActionMode::Write,
            2,
        ),
        Ok(())
    );
    assert_eq!(
        admit_db_statement(
            "INSERT INTO t (id) VALUES ($1) ON CONFLICT (id) DO NOTHING",
            DbActionDialect::Postgres,
            DbActionMode::Write,
            1,
        ),
        Ok(())
    );
}

#[test]
fn numeric_bounds_and_artifact_result_mode_refusal_are_enforced() {
    // Numeric length and exponent bounds.
    let ok_len = "1".repeat(MAX_DB_NUMERIC_BYTES);
    let over_len = "1".repeat(MAX_DB_NUMERIC_BYTES + 1);
    assert!(bind_param_value(DbParamType::Numeric, &json!(ok_len)).is_ok());
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!(over_len)),
        Err(DbActionError::InvalidInput)
    );
    assert!(bind_param_value(DbParamType::Numeric, &json!("1e16383")).is_ok());
    assert!(bind_param_value(DbParamType::Numeric, &json!("1e-16383")).is_ok());
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!("1e16384")),
        Err(DbActionError::InvalidInput)
    );
    assert_eq!(
        bind_param_value(DbParamType::Numeric, &json!("1e999999999999999999999")),
        Err(DbActionError::InvalidInput)
    );

    // result.mode: artifact is explicitly refused until a large-artifact upload path exists.
    let artifact_yaml = "id: r_art\ntype: db\noperation: warehouse.read\nmode: read\nstatements:\n  - sql: SELECT 1\nresult: {mode: artifact, max_rows: 100}\noutput: [out]\n";
    assert!(matches!(
        DbActionNodeDefinition::from_yaml(artifact_yaml),
        Err(DbActionConfigurationError::Invalid(_))
    ));
}
