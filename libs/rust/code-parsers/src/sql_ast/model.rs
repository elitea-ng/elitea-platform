//! Version 2 structured SQL & ORM result model (`SQL_RESULT_SCHEMA_VERSION = 2`).
//!
//! Boundary invariants:
//! - Pure UTF-8 input with original line endings (`CRLF` / `LF`) and leading BOM offsets preserved.
//! - Zero `&'static str` fields in serialized structs (closed enums + `String`).
//! - Zero floating-point confidence (`Certainty` enum only).
//! - Zero cross-file guessing; alias targets remain `Option::None` until resolved.

use serde::{Deserialize, Serialize};

/// Current serialized schema version for [`SqlFileParseResult`].
pub const SQL_RESULT_SCHEMA_VERSION: u32 = 2;
/// Current extraction rule version for stored index invalidation alongside grammar versions.
pub const SQL_RULES_VERSION: u32 = 1;

/// Default maximum input size (`32 MiB`) accepted for a single SQL or ORM source file.
pub const DEFAULT_MAX_FILE_BYTES: usize = 32 * 1024 * 1024;
/// Default maximum statements cut from one SQL file before stopping.
pub const DEFAULT_MAX_STATEMENTS: u32 = 50_000;
/// Default maximum byte length (`512 KiB`) retained for a single statement.
pub const DEFAULT_MAX_STATEMENT_BYTES: usize = 512 * 1024;
/// Default maximum `VALUES (...), (...)` tuple rows scanned inside one `INSERT` statement.
pub const DEFAULT_MAX_BULK_INSERT_ROWS: u32 = 200;
/// Default maximum extracted facts (`declarations + usages + lineage + descriptions`) per file.
pub const DEFAULT_MAX_FACTS_PER_FILE: u32 = 50_000;
/// Default soft serialized result budget (`32 MiB`) per file.
pub const DEFAULT_MAX_RESULT_BYTES: usize = 32 * 1024 * 1024;
/// Default maximum AST recursion depth before refusing a hostile file.
pub const DEFAULT_MAX_TREE_DEPTH: usize = 128;
/// Default parse budget per file in milliseconds.
pub const DEFAULT_MAX_PARSE_TIME_MS: u64 = 5_000;

/// Per-file safety and resource budgets enforced across SQL and ORM extractors.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlLimits {
    pub max_file_bytes: usize,
    pub max_statements: u32,
    pub max_statement_bytes: usize,
    pub max_bulk_insert_rows: u32,
    pub max_facts_per_file: u32,
    pub max_result_bytes: usize,
    pub max_tree_depth: usize,
    pub max_parse_time_ms: u64,
}

impl Default for SqlLimits {
    fn default() -> Self {
        Self {
            max_file_bytes: DEFAULT_MAX_FILE_BYTES,
            max_statements: DEFAULT_MAX_STATEMENTS,
            max_statement_bytes: DEFAULT_MAX_STATEMENT_BYTES,
            max_bulk_insert_rows: DEFAULT_MAX_BULK_INSERT_ROWS,
            max_facts_per_file: DEFAULT_MAX_FACTS_PER_FILE,
            max_result_bytes: DEFAULT_MAX_RESULT_BYTES,
            max_tree_depth: DEFAULT_MAX_TREE_DEPTH,
            max_parse_time_ms: DEFAULT_MAX_PARSE_TIME_MS,
        }
    }
}

/// Caller configuration for SQL and ORM parsing.
#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct SqlParseOptions {
    pub dialect_hint: Option<SqlDialect>,
    pub folder_markers: Vec<RecognitionSignal>,
    pub limits: SqlLimits,
}

/// Exact raw-byte span (`CRLF`/`LF` preserved) plus 1-based line and 0-based UTF-8 byte column.
///
/// For `StandaloneFile` and `EmbeddedHostCode`, offsets count bytes in the SQL text as handed in;
/// for `OrmClass`, offsets count bytes in the host source file (for example `.py`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlSpan {
    pub start_byte: u32,
    pub end_byte: u32,
    pub start_line: u32,
    pub start_col: u32,
    pub end_line: u32,
    pub end_col: u32,
}

