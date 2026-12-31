//! SQL AST extraction regression tests covering T-SQL and PostgreSQL lists,
//! renames, descriptions, compound bodies, dialect signals, and ORM metadata.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DescriptionTarget, LimitHit, MigrationSection, NameSegment, ParamMode,
    SqlDeclKind, SqlDialect, SqlFileParseResult, SqlLimits, SqlParseOptions, StatementOutcome,
    TableRelation, TriggerEvent, TriggerTiming, UncertaintyReason, extract_sqlalchemy_sql,
    parse_sql_file,
};
use std::fmt::Write as _;
use std::time::Instant;

fn seg_text(seg: &NameSegment) -> &str {
    match seg {
        NameSegment::Identifier(p) => p.text.as_str(),
        NameSegment::Placeholder(p) => p.name.as_deref().unwrap_or(""),
        NameSegment::Mixed { written, .. } => written.as_str(),
    }
}

fn col_names(cols: &[elitea_code_parsers::sql_ast::ColumnRef]) -> Vec<&str> {
    cols.iter().map(|c| seg_text(&c.name)).collect()
}

fn tsql_opts() -> SqlParseOptions {
    SqlParseOptions {
        dialect_hint: Some(SqlDialect::TSql),
        ..SqlParseOptions::default()
    }
}

fn pg_opts() -> SqlParseOptions {
    SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        ..SqlParseOptions::default()
    }
}

fn decls_of(
    res: &SqlFileParseResult,
    kind: SqlDeclKind,
) -> Vec<&elitea_code_parsers::sql_ast::SqlDeclaration> {
    res.declarations.iter().filter(|d| d.kind == kind).collect()
}

// --- T-SQL sort direction & comments in column_list ---

#[test]
fn tsql_key_and_index_columns_exclude_sort_direction_and_comments() {
    let sql = "\
CREATE TABLE dbo.T (
    Id int NOT NULL,
    A int NOT NULL,
    B int NOT NULL,
    CONSTRAINT PK_T PRIMARY KEY CLUSTERED ([Id] ASC)
);
CREATE INDEX IX_T ON dbo.T (A ASC, B DESC /* sort note */);
";
    let res = parse_sql_file("f1.sql", sql, &tsql_opts());
    assert_eq!(res.counts.not_read, 0);

    let pk = decls_of(&res, SqlDeclKind::PrimaryKey)[0];
    assert_eq!(col_names(&pk.own_columns), vec!["Id"]);

    let idx = decls_of(&res, SqlDeclKind::Index)[0];
    assert_eq!(col_names(&idx.own_columns), vec!["A", "B"]);
}

// --- T-SQL node-text scanning edge cases ---

#[test]
fn tsql_literals_and_comments_do_not_forge_constraints_or_modes() {
    let sql = "\
CREATE TABLE dbo.Items (
    Kind varchar(9) DEFAULT 'primary',
    State varchar(9) CHECK (State IN ('primary', 'x')),
    Note varchar(20) DEFAULT 'not null'
);
CREATE PROCEDURE dbo.P (@y varchar(10) = 'out') AS SELECT 1;
CREATE TRIGGER dbo.Tr ON dbo.Items AFTER UPDATE AS
BEGIN
    /* instead of updating directly */
    INSERT INTO dbo.Audit VALUES (1);
END;
DROP VIEW dbo.[Order Table];
";
    let res = parse_sql_file("f2.sql", sql, &tsql_opts());
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(decls_of(&res, SqlDeclKind::PrimaryKey).len(), 0);
    assert_eq!(decls_of(&res, SqlDeclKind::CheckConstraint).len(), 1);

    let cols = &decls_of(&res, SqlDeclKind::Table)[0].columns;
    assert_eq!(cols.len(), 3);
    assert!(cols[0].has_default);
    assert!(cols[2].has_default);
    assert_ne!(cols[2].nullable, Some(false));

    let proc_decl = decls_of(&res, SqlDeclKind::Procedure)[0];
    assert_eq!(proc_decl.params.len(), 1);
    assert_eq!(proc_decl.params[0].mode, ParamMode::In);

    let trig = decls_of(&res, SqlDeclKind::Trigger)[0];
    let ta = trig.trigger_action.as_ref().expect("trigger_action");
    assert_eq!(ta.timing, TriggerTiming::After);
    assert_eq!(ta.events, vec![TriggerEvent::Update]);

    let view_drops = decls_of(&res, SqlDeclKind::View);
    assert_eq!(view_drops.len(), 1);
    assert_eq!(view_drops[0].op, DeclOp::Drop);
    assert_eq!(decls_of(&res, SqlDeclKind::Table).len(), 1);
}

