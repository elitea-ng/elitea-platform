//! Interleaved unsupported DDL statement mutation checks and T-SQL/PostgreSQL
//! control-flow, `USE` block scoping, drop-filter, and rollback certainty tests.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DynamicSqlForm, NameSegment, SqlDeclKind, SqlDialect, SqlFileParseResult,
    SqlParseOptions, StatementContext, StatementOutcome, UncertaintyReason, parse_sql_file,
};
use std::collections::BTreeSet;

fn parse_with(sql: &str, dialect: SqlDialect) -> SqlFileParseResult {
    parse_sql_file(
        "flow_and_mutations.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(dialect),
            ..SqlParseOptions::default()
        },
    )
}

fn seg_text(seg: &NameSegment) -> &str {
    match seg {
        NameSegment::Identifier(p) => p.text.as_str(),
        NameSegment::Placeholder(p) => p.name.as_deref().unwrap_or(""),
        NameSegment::Mixed { written, .. } => written.as_str(),
    }
}

fn has_decl(res: &SqlFileParseResult, op: DeclOp, kind: SqlDeclKind, obj: &str) -> bool {
    res.declarations.iter().any(|d| {
        d.op == op
            && d.kind == kind
            && d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object).eq_ignore_ascii_case(obj))
    })
}

fn decl_certainty(
    res: &SqlFileParseResult,
    op: DeclOp,
    kind: SqlDeclKind,
    obj: &str,
) -> Option<Certainty> {
    res.declarations
        .iter()
        .find(|d| {
            d.op == op
                && d.kind == kind
                && d.name
                    .as_ref()
                    .is_some_and(|n| seg_text(&n.object).eq_ignore_ascii_case(obj))
        })
        .map(|d| d.certainty)
}

fn decl_stmt_context<'a>(
    res: &'a SqlFileParseResult,
    kind: SqlDeclKind,
    obj: &str,
) -> Option<&'a StatementContext> {
    let decl = res.declarations.iter().find(|d| {
        d.kind == kind
            && d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object).eq_ignore_ascii_case(obj))
    })?;
    let meta = res
        .statements
        .iter()
        .find(|s| s.statement_idx == decl.statement_idx)?;
    res.contexts.get(usize::try_from(meta.context_idx).ok()?)
}