impl SqlSpan {
    /// Constructs a zero-length span at `(start_byte=0, line=1, col=0)`.
    #[must_use]
    pub const fn zero() -> Self {
        Self {
            start_byte: 0,
            end_byte: 0,
            start_line: 1,
            start_col: 0,
            end_line: 1,
            end_col: 0,
        }
    }
}

/// Schema version, extraction rules version, and parser/grammar provenance attached to every [`SqlFileParseResult`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ParserProvenance {
    pub schema_version: u32,
    pub rules_version: u32,
    pub grammar_name: String,
    pub grammar_version: String,
}

/// Resource limit reached while parsing or extracting a file.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum LimitHit {
    MaxFileBytes,
    MaxStatements,
    MaxStatementBytes,
    MaxBulkInsertRows,
    MaxFactsPerFile,
    MaxResultBytes,
    MaxTreeDepth,
    MaxParseTimeMs,
}

/// Counts of statements or facts omitted after hitting [`SqlLimits`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct DroppedCounts {
    pub statements: u32,
    pub declarations: u32,
    pub usages: u32,
    pub lineage: u32,
    pub descriptions: u32,
}

/// Why an extracted fact is marked uncertain.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum UncertaintyReason {
    UnresolvedAlias,
    AmbiguousColumnOwner,
    ExternalPlaceholder,
    RuntimeConcatenation,
    DynamicSql,
    WildcardExpansionUnavailable,
    ContextUnknown,
    DialectFallbackGeneral,
    OwnerIsNotATable,
    UnsupportedConstruct,
}

/// Binary certainty model: either `Certain` or `Uncertain(reason)` (no float score).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum Certainty {
    Certain,
    Uncertain(UncertaintyReason),
}

impl Certainty {
    /// Upgrades `Certain` to `Uncertain(ExternalPlaceholder)` if `segment` is a placeholder or mixed segment.
    ///
    /// Enforces in one place that a placeholder inside an identifier forces uncertainty when checked.
    #[must_use]
    pub const fn with_segment(self, segment: &NameSegment) -> Self {
        match (self, segment) {
            (Self::Certain, NameSegment::Placeholder(_) | NameSegment::Mixed { .. }) => {
                Self::Uncertain(UncertaintyReason::ExternalPlaceholder)
            }
            _ => self,
        }
    }

    /// Upgrades `Certain` to `Uncertain(ExternalPlaceholder)` when the named object or column itself
    /// comes from a placeholder or mixed segment (`RUNS_TABLE`, `Mixed` object/column).
    ///
    /// Qualifier-only placeholders (`server`, `database`, `schema`, `package`, `db_link`, e.g.
    /// `$(TargetDb).dbo.Orders` or `conf.TENANT_SCHEMA`) preserve `Certain` on the fact because
    /// the named object itself is explicit; the placeholder segment remains `Placeholder` or `Mixed`
    /// inside [`SqlName`] so consumers never link by object name alone while a qualifier is unknown.
    #[must_use]
    pub fn with_name(self, name: &SqlName) -> Self {
        if matches!(self, Self::Certain) && name.has_object_or_column_placeholder() {
            Self::Uncertain(UncertaintyReason::ExternalPlaceholder)
        } else {
            self
        }
    }
}

/// SQL dialect identified for a file.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
pub enum SqlDialect {
    General,
    Postgres,
    TSql,
    MySql,
    Oracle,
    Db2,
}

/// Identifier case folding rule of a dialect.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum CaseFold {
    Lowercase,
    Uppercase,
    Preserve,
}

/// How two SQL names compare for equality in a dialect (`objects` vs `columns`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum NameComparison {
    Exact,
    FoldUnquoted,
    IgnoreCase,
    DependsOnServer,
}

/// Identifier quote syntax supported by a dialect.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum QuoteDelimiter {
    DoubleQuote,
    Backtick,
    SquareBracket,
}

/// How the file's dialect was chosen.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum RecognitionMethod {
    ExplicitOption,
    FolderMarker,
    FileContentSignals,
    FallbackGeneral,
}

