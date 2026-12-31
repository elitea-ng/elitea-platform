//! SQL guards, conditional vs unconditional control-flow jumps,
//! drop-statement filtering, `USE` block scoping, and PostgreSQL savepoints/`DISCARD`.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, NameSegment, SqlDeclKind, SqlDeclaration, SqlDialect, SqlFileParseResult,
    SqlParseOptions, StatementContext, UncertaintyReason, parse_sql_file,
};

fn parse_with(sql: &str, dialect: SqlDialect) -> SqlFileParseResult {
    parse_sql_file(
        "guards_and_jumps.sql",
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

fn find_decl<'a>(
    res: &'a SqlFileParseResult,
    op: DeclOp,
    kind: SqlDeclKind,
    obj: &str,
) -> Option<&'a SqlDeclaration> {
    res.declarations.iter().find(|d| {
        d.op == op
            && d.kind == kind
            && d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object).eq_ignore_ascii_case(obj))
    })
}

fn decl_stmt_context<'a>(
    res: &'a SqlFileParseResult,
    decl: &SqlDeclaration,
) -> &'a StatementContext {
    let meta = res
        .statements
        .iter()
        .find(|s| s.statement_idx == decl.statement_idx)
        .expect("stmt meta");
    &res.contexts[usize::try_from(meta.context_idx).expect("ctx idx")]
}

#[test]
fn tsql_drop_variants_certainty_and_unsupported() {
    let b1_no = "\
DROP PARTITION FUNCTION IF EXISTS [pfYear];\nGO\n\
drop fulltext index on [sales].[Orders]\nGO\n\
DROP XML SCHEMA COLLECTION [hr].[Resume]\nGO\n\
DROP MESSAGE TYPE [//a/b/Type]\nGO\n\
DROP EXTERNAL TABLE IF EXISTS lake.clicks\nGO\n\
DROP TRIGGER IF EXISTS trgGuard, trgGuard2 ON DATABASE\nGO\n\
DROP /* old */ PARTITION /* x */ FUNCTION pfOld\nGO\n\
IF 1=1 DROP FULLTEXT INDEX ON dbo.t\nGO\n\
CREATE PROC dbo.cleanup AS DROP PARTITION FUNCTION pfA; DROP TABLE dbo.keepme\nGO\n";
    let no_res = parse_with(b1_no, SqlDialect::TSql);
    assert!(
        find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Function, "pfYear").is_none()
            && find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Index, "Orders").is_none()
            && find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Schema, "hr").is_none()
            && find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Schema, "Resume").is_none()
            && find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Trigger, "trgGuard").is_none()
            && find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Function, "pfOld").is_none(),
        "wrong drop emitted: {:?}",
        no_res.declarations
    );
    let clicks = find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Table, "clicks").expect("clicks");
    assert_eq!(clicks.certainty, Certainty::Certain);
    let keepme = find_decl(&no_res, DeclOp::Drop, SqlDeclKind::Table, "keepme").expect("keepme");
    assert_eq!(keepme.certainty, Certainty::Certain);
    let cleanup =
        find_decl(&no_res, DeclOp::Create, SqlDeclKind::Procedure, "cleanup").expect("cleanup");
    assert_eq!(
        cleanup.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(no_res.counts.known_unsupported, 7);

    let b1_yes = "\
DROP TABLE IF EXISTS dbo.[Partition], dbo.[Fulltext]\nGO\n\
DROP TABLE #a, dbo.b\nGO\n\
DROP VIEW dbo.[Type]\nGO\n\
DROP PROCEDURE IF EXISTS dbo.[Message]\nGO\n\
DROP PROC dbo.p1\nGO\n\
DROP FUNCTION dbo.[Partition], dbo.f2\nGO\n\
DROP TRIGGER sales.trg1, sales.trg2\nGO\n\
DROP SCHEMA IF EXISTS stage\nGO\n\
DROP SEQUENCE dbo.sq\nGO\n\
DROP SYNONYM IF EXISTS dbo.sy\nGO\n\
DROP TYPE dbo.ty\nGO\n\
DROP INDEX ix1 ON dbo.t\nGO\n\
DROP INDEX dbo.t.ix2\nGO\n\
DROP INDEX [Fulltext] ON dbo.[Xml]\nGO\n";
    let yes_res = parse_with(b1_yes, SqlDialect::TSql);
    assert_eq!(yes_res.counts.known_unsupported, 0);
    assert_eq!(yes_res.counts.not_read, 0);
    assert!(
        yes_res
            .declarations
            .iter()
            .all(|d| d.op == DeclOp::Drop && matches!(d.certainty, Certainty::Certain)),
        "expected all certain drops: {:?}",
        yes_res.declarations
    );
    assert!(find_decl(&yes_res, DeclOp::Drop, SqlDeclKind::Table, "Partition").is_some());
    assert!(find_decl(&yes_res, DeclOp::Drop, SqlDeclKind::Table, "Fulltext").is_some());
    assert!(find_decl(&yes_res, DeclOp::Drop, SqlDeclKind::Index, "Fulltext").is_some());
}