const TSQL_MUTATIONS: &[&str] = &[
    "CREATE XML SCHEMA COLLECTION dbo.Xsd AS N'<x/>'",
    "CREATE ASYMMETRIC KEY ak WITH ALGORITHM = RSA_2048",
    "CREATE SYMMETRIC KEY sk WITH ALGORITHM = AES_256 ENCRYPTION BY PASSWORD = 'x'",
    "CREATE CERTIFICATE c1 WITH SUBJECT = 's'",
    "CREATE CREDENTIAL cr WITH IDENTITY = 'i'",
    "CREATE SERVER AUDIT a1 TO FILE (FILEPATH = 'c:\\a')",
    "CREATE DATABASE AUDIT SPECIFICATION das FOR SERVER AUDIT a1 ADD (SELECT ON SCHEMA::dbo BY public)",
    "CREATE EVENT SESSION es ON SERVER ADD EVENT sqlserver.rpc_completed",
    "CREATE ENDPOINT ep STATE = STARTED AS TCP (LISTENER_PORT = 5022) FOR DATABASE_MIRRORING (ROLE = ALL)",
    "CREATE RESOURCE POOL rp WITH (MAX_CPU_PERCENT = 50)",
    "CREATE WORKLOAD GROUP wg USING rp",
    "CREATE AVAILABILITY GROUP ag FOR DATABASE d1 REPLICA ON N's' WITH (ENDPOINT_URL = N'tcp://s:5022', AVAILABILITY_MODE = SYNCHRONOUS_COMMIT, FAILOVER_MODE = MANUAL)",
    "CREATE CONTRACT ct (m1 SENT BY INITIATOR)",
    "CREATE ROUTE rt WITH ADDRESS = 'LOCAL'",
    "CREATE REMOTE SERVICE BINDING rsb TO SERVICE 's' WITH USER = u",
    "CREATE FULLTEXT STOPLIST fs FROM SYSTEM STOPLIST",
    "CREATE SELECTIVE XML INDEX sxi ON dbo.t (x) FOR (p1 = '/a/b')",
    "CREATE APPLICATION ROLE ar WITH PASSWORD = 'x'",
    "CREATE DATABASE NewDb",
    "CREATE EXTERNAL LIBRARY el FROM (CONTENT = 'c:\\x.zip') WITH (LANGUAGE = 'R')",
    "CREATE COLUMN MASTER KEY cmk WITH (KEY_STORE_PROVIDER_NAME = 'p', KEY_PATH = 'k')",
    "CREATE DEFAULT dbo.df AS 0",
    "CREATE RULE dbo.rl AS @x > 0",
    "ALTER AUTHORIZATION ON OBJECT::dbo.t TO bob",
    "ALTER DATABASE CURRENT SET RECOVERY SIMPLE",
    "ALTER DATABASE NewDb MODIFY NAME = NewerDb",
    "ALTER QUEUE q1 WITH STATUS = OFF",
    "ALTER FULLTEXT INDEX ON dbo.t ADD (c1)",
    "ALTER SECURITY POLICY dbo.sp WITH (STATE = OFF)",
    "ALTER XML SCHEMA COLLECTION dbo.Xsd ADD N'<y/>'",
    "ALTER SCHEMA arch TRANSFER dbo.t",
    "ALTER TABLE dbo.t SWITCH TO dbo.t_arch",
    "ALTER TABLE dbo.t SET (LOCK_ESCALATION = AUTO)",
    "ALTER TABLE dbo.t ENABLE CHANGE_TRACKING",
    "ALTER TABLE dbo.t DISABLE TRIGGER ALL",
    "ALTER TABLE dbo.t REBUILD",
    "ALTER TABLE dbo.t ALTER COLUMN c1 ADD MASKED WITH (FUNCTION = 'default()')",
    "ALTER TABLE dbo.t DROP PERIOD FOR SYSTEM_TIME",
    "ALTER TABLE dbo.t NOCHECK CONSTRAINT ALL",
    "DROP PARTITION SCHEME ps",
    "DROP ASSEMBLY asm",
    "DROP DATABASE OldDb",
    "DROP LOGIN lg",
    "DROP USER us",
    "DROP ROLE ro",
    "DROP STATISTICS dbo.t.st1",
    "DROP FULLTEXT INDEX ON dbo.t",
    "DROP SECURITY POLICY dbo.sp",
    "DROP EXTERNAL TABLE dbo.et",
    "DROP AGGREGATE dbo.ag",
    "DROP XML SCHEMA COLLECTION dbo.Xsd",
    "DROP DEFAULT dbo.df",
    "BACKUP DATABASE d1 TO DISK = 'x.bak'",
    "RESTORE DATABASE d1 FROM DISK = 'x.bak'",
    "BULK INSERT dbo.t FROM 'x.csv' WITH (FIRSTROW = 2)",
    "DISABLE TRIGGER dbo.tr ON dbo.t",
    "FROBNICATE TABLE dbo.t",
    "EXEC sp_addtype 'Phone2', 'varchar(20)'",
    "EXEC sp_bindrule 'dbo.rl', 'dbo.t.c1'",
    "EXEC sp_dropindex 'dbo.t', 'ix'",
    "EXEC sp_changeobjectowner 'dbo.t', 'bob'",
    "EXEC sp_addlinkedserver 'S2'",
    "EXEC sys.sp_cdc_enable_table @source_schema = N'dbo', @source_name = N't', @role_name = NULL",
    "EXEC sp_fulltext_table 'dbo.t', 'create', 'ft', 'pk'",
];