/// Observable dialect or project marker signals.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
pub enum RecognitionSignal {
    GoBatchSeparator,
    MysqlDelimiter,
    MysqlVersionedComment,
    MysqlBacktickQuotes,
    PostgresDollarQuote,
    PostgresPlpgsqlLanguage,
    PostgresReturningOrCast,
    TSqlBracketQuotes,
    TSqlTempOrTableVar,
    TSqlCreateOrAlter,
    OracleSlashTerminator,
    OraclePackageOrBody,
    OraclePercentType,
    OracleOuterJoinPlus,
    OracleDbLinkAt,
    Db2SetTerminator,
    Db2LanguageSql,
    Db2TablespaceOrLabelOn,
    Db2DeclareGlobalTemp,
    FolderSqlProj,
    FolderFlywayConf,
    FolderAlembicIni,
    FolderDockerComposeImage,
}

/// How this file's dialect was recognized (fact of the file, separate from [`DialectNameRules`]).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DialectRecognition {
    pub dialect: SqlDialect,
    pub method: RecognitionMethod,
    pub signals: Vec<RecognitionSignal>,
}

/// Pure dialect identifier and casing rules as data.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DialectNameRules {
    pub dialect: SqlDialect,
    pub unquoted_fold: CaseFold,
    pub objects: NameComparison,
    pub columns: NameComparison,
    pub case_sensitive_collation: Option<bool>,
    pub default_schema: Option<String>,
    pub quote_delimiters: Vec<QuoteDelimiter>,
}

/// External template / parameter placeholder syntax.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum PlaceholderStyle {
    SqlCmd,
    Braced,
    Template,
    Colon,
    Ampersand,
    Positional,
    AtParam,
    Percent,
    HostExpression,
}

/// An unresolved external placeholder inside an identifier or schema context.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Placeholder {
    pub name: Option<String>,
    pub style: PlaceholderStyle,
    pub span: SqlSpan,
}

/// One literal identifier segment (quoted or unquoted as written).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct NamePart {
    pub text: String,
    pub quoted: bool,
    pub span: SqlSpan,
}

/// One segment of a qualified SQL name.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum NameSegment {
    Identifier(NamePart),
    Placeholder(Placeholder),
    Mixed {
        written: String,
        placeholders: Vec<Placeholder>,
        span: SqlSpan,
    },
}

impl NameSegment {
    /// Returns the span of this segment regardless of variant.
    #[must_use]
    pub const fn span(&self) -> SqlSpan {
        match self {
            Self::Identifier(part) => part.span,
            Self::Placeholder(ph) => ph.span,
            Self::Mixed { span, .. } => *span,
        }
    }

    /// Returns `true` when this segment contains or is a placeholder.
    #[must_use]
    pub const fn has_placeholder(&self) -> bool {
        matches!(self, Self::Placeholder(_) | Self::Mixed { .. })
    }
}

/// Structured SQL name supporting server, database, schema, Oracle package, object, column, and `@dblink`.
///
/// Span rule: for table/object declarations and usages, `span` covers the object part (`object`) when
/// other parts (such as schema in `__table_args__`, `sp_addextendedproperty`, or an interpolated host
/// f-string qualifier where the placeholder carries its own span) live elsewhere, or the qualified written
/// name span when written inline; for `Column` declarations, `name.object` keeps the table part and span,
/// `name.column` holds the column part and span, and `name.span` equals the column's span.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlName {
    pub server: Option<NameSegment>,
    pub database: Option<NameSegment>,
    pub schema: Option<NameSegment>,
    pub package: Option<NameSegment>,
    pub object: NameSegment,
    pub column: Option<NameSegment>,
    pub db_link: Option<NameSegment>,
    pub span: SqlSpan,
}

impl SqlName {
    /// Constructs a simple single-segment [`SqlName`].
    #[must_use]
    pub fn simple(object: NameSegment) -> Self {
        let span = object.span();
        Self {
            server: None,
            database: None,
            schema: None,
            package: None,
            object,
            column: None,
            db_link: None,
            span,
        }
    }

    /// Returns `true` when any segment of this [`SqlName`] is a placeholder or mixed segment.
    #[must_use]
    pub fn has_placeholder(&self) -> bool {
        let slots = [
            self.server.as_ref(),
            self.database.as_ref(),
            self.schema.as_ref(),
            self.package.as_ref(),
            Some(&self.object),
            self.column.as_ref(),
            self.db_link.as_ref(),
        ];
        slots
            .into_iter()
            .flatten()
            .any(NameSegment::has_placeholder)
    }