#[test]
fn tsql_use_database_across_nested_blocks() {
    let b2 = "\
USE Main\nGO\n\
CREATE TABLE dbo.y1 (Id int)\nGO\n\
USE Alt;\nCREATE TABLE dbo.y2 (Id int);\nUSE Main;\nCREATE TABLE dbo.y3 (Id int);\nGO\n\
CREATE TABLE dbo.y4 (Id int)\nGO\n\
BEGIN\n  USE Alt;\n  CREATE TABLE dbo.y5 (Id int);\nEND\nGO\n\
CREATE TABLE dbo.y6 (Id int)\nGO\n\
USE Main\nGO\n\
IF 1=1\nBEGIN\n  CREATE TABLE dbo.n1 (Id int);\n  USE Alt;\n  CREATE TABLE dbo.n2 (Id int);\nEND\nGO\n\
CREATE TABLE dbo.n3 (Id int)\nGO\n\
USE Main\nGO\n\
CREATE TABLE dbo.y7 (Id int)\nGO\n\
WHILE @i < 2 BEGIN USE Alt; CREATE TABLE dbo.n4 (Id int); SET @i += 1 END\nGO\n\
CREATE TABLE dbo.n5 (Id int)\nGO\n\
USE Main\nGO\n\
BEGIN TRY CREATE TABLE dbo.y8 (Id int) END TRY BEGIN CATCH USE Alt; CREATE TABLE dbo.n6 (Id int) END CATCH\nGO\n\
CREATE TABLE dbo.n7 (Id int)\nGO\n\
USE Main\nGO\n\
IF 1=1 PRINT 'x' ELSE BEGIN USE Alt; EXEC sp_addextendedproperty 'MS_Description','d','SCHEMA','dbo','TABLE','n8' END\nGO\n\
USE Main\nGO\n\
IF 1=1 BEGIN USE Alt; CREATE TABLE dbo.n9 (Id int); USE Main END\nGO\n\
CREATE TABLE dbo.n10 (Id int)\nGO\n\
USE Main\nGO\n\
CREATE TABLE dbo.y9 (Id int)\nGO\n";
    let res = parse_with(b2, SqlDialect::TSql);
    for (tbl, want_db) in [
        ("y1", "Main"),
        ("y2", "Alt"),
        ("y3", "Main"),
        ("y4", "Main"),
        ("y5", "Alt"),
        ("y6", "Alt"),
        ("y7", "Main"),
        ("y9", "Main"),
    ] {
        let decl = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, tbl).expect("y table");
        assert_eq!(decl.certainty, Certainty::Certain, "{tbl} certainty");
        let ctx = decl_stmt_context(&res, decl);
        assert_eq!(
            ctx.database.as_ref().map(seg_text),
            Some(want_db),
            "{tbl} db"
        );
        assert_eq!(ctx.certainty, Certainty::Certain, "{tbl} ctx certainty");
    }
    for tbl in ["n1", "n2", "n3", "n4", "n5", "n6", "n7", "y8", "n9", "n10"] {
        let decl = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, tbl).expect("n table");
        let ctx = decl_stmt_context(&res, decl);
        let certain_ctx =
            decl.certainty == Certainty::Certain && ctx.certainty == Certainty::Certain;
        assert!(
            !certain_ctx,
            "{tbl} must not have Certain decl + Certain ctx"
        );
    }
}