const PG_MUTATIONS: &[&str] = &[
    "CREATE ACCESS METHOD am TYPE TABLE HANDLER h",
    "CREATE CONVERSION cv FOR 'UTF8' TO 'LATIN1' FROM f",
    "CREATE DATABASE nd",
    "CREATE FOREIGN DATA WRAPPER fw",
    "CREATE LANGUAGE pl",
    "CREATE OPERATOR CLASS oc FOR TYPE int USING btree AS OPERATOR 1 <",
    "CREATE OPERATOR FAMILY of1 USING btree",
    "CREATE TEXT SEARCH CONFIGURATION tc (COPY = english)",
    "CREATE TEXT SEARCH DICTIONARY td (TEMPLATE = simple)",
    "CREATE TRANSFORM FOR hstore LANGUAGE plpython3u (FROM SQL WITH FUNCTION f(internal))",
    "CREATE TABLESPACE ts LOCATION '/x'",
    "CREATE GROUP g1",
    "CREATE USER u1",
    "CREATE RULE r1 AS ON INSERT TO t DO NOTHING",
    "CREATE EXTENSION hstore",
    "CREATE STATISTICS s1 ON a, b FROM t",
    "CREATE AGGREGATE ag (int) (sfunc = f, stype = int)",
    "CREATE EVENT TRIGGER et ON ddl_command_end EXECUTE FUNCTION f()",
    "ALTER AGGREGATE ag(int) RENAME TO ag2",
    "ALTER COLLATION c1 REFRESH VERSION",
    "ALTER DATABASE nd SET work_mem = '1MB'",
    "ALTER DATABASE nd RENAME TO nd2",
    "ALTER EXTENSION hstore UPDATE",
    "ALTER EXTENSION hstore ADD TABLE t",
    "ALTER FUNCTION f(int) SET search_path = a",
    "ALTER FUNCTION f(int) DEPENDS ON EXTENSION hstore",
    "ALTER GROUP g1 ADD USER u1",
    "ALTER INDEX i1 SET TABLESPACE ts",
    "ALTER LARGE OBJECT 1 OWNER TO u1",
    "ALTER MATERIALIZED VIEW mv CLUSTER ON i1",
    "ALTER OPERATOR + (int, int) OWNER TO u1",
    "ALTER POLICY p1 ON t RENAME TO p2",
    "ALTER PUBLICATION pb ADD TABLE t",
    "ALTER ROLE u1 SET search_path = a",
    "ALTER RULE r1 ON t RENAME TO r2",
    "ALTER SEQUENCE s1 RESTART",
    "ALTER SERVER sv OPTIONS (SET host 'h')",
    "ALTER STATISTICS s1 SET STATISTICS 100",
    "ALTER SYSTEM SET work_mem = '1MB'",
    "ALTER TABLE t CLUSTER ON i1",
    "ALTER TABLE t SET LOGGED",
    "ALTER TABLE t SET (fillfactor = 70)",
    "ALTER TABLE t OWNER TO u1",
    "ALTER TABLE t ENABLE ROW LEVEL SECURITY",
    "ALTER TABLE t NO INHERIT b",
    "ALTER TABLE t OF ty",
    "ALTER TABLE t NOT OF",
    "ALTER TABLE t DETACH PARTITION p FINALIZE",
    "ALTER TABLE t VALIDATE CONSTRAINT c",
    "ALTER TABLE t ALTER CONSTRAINT c DEFERRABLE",
    "ALTER TABLE t RENAME CONSTRAINT a TO b",
    "ALTER TEXT SEARCH CONFIGURATION tc ADD MAPPING FOR word WITH simple",
    "ALTER TRIGGER tr ON t DEPENDS ON EXTENSION hstore",
    "ALTER TYPE ty OWNER TO u1",
    "ALTER TYPE ty ADD VALUE 'x'",
    "ALTER VIEW v ALTER COLUMN a SET DEFAULT 1",
    "ALTER VIEW v OWNER TO u1",
    "DROP ACCESS METHOD am",
    "DROP AGGREGATE ag(int)",
    "DROP CAST (int AS text)",
    "DROP COLLATION c1",
    "DROP DATABASE nd",
    "DROP EVENT TRIGGER et",
    "DROP EXTENSION hstore",
    "DROP FOREIGN DATA WRAPPER fw",
    "DROP OPERATOR + (int, int)",
    "DROP OWNED BY u1",
    "DROP POLICY p1 ON t",
    "DROP PUBLICATION pb",
    "DROP ROLE u1",
    "DROP ROUTINE f1",
    "DROP RULE r1 ON t",
    "DROP SERVER sv",
    "DROP STATISTICS s1",
    "DROP TABLESPACE ts",
    "DROP USER MAPPING FOR u1 SERVER sv",
    "REASSIGN OWNED BY a TO b",
    "REFRESH MATERIALIZED VIEW mv",
    "SECURITY LABEL ON TABLE t IS 'x'",
    "IMPORT FOREIGN SCHEMA a FROM SERVER sv INTO b",
    "COMMENT ON POLICY p1 ON t IS 'x'",
    "COMMENT ON EXTENSION hstore IS 'x'",
    "FROBNICATE TABLE t",
    "DO $$ BEGIN CREATE TABLE hidden (id int); END $$",
];

fn build_interleaved(
    mutations: &[&str],
    goods: &[fn(usize) -> String],
    sep: &str,
) -> (String, Vec<usize>) {
    let mut sql = String::new();
    let mut mut_starts = Vec::with_capacity(mutations.len());
    for (idx, &m) in mutations.iter().enumerate() {
        let g = goods[idx % goods.len()](idx);
        sql.push_str(&g);
        sql.push_str(sep);
        mut_starts.push(sql.len());
        sql.push_str(m);
        sql.push_str(sep);
    }
    sql.push_str(&goods[0](mutations.len()));
    sql.push_str(sep);
    (sql, mut_starts)
}

fn stmt_at_byte(
    res: &SqlFileParseResult,
    byte: usize,
) -> Option<&elitea_code_parsers::sql_ast::StatementMeta> {
    let b = u32::try_from(byte).ok()?;
    res.statements
        .iter()
        .find(|s| s.span.start_byte <= b && b < s.span.end_byte)
}