// --- PostgreSQL nested lists (1, 2, 3 items) & CREATE INDEX name ---

#[test]
fn postgres_index_lists_1_2_3_and_names() {
    let sql = "\
CREATE INDEX idx_1 ON public.t (a);
CREATE INDEX idx_2 ON public.t (a, b);
CREATE INDEX idx_3 ON public.t (a, b, c);
CREATE INDEX idx_expr ON public.t (a, b, c, lower(d));
";
    let res = parse_sql_file("f3_idx.sql", sql, &pg_opts());
    assert_eq!(res.counts.not_read, 0);
    let idxs = decls_of(&res, SqlDeclKind::Index);
    assert_eq!(idxs.len(), 4);
    assert_eq!(
        idxs.iter()
            .map(|d| d.name.as_ref().map(|n| seg_text(&n.object)))
            .collect::<Vec<_>>(),
        vec![
            Some("idx_1"),
            Some("idx_2"),
            Some("idx_3"),
            Some("idx_expr")
        ]
    );
    assert_eq!(col_names(&idxs[0].own_columns), vec!["a"]);
    assert_eq!(col_names(&idxs[1].own_columns), vec!["a", "b"]);
    assert_eq!(col_names(&idxs[2].own_columns), vec!["a", "b", "c"]);
    assert_eq!(col_names(&idxs[3].own_columns), vec!["a", "b", "c"]);
}

#[test]
fn postgres_drop_truncate_inherits_and_composite_1_2_3_items() {
    let sql = "\
DROP TABLE t1;
DROP TABLE t2, t3;
DROP TABLE t4, t5, t6;
TRUNCATE TABLE x1;
TRUNCATE TABLE x2, x3;
TRUNCATE TABLE x4, x5, x6;
CREATE TABLE c1 (id int) INHERITS (p1);
CREATE TABLE c2 (id int) INHERITS (p1, p2);
CREATE TABLE c3 (id int) INHERITS (p1, p2, p3);
CREATE TYPE comp1 AS (f1 int);
CREATE TYPE comp2 AS (f1 int, f2 text);
CREATE TYPE comp3 AS (f1 int, f2 text, f3 bool);
";
    let res = parse_sql_file("f3_lists.sql", sql, &pg_opts());
    assert_eq!(res.counts.not_read, 0);

    let drops: Vec<&str> = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Table && d.op == DeclOp::Drop)
        .filter_map(|d| d.name.as_ref().map(|n| seg_text(&n.object)))
        .collect();
    assert_eq!(drops, vec!["t1", "t2", "t3", "t4", "t5", "t6"]);

    let truncs: Vec<&str> = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Table && d.op == DeclOp::Truncate)
        .filter_map(|d| d.name.as_ref().map(|n| seg_text(&n.object)))
        .collect();
    assert_eq!(truncs, vec!["x1", "x2", "x3", "x4", "x5", "x6"]);

    let inherits: Vec<Vec<&str>> = ["c1", "c2", "c3"]
        .iter()
        .map(|tbl| {
            let d = res
                .declarations
                .iter()
                .find(|d| {
                    d.kind == SqlDeclKind::Table
                        && d.name.as_ref().is_some_and(|n| seg_text(&n.object) == *tbl)
                })
                .expect("inherited table");
            match d.table_relation.as_ref().expect("relation") {
                TableRelation::InheritsFrom(ps) => ps.iter().map(|p| seg_text(&p.object)).collect(),
                TableRelation::PartitionOf(_) => panic!("expected InheritsFrom"),
            }
        })
        .collect();
    assert_eq!(inherits[0], vec!["p1"]);
    assert_eq!(inherits[1], vec!["p1", "p2"]);
    assert_eq!(inherits[2], vec!["p1", "p2", "p3"]);

    let comp_cols: Vec<Vec<&str>> = ["comp1", "comp2", "comp3"]
        .iter()
        .map(|tn| {
            res.declarations
                .iter()
                .find(|d| {
                    d.kind == SqlDeclKind::Type
                        && d.name.as_ref().is_some_and(|n| seg_text(&n.object) == *tn)
                })
                .map(|d| d.columns.iter().map(|c| seg_text(&c.name)).collect())
                .unwrap_or_default()
        })
        .collect();
    assert_eq!(comp_cols[0], vec!["f1"]);
    assert_eq!(comp_cols[1], vec!["f1", "f2"]);
    assert_eq!(comp_cols[2], vec!["f1", "f2", "f3"]);
}