#[test]
fn tsql_alter_table_add_default_variants() {
    let b3 = "\
ALTER TABLE dbo.o ADD CONSTRAINT PK_o PRIMARY KEY (a), CONSTRAINT D1 DEFAULT (0) FOR b\nGO\n\
ALTER TABLE dbo.o WITH CHECK ADD DEFAULT (getdate()) FOR b, CONSTRAINT FK1 FOREIGN KEY (c) REFERENCES dbo.p (c)\nGO\n\
ALTER TABLE dbo.o ADD c int NULL, CONSTRAINT D2 DEFAULT 1 FOR b\nGO\n\
ALTER TABLE dbo.o ADD CONSTRAINT D3 DEFAULT 1 FOR b, CONSTRAINT D4 DEFAULT 1 FOR c, CONSTRAINT CK CHECK (b > 0), CONSTRAINT UQ UNIQUE (c)\nGO\n\
IF 1=1 ALTER TABLE dbo.o ADD CONSTRAINT UQ2 UNIQUE (c), CONSTRAINT D5 DEFAULT 1 FOR b\nGO\n\
CREATE PROC dbo.pp AS ALTER TABLE dbo.o ADD CONSTRAINT UQ3 UNIQUE (c), CONSTRAINT D6 DEFAULT 1 FOR b\nGO\n\
ALTER TABLE dbo.y ADD CONSTRAINT PK_y PRIMARY KEY CLUSTERED (a ASC) WITH (PAD_INDEX = OFF) ON [PRIMARY]\nGO\n\
ALTER TABLE dbo.y WITH CHECK ADD CONSTRAINT FK_y FOREIGN KEY (c) REFERENCES dbo.p (c) ON DELETE CASCADE\nGO\n\
ALTER TABLE dbo.y ADD CONSTRAINT CK_y CHECK (a > 0)\nGO\n\
ALTER TABLE dbo.y ADD CONSTRAINT UQ_y UNIQUE NONCLUSTERED (b)\nGO\n\
ALTER TABLE dbo.y ADD k int NOT NULL CONSTRAINT D_k DEFAULT (0), m int NULL\nGO\n\
ALTER TABLE dbo.y ADD PRIMARY KEY (a), UNIQUE (b), CHECK (c > 1)\nGO\n\
CREATE TABLE dbo.z (a int NOT NULL CONSTRAINT D_a DEFAULT 1, CONSTRAINT PK_z PRIMARY KEY (a), CONSTRAINT CK_z CHECK (a>0))\nGO\n";
    let res = parse_with(b3, SqlDialect::TSql);
    let o_alters: Vec<_> = res
        .declarations
        .iter()
        .filter(|d| {
            d.op == DeclOp::Alter
                && d.kind == SqlDeclKind::Table
                && d.name.as_ref().is_some_and(|n| seg_text(&n.object) == "o")
        })
        .collect();
    assert_eq!(o_alters.len(), 6);
    assert!(
        o_alters
            .iter()
            .all(|d| d.certainty == Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)),
        "all mixed DEFAULT FOR alters must be uncertain: {o_alters:?}"
    );
    let pp = find_decl(&res, DeclOp::Create, SqlDeclKind::Procedure, "pp").expect("pp");
    assert_eq!(
        pp.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    let y_and_z_certain = res
        .declarations
        .iter()
        .filter(|d| d.statement_idx >= 6)
        .all(|d| d.certainty == Certainty::Certain);
    assert!(
        y_and_z_certain,
        "plain alters and CREATE TABLE must stay Certain"
    );
}