#[test]
fn tsql_unsupported_ddl_interleaved_never_drops_siblings() {
    let goods: [fn(usize) -> String; 4] = [
        |n| format!("CREATE TABLE dbo.g{n} (Id int NOT NULL, N varchar(10))"),
        |n| format!("CREATE VIEW dbo.gv{n} AS SELECT 1 AS a"),
        |n| format!("CREATE INDEX gi{n} ON dbo.g (N)"),
        |n| format!("ALTER TABLE dbo.g ADD gc{n} int"),
    ];
    let (sql, mut_starts) = build_interleaved(TSQL_MUTATIONS, &goods, "\nGO\n");
    let res = parse_with(&sql, SqlDialect::TSql);
    let allow_non_counted: BTreeSet<usize> = (0..TSQL_MUTATIONS.len())
        .filter(|&i| {
            let s = TSQL_MUTATIONS[i];
            s.starts_with("DROP EXTERNAL TABLE")
                || s.contains("ADD MASKED")
                || s.starts_with("EXEC sp_addlinkedserver")
                || s.starts_with("EXEC sys.sp_cdc_enable_table")
                || s.starts_with("EXEC sp_fulltext_table")
        })
        .collect();
    let mut mut_idx_set = BTreeSet::new();
    for (idx, &start) in mut_starts.iter().enumerate() {
        let stmt = stmt_at_byte(&res, start).expect("mutation stmt present");
        mut_idx_set.insert(stmt.statement_idx);
        if !allow_non_counted.contains(&idx) {
            assert!(
                matches!(
                    stmt.outcome,
                    StatementOutcome::KnownUnsupported | StatementOutcome::NotRead
                ),
                "T-SQL mutation #{idx} `{}` must be counted, got {:?}",
                TSQL_MUTATIONS[idx],
                stmt.outcome
            );
        }
    }
    for s in &res.statements {
        if !mut_idx_set.contains(&s.statement_idx) {
            assert_eq!(s.outcome, StatementOutcome::ReadWithFacts, "good stmt lost");
        }
    }
}

#[test]
fn postgres_unsupported_ddl_interleaved_never_drops_siblings() {
    let goods: [fn(usize) -> String; 4] = [
        |n| format!("CREATE TABLE g{n} (id int NOT NULL, n text)"),
        |n| format!("CREATE VIEW gv{n} AS SELECT 1 AS a"),
        |n| format!("CREATE INDEX gi{n} ON g (n)"),
        |n| format!("ALTER TABLE g ADD COLUMN gc{n} int"),
    ];
    let (sql, mut_starts) = build_interleaved(PG_MUTATIONS, &goods, ";\n");
    let res = parse_with(&sql, SqlDialect::Postgres);
    let mut mut_idx_set = BTreeSet::new();
    for (idx, &start) in mut_starts.iter().enumerate() {
        let stmt = stmt_at_byte(&res, start).expect("pg mutation stmt present");
        mut_idx_set.insert(stmt.statement_idx);
        if PG_MUTATIONS[idx] == "ALTER SEQUENCE s1 RESTART" {
            assert_eq!(stmt.outcome, StatementOutcome::ReadWithFacts);
        } else {
            assert!(
                matches!(
                    stmt.outcome,
                    StatementOutcome::KnownUnsupported | StatementOutcome::NotRead
                ),
                "PG mutation #{idx} `{}` must be counted, got {:?}",
                PG_MUTATIONS[idx],
                stmt.outcome
            );
        }
    }
    for s in &res.statements {
        if !mut_idx_set.contains(&s.statement_idx) {
            assert_eq!(
                s.outcome,
                StatementOutcome::ReadWithFacts,
                "good PG stmt lost"
            );
        }
    }
}

#[test]
fn tsql_unsupported_ddl_inside_proc_and_if_blocks() {
    for &m in TSQL_MUTATIONS {
        if m == "DROP EXTERNAL TABLE dbo.et"
            || m.contains("ADD MASKED")
            || m.starts_with("EXEC sp_addlinkedserver")
            || m.starts_with("EXEC sys.sp_cdc_enable_table")
            || m.starts_with("EXEC sp_fulltext_table")
        {
            continue;
        }
        let proc_sql = format!(
            "CREATE PROCEDURE dbo.host AS\nBEGIN\n  SELECT 1;\n  {m};\n  DROP TABLE dbo.z;\nEND\nGO\n"
        );
        let proc_res = parse_with(&proc_sql, SqlDialect::TSql);
        let host_certain =
            decl_certainty(&proc_res, DeclOp::Create, SqlDeclKind::Procedure, "host");
        let proc_ok = proc_res.statements[0].outcome != StatementOutcome::ReadWithFacts
            || !matches!(host_certain, Some(Certainty::Certain));
        assert!(proc_ok, "proc silently stayed certain for `{m}`");

        let if_sql = format!("IF 1 = 1\nBEGIN\n  {m};\n  DROP TABLE dbo.z;\nEND\nGO\n");
        let if_res = parse_with(&if_sql, SqlDialect::TSql);
        let if_ok = (if_res.counts.known_unsupported + if_res.counts.not_read) > 0
            || if_res
                .declarations
                .iter()
                .any(|d| !matches!(d.certainty, Certainty::Certain));
        assert!(if_ok, "IF BEGIN END silently stayed certain for `{m}`");
    }
}