    /// Returns `true` when `object` or `column` itself is a placeholder or mixed segment.
    #[must_use]
    pub fn has_object_or_column_placeholder(&self) -> bool {
        self.object.has_placeholder()
            || self
                .column
                .as_ref()
                .is_some_and(NameSegment::has_placeholder)
    }
}

/// Reference to a column inside a key, index, or lineage target.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ColumnRef {
    pub name: NameSegment,
    pub span: SqlSpan,
}

/// Supported ORM frameworks for [`SqlOrigin::OrmClass`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum OrmFramework {
    SqlAlchemy,
    Django,
    EntityFramework,
    HibernateJpa,
    Prisma,
    TypeOrm,
    Drizzle,
    Gorm,
    Sqlx,
}

/// Provenance of the parsed SQL or ORM artifact.
///
/// Spans inside [`SqlFileParseResult`] count raw bytes in the SQL text as handed in for
/// `StandaloneFile` and `EmbeddedHostCode`, and raw bytes in `host_file` for `OrmClass`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum SqlOrigin {
    StandaloneFile,
    EmbeddedHostCode {
        host_file: String,
        host_language: String,
        enclosing_symbol: String,
        host_span: SqlSpan,
        placeholders: Vec<Placeholder>,
        has_runtime_concat: bool,
    },
    OrmClass {
        host_file: String,
        host_language: String,
        framework: OrmFramework,
        class_name: String,
        bases: Vec<String>,
        no_table: bool,
        table_schema: Option<NameSegment>,
        host_span: SqlSpan,
    },
}

/// Active migration direction section inside a migration script.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum MigrationSection {
    None,
    Up,
    Down,
}

/// Recognized SQL migration runner tool.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum MigrationTool {
    Goose,
    DbMate,
    Tern,
    Flyway,
    Liquibase,
    Alembic,
    GenericComment,
}

/// Directive comment marking migration direction changes in a file.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct MigrationMarker {
    pub section: MigrationSection,
    pub tool: MigrationTool,
    pub span: SqlSpan,
}

/// Parse classification of one cut statement.
///
/// Rule: any statement whose AST or parse tree contains an error MUST be classified as `NotRead`
/// and emit zero facts (partial parse recovery facts are never emitted).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum StatementOutcome {
    ReadWithFacts,
    ReadNoGraphFacts,
    KnownUnsupported,
    NotRead,
}

/// Four-bucket statement accounting (`seen == read_with_facts + read_no_graph_facts + known_unsupported + not_read`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct StatementCounts {
    pub seen: u32,
    pub read_with_facts: u32,
    pub read_no_graph_facts: u32,
    pub known_unsupported: u32,
    pub not_read: u32,
}

impl StatementCounts {
    /// Verifies that every seen statement falls into exactly one outcome bucket.
    #[must_use]
    pub const fn is_consistent(self) -> bool {
        self.seen
            == self.read_with_facts
                + self.read_no_graph_facts
                + self.known_unsupported
                + self.not_read
    }
}

/// Active database/schema in force at a given statement (`USE`, `SET search_path`, `CURRENT_SCHEMA`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StatementContext {
    pub database: Option<NameSegment>,
    pub schema: Option<NameSegment>,
    pub search_path: Vec<NameSegment>,
    pub certainty: Certainty,
}

impl Default for StatementContext {
    fn default() -> Self {
        Self {
            database: None,
            schema: None,
            search_path: Vec::new(),
            certainty: Certainty::Certain,
        }
    }
}

/// Metadata recorded per statement cut from a file (`context_idx` indexes [`SqlFileParseResult::contexts`]).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StatementMeta {
    pub statement_idx: u32,
    pub span: SqlSpan,
    pub outcome: StatementOutcome,
    pub migration_section: MigrationSection,
    pub context_idx: u32,
}

/// Routine parameter direction.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum ParamMode {
    In,
    Out,
    InOut,
    Table,
}

/// Parameter declaration of a SQL procedure or function.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RoutineParam {
    pub name: Option<NamePart>,
    pub data_type: String,
    pub mode: ParamMode,
    pub has_default: bool,
    pub is_variadic: bool,
    pub span: SqlSpan,
}