#[test]
fn tsql_error_and_sqlcmd_env_guard_scripts_stay_certain() {
    let c1 = "\
SET NUMERIC_ROUNDABORT OFF\nGO\n\
SET ANSI_PADDING, ANSI_WARNINGS, CONCAT_NULL_YIELDS_NULL, ARITHABORT, QUOTED_IDENTIFIER, ANSI_NULLS ON\nGO\n\
SET XACT_ABORT ON\nGO\n\
SET TRANSACTION ISOLATION LEVEL Serializable\nGO\n\
BEGIN TRANSACTION\nGO\n\
IF @@ERROR <> 0 SET NOEXEC ON\nGO\n\
PRINT N'Creating [dbo].[Depot]'\nGO\n\
CREATE TABLE [dbo].[Depot] ([Id] [int] NOT NULL IDENTITY(1, 1), [Name] [nvarchar] (50) NOT NULL)\nGO\n\
IF @@ERROR <> 0 SET NOEXEC ON\nGO\n\
ALTER TABLE [dbo].[Depot] ADD CONSTRAINT [PK_Depot] PRIMARY KEY CLUSTERED ([Id])\nGO\n\
IF @@ERROR <> 0 SET NOEXEC ON\nGO\n\
CREATE PROCEDURE [dbo].[GetDepot] @Id int AS SELECT * FROM dbo.Depot WHERE Id = @Id\nGO\n\
IF @@ERROR <> 0 SET NOEXEC ON\nGO\n\
COMMIT TRANSACTION\nGO\n\
IF @@ERROR <> 0 SET NOEXEC ON\nGO\n\
DECLARE @Success AS BIT\nSET @Success = 1\nSET NOEXEC OFF\nIF (@Success = 1) PRINT 'The database update succeeded'\nELSE BEGIN\n\tIF @@TRANCOUNT > 0 ROLLBACK TRANSACTION\n\tPRINT 'The database update failed'\nEND\nGO\n";
    let res1 = parse_with(c1, SqlDialect::TSql);
    assert_eq!(res1.counts.known_unsupported, 0);
    for (op, kind, obj) in [
        (DeclOp::Create, SqlDeclKind::Table, "Depot"),
        (DeclOp::Alter, SqlDeclKind::Table, "Depot"),
        (DeclOp::Create, SqlDeclKind::PrimaryKey, "PK_Depot"),
        (DeclOp::Create, SqlDeclKind::Procedure, "GetDepot"),
    ] {
        let d = find_decl(&res1, op, kind, obj).expect("c1 decl");
        assert_eq!(d.certainty, Certainty::Certain, "c1 {obj}");
        assert!(!d.placement.conditional, "c1 {obj} unconditional");
    }

    let c2 = "\
SET ANSI_NULLS, ANSI_PADDING, ANSI_WARNINGS, ARITHABORT, CONCAT_NULL_YIELDS_NULL, QUOTED_IDENTIFIER ON;\nSET NUMERIC_ROUNDABORT OFF;\nGO\n\
:setvar DatabaseName \"Depot\"\n:on error exit\nGO\n\
:setvar __IsSqlCmdEnabled \"True\"\nGO\n\
IF N'$(__IsSqlCmdEnabled)' NOT LIKE N'True'\n    BEGIN\n        PRINT N'SQLCMD mode must be enabled to successfully execute this script.';\n        SET NOEXEC ON;\n    END\nGO\n\
USE [Depot];\nGO\n\
IF (SELECT OBJECT_ID('tempdb..#tmpErrors')) IS NOT NULL DROP TABLE #tmpErrors\nGO\n\
CREATE TABLE #tmpErrors (Error int)\nGO\n\
SET XACT_ABORT ON\nGO\nBEGIN TRANSACTION\nGO\n\
CREATE TABLE [dbo].[Lane] ([Id] INT NOT NULL, CONSTRAINT [PK_Lane] PRIMARY KEY CLUSTERED ([Id] ASC));\nGO\n\
IF @@ERROR <> 0 AND @@TRANCOUNT > 0\n    BEGIN\n        ROLLBACK;\n    END\nIF @@TRANCOUNT = 0\n    BEGIN\n        INSERT INTO #tmpErrors (Error) VALUES (1);\n        BEGIN TRANSACTION;\n    END\nGO\n\
CREATE VIEW [dbo].[vLane] AS SELECT Id FROM dbo.Lane;\nGO\n\
IF EXISTS (SELECT * FROM #tmpErrors) ROLLBACK TRANSACTION\nGO\n\
IF @@TRANCOUNT>0 BEGIN\nPRINT N'The transacted portion of the database update succeeded.'\nCOMMIT TRANSACTION\nEND\nELSE PRINT N'The transacted portion of the database update failed.'\nGO\n\
DROP TABLE #tmpErrors\nGO\n";
    let res2 = parse_with(c2, SqlDialect::TSql);
    for (op, kind, obj) in [
        (DeclOp::Create, SqlDeclKind::Table, "Lane"),
        (DeclOp::Create, SqlDeclKind::PrimaryKey, "PK_Lane"),
        (DeclOp::Create, SqlDeclKind::View, "vLane"),
    ] {
        let d = find_decl(&res2, op, kind, obj).expect("c2 decl");
        assert_eq!(d.certainty, Certainty::Certain, "c2 {obj}");
        assert!(!d.placement.conditional, "c2 {obj} unconditional");
        let ctx = decl_stmt_context(&res2, d);
        assert_eq!(ctx.database.as_ref().map(seg_text), Some("Depot"));
        assert_eq!(ctx.certainty, Certainty::Certain);
    }
}