#[test]
fn tsql_drop_object_kinds_and_unsupported_drops() {
    let bad_drops = "\
DROP PARTITION FUNCTION pf\nGO\n\
DROP PARTITION SCHEME ps\nGO\n\
DROP FULLTEXT INDEX ON dbo.t\nGO\n\
DROP XML SCHEMA COLLECTION dbo.Xsd\nGO\n\
DROP MESSAGE TYPE [//x/y]\nGO\n\
DROP STATISTICS dbo.t.st1\nGO\n\
DROP EXTERNAL DATA SOURCE ds\nGO\n\
DROP EXTERNAL FILE FORMAT ff\nGO\n\
DROP TRIGGER trgDb ON DATABASE\nGO\n\
DROP TRIGGER trgSrv ON ALL SERVER\nGO\n";
    let bad_res = parse_with(bad_drops, SqlDialect::TSql);
    assert!(
        bad_res.declarations.is_empty(),
        "{:?}",
        bad_res.declarations
    );
    assert_eq!(bad_res.counts.known_unsupported, 10);

    let good_drops = "\
DROP EXTERNAL TABLE dbo.et\nGO\n\
DROP TABLE dbo.t1, #tmp1\nGO\n\
DROP VIEW IF EXISTS dbo.v1\nGO\n\
DROP PROCEDURE dbo.p1\nGO\n\
DROP PROC dbo.p2\nGO\n\
DROP FUNCTION dbo.f1\nGO\n\
DROP TRIGGER dbo.tr1\nGO\n\
DROP TRIGGER [Database]\nGO\n\
DROP SCHEMA s1\nGO\n\
DROP SEQUENCE dbo.sq1\nGO\n\
DROP SYNONYM dbo.sy1\nGO\n\
DROP TYPE dbo.ty1\nGO\n\
DROP INDEX dbo.t.ix_old\nGO\n\
DROP INDEX IF EXISTS ix2 ON dbo.t\nGO\n";
    let good_res = parse_with(good_drops, SqlDialect::TSql);
    assert_eq!(good_res.counts.known_unsupported, 0);
    assert_eq!(good_res.counts.not_read, 0);
    assert!(has_decl(&good_res, DeclOp::Drop, SqlDeclKind::Table, "et"));
    assert!(has_decl(
        &good_res,
        DeclOp::Drop,
        SqlDeclKind::TempTable,
        "#tmp1"
    ));
    assert!(has_decl(
        &good_res,
        DeclOp::Drop,
        SqlDeclKind::Trigger,
        "Database"
    ));
    assert!(has_decl(
        &good_res,
        DeclOp::Drop,
        SqlDeclKind::Index,
        "ix_old"
    ));
    assert!(has_decl(&good_res, DeclOp::Drop, SqlDeclKind::Index, "ix2"));
}