/// Disambiguates overloaded routines (`PostgreSQL` functions, Oracle package members).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RoutineKey {
    pub name: SqlName,
    pub param_types: Vec<String>,
}

/// Enclosing block or routine stored in [`SqlFileParseResult::scopes`] and referenced via `scope_idx`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum EnclosingScope {
    LooseStatement,
    Procedure(Box<RoutineKey>),
    Function(Box<RoutineKey>),
    Trigger(Box<SqlName>),
    View(Box<SqlName>),
    Package(Box<SqlName>),
    PackageBody(Box<SqlName>),
    PackageMember {
        package: Box<SqlName>,
        member: Box<RoutineKey>,
    },
    Event(Box<SqlName>),
    AnonymousBlock {
        span: SqlSpan,
    },
}

/// Where a declaration appears inside a file (`scope_idx` indexes [`SqlFileParseResult::scopes`]).
///
/// Keeps `IF [NOT] EXISTS` (`if_exists_clause`) separate from enclosing conditional DDL (`conditional`, e.g. `IF ... THEN`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct DeclPlacement {
    pub scope_idx: u32,
    pub if_exists_clause: bool,
    pub conditional: bool,
}

/// Kind of declared SQL or ORM object.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum SqlDeclKind {
    Schema,
    Table,
    TempTable,
    TableVar,
    View,
    MaterializedView,
    Column,
    PrimaryKey,
    UniqueKey,
    ForeignKey,
    CheckConstraint,
    Constraint,
    Index,
    Sequence,
    Type,
    Synonym,
    DatabaseLink,
    Trigger,
    Procedure,
    Function,
    Package,
    PackageBody,
    PackageMember,
    Event,
    Job,
}

/// DDL operation performed by a declaration statement.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum DeclOp {
    Create,
    CreateOrReplace,
    CreateOrAlter,
    Alter,
    Drop,
    Rename,
    Truncate,
}

/// Table inheritance or partitioning relationship.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum TableRelation {
    PartitionOf(Box<SqlName>),
    InheritsFrom(Vec<SqlName>),
}

/// Timing of a database trigger.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum TriggerTiming {
    Before,
    After,
    InsteadOf,
}

/// DML/DDL event firing a trigger.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum TriggerEvent {
    Insert,
    Update,
    Delete,
    Truncate,
    Ddl,
}

/// Argument summary on a procedure, function, or trigger execution call.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CallArgs {
    pub positional_count: u32,
    pub named: Vec<NamePart>,
}

/// Trigger target table, timing, events, and executed routine.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct TriggerAction {
    pub target_table: SqlName,
    pub timing: TriggerTiming,
    pub events: Vec<TriggerEvent>,
    pub executes: Option<SqlName>,
    pub executes_args: Option<CallArgs>,
}

/// One declared database object, column, constraint, index, or routine.
///
/// - `name` is `None` for unnamed constraints/indexes and for `no_table` ORM mixin columns
///   (whose column identifier is carried in `own_columns[0]`).
/// - `target_name` holds the referenced table for `ForeignKey`, the indexed table for `Index`,
///   and the new name for `op == DeclOp::Rename`. When a qualifier comes from host interpolation,
///   `target_name.span` covers the object part only, since the placeholder segment carries its own span.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlDeclaration {
    pub id: u32,
    pub statement_idx: u32,
    pub migration_section: MigrationSection,
    pub placement: DeclPlacement,
    pub kind: SqlDeclKind,
    pub op: DeclOp,
    pub name: Option<SqlName>,
    pub parent_id: Option<u32>,
    pub span: SqlSpan,
    pub statement_span: SqlSpan,
    pub data_type: Option<String>,
    pub nullable: Option<bool>,
    pub has_default: bool,
    pub own_columns: Vec<ColumnRef>,
    pub target_name: Option<SqlName>,
    pub target_columns: Vec<ColumnRef>,
    pub table_relation: Option<TableRelation>,
    pub trigger_action: Option<TriggerAction>,
    pub params: Vec<RoutineParam>,
    pub return_type: Option<String>,
    pub certainty: Certainty,
}