#[test]
fn tsql_guard_vs_conditional_vs_unconditional_jumps() {
    let c3 = "\
IF DB_NAME() <> 'Shop' BEGIN RAISERROR('wrong db', 16, 1); SET NOEXEC ON END\nGO\n\
CREATE TABLE dbo.guarded (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n\
IF EXISTS (SELECT 1 FROM dbo.Ver WHERE V = 7) RETURN\nCREATE TABLE dbo.afterguard (Id int)\nGO\n\
CREATE PROCEDURE dbo.Report @From date AS\nBEGIN\n  SET NOCOUNT ON;\n  IF @From IS NULL\n  BEGIN\n    RAISERROR('From is needed', 16, 1);\n    RETURN;\n  END\n  CREATE TABLE #work (Id int);\n  SELECT * INTO #sum FROM #work;\n  TRUNCATE TABLE rpt.Cache;\n  RETURN 0;\nEND\nGO\n\
CREATE PROCEDURE dbo.OldStyle AS\nBEGIN TRAN\n  CREATE TABLE dbo.x1 (Id int)\n  IF @@ERROR <> 0 GOTO fail\n  CREATE TABLE dbo.x2 (Id int)\nCOMMIT TRAN\nRETURN 0\nfail:\nROLLBACK TRAN\nRETURN 1\nGO\n\
BEGIN TRAN\nCREATE TABLE dbo.k1 (Id int)\nIF @@ERROR <> 0 BEGIN ROLLBACK TRAN; RETURN END\nCREATE TABLE dbo.k2 (Id int)\nCOMMIT\nGO\n\
BEGIN TRY\nBEGIN TRAN\nCREATE TABLE dbo.k3 (Id int)\nCOMMIT\nEND TRY\nBEGIN CATCH\nIF @@TRANCOUNT > 0 ROLLBACK;\nTHROW;\nEND CATCH\nGO\n\
CREATE TABLE dbo.k4 (Id int)\nGO\n\
BEGIN TRAN\nCREATE TABLE dbo.k5 (Id int)\nSAVE TRAN s1\nCREATE TABLE dbo.r1 (Id int)\nROLLBACK TRAN s1\nCOMMIT\nGO\n\
BEGIN TRAN\nCREATE TABLE dbo.r2 (Id int)\nROLLBACK\nGO\n\
CREATE TABLE dbo.k6 (Id int)\nGO\n";
    let res = parse_with(c3, SqlDialect::TSql);
    for (op, kind, obj, want_cond) in [
        (DeclOp::Create, SqlDeclKind::Table, "guarded", true),
        (DeclOp::Create, SqlDeclKind::Table, "afterguard", true),
        (DeclOp::Create, SqlDeclKind::TempTable, "#work", true),
        (DeclOp::Create, SqlDeclKind::TempTable, "#sum", true),
        (DeclOp::Truncate, SqlDeclKind::Table, "Cache", true),
        (DeclOp::Create, SqlDeclKind::Procedure, "Report", false),
        (DeclOp::Create, SqlDeclKind::Procedure, "OldStyle", false),
        (DeclOp::Create, SqlDeclKind::Table, "x1", false),
        (DeclOp::Create, SqlDeclKind::Table, "x2", false),
        (DeclOp::Create, SqlDeclKind::Table, "k1", false),
        (DeclOp::Create, SqlDeclKind::Table, "k2", false),
        (DeclOp::Create, SqlDeclKind::Table, "k3", false),
        (DeclOp::Create, SqlDeclKind::Table, "k4", false),
        (DeclOp::Create, SqlDeclKind::Table, "k6", false),
    ] {
        let d = find_decl(&res, op, kind, obj).expect("c3 decl");
        assert_eq!(d.certainty, Certainty::Certain, "c3 {obj} certainty");
        assert_eq!(d.placement.conditional, want_cond, "c3 {obj} cond");
    }
    let r2 = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, "r2").expect("r2");
    assert_eq!(
        r2.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
}