#[test]
fn tsql_use_database_in_blocks_and_branches() {
    let r1 = "\
USE Main\nGO\n\
IF 1=1 BEGIN USE Alt CREATE TABLE dbo.n1 (Id int) USE Main END\nGO\n\
BEGIN USE Alt CREATE TABLE dbo.n2 (Id int) END\nGO\n\
CREATE TABLE dbo.n3 (Id int)\nGO\n\
BEGIN TRY USE Main CREATE TABLE dbo.n4 (Id int) END TRY BEGIN CATCH THROW END CATCH\nGO\n\
IF 1=0 USE Alt ELSE USE Third\nGO\n\
CREATE TABLE dbo.n5 (Id int)\nGO\n";
    let res1 = parse_with(r1, SqlDialect::TSql);

    let c1 = decl_stmt_context(&res1, SqlDeclKind::Table, "n1").expect("n1 ctx");
    assert_eq!(c1.database.as_ref().map(seg_text), Some("Alt"));
    assert_eq!(
        c1.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );
    assert_eq!(
        decl_certainty(&res1, DeclOp::Create, SqlDeclKind::Table, "n1"),
        Some(Certainty::Certain)
    );

    let c2 = decl_stmt_context(&res1, SqlDeclKind::Table, "n2").expect("n2 ctx");
    assert_eq!(c2.database.as_ref().map(seg_text), Some("Alt"));
    assert_eq!(c2.certainty, Certainty::Certain);
    let c3 = decl_stmt_context(&res1, SqlDeclKind::Table, "n3").expect("n3 ctx");
    assert_eq!(c3.database.as_ref().map(seg_text), Some("Alt"));
    assert_eq!(c3.certainty, Certainty::Certain);

    let c4 = decl_stmt_context(&res1, SqlDeclKind::Table, "n4").expect("n4 ctx");
    assert_eq!(c4.database.as_ref().map(seg_text), Some("Main"));
    assert_eq!(c4.certainty, Certainty::Certain);

    let c5 = decl_stmt_context(&res1, SqlDeclKind::Table, "n5").expect("n5 ctx");
    assert!(c5.database.is_none());
    assert_eq!(
        c5.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );

    let r2 = "USE Main\nGO\nIF 1=1 USE Alt\nGO\nCREATE TABLE dbo.n5 (Id int)\nGO\n";
    let res2 = parse_with(r2, SqlDialect::TSql);
    let r2c = decl_stmt_context(&res2, SqlDeclKind::Table, "n5").expect("r2 n5 ctx");
    assert!(r2c.database.is_none());
    assert_eq!(
        r2c.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );

    let q6_mix = "\
USE Main\nGO\n\
IF DB_ID('Alt') IS NOT NULL BEGIN USE Alt CREATE TABLE dbo.a3 (Id int) END CREATE TABLE dbo.a4 (Id int)\nGO\n\
USE Main\nGO\n\
EXEC('USE Alt')\nGO\n\
CREATE TABLE dbo.a7 (Id int)\nGO\n\
IF 1=1 BEGIN USE Alt CREATE TABLE dbo.m1 (Id int) USE Third CREATE TABLE dbo.m2 (Id int) END\nGO\n";
    let res6 = parse_with(q6_mix, SqlDialect::TSql);
    let ca3 = decl_stmt_context(&res6, SqlDeclKind::Table, "a3").expect("a3 ctx");
    assert_eq!(ca3.database.as_ref().map(seg_text), Some("Alt"));
    assert_eq!(
        ca3.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );
    let ca4 = decl_stmt_context(&res6, SqlDeclKind::Table, "a4").expect("a4 ctx");
    assert!(ca4.database.is_none());
    assert_eq!(
        ca4.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );
    assert_eq!(res6.dynamic_sql.len(), 1);
    let ca7 = decl_stmt_context(&res6, SqlDeclKind::Table, "a7").expect("a7 ctx");
    assert_eq!(ca7.database.as_ref().map(seg_text), Some("Main"));
    assert_eq!(ca7.certainty, Certainty::Certain);
    assert_eq!(
        decl_certainty(&res6, DeclOp::Create, SqlDeclKind::Table, "m1"),
        Some(Certainty::Uncertain(UncertaintyReason::ContextUnknown))
    );
    assert_eq!(
        decl_certainty(&res6, DeclOp::Create, SqlDeclKind::Table, "m2"),
        Some(Certainty::Uncertain(UncertaintyReason::ContextUnknown))
    );
}

#[test]
fn tsql_alter_add_default_and_graph_edge_constraints() {
    let alone = "\
ALTER TABLE dbo.t1 ADD CONSTRAINT df1 DEFAULT 0 FOR Id\nGO\n\
ALTER TABLE dbo.o ADD CONSTRAINT d1 DEFAULT 0 FOR a, CONSTRAINT d2 DEFAULT 1 FOR b\nGO\n";
    let res_alone = parse_with(alone, SqlDialect::TSql);
    assert!(
        res_alone.declarations.is_empty(),
        "{:?}",
        res_alone.declarations
    );
    assert_eq!(res_alone.counts.known_unsupported, 2);

    let mixed_pk = "ALTER TABLE [dbo].[Orders] WITH NOCHECK ADD \
        CONSTRAINT [DF_Orders_Freight] DEFAULT (0) FOR [Freight], \
        CONSTRAINT [PK_Orders] PRIMARY KEY NONCLUSTERED ([OrderID]), \
        CONSTRAINT [CK_Q] CHECK ([Qty] > 0)\nGO\n";
    let res_pk = parse_with(mixed_pk, SqlDialect::TSql);
    assert_eq!(
        decl_certainty(&res_pk, DeclOp::Alter, SqlDeclKind::Table, "Orders"),
        Some(Certainty::Uncertain(
            UncertaintyReason::UnsupportedConstruct
        ))
    );
    assert_eq!(
        decl_certainty(
            &res_pk,
            DeclOp::Create,
            SqlDeclKind::PrimaryKey,
            "PK_Orders"
        ),
        Some(Certainty::Certain)
    );

    let with_unique =
        "ALTER TABLE dbo.o ADD CONSTRAINT d2 DEFAULT 1 FOR b, CONSTRAINT q1 UNIQUE (a)\nGO\n";
    let unique_out = parse_with(with_unique, SqlDialect::TSql);
    assert_eq!(
        decl_certainty(&unique_out, DeclOp::Alter, SqlDeclKind::Table, "o"),
        Some(Certainty::Uncertain(
            UncertaintyReason::UnsupportedConstruct
        ))
    );

    let mixed_col = "ALTER TABLE dbo.o ADD b int, DEFAULT 1 FOR a\nGO\n";
    let res_col = parse_with(mixed_col, SqlDialect::TSql);
    assert_eq!(
        decl_certainty(&res_col, DeclOp::Alter, SqlDeclKind::Table, "o"),
        Some(Certainty::Uncertain(
            UncertaintyReason::UnsupportedConstruct
        ))
    );

    let edge = "CREATE TABLE dbo.p1 (a int, CONSTRAINT e CONNECTION (dbo.x TO dbo.y))\nGO\n\
                CREATE TABLE dbo.p2 (a int, CONSTRAINT e2 CONNECTION (dbo.x TO dbo.y)) AS EDGE\nGO\n";
    let res_edge = parse_with(edge, SqlDialect::TSql);
    assert_eq!(
        decl_certainty(&res_edge, DeclOp::Create, SqlDeclKind::Table, "p1"),
        Some(Certainty::Certain)
    );
    assert_eq!(
        decl_certainty(&res_edge, DeclOp::Create, SqlDeclKind::Table, "p2"),
        Some(Certainty::Certain)
    );
}