#[test]
fn postgres_pk_and_fk_columns_1_2_3_items() {
    let sql = "\
CREATE TABLE r (k1 int, k2 int, k3 int);
CREATE TABLE f1 (a int, PRIMARY KEY (a), FOREIGN KEY (a) REFERENCES r (k1));
CREATE TABLE f2 (a int, b int, PRIMARY KEY (a, b), FOREIGN KEY (a, b) REFERENCES r (k1, k2));
CREATE TABLE f3 (a int, b int, c int, PRIMARY KEY (a, b, c), FOREIGN KEY (a, b, c) REFERENCES r (k1, k2, k3));
";
    let res = parse_sql_file("f3_keys.sql", sql, &pg_opts());
    assert_eq!(res.counts.not_read, 0);
    let pks = decls_of(&res, SqlDeclKind::PrimaryKey);
    assert_eq!(col_names(&pks[0].own_columns), vec!["a"]);
    assert_eq!(col_names(&pks[1].own_columns), vec!["a", "b"]);
    assert_eq!(col_names(&pks[2].own_columns), vec!["a", "b", "c"]);

    let fks = decls_of(&res, SqlDeclKind::ForeignKey);
    assert_eq!(col_names(&fks[0].own_columns), vec!["a"]);
    assert_eq!(col_names(&fks[0].target_columns), vec!["k1"]);
    assert_eq!(col_names(&fks[1].own_columns), vec!["a", "b"]);
    assert_eq!(col_names(&fks[1].target_columns), vec!["k1", "k2"]);
    assert_eq!(col_names(&fks[2].own_columns), vec!["a", "b", "c"]);
    assert_eq!(col_names(&fks[2].target_columns), vec!["k1", "k2", "k3"]);
}

// --- PostgreSQL RenameStmt classification ---

#[test]
fn postgres_renames_never_misattributed_to_table() {
    let sql = "\
ALTER TABLE public.t RENAME CONSTRAINT a TO b;
ALTER TABLE public.t RENAME old_col TO new_col;
ALTER TYPE public.my_enum RENAME TO my_enum_v2;
ALTER TYPE public.my_enum RENAME VALUE 'a' TO 'b';
ALTER TABLE public.t RENAME TO t2;
";
    let res = parse_sql_file("f4.sql", sql, &pg_opts());
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(
        res.statements[0].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert_eq!(
        res.statements[3].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert!(
        !res.declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::Type && d.op == DeclOp::Alter),
        "bare ALTER TYPE RENAME VALUE must not emit bare Alter Type decl"
    );
    assert!(
        res.declarations.iter().all(|d| d.statement_idx != 3),
        "ALTER TYPE RENAME VALUE statement must emit zero declarations"
    );

    let tbl_renames: Vec<_> = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Table && d.op == DeclOp::Rename)
        .collect();
    assert_eq!(tbl_renames.len(), 1);
    assert_eq!(
        tbl_renames[0].name.as_ref().map(|n| seg_text(&n.object)),
        Some("t")
    );
    assert_eq!(
        tbl_renames[0]
            .target_name
            .as_ref()
            .map(|n| seg_text(&n.object)),
        Some("t2")
    );

    let col_renames: Vec<_> = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Column && d.op == DeclOp::Rename)
        .collect();
    assert_eq!(col_renames.len(), 1);
    assert_eq!(
        col_renames[0]
            .name
            .as_ref()
            .and_then(|n| n.column.as_ref())
            .map(seg_text),
        Some("old_col")
    );

    let type_renames: Vec<_> = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Type && d.op == DeclOp::Rename)
        .collect();
    assert_eq!(type_renames.len(), 1);
    assert_eq!(
        type_renames[0].name.as_ref().map(|n| seg_text(&n.object)),
        Some("my_enum")
    );
}

// --- Descriptions never land on wrong objects ---