/// Kind of reference to a table, view, or routine.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum UsageKind {
    Read,
    Insert,
    Update,
    Delete,
    Merge,
    Truncate,
    SelectInto,
    CallProc,
    CallFunc,
}

/// Ephemeral table kind scoped to a session or batch.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum TempTableKind {
    LocalTemp,
    GlobalTemp,
    TableVar,
}

/// How [`SqlUsage::written_as`] resolved within the statement.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum TargetResolution {
    Direct,
    FromAlias {
        alias: NamePart,
    },
    Cte {
        cte_name: NamePart,
        cte_decl_span: SqlSpan,
    },
    TempOrTableVar {
        kind: TempTableKind,
        name: NamePart,
    },
    Unresolved {
        reason: UncertaintyReason,
    },
}

/// Resolved or ambiguous table owner for a column reference.
///
/// An `Ambiguous` column access is recorded once on the first candidate usage in statement order.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum ColumnOwner {
    Resolved(Box<SqlName>),
    Ambiguous { candidates: Vec<SqlName> },
    Unknown { reason: UncertaintyReason },
}

/// One column access inside a SQL usage.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ColumnAccess {
    pub column: NameSegment,
    pub owner: ColumnOwner,
    pub span: SqlSpan,
}

/// Reference to a table, view, CTE, temp table, or routine.
///
/// Invariant: `target` is `Some` ONLY for `Direct` or resolved `FromAlias`;
/// for `Cte`, `TempOrTableVar`, and `Unresolved`, `target` MUST be `None`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlUsage {
    pub statement_idx: u32,
    pub migration_section: MigrationSection,
    pub scope_idx: u32,
    pub kind: UsageKind,
    pub written_as: SqlName,
    pub target: Option<SqlName>,
    pub resolution: TargetResolution,
    pub all_columns: bool,
    pub columns: Vec<ColumnAccess>,
    pub call_args: Option<CallArgs>,
    pub is_builtin: bool,
    pub span: SqlSpan,
    pub statement_span: SqlSpan,
    pub certainty: Certainty,
}

/// Transformation shape of a column lineage edge.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum LineageKind {
    Direct,
    Expression,
    Aggregate,
    Conditional,
    Wildcard,
}

/// Source column feeding a [`ColumnLineage`] edge.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LineageSource {
    pub owner: ColumnOwner,
    pub column: Option<NameSegment>,
    pub span: SqlSpan,
}

/// Output column dataflow edge (`target_column` <- `sources`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ColumnLineage {
    pub statement_idx: u32,
    pub migration_section: MigrationSection,
    pub scope_idx: u32,
    pub target_table: Option<SqlName>,
    pub target_column: Option<ColumnRef>,
    pub sources: Vec<LineageSource>,
    pub kind: LineageKind,
    pub span: SqlSpan,
    pub statement_span: SqlSpan,
    pub certainty: Certainty,
}

/// Target object or column for a SQL description (`COMMENT ON`, ORM `comment=`, extended property).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum DescriptionTarget {
    Object(SqlName),
    Column { table: SqlName, column: NameSegment },
}

/// Natural-language description attached to a database object or column.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlDescription {
    pub statement_idx: u32,
    pub migration_section: MigrationSection,
    pub target: DescriptionTarget,
    pub text: String,
    pub span: SqlSpan,
    pub statement_span: SqlSpan,
    pub certainty: Certainty,
}

/// Dynamic SQL execution form detected inside a statement or routine.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum DynamicSqlForm {
    ExecString,
    SpExecuteSql,
    ExecuteImmediate,
    PrepareExecute,
    PlpgsqlExecute,
    Db2PrepareExecute,
}

/// Recorded dynamic SQL execution site.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DynamicSqlSite {
    pub statement_idx: u32,
    pub migration_section: MigrationSection,
    pub scope_idx: u32,
    pub form: DynamicSqlForm,
    pub span: SqlSpan,
    pub statement_span: SqlSpan,
}

/// Reason a statement was skipped (`KnownUnsupported` or `NotRead`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum SkipReason {
    SyntaxError,
    UnterminatedStringOrComment,
    UnsupportedDialectConstruct,
    BulkInsertDumpTruncated,
    StatementTooLarge,
    ParseTimeout,
    DepthLimitExceeded,
}