#[test]
fn postgres_savepoints_and_discard_context() {
    let c4 = "\
BEGIN;\n\
CREATE TABLE a.k1 (id int);\n\
SAVEPOINT s;\n\
CREATE TABLE a.r1 (id int);\n\
ROLLBACK TO SAVEPOINT s;\n\
CREATE TABLE a.k2 (id int);\n\
COMMIT;\n\
BEGIN;\n\
CREATE TABLE a.r2 (id int);\n\
ROLLBACK;\n\
CREATE TABLE a.k3 (id int);\n\
SET search_path = x;\n\
DISCARD ALL;\n\
CREATE TABLE k4 (id int);\n\
SET search_path = x;\n\
DISCARD TEMP;\n\
CREATE TABLE k5 (id int);\n";
    let res = parse_with(c4, SqlDialect::Postgres);
    for tbl in ["k1", "k2", "k3", "k4", "k5"] {
        let d = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, tbl).expect("c4 decl");
        assert_eq!(d.certainty, Certainty::Certain, "c4 {tbl}");
    }
    let r2 = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, "r2").expect("c4 r2");
    assert_eq!(
        r2.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    let k4 = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, "k4").expect("k4");
    assert!(
        decl_stmt_context(&res, k4).search_path.is_empty(),
        "DISCARD ALL must clear search_path"
    );
    let k5 = find_decl(&res, DeclOp::Create, SqlDeclKind::Table, "k5").expect("k5");
    let sp5: Vec<&str> = decl_stmt_context(&res, k5)
        .search_path
        .iter()
        .map(seg_text)
        .collect();
    assert_eq!(sp5, vec!["x"], "DISCARD TEMP must keep search_path");
}

#[test]
fn tsql_non_env_sqlcmd_variable_is_conditional_not_guard() {
    let demo_str = "\
USE AppDb\nGO\n\
IF '$(DeployDemo)' <> 'yes' SET NOEXEC ON\nGO\n\
CREATE TABLE dbo.Demo (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n";
    let demo_res = parse_with(demo_str, SqlDialect::TSql);
    let demo_tbl = find_decl(&demo_res, DeclOp::Create, SqlDeclKind::Table, "Demo").expect("Demo");
    assert_eq!(demo_tbl.certainty, Certainty::Certain);
    assert!(
        demo_tbl.placement.conditional,
        "feature-flag SQLCMD variable check must mark following DDL conditional"
    );
    assert_eq!(
        decl_stmt_context(&demo_res, demo_tbl)
            .database
            .as_ref()
            .map(seg_text),
        Some("AppDb")
    );

    let unquoted_var = "\
USE AppDb\nGO\n\
IF $(DeployDemo) <> 1 SET NOEXEC ON\nGO\n\
CREATE TABLE dbo.DemoUnquoted (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n";
    let unquoted_res = parse_with(unquoted_var, SqlDialect::TSql);
    let unquoted_tbl = find_decl(
        &unquoted_res,
        DeclOp::Create,
        SqlDeclKind::Table,
        "DemoUnquoted",
    )
    .expect("DemoUnquoted");
    assert_eq!(unquoted_tbl.certainty, Certainty::Certain);
    assert!(
        unquoted_tbl.placement.conditional,
        "unquoted non-env SQLCMD variable must be conditional, not a guard"
    );

    let mixed_or = "\
IF @@ERROR <> 0 OR '$(DeployDemo)' <> 'yes' SET NOEXEC ON\nGO\n\
CREATE TABLE dbo.DemoMixed (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n";
    let mixed_res = parse_with(mixed_or, SqlDialect::TSql);
    let mixed_tbl =
        find_decl(&mixed_res, DeclOp::Create, SqlDeclKind::Table, "DemoMixed").expect("DemoMixed");
    assert_eq!(mixed_tbl.certainty, Certainty::Certain);
    assert!(
        mixed_tbl.placement.conditional,
        "compound condition mentioning non-env SQLCMD variable must be conditional"
    );

    let env_guard = "\
USE AppDb\nGO\n\
IF N'$(__IsSqlCmdEnabled)' NOT LIKE N'True' SET NOEXEC ON\nGO\n\
CREATE TABLE dbo.Core (Id int)\nGO\n\
SET NOEXEC OFF\nGO\n";
    let env_res = parse_with(env_guard, SqlDialect::TSql);
    let core_tbl = find_decl(&env_res, DeclOp::Create, SqlDeclKind::Table, "Core").expect("Core");
    assert_eq!(core_tbl.certainty, Certainty::Certain);
    assert!(
        !core_tbl.placement.conditional,
        "__IsSqlCmdEnabled guard must keep following DDL unconditional"
    );
    assert_eq!(
        decl_stmt_context(&env_res, core_tbl)
            .database
            .as_ref()
            .map(seg_text),
        Some("AppDb")
    );
}