#[test]
fn postgres_and_tsql_descriptions_reject_wrong_targets_and_diagrams() {
    let pg_sql = "\
COMMENT ON CONSTRAINT chk ON public.t IS 'c doc';
COMMENT ON TRIGGER tr ON public.t IS 'tr doc';
COMMENT ON POLICY p ON public.t IS 'p doc';
COMMENT ON RULE r ON public.t IS 'r doc';
";
    let pg_res = parse_sql_file("f5_pg.sql", pg_sql, &pg_opts());
    assert_eq!(pg_res.counts.not_read, 0);
    assert_eq!(pg_res.counts.known_unsupported, 4);
    assert_eq!(pg_res.descriptions.len(), 0);

    let tsql_sql = "\
EXEC sys.sp_addextendedproperty @name = N'MS_DiagramPane1', @value = N'diagram xml',
    @level0type = N'SCHEMA', @level0name = N'dbo',
    @level1type = N'VIEW', @level1name = N'V';
EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = N'pk doc',
    @level0type = N'SCHEMA', @level0name = N'dbo',
    @level1type = N'TABLE', @level1name = N'T',
    @level2type = N'CONSTRAINT', @level2name = N'PK_T';
EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = N'idx doc',
    @level0type = N'SCHEMA', @level0name = N'dbo',
    @level1type = N'TABLE', @level1name = N'T',
    @level2type = N'INDEX', @level2name = N'IX_T';
EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = N'param doc',
    @level0type = N'SCHEMA', @level0name = N'dbo',
    @level1type = N'PROCEDURE', @level1name = N'P',
    @level2type = N'PARAMETER', @level2name = N'@x';
";
    let tsql_res = parse_sql_file("f5_tsql.sql", tsql_sql, &tsql_opts());
    assert_eq!(tsql_res.counts.not_read, 0);
    assert_eq!(tsql_res.descriptions.len(), 0);
    assert_eq!(
        tsql_res.statements[0].outcome,
        StatementOutcome::ReadNoGraphFacts
    );
    assert_eq!(
        tsql_res.statements[1].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert_eq!(
        tsql_res.statements[2].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert_eq!(
        tsql_res.statements[3].outcome,
        StatementOutcome::KnownUnsupported
    );
}

// --- Compound bodies protected across General, Postgres, MySQL, DB2 ---

#[test]
fn compound_bodies_not_split_at_inner_semicolon_across_dialects() {
    let sqlite_sql = "\
CREATE TRIGGER tr AFTER INSERT ON a BEGIN UPDATE b SET x = 1; DELETE FROM c; END;
SELECT 1;
";
    let sqlite_res = parse_sql_file("sqlite.sql", sqlite_sql, &SqlParseOptions::default());
    assert_eq!(sqlite_res.recognition.dialect, SqlDialect::General);
    assert_eq!(sqlite_res.counts.seen, 2);

    let pg_sql = "\
CREATE FUNCTION f() RETURNS int LANGUAGE SQL BEGIN ATOMIC SELECT 1; RETURN 2; END;
SELECT 3;
";
    let pg_res = parse_sql_file("pg_atomic.sql", pg_sql, &pg_opts());
    assert_eq!(pg_res.counts.seen, 2);

    let mysql_sql = "\
CREATE TRIGGER tr BEFORE INSERT ON a FOR EACH ROW BEGIN SET NEW.x = 1; UPDATE b SET c = 2; END;
SELECT 1;
";
    let mysql_res = parse_sql_file(
        "mysql_trig.sql",
        mysql_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::MySql),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(mysql_res.counts.seen, 2);

    let db2_sql = "\
CREATE TRIGGER tr AFTER INSERT ON a FOR EACH ROW BEGIN ATOMIC INSERT INTO b VALUES (1); UPDATE c SET x = 1; END;
SELECT 1;
";
    let db2_res = parse_sql_file(
        "db2_trig.sql",
        db2_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Db2),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(db2_res.counts.seen, 2);

    let pg_tx_sql = "BEGIN; INSERT INTO t VALUES (1); COMMIT;";
    let pg_tx = parse_sql_file("pg_tx.sql", pg_tx_sql, &pg_opts());
    assert_eq!(pg_tx.counts.seen, 3);
}

// --- General dialect :param lines, non-nested /* */, ESCAPE '\' ---

#[test]
fn general_colon_bind_lines_non_nested_comments_and_escape_backslash() {
    let bind_sql = "INSERT INTO t (a, b) VALUES (\n:id,\n:name\n);";
    let gen_bind = parse_sql_file("bind.sql", bind_sql, &SqlParseOptions::default());
    assert_eq!(gen_bind.recognition.dialect, SqlDialect::General);
    assert_eq!(gen_bind.counts.seen, 1);

    let tsql_bind = parse_sql_file("bind_t.sql", bind_sql, &tsql_opts());
    assert_eq!(tsql_bind.counts.seen, 1);

    let comment_sql = "/* see src/*.sql */\nCREATE TABLE t (id int);";
    let gen_comment = parse_sql_file("comment.sql", comment_sql, &SqlParseOptions::default());
    assert_eq!(gen_comment.counts.seen, 1);
    assert_eq!(gen_comment.counts.not_read, 0);
    assert_eq!(gen_comment.counts.known_unsupported, 1);

    let escape_sql = "\
CREATE TABLE t (x text CHECK (x LIKE 'a%' ESCAPE '\\'));
CREATE TABLE t2 (id int);
";
    let gen_esc = parse_sql_file("esc.sql", escape_sql, &SqlParseOptions::default());
    assert_eq!(gen_esc.counts.seen, 2);
    assert_eq!(gen_esc.counts.not_read, 0);
    assert_eq!(gen_esc.counts.known_unsupported, 2);
}

// --- T-SQL migration section flushes without GO ---

#[test]
fn tsql_migration_sections_flush_without_go() {
    let sql = "\
-- +goose Up
CREATE TABLE dbo.UpTbl (Id int);
-- +goose Down
DROP TABLE dbo.UpTbl;
";
    let res = parse_sql_file("f8.sql", sql, &tsql_opts());
    assert_eq!(res.counts.not_read, 0);
    let tbls = decls_of(&res, SqlDeclKind::Table);
    assert_eq!(tbls.len(), 2);
    assert_eq!(tbls[0].op, DeclOp::Create);
    assert_eq!(tbls[0].migration_section, MigrationSection::Up);
    assert_eq!(tbls[1].op, DeclOp::Drop);
    assert_eq!(tbls[1].migration_section, MigrationSection::Down);
}

// --- Bounded search_path & SQLAlchemy shared 1 MiB string ---

#[test]
fn hostile_search_path_and_sqlalchemy_shared_string_stay_bounded() {
    let mut sql = String::from("SET search_path TO ");
    for i in 0..80_000 {
        if i > 0 {
            sql.push(',');
        }
        sql.push('a');
    }
    sql.push_str(";\nSELECT 1;\n");
    let opts = SqlParseOptions {
        limits: SqlLimits {
            max_result_bytes: 256 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let t0 = Instant::now();
    let res = parse_sql_file("hostile_sp.sql", &sql, &opts);
    assert!(
        t0.elapsed().as_millis() < 500,
        "quadratic search_path trim took {:?}",
        t0.elapsed()
    );
    assert!(res.limits_hit.contains(&LimitHit::MaxResultBytes));

    let mut py = String::from("from sqlalchemy import Column, Integer\nBIG = \"");
    for _ in 0..(1024 * 1024) {
        py.push('a');
    }
    py.push_str("\"\n");
    for i in 0..200 {
        let _ = writeln!(
            py,
            "class M{i}(Base):\n    __tablename__ = BIG\n    id = Column(Integer)"
        );
    }
    let sa_opts = SqlParseOptions {
        limits: SqlLimits {
            max_file_bytes: 4 * 1024 * 1024,
            max_result_bytes: 256 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let sa_res = extract_sqlalchemy_sql("hostile_sa.py", &py, &sa_opts);
    let total_json_bytes: usize = sa_res
        .iter()
        .map(|r| serde_json::to_vec(r).expect("json").len())
        .sum();
    assert!(
        total_json_bytes <= 512 * 1024,
        "SQLAlchemy total JSON output {total_json_bytes} blew file-wide cap"
    );
    assert!(
        sa_res
            .iter()
            .any(|r| r.limits_hit.contains(&LimitHit::MaxResultBytes))
    );
}

// --- Wide 300-column PostgreSQL table passes while deep parens fail ---

#[test]
fn wide_300_column_postgres_table_succeeds_and_deep_nesting_still_fails() {
    let mut wide = String::from("CREATE TABLE public.wide (\n");
    for i in 0..300 {
        if i > 0 {
            wide.push_str(",\n");
        }
        let _ = write!(wide, "    col_{i} int");
    }
    wide.push_str("\n);");
    let res = parse_sql_file("wide.sql", &wide, &pg_opts());
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(decls_of(&res, SqlDeclKind::Table).len(), 1);
    assert_eq!(decls_of(&res, SqlDeclKind::Table)[0].columns.len(), 300);
    assert!(
        decls_of(&res, SqlDeclKind::Column).is_empty(),
        "decls={:?}",
        decls_of(&res, SqlDeclKind::Column)
    );

    let mut deep = String::from("SELECT ");
    for _ in 0..160 {
        deep.push('(');
    }
    deep.push('1');
    for _ in 0..160 {
        deep.push(')');
    }
    deep.push(';');
    let deep_res = parse_sql_file("deep.sql", &deep, &pg_opts());
    assert_eq!(deep_res.counts.not_read, 1);
}

// --- PostgreSQL unique/include, drops, comments, partitions, and DO block counts ---

#[test]
fn postgres_unique_include_drops_comments_partitions_and_do_count() {
    let sql = "\
CREATE TABLE public.u (a int, b int, UNIQUE (a) INCLUDE (b));
DROP TYPE public.t1, public.t2;
DROP SCHEMA s1, s2;
DROP TRIGGER tr ON public.u;
COMMENT ON FUNCTION public.fn(int) IS 'fn doc';
COMMENT ON SCHEMA s1 IS 'sc doc';
ALTER TABLE public.p ATTACH PARTITION public.c FOR VALUES IN (1);
DO $$ BEGIN PERFORM 1; END $$;
";
    let res = parse_sql_file("f12.sql", sql, &pg_opts());
    assert_eq!(res.counts.not_read, 0);

    let uniq = decls_of(&res, SqlDeclKind::UniqueKey)[0];
    assert_eq!(col_names(&uniq.own_columns), vec!["a"]);

    let type_drops: Vec<_> = decls_of(&res, SqlDeclKind::Type)
        .into_iter()
        .filter(|d| d.op == DeclOp::Drop)
        .filter_map(|d| d.name.as_ref().map(|n| seg_text(&n.object)))
        .collect();
    assert_eq!(type_drops, vec!["t1", "t2"]);

    let schema_drops: Vec<_> = decls_of(&res, SqlDeclKind::Schema)
        .into_iter()
        .filter(|d| d.op == DeclOp::Drop)
        .filter_map(|d| d.name.as_ref().map(|n| seg_text(&n.object)))
        .collect();
    assert_eq!(schema_drops, vec!["s1", "s2"]);

    let trig_drops: Vec<_> = decls_of(&res, SqlDeclKind::Trigger)
        .into_iter()
        .filter(|d| d.op == DeclOp::Drop)
        .collect();
    assert_eq!(trig_drops.len(), 1);
    assert_eq!(
        trig_drops[0]
            .target_name
            .as_ref()
            .map(|n| seg_text(&n.object)),
        Some("u")
    );

    assert_eq!(res.descriptions.len(), 2);
    assert!(matches!(
        &res.descriptions[0].target,
        DescriptionTarget::Object(n) if seg_text(&n.object) == "fn"
    ));
    assert!(matches!(
        &res.descriptions[1].target,
        DescriptionTarget::Object(n) if seg_text(&n.object) == "s1"
    ));

    let part = decls_of(&res, SqlDeclKind::Table)
        .into_iter()
        .find(|d| d.op == DeclOp::Alter && d.table_relation.is_some())
        .expect("attached partition");
    assert_eq!(part.name.as_ref().map(|n| seg_text(&n.object)), Some("c"));
    assert!(matches!(
        &part.table_relation,
        Some(TableRelation::PartitionOf(parent)) if seg_text(&parent.object) == "p"
    ));

    let do_stmt = res.statements.last().expect("DO stmt");
    assert_eq!(do_stmt.outcome, StatementOutcome::KnownUnsupported);
}

// --- T-SQL facts inside proc bodies & multi-col DROP COLUMN ---

#[test]
fn tsql_proc_alter_table_create_index_and_multi_drop_column() {
    let sql = "\
CREATE PROCEDURE dbo.Maintain AS
BEGIN
    ALTER TABLE dbo.T ADD X int;
    CREATE INDEX IX_X ON dbo.T (X);
END;
GO
ALTER TABLE dbo.T DROP COLUMN a, b, c;
";
    let res = parse_sql_file("f13.sql", sql, &tsql_opts());
    assert_eq!(res.counts.not_read, 0);

    assert!(res.declarations.iter().any(|d| {
        d.kind == SqlDeclKind::Table
            && d.op == DeclOp::Alter
            && d.name.as_ref().is_some_and(|n| seg_text(&n.object) == "T")
    }));
    assert!(res.declarations.iter().any(|d| {
        d.kind == SqlDeclKind::Column
            && d.op == DeclOp::Create
            && d.name
                .as_ref()
                .and_then(|n| n.column.as_ref())
                .is_some_and(|c| seg_text(c) == "X")
    }));
    assert!(res.declarations.iter().any(|d| {
        d.kind == SqlDeclKind::Index
            && d.op == DeclOp::Create
            && d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == "IX_X")
    }));

    let col_drops: Vec<_> = decls_of(&res, SqlDeclKind::Column)
        .into_iter()
        .filter(|d| d.op == DeclOp::Drop)
        .filter_map(|d| d.name.as_ref()?.column.as_ref().map(seg_text))
        .collect();
    assert_eq!(col_drops, vec!["a", "b", "c"]);
}

// --- SQLAlchemy DeclarativeBase metadata = MetaData(schema=...) ---

#[test]
fn sqlalchemy_base_metadata_schema_and_dynamic_uncertainty() {
    let py = "\
from sqlalchemy import MetaData, Integer
from sqlalchemy.orm import DeclarativeBase, Mapped, mapped_column

class Base(DeclarativeBase):
    metadata = MetaData(schema=\"app\")

class Order(Base):
    __tablename__ = \"orders\"
    id: Mapped[int] = mapped_column(Integer, primary_key=True)

class DynBase(DeclarativeBase):
    metadata = MetaData(schema=get_schema())

class DynItem(DynBase):
    __tablename__ = \"items\"
    id: Mapped[int] = mapped_column(Integer, primary_key=True)
";
    let res = extract_sqlalchemy_sql("sa_meta.py", py, &SqlParseOptions::default());
    let find_cls = |name: &str| {
        res.iter()
            .find(|r| {
                matches!(
                    &r.origin,
                    elitea_code_parsers::sql_ast::SqlOrigin::OrmClass { class_name, .. }
                        if class_name == name
                )
            })
            .expect("orm class")
    };
    let order = decls_of(find_cls("Order"), SqlDeclKind::Table)[0];
    assert_eq!(order.certainty, Certainty::Certain);
    assert_eq!(
        order
            .name
            .as_ref()
            .and_then(|n| n.schema.as_ref())
            .map(seg_text),
        Some("app")
    );

    let dyn_item = decls_of(find_cls("DynItem"), SqlDeclKind::Table)[0];
    assert!(
        dyn_item
            .name
            .as_ref()
            .and_then(|n| n.schema.as_ref())
            .is_none()
    );
    assert_eq!(
        dyn_item.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );
}

// --- Dialect recognition for MySQL @@ and PG migration markers ---

#[test]
fn mysql_double_at_not_tsql_and_pg_migrations_detect_postgres() {
    let mysql_sql = "SELECT @@version; SET @@SESSION.sql_mode = '';";
    let mysql_res = parse_sql_file("ver.sql", mysql_sql, &SqlParseOptions::default());
    assert_ne!(mysql_res.recognition.dialect, SqlDialect::TSql);

    let pg_idx =
        "CREATE INDEX CONCURRENTLY idx_p ON app.items (project_id, id) WHERE retired_seq IS NULL;";
    let pg_res = parse_sql_file("0092_idx.sql", pg_idx, &SqlParseOptions::default());
    assert_eq!(pg_res.recognition.dialect, SqlDialect::Postgres);

    let rls_sql = "ALTER TABLE app.items ENABLE ROW LEVEL SECURITY;";
    let pg_rls_res = parse_sql_file("0093_rls.sql", rls_sql, &SqlParseOptions::default());
    assert_eq!(pg_rls_res.recognition.dialect, SqlDialect::Postgres);

    let pg_trig =
        "CREATE TRIGGER tr AFTER INSERT ON app.items FOR EACH ROW EXECUTE FUNCTION app.fn();";
    let pg_trig_res = parse_sql_file("0094_trig.sql", pg_trig, &SqlParseOptions::default());
    assert_eq!(pg_trig_res.recognition.dialect, SqlDialect::Postgres);
}