/// Statement that was skipped or could not yield full AST facts.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SkippedStatement {
    pub statement_idx: u32,
    pub span: SqlSpan,
    pub reason: SkipReason,
}

/// Raw bulk-data payload block (such as `COPY ... FROM stdin` rows) intentionally unread by the parser.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UnreadDataBlock {
    pub statement_idx: u32,
    pub lines: u32,
    pub span: SqlSpan,
}

/// Complete parse/extraction result for a single SQL file or ORM model.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SqlFileParseResult {
    pub file_path: String,
    pub provenance: ParserProvenance,
    pub origin: SqlOrigin,
    pub recognition: DialectRecognition,
    pub rules: DialectNameRules,
    pub scopes: Vec<EnclosingScope>,
    pub contexts: Vec<StatementContext>,
    pub counts: StatementCounts,
    pub limits_hit: Vec<LimitHit>,
    pub dropped: DroppedCounts,
    pub migration_markers: Vec<MigrationMarker>,
    pub statements: Vec<StatementMeta>,
    pub unread_data: Vec<UnreadDataBlock>,
    pub skipped: Vec<SkippedStatement>,
    pub dynamic_sql: Vec<DynamicSqlSite>,
    pub declarations: Vec<SqlDeclaration>,
    pub usages: Vec<SqlUsage>,
    pub lineage: Vec<ColumnLineage>,
    pub descriptions: Vec<SqlDescription>,
}

impl SqlFileParseResult {
    /// Returns the index in [`Self::scopes`] for `scope`, appending if absent.
    pub fn intern_scope(&mut self, scope: EnclosingScope) -> u32 {
        if let Some(pos) = self.scopes.iter().position(|existing| existing == &scope) {
            return u32::try_from(pos).unwrap_or(u32::MAX);
        }
        let idx = u32::try_from(self.scopes.len()).unwrap_or(u32::MAX);
        self.scopes.push(scope);
        idx
    }

    /// Looks up a scope previously interned via `scope_idx`.
    #[must_use]
    pub fn scope(&self, scope_idx: u32) -> Option<&EnclosingScope> {
        usize::try_from(scope_idx)
            .ok()
            .and_then(|idx| self.scopes.get(idx))
    }

    /// Returns the index in [`Self::contexts`] for `ctx`, appending if absent.
    pub fn intern_context(&mut self, ctx: StatementContext) -> u32 {
        if let Some(pos) = self.contexts.iter().position(|existing| existing == &ctx) {
            return u32::try_from(pos).unwrap_or(u32::MAX);
        }
        let idx = u32::try_from(self.contexts.len()).unwrap_or(u32::MAX);
        self.contexts.push(ctx);
        idx
    }

    /// Looks up a context previously interned via `context_idx`.
    #[must_use]
    pub fn context(&self, context_idx: u32) -> Option<&StatementContext> {
        usize::try_from(context_idx)
            .ok()
            .and_then(|idx| self.contexts.get(idx))
    }

    /// Records `limit` once if not already present in [`Self::limits_hit`].
    pub fn record_limit_hit(&mut self, limit: LimitHit) {
        for &existing in &self.limits_hit {
            if existing == limit {
                return;
            }
        }
        self.limits_hit.push(limit);
    }

    /// Returns current extracted fact count across declarations, usages, lineage, and descriptions.
    #[must_use]
    pub fn fact_count(&self) -> usize {
        self.declarations.len() + self.usages.len() + self.lineage.len() + self.descriptions.len()
    }
}

pub(crate) fn estimate_segment_bytes(seg: &NameSegment) -> usize {
    match seg {
        NameSegment::Identifier(part) => 112 + part.text.len(),
        NameSegment::Placeholder(ph) => 128 + ph.name.as_ref().map_or(0, String::len),
        NameSegment::Mixed {
            written,
            placeholders,
            ..
        } => 128 + written.len() + placeholders.len() * 128,
    }
}

pub(crate) fn estimate_sql_name_bytes(name: &SqlName) -> usize {
    let mut sum = 128;
    for seg in [
        name.server.as_ref(),
        name.database.as_ref(),
        name.schema.as_ref(),
        name.package.as_ref(),
        Some(&name.object),
        name.column.as_ref(),
        name.db_link.as_ref(),
    ]
    .into_iter()
    .flatten()
    {
        sum += estimate_segment_bytes(seg);
    }
    sum
}