#[test]
fn tsql_conditional_jump_noexec_and_rollback_certainty() {
    let q2 = "\
CREATE PROCEDURE dbo.early @x int AS\n\
BEGIN\n\
  IF @x IS NULL RETURN;\n\
  CREATE TABLE dbo.after_return (Id int);\n\
  WHILE @x > 0 BEGIN CREATE TABLE dbo.in_while (Id int); SET @x = @x - 1; END\n\
  GOTO done;\n\
  DROP TABLE dbo.skipped;\n\
done:\n\
  DROP TABLE dbo.at_label;\n\
END\nGO\n\
IF OBJECT_ID('dbo.q') IS NULL SET NOEXEC ON\nGO\n\
CREATE TABLE dbo.maybe (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n\
CREATE TABLE dbo.sure (Id int)\nGO\n\
RETURN\nCREATE TABLE dbo.dead (Id int)\nGO\n\
BEGIN TRAN\nCREATE TABLE dbo.rolled (Id int)\nROLLBACK\nGO\n";
    let res = parse_with(q2, SqlDialect::TSql);
    for (op, tbl, want_cert, want_cond) in [
        (DeclOp::Create, "after_return", Certainty::Certain, true),
        (DeclOp::Create, "in_while", Certainty::Certain, true),
        (DeclOp::Create, "maybe", Certainty::Certain, true),
        (DeclOp::Create, "sure", Certainty::Certain, false),
        (
            DeclOp::Drop,
            "skipped",
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            true,
        ),
        (
            DeclOp::Drop,
            "at_label",
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            true,
        ),
        (
            DeclOp::Create,
            "dead",
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            true,
        ),
        (
            DeclOp::Create,
            "rolled",
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            false,
        ),
    ] {
        let decl = res
            .declarations
            .iter()
            .find(|d| {
                d.op == op
                    && d.kind == SqlDeclKind::Table
                    && d.name
                        .as_ref()
                        .is_some_and(|n| seg_text(&n.object).eq_ignore_ascii_case(tbl))
            })
            .expect("q2 table decl");
        assert_eq!(decl.certainty, want_cert, "q2 certainty mismatch on {tbl}");
        assert_eq!(
            decl.placement.conditional, want_cond,
            "q2 conditional mismatch on {tbl}"
        );
        if op == DeclOp::Create {
            assert!(
                !decl.columns.is_empty() && decl.columns.iter().all(|c| c.certainty == want_cert),
                "q2 {tbl} columns certainty mismatch: {:?}",
                decl.columns
            );
        }
    }

    let pg_rb = "BEGIN; ALTER TABLE a.t ADD COLUMN m1 int; ROLLBACK;";
    let pg_res = parse_with(pg_rb, SqlDialect::Postgres);
    assert_eq!(
        decl_certainty(&pg_res, DeclOp::Alter, SqlDeclKind::Table, "t"),
        Some(Certainty::Uncertain(
            UncertaintyReason::UnsupportedConstruct
        ))
    );
    assert!(
        pg_res
            .declarations
            .iter()
            .all(|d| !matches!(d.certainty, Certainty::Certain))
    );
}