pub(crate) fn estimate_context_bytes(ctx: &StatementContext) -> usize {
    128 + ctx.database.as_ref().map_or(0, estimate_segment_bytes)
        + ctx.schema.as_ref().map_or(0, estimate_segment_bytes)
        + ctx
            .search_path
            .iter()
            .map(estimate_segment_bytes)
            .sum::<usize>()
}

pub(crate) fn estimate_scope_bytes(scope: &EnclosingScope) -> usize {
    match scope {
        EnclosingScope::LooseStatement => 16,
        EnclosingScope::AnonymousBlock { .. } => 112,
        EnclosingScope::Procedure(rk) | EnclosingScope::Function(rk) => {
            160 + estimate_sql_name_bytes(&rk.name)
                + rk.param_types.iter().map(|t| t.len() + 4).sum::<usize>()
        }
        EnclosingScope::Trigger(n)
        | EnclosingScope::View(n)
        | EnclosingScope::Package(n)
        | EnclosingScope::PackageBody(n)
        | EnclosingScope::Event(n) => 48 + estimate_sql_name_bytes(n),
        EnclosingScope::PackageMember { package, member } => {
            160 + estimate_sql_name_bytes(package)
                + estimate_sql_name_bytes(&member.name)
                + member
                    .param_types
                    .iter()
                    .map(|t| t.len() + 4)
                    .sum::<usize>()
        }
    }
}

pub(crate) fn estimate_decl_bytes(decl: &SqlDeclaration) -> usize {
    let mut sum = 320
        + decl.name.as_ref().map_or(0, estimate_sql_name_bytes)
        + decl.target_name.as_ref().map_or(0, estimate_sql_name_bytes)
        + decl.data_type.as_ref().map_or(0, String::len)
        + decl.return_type.as_ref().map_or(0, String::len)
        + decl
            .own_columns
            .iter()
            .map(|c| 96 + estimate_segment_bytes(&c.name))
            .sum::<usize>()
        + decl
            .target_columns
            .iter()
            .map(|c| 96 + estimate_segment_bytes(&c.name))
            .sum::<usize>()
        + decl
            .params
            .iter()
            .map(|p| 160 + p.name.as_ref().map_or(0, |n| n.text.len()) + p.data_type.len())
            .sum::<usize>();
    if let Some(rel) = &decl.table_relation {
        sum += match rel {
            TableRelation::PartitionOf(parent) => 32 + estimate_sql_name_bytes(parent),
            TableRelation::InheritsFrom(list) => {
                32 + list.iter().map(estimate_sql_name_bytes).sum::<usize>()
            }
        };
    }
    if let Some(trig) = &decl.trigger_action {
        sum += 128
            + estimate_sql_name_bytes(&trig.target_table)
            + trig.events.len() * 12
            + trig.executes.as_ref().map_or(0, estimate_sql_name_bytes)
            + trig.executes_args.as_ref().map_or(0, |a| {
                48 + a.named.iter().map(|p| 112 + p.text.len()).sum::<usize>()
            });
    }
    sum
}

pub(crate) fn estimate_desc_bytes(desc: &SqlDescription) -> usize {
    let target_bytes = match &desc.target {
        DescriptionTarget::Object(n) => estimate_sql_name_bytes(n),
        DescriptionTarget::Column { table, column } => {
            estimate_sql_name_bytes(table) + estimate_segment_bytes(column)
        }
    };
    192 + target_bytes + desc.text.len()
}

pub(crate) const fn estimate_base_envelope_bytes(file_path_len: usize) -> usize {
    768 + file_path_len * 2
}

pub(crate) const ESTIMATE_STMT_META_BYTES: usize = 160;
pub(crate) const ESTIMATE_UNREAD_DATA_BYTES: usize = 128;
pub(crate) const ESTIMATE_SKIPPED_BYTES: usize = 144;
pub(crate) const ESTIMATE_DYNAMIC_SITE_BYTES: usize = 256;
pub(crate) const ESTIMATE_MARKER_BYTES: usize = 128;