#[test]
fn tsql_unconditional_noexec_marks_following_uncertain() {
    let uncond_sql = "\
SET NOEXEC ON\nGO\n\
CREATE TABLE dbo.uncond_noexec (Id int)\nGO\n\
USE OtherDb\nGO\n\
CREATE TABLE dbo.after_uncond_use (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n\
USE Main\nGO\n\
CREATE TABLE dbo.recovered (Id int)\nGO\n";
    let uncond_res = parse_with(uncond_sql, SqlDialect::TSql);
    assert_eq!(
        decl_certainty(
            &uncond_res,
            DeclOp::Create,
            SqlDeclKind::Table,
            "uncond_noexec"
        ),
        Some(Certainty::Uncertain(
            UncertaintyReason::UnsupportedConstruct
        ))
    );
    let lost_ctx = decl_stmt_context(&uncond_res, SqlDeclKind::Table, "after_uncond_use")
        .expect("after_uncond_use ctx");
    assert!(lost_ctx.database.is_none());
    assert_eq!(
        lost_ctx.certainty,
        Certainty::Uncertain(UncertaintyReason::ContextUnknown)
    );
    let rec_ctx =
        decl_stmt_context(&uncond_res, SqlDeclKind::Table, "recovered").expect("recovered ctx");
    assert_eq!(rec_ctx.database.as_ref().map(seg_text), Some("Main"));
    assert_eq!(rec_ctx.certainty, Certainty::Certain);
    let uncond_tbl = uncond_res
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Table
                && d.name
                    .as_ref()
                    .is_some_and(|n| seg_text(&n.object).eq_ignore_ascii_case("uncond_noexec"))
        })
        .expect("uncond_noexec decl");
    assert!(
        !uncond_tbl.columns.is_empty()
            && uncond_tbl
                .columns
                .iter()
                .all(|c| c.certainty
                    == Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)),
        "uncond_noexec columns certainty mismatch: {:?}",
        uncond_tbl.columns
    );
}

#[test]
fn postgres_discard_and_tsql_proc_trigger_statistics() {
    let pg = "\
SET search_path TO custom_schema, public;\n\
CREATE TABLE before_discard (id int);\n\
DISCARD ALL;\n\
CREATE TABLE after_discard (id int);\n\
BEGIN;\n\
SET search_path TO rolled_sch;\n\
CREATE TABLE in_rb (id int);\n\
ROLLBACK;\n\
CREATE TABLE after_rb (id int);\n";
    let pg_res = parse_with(pg, SqlDialect::Postgres);
    let c_before =
        decl_stmt_context(&pg_res, SqlDeclKind::Table, "before_discard").expect("before");
    assert_eq!(c_before.search_path.len(), 2);
    let c_after = decl_stmt_context(&pg_res, SqlDeclKind::Table, "after_discard").expect("after");
    assert!(
        c_after.search_path.is_empty(),
        "DISCARD ALL must clear search_path"
    );
    assert_eq!(c_after.certainty, Certainty::Certain);
    assert_eq!(
        decl_certainty(&pg_res, DeclOp::Create, SqlDeclKind::Table, "in_rb"),
        Some(Certainty::Uncertain(
            UncertaintyReason::UnsupportedConstruct
        ))
    );
    let c_rb = decl_stmt_context(&pg_res, SqlDeclKind::Table, "after_rb").expect("after_rb");
    assert!(c_rb.search_path.is_empty(), "{:?}", c_rb.search_path);

    let tsql = "\
CREATE STATISTICS st1 ON dbo.T (a, b) WITH FULLSCAN\nGO\n\
EXEC sp_addtype 'Phone2', 'varchar(20)'\nGO\n\
EXEC sp_droptype 'Phone2'\nGO\n\
EXEC sp_dropindex 'dbo.t', 'ix'\nGO\n\
EXEC sp_changeobjectowner 'dbo.t', 'bob'\nGO\n\
EXEC sp_bindrule 'dbo.rl', 'dbo.t.c1'\nGO\n\
EXEC sp_unbindrule 'dbo.t.c1'\nGO\n\
EXEC sp_bindefault 'dbo.df', 'dbo.t.c1'\nGO\n\
EXEC sp_unbindefault 'dbo.t.c1'\nGO\n\
EXEC sp_MSforeachdb 'USE ?; CREATE TABLE dbo.a9 (Id int)'\nGO\n\
EXEC sp_MSforeachtable 'PRINT ''?'''\nGO\n\
CREATE TRIGGER trL ON ALL SERVER FOR LOGON AS ROLLBACK\nGO\n\
CREATE TRIGGER trD ON DATABASE FOR DROP_TABLE AS ROLLBACK\nGO\n";
    let t_res = parse_with(tsql, SqlDialect::TSql);
    assert!(t_res.declarations.is_empty(), "{:?}", t_res.declarations);
    assert_eq!(t_res.counts.known_unsupported, 11);
    assert_eq!(t_res.dynamic_sql.len(), 2);
    assert!(
        t_res
            .dynamic_sql
            .iter()
            .all(|d| d.form == DynamicSqlForm::ExecString)
    );
}
