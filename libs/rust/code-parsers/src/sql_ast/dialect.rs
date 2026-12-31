//! Dialect identification and per-dialect identifier casing/quoting rules.

use super::model::{
    CaseFold, DialectNameRules, DialectRecognition, NameComparison, QuoteDelimiter,
    RecognitionMethod, RecognitionSignal, SqlDialect, SqlParseOptions,
};
use super::splitter::{
    SkipLexResult, bom_start_offset, bytes_eq_icase, bytes_starts_with_icase, is_ident_cont,
    is_ident_start, line_end, line_is_tsql_go, match_custom_delim, match_dollar_quote_tag,
    match_oracle_q_quote, matches_any_icase, parse_mysql_delimiter_directive, skip_block_comment,
    skip_dollar_quote, skip_oracle_q_quote, skip_quoted_ident, skip_single_quote, slice_bytes,
    slice_has_byte, trim_ascii_slice,
};

#[derive(Debug, Clone)]
pub(super) struct DialectSignals {
    pub(super) recognition: DialectRecognition,
}

#[must_use]
pub(super) const fn dialect_provenance_name(dialect: SqlDialect) -> &'static str {
    match dialect {
        SqlDialect::General => "general",
        SqlDialect::Postgres => "postgres",
        SqlDialect::TSql => "tsql",
        SqlDialect::MySql => "mysql",
        SqlDialect::Oracle => "oracle",
        SqlDialect::Db2 => "db2",
    }
}

/// Returns pure data rules (`unquoted_fold`, `objects`/`columns` comparison, `default_schema`, quotes)
/// for `dialect`.
#[must_use]
pub fn rules_for_dialect(dialect: SqlDialect) -> DialectNameRules {
    match dialect {
        SqlDialect::Postgres => DialectNameRules {
            dialect,
            unquoted_fold: CaseFold::Lowercase,
            objects: NameComparison::FoldUnquoted,
            columns: NameComparison::FoldUnquoted,
            case_sensitive_collation: Some(true),
            default_schema: Some("public".to_owned()),
            quote_delimiters: vec![QuoteDelimiter::DoubleQuote],
        },
        SqlDialect::TSql => DialectNameRules {
            dialect,
            unquoted_fold: CaseFold::Preserve,
            objects: NameComparison::DependsOnServer,
            columns: NameComparison::DependsOnServer,
            case_sensitive_collation: Some(false),
            default_schema: Some("dbo".to_owned()),
            quote_delimiters: vec![QuoteDelimiter::SquareBracket, QuoteDelimiter::DoubleQuote],
        },
        SqlDialect::MySql => DialectNameRules {
            dialect,
            unquoted_fold: CaseFold::Preserve,
            objects: NameComparison::DependsOnServer,
            columns: NameComparison::IgnoreCase,
            case_sensitive_collation: Some(false),
            default_schema: None,
            quote_delimiters: vec![QuoteDelimiter::Backtick, QuoteDelimiter::DoubleQuote],
        },
        SqlDialect::Oracle | SqlDialect::Db2 => DialectNameRules {
            dialect,
            unquoted_fold: CaseFold::Uppercase,
            objects: NameComparison::FoldUnquoted,
            columns: NameComparison::FoldUnquoted,
            case_sensitive_collation: Some(true),
            default_schema: None,
            quote_delimiters: vec![QuoteDelimiter::DoubleQuote],
        },
        SqlDialect::General => DialectNameRules {
            dialect,
            unquoted_fold: CaseFold::Lowercase,
            objects: NameComparison::DependsOnServer,
            columns: NameComparison::DependsOnServer,
            case_sensitive_collation: None,
            default_schema: None,
            quote_delimiters: vec![
                QuoteDelimiter::DoubleQuote,
                QuoteDelimiter::Backtick,
                QuoteDelimiter::SquareBracket,
            ],
        },
    }
}

fn push_unique(signals: &mut Vec<RecognitionSignal>, sig: RecognitionSignal) {
    for &existing in &*signals {
        if existing == sig {
            return;
        }
    }
    signals.push(sig);
}

fn has_signal(signals: &[RecognitionSignal], target: RecognitionSignal) -> bool {
    for &sig in signals {
        if sig == target {
            return true;
        }
    }
    false
}

/// `ARRAY [1, 2]` (PostgreSQL) is a subscript list, not a bracketed name.
fn follows_array_keyword(bytes: &[u8], open_pos: usize) -> bool {
    let mut end = open_pos;
    while end > 0 && bytes[end - 1].is_ascii_whitespace() {
        end -= 1;
    }
    if end < 5 {
        return false;
    }
    let word = slice_bytes(bytes, end - 5, end);
    let boundary = end == 5 || !is_ident_cont(bytes[end - 6]);
    boundary && bytes_eq_icase(word, b"array")
}

fn is_valid_tsql_bracket_ident(bytes: &[u8], open_pos: usize, next_pos: usize) -> bool {
    if open_pos > 0 {
        let prev = bytes[open_pos - 1];
        if prev.is_ascii_alphanumeric() || prev == b'_' || prev == b')' || prev == b']' {
            return false;
        }
    }
    if next_pos <= open_pos + 2 {
        return false;
    }
    if follows_array_keyword(bytes, open_pos) {
        return false;
    }
    let inner = trim_ascii_slice(slice_bytes(bytes, open_pos + 1, next_pos - 1));
    !inner.is_empty() && !inner.iter().all(u8::is_ascii_digit)
}

fn is_tsql_securable_single_word(w: &[u8]) -> bool {
    matches_any_icase(
        w,
        &[
            b"schema",
            b"object",
            b"type",
            b"database",
            b"role",
            b"user",
            b"login",
            b"server",
            b"endpoint",
            b"certificate",
            b"assembly",
            b"service",
            b"contract",
            b"route",
            b"queue",
            b"catalog",
            b"collection",
            b"key",
            b"list",
            b"binding",
        ],
    )
}

fn is_tsql_double_colon_scope(
    bytes: &[u8],
    cur: usize,
    limit: usize,
    window: &WordWindow<'_>,
) -> bool {
    if bytes_eq_icase(window.prev2, b"on") && is_tsql_securable_single_word(window.prev1) {
        return true;
    }
    if (bytes_eq_icase(window.prev2, b"application") && bytes_eq_icase(window.prev1, b"role"))
        || ((bytes_eq_icase(window.prev2, b"symmetric")
            || bytes_eq_icase(window.prev2, b"asymmetric"))
            && bytes_eq_icase(window.prev1, b"key"))
        || (bytes_eq_icase(window.prev2, b"fulltext")
            && matches_any_icase(window.prev1, &[b"catalog", b"stoplist"]))
        || (bytes_eq_icase(window.prev2, b"property") && bytes_eq_icase(window.prev1, b"list"))
        || (bytes_eq_icase(window.prev2, b"schema") && bytes_eq_icase(window.prev1, b"collection"))
        || (bytes_eq_icase(window.prev2, b"service") && bytes_eq_icase(window.prev1, b"binding"))
        || (bytes_eq_icase(window.prev2, b"availability") && bytes_eq_icase(window.prev1, b"group"))
        || (bytes_eq_icase(window.prev2, b"server") && bytes_eq_icase(window.prev1, b"role"))
    {
        return true;
    }
    bytes_starts_with_icase(slice_bytes(bytes, cur + 2, limit), b"fn_")
}

#[derive(Default)]
struct WordWindow<'a> {
    prev3: &'a [u8],
    prev2: &'a [u8],
    prev1: &'a [u8],
}

impl<'a> WordWindow<'a> {
    fn shift(&mut self, tok: &'a [u8]) {
        self.prev3 = self.prev2;
        self.prev2 = self.prev1;
        self.prev1 = tok;
    }

    fn is_pg_signal_phrase(&self, w: &[u8]) -> bool {
        (bytes_eq_icase(self.prev1, b"on") && bytes_eq_icase(w, b"conflict"))
            || (bytes_eq_icase(w, b"returning")
                && matches_any_icase(self.prev1, &[b")", b";", b"*"]))
            || ((bytes_eq_icase(self.prev3, b"enable") || bytes_eq_icase(self.prev3, b"force"))
                && bytes_eq_icase(self.prev2, b"row")
                && bytes_eq_icase(self.prev1, b"level")
                && bytes_eq_icase(w, b"security"))
            || (matches_any_icase(self.prev1, &[b"create", b"alter", b"drop"])
                && bytes_eq_icase(w, b"policy"))
            || (bytes_eq_icase(self.prev1, b"execute") && bytes_eq_icase(w, b"function"))
            || (bytes_eq_icase(self.prev1, b"index") && bytes_eq_icase(w, b"concurrently"))
            || (bytes_eq_icase(self.prev2, b"create")
                && bytes_eq_icase(self.prev1, b"index")
                && bytes_eq_icase(w, b"on"))
            || (bytes_eq_icase(self.prev3, b"create")
                && bytes_eq_icase(self.prev2, b"unique")
                && bytes_eq_icase(self.prev1, b"index")
                && bytes_eq_icase(w, b"on"))
            || (bytes_eq_icase(self.prev2, b"alter")
                && bytes_eq_icase(self.prev1, b"table")
                && bytes_eq_icase(w, b"only"))
            || (bytes_eq_icase(self.prev1, b"using")
                && matches_any_icase(w, &[b"gin", b"gist", b"brin", b"spgist"]))
            || ((bytes_eq_icase(self.prev2, b"like") || bytes_eq_icase(self.prev3, b"like"))
                && bytes_eq_icase(w, b"including"))
            || (bytes_eq_icase(self.prev1, b"serial")
                && matches_any_icase(
                    w,
                    &[
                        b"primary",
                        b"not",
                        b"unique",
                        b"check",
                        b"references",
                        b"default",
                    ],
                ))
            || matches_any_icase(
                w,
                &[
                    b"timestamptz",
                    b"jsonb",
                    b"pg_catalog",
                    b"bigserial",
                    b"smallserial",
                ],
            )
    }

    fn observe(
        &mut self,
        w: &'a [u8],
        scan: &mut SignalScanState,
        signals: &mut Vec<RecognitionSignal>,
    ) {
        if bytes_eq_icase(self.prev1, b"language") && bytes_eq_icase(w, b"plpgsql") {
            push_unique(signals, RecognitionSignal::PostgresPlpgsqlLanguage);
        } else if bytes_eq_icase(self.prev1, b"language") && bytes_eq_icase(w, b"sql") {
            if scan.lang_sql == LangSqlPhase::SawPgAsBody {
                push_unique(signals, RecognitionSignal::PostgresReturningOrCast);
            } else {
                scan.lang_sql = LangSqlPhase::PendingLanguageSql;
            }
        } else if scan.lang_sql == LangSqlPhase::PendingLanguageSql
            && bytes_eq_icase(self.prev1, b"begin")
            && bytes_eq_icase(w, b"atomic")
        {
            scan.lang_sql = LangSqlPhase::None;
            push_unique(signals, RecognitionSignal::PostgresReturningOrCast);
        } else if bytes_eq_icase(self.prev2, b"create")
            && bytes_eq_icase(self.prev1, b"or")
            && bytes_eq_icase(w, b"alter")
        {
            push_unique(signals, RecognitionSignal::TSqlCreateOrAlter);
        } else if self.is_pg_signal_phrase(w) {
            push_unique(signals, RecognitionSignal::PostgresReturningOrCast);
        } else if (bytes_eq_icase(self.prev1, b"package") && bytes_eq_icase(w, b"body"))
            || (bytes_eq_icase(self.prev1, b"create") && bytes_eq_icase(w, b"package"))
            || (bytes_eq_icase(self.prev3, b"create")
                && bytes_eq_icase(self.prev2, b"or")
                && bytes_eq_icase(self.prev1, b"replace")
                && matches_any_icase(w, &[b"package", b"synonym"]))
            || (bytes_eq_icase(self.prev2, b"create")
                && bytes_eq_icase(self.prev1, b"public")
                && bytes_eq_icase(w, b"synonym"))
            || (bytes_eq_icase(self.prev2, b"replace")
                && bytes_eq_icase(self.prev1, b"public")
                && bytes_eq_icase(w, b"synonym"))
            || (bytes_eq_icase(self.prev1, b"database") && bytes_eq_icase(w, b"link"))
        {
            push_unique(signals, RecognitionSignal::OraclePackageOrBody);
        // `LABEL ON TABLE|COLUMN ...`; `JOIN public.label ON (...)` is a join.
        } else if (bytes_eq_icase(self.prev2, b"label")
            && bytes_eq_icase(self.prev1, b"on")
            && matches_any_icase(w, &[b"table", b"column", b"index", b"alias", b"sequence"]))
            || (bytes_eq_icase(self.prev1, b"final") && bytes_eq_icase(w, b"table"))
            || (bytes_eq_icase(self.prev1, b"summary") && bytes_eq_icase(w, b"table"))
        {
            push_unique(signals, RecognitionSignal::Db2TablespaceOrLabelOn);
        } else if (bytes_eq_icase(self.prev2, b"declare")
            && bytes_eq_icase(self.prev1, b"global")
            && bytes_eq_icase(w, b"temporary"))
            || (bytes_eq_icase(self.prev2, b"set")
                && bytes_eq_icase(self.prev1, b"current")
                && bytes_eq_icase(w, b"schema"))
        {
            push_unique(signals, RecognitionSignal::Db2DeclareGlobalTemp);
        } else if bytes_eq_icase(self.prev1, b"set")
            && matches_any_icase(w, &[b"nocount", b"ansi_nulls", b"quoted_identifier"])
        {
            push_unique(signals, RecognitionSignal::TSqlCreateOrAlter);
        }

        self.shift(w);
    }
}

#[derive(Clone, Copy, Default, PartialEq, Eq)]
enum CopyScanPhase {
    #[default]
    Inactive,
    Scanning {
        prev_from: bool,
    },
    FromStdin,
}

#[derive(Default, Clone, Copy, PartialEq, Eq)]
enum LangSqlPhase {
    #[default]
    None,
    PendingLanguageSql,
    SawPgAsBody,
}

#[derive(Default)]
struct SignalScanState {
    at_stmt_boundary: bool,
    copy_phase: CopyScanPhase,
    in_account_stmt: bool,
    in_mysql_cond_comment: bool,
    lang_sql: LangSqlPhase,
}

impl SignalScanState {
    fn new() -> Self {
        Self {
            at_stmt_boundary: true,
            ..Self::default()
        }
    }

    fn reset_statement(&mut self, signals: &mut Vec<RecognitionSignal>) {
        if self.lang_sql == LangSqlPhase::PendingLanguageSql {
            push_unique(signals, RecognitionSignal::Db2LanguageSql);
        }
        self.at_stmt_boundary = true;
        self.copy_phase = CopyScanPhase::Inactive;
        self.in_account_stmt = false;
        self.in_mysql_cond_comment = false;
        self.lang_sql = LangSqlPhase::None;
    }

    fn observe_word(&mut self, w: &[u8], signals: &mut Vec<RecognitionSignal>) {
        if self.at_stmt_boundary {
            self.at_stmt_boundary = false;
            self.copy_phase = if bytes_eq_icase(w, b"copy") {
                CopyScanPhase::Scanning { prev_from: false }
            } else {
                CopyScanPhase::Inactive
            };
            self.in_account_stmt = matches_any_icase(w, &[b"grant", b"revoke", b"definer"]);
        } else if matches_any_icase(w, &[b"definer", b"current_user", b"identified"]) {
            self.in_account_stmt = true;
        }
        if let CopyScanPhase::Scanning { prev_from } = self.copy_phase {
            self.copy_phase = if prev_from && bytes_eq_icase(w, b"stdin") {
                push_unique(signals, RecognitionSignal::PostgresReturningOrCast);
                CopyScanPhase::FromStdin
            } else {
                CopyScanPhase::Scanning {
                    prev_from: bytes_eq_icase(w, b"from"),
                }
            };
        }
    }
}

fn is_valid_delimiter_token(tok: &[u8]) -> bool {
    !tok.is_empty() && !matches!(tok[0], b'\'' | b'"' | b'`')
}

fn skip_copy_data_for_signals(bytes: &[u8], after_semi: usize, limit: usize) -> usize {
    let mut p = after_semi;
    while p < limit && matches!(bytes[p], b' ' | b'\t' | b'\r') {
        p += 1;
    }
    if bytes.get(p).copied() != Some(b'\n') {
        return after_semi;
    }
    p += 1;
    while p < limit {
        let le = line_end(bytes, p).min(limit);
        let no_cr = if le > p && bytes[le - 1] == b'\r' {
            le - 1
        } else {
            le
        };
        let next = if le < limit { le + 1 } else { limit };
        if slice_bytes(bytes, p, no_cr) == b"\\." {
            return next;
        }
        p = next;
    }
    limit
}

fn scan_line_start_signal(
    bytes: &[u8],
    cur: usize,
    limit: usize,
    active_delim: &mut Vec<u8>,
    scan: &mut SignalScanState,
    signals: &mut Vec<RecognitionSignal>,
) -> Option<usize> {
    let is_line_start =
        cur == bom_start_offset(bytes) || bytes.get(cur.saturating_sub(1)) == Some(&b'\n');
    if !is_line_start {
        return None;
    }
    let le = line_end(bytes, cur).min(limit);
    let trimmed = trim_ascii_slice(slice_bytes(bytes, cur, le));
    let next_line = if le < limit { le + 1 } else { le };
    if bytes_starts_with_icase(trimmed, b"--#set terminator ") {
        push_unique(signals, RecognitionSignal::Db2SetTerminator);
        scan.reset_statement(signals);
        return Some(next_line);
    }
    if line_is_tsql_go(trimmed) {
        push_unique(signals, RecognitionSignal::GoBatchSeparator);
        scan.reset_statement(signals);
        return Some(next_line);
    }
    if scan.at_stmt_boundary
        && let Some(delim) = parse_mysql_delimiter_directive(trimmed)
        && is_valid_delimiter_token(&delim)
    {
        push_unique(signals, RecognitionSignal::MysqlDelimiter);
        *active_delim = delim;
        scan.reset_statement(signals);
        return Some(next_line);
    }
    if trimmed == b"/" {
        push_unique(signals, RecognitionSignal::OracleSlashTerminator);
        scan.reset_statement(signals);
        return Some(next_line);
    }
    if scan.at_stmt_boundary && is_sqlplus_ignored_signal_line(trimmed) {
        return Some(next_line);
    }
    None
}

fn is_sqlplus_ignored_signal_line(trimmed: &[u8]) -> bool {
    if trimmed.first() == Some(&b'@') {
        return true;
    }
    let mut end = 0;
    while end < trimmed.len() && trimmed[end].is_ascii_alphabetic() {
        end += 1;
    }
    if end == 0 {
        return false;
    }
    let cmd = slice_bytes(trimmed, 0, end);
    let at_end = end == trimmed.len() || matches!(trimmed[end], b' ' | b'\t');
    if !at_end {
        return false;
    }
    if matches_any_icase(
        cmd,
        &[
            b"prompt",
            b"spool",
            b"whenever",
            b"define",
            b"undefine",
            b"rem",
            b"remark",
        ],
    ) {
        return true;
    }
    if bytes_eq_icase(cmd, b"show") {
        let rest = trim_ascii_slice(slice_bytes(trimmed, end, trimmed.len()));
        return bytes_starts_with_icase(rest, b"err");
    }
    if bytes_eq_icase(cmd, b"set") && !slice_has_byte(trimmed, b';') {
        let rest = trim_ascii_slice(slice_bytes(trimmed, end, trimmed.len()));
        let mut r_end = 0;
        while r_end < rest.len() && rest[r_end].is_ascii_alphabetic() {
            r_end += 1;
        }
        let second = slice_bytes(rest, 0, r_end);
        return matches_any_icase(
            second,
            &[
                b"lines",
                b"linesize",
                b"feed",
                b"feedback",
                b"define",
                b"serveroutput",
                b"echo",
                b"heading",
                b"pagesize",
                b"verify",
                b"termout",
                b"timing",
                b"trimspool",
                b"scan",
            ],
        );
    }
    false
}

fn is_hash_temp_preceding_word(w: &[u8]) -> bool {
    matches_any_icase(
        w,
        &[
            b"from",
            b"join",
            b"into",
            b"table",
            b"update",
            b"delete",
            b"truncate",
            b"merge",
            b"exists",
            b"object_id",
            b",",
            b"(",
        ],
    )
}

fn is_tsql_global_double_at_var(bytes: &[u8], start: usize, limit: usize) -> bool {
    let mut end = start;
    while end < limit && is_ident_cont(bytes[end]) {
        end += 1;
    }
    let name = slice_bytes(bytes, start, end);
    matches_any_icase(
        name,
        &[
            b"fetch_status",
            b"rowcount",
            b"trancount",
            b"error",
            b"spid",
            b"procid",
            b"nestlevel",
            b"options",
            b"lock_timeout",
            b"servername",
            b"servicename",
            b"datefirst",
            b"langid",
            b"language",
            b"max_precision",
            b"textsize",
            b"dbts",
            b"microsoftversion",
            b"cursor_rows",
            b"idle",
            b"io_busy",
            b"cpu_busy",
            b"pack_received",
            b"pack_sent",
            b"packet_errors",
            b"remserver",
            b"timeticks",
            b"total_errors",
            b"total_read",
            b"total_write",
        ],
    )
}

fn scan_symbol_signal<'a>(
    bytes: &'a [u8],
    cur: usize,
    limit: usize,
    window: &mut WordWindow<'a>,
    scan: &mut SignalScanState,
    signals: &mut Vec<RecognitionSignal>,
) -> Option<usize> {
    let b = bytes[cur];
    if b == b':' && bytes.get(cur + 1).copied() == Some(b':') {
        if !is_tsql_double_colon_scope(bytes, cur, limit, window) {
            push_unique(signals, RecognitionSignal::PostgresReturningOrCast);
        }
        scan.at_stmt_boundary = false;
        return Some(cur + 2);
    }
    if b == b'(' && bytes.get(cur + 1).copied() == Some(b'+') && bytes.get(cur + 2) == Some(&b')') {
        push_unique(signals, RecognitionSignal::OracleOuterJoinPlus);
        scan.at_stmt_boundary = false;
        return Some(cur + 3);
    }
    if b == b'%'
        && cur > 0
        && is_ident_cont(bytes[cur - 1])
        && (bytes_starts_with_icase(slice_bytes(bytes, cur + 1, limit), b"rowtype")
            || bytes_starts_with_icase(slice_bytes(bytes, cur + 1, limit), b"type")
            || bytes_starts_with_icase(slice_bytes(bytes, cur + 1, limit), b"rowcount"))
    {
        push_unique(signals, RecognitionSignal::OraclePercentType);
        scan.at_stmt_boundary = false;
        return Some(cur + 1);
    }
    if b == b'@' {
        let prev_ident = cur > 0 && is_ident_cont(bytes[cur - 1]) && bytes[cur - 1] != b'@';
        let next_ident = bytes.get(cur + 1).copied().is_some_and(is_ident_start);
        let is_global_var = bytes.get(cur + 1).copied() == Some(b'@')
            && bytes.get(cur + 2).copied().is_some_and(is_ident_start)
            && is_tsql_global_double_at_var(bytes, cur + 2, limit);
        if prev_ident && next_ident {
            let account_clause = scan.in_account_stmt
                || matches_any_icase(window.prev1, &[b"=", b"to", b"user", b"definer"])
                || matches_any_icase(window.prev2, &[b"to", b"user", b"definer"]);
            if !account_clause {
                push_unique(signals, RecognitionSignal::OracleDbLinkAt);
            }
        } else if !prev_ident
            && !scan.in_mysql_cond_comment
            && (is_global_var || (next_ident && bytes_eq_icase(window.prev1, b"declare")))
        {
            push_unique(signals, RecognitionSignal::TSqlTempOrTableVar);
        }
        scan.at_stmt_boundary = false;
        return Some(cur + 1);
    }
    if b == b'#' {
        let is_temp_ident = (cur == 0 || !is_ident_cont(bytes[cur - 1]))
            && (bytes.get(cur + 1).copied().is_some_and(is_ident_start)
                || (bytes.get(cur + 1).copied() == Some(b'#')
                    && bytes.get(cur + 2).copied().is_some_and(is_ident_start)));
        if is_temp_ident && !scan.at_stmt_boundary && is_hash_temp_preceding_word(window.prev1) {
            push_unique(signals, RecognitionSignal::TSqlTempOrTableVar);
            return Some(cur + 1);
        }
        return Some(line_end(bytes, cur).min(limit));
    }
    if b == b'*' && scan.in_mysql_cond_comment && bytes.get(cur + 1).copied() == Some(b'/') {
        scan.in_mysql_cond_comment = false;
        return Some(cur + 2);
    }
    if matches!(b, b')' | b'*' | b',' | b'(' | b'=') {
        window.shift(slice_bytes(bytes, cur, cur + 1));
        scan.at_stmt_boundary = false;
        return Some(cur + 1);
    }
    None
}

fn note_pg_as_body(
    prev_word: &[u8],
    scan: &mut SignalScanState,
    signals: &mut Vec<RecognitionSignal>,
) {
    if bytes_eq_icase(prev_word, b"as") {
        if scan.lang_sql == LangSqlPhase::PendingLanguageSql {
            push_unique(signals, RecognitionSignal::PostgresReturningOrCast);
        }
        scan.lang_sql = LangSqlPhase::SawPgAsBody;
    }
}

fn skip_delimited_signal(
    bytes: &[u8],
    cur: usize,
    limit: usize,
    prev_word: &[u8],
    scan: &mut SignalScanState,
    signals: &mut Vec<RecognitionSignal>,
) -> Option<usize> {
    let b = bytes[cur];
    if matches!(b, b'e' | b'E') && bytes.get(cur + 1).copied() == Some(b'\'') {
        scan.at_stmt_boundary = false;
        note_pg_as_body(prev_word, scan, signals);
        return Some(
            match skip_single_quote(bytes, cur + 1, true) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    if b == b'\'' {
        scan.at_stmt_boundary = false;
        note_pg_as_body(prev_word, scan, signals);
        return Some(
            // After a MySQL signal (backtick names) a backslash escapes a quote.
            match skip_single_quote(
                bytes,
                cur,
                has_signal(signals, RecognitionSignal::MysqlBacktickQuotes),
            ) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    if b == b'"' {
        scan.at_stmt_boundary = false;
        return Some(
            match skip_quoted_ident(bytes, cur, b'"') {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    if b == b'`' {
        scan.at_stmt_boundary = false;
        return Some(
            match skip_quoted_ident(bytes, cur, b'`') {
                SkipLexResult::Advanced(n) => {
                    push_unique(signals, RecognitionSignal::MysqlBacktickQuotes);
                    n
                }
                SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    if b == b'[' {
        scan.at_stmt_boundary = false;
        return Some(
            match skip_quoted_ident(bytes, cur, b']') {
                SkipLexResult::Advanced(n) => {
                    if is_valid_tsql_bracket_ident(bytes, cur, n) {
                        push_unique(signals, RecognitionSignal::TSqlBracketQuotes);
                    }
                    n
                }
                SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    None
}

fn skip_quoted_or_comment_signal(
    bytes: &[u8],
    cur: usize,
    limit: usize,
    prev_word: &[u8],
    scan: &mut SignalScanState,
    signals: &mut Vec<RecognitionSignal>,
) -> Option<usize> {
    if let Some(next) = skip_delimited_signal(bytes, cur, limit, prev_word, scan, signals) {
        return Some(next);
    }
    let b = bytes[cur];
    if b == b'-' && bytes.get(cur + 1).copied() == Some(b'-') {
        return Some(line_end(bytes, cur).min(limit));
    }
    if b == b'/' && bytes.get(cur + 1).copied() == Some(b'*') {
        if bytes.get(cur + 2).copied() == Some(b'!')
            && bytes.get(cur + 3).is_some_and(u8::is_ascii_digit)
        {
            push_unique(signals, RecognitionSignal::MysqlVersionedComment);
            scan.in_mysql_cond_comment = true;
            let mut p = cur + 3;
            while p < limit && bytes[p].is_ascii_digit() {
                p += 1;
            }
            return Some(p);
        }
        return Some(
            match skip_block_comment(bytes, cur, false) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    if b == b'$'
        && let Some(tag_len) = match_dollar_quote_tag(bytes, cur)
    {
        scan.at_stmt_boundary = false;
        scan.lang_sql = LangSqlPhase::SawPgAsBody;
        push_unique(signals, RecognitionSignal::PostgresDollarQuote);
        return Some(
            match skip_dollar_quote(bytes, cur, tag_len) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    if matches!(b, b'q' | b'Q' | b'n' | b'N')
        && let Some(close) = match_oracle_q_quote(bytes, cur)
    {
        scan.at_stmt_boundary = false;
        push_unique(signals, RecognitionSignal::OraclePackageOrBody);
        return Some(
            match skip_oracle_q_quote(bytes, cur, close) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(limit),
        );
    }
    None
}

/// Scans raw SQL input for dialect recognition signals outside ordinary strings, comments, and `COPY` data.
#[must_use]
pub fn scan_content_signals(input: &str) -> Vec<RecognitionSignal> {
    let bytes = AsRef::<[u8]>::as_ref(input);
    let mut signals = Vec::new();
    let mut cur = bom_start_offset(bytes);
    let mut window = WordWindow::default();
    let mut scan = SignalScanState::new();
    let mut active_delim = b";".to_vec();
    let limit = bytes.len().min(512 * 1024);

    while cur < limit {
        if let Some(next) = scan_line_start_signal(
            bytes,
            cur,
            limit,
            &mut active_delim,
            &mut scan,
            &mut signals,
        ) {
            cur = next;
            continue;
        }
        if let Some(next) = match_custom_delim(bytes, cur, limit, &active_delim) {
            let was_copy_stdin = scan.copy_phase == CopyScanPhase::FromStdin;
            scan.reset_statement(&mut signals);
            window.shift(slice_bytes(bytes, cur, next));
            cur = if was_copy_stdin {
                skip_copy_data_for_signals(bytes, next, limit)
            } else {
                next
            };
            continue;
        }
        let b = bytes[cur];
        if b.is_ascii_whitespace() {
            cur += 1;
            continue;
        }
        if b == b';' {
            let was_copy_stdin = scan.copy_phase == CopyScanPhase::FromStdin;
            scan.reset_statement(&mut signals);
            window.shift(b";");
            cur = if was_copy_stdin {
                skip_copy_data_for_signals(bytes, cur + 1, limit)
            } else {
                cur + 1
            };
            continue;
        }
        if let Some(next) =
            skip_quoted_or_comment_signal(bytes, cur, limit, window.prev1, &mut scan, &mut signals)
        {
            cur = next;
            continue;
        }
        if let Some(next) =
            scan_symbol_signal(bytes, cur, limit, &mut window, &mut scan, &mut signals)
        {
            cur = next;
            continue;
        }
        if is_ident_start(b) {
            let s = cur;
            cur += 1;
            while cur < limit
                && is_ident_cont(bytes[cur])
                && match_custom_delim(bytes, cur, limit, &active_delim).is_none()
            {
                cur += 1;
            }
            let word = slice_bytes(bytes, s, cur);
            scan.observe_word(word, &mut signals);
            window.observe(word, &mut scan, &mut signals);
            continue;
        }
        cur += 1;
    }

    if scan.lang_sql == LangSqlPhase::PendingLanguageSql {
        push_unique(&mut signals, RecognitionSignal::Db2LanguageSql);
    }

    signals
}

fn score_signal(sig: RecognitionSignal) -> Option<(SqlDialect, u32)> {
    Some(match sig {
        RecognitionSignal::GoBatchSeparator
        | RecognitionSignal::TSqlCreateOrAlter
        | RecognitionSignal::FolderSqlProj => (SqlDialect::TSql, 4),
        RecognitionSignal::TSqlBracketQuotes | RecognitionSignal::TSqlTempOrTableVar => {
            (SqlDialect::TSql, 2)
        }
        RecognitionSignal::PostgresDollarQuote | RecognitionSignal::PostgresPlpgsqlLanguage => {
            (SqlDialect::Postgres, 4)
        }
        RecognitionSignal::PostgresReturningOrCast => (SqlDialect::Postgres, 2),
        RecognitionSignal::MysqlDelimiter | RecognitionSignal::MysqlVersionedComment => {
            (SqlDialect::MySql, 4)
        }
        RecognitionSignal::MysqlBacktickQuotes => (SqlDialect::MySql, 2),
        RecognitionSignal::OraclePackageOrBody
        | RecognitionSignal::OracleOuterJoinPlus
        | RecognitionSignal::OraclePercentType
        | RecognitionSignal::OracleDbLinkAt => (SqlDialect::Oracle, 4),
        RecognitionSignal::OracleSlashTerminator => (SqlDialect::Oracle, 3),
        RecognitionSignal::Db2SetTerminator
        | RecognitionSignal::Db2DeclareGlobalTemp
        | RecognitionSignal::Db2TablespaceOrLabelOn => (SqlDialect::Db2, 4),
        RecognitionSignal::Db2LanguageSql => (SqlDialect::Db2, 2),
        RecognitionSignal::FolderFlywayConf
        | RecognitionSignal::FolderAlembicIni
        | RecognitionSignal::FolderDockerComposeImage => return None,
    })
}

/// Identifies the SQL dialect using explicit hint > folder markers > content signals > `General`.
#[must_use]
pub(super) fn recognize_dialect(input: &str, opts: &SqlParseOptions) -> DialectSignals {
    let mut signals = Vec::new();
    for &marker in &opts.folder_markers {
        push_unique(&mut signals, marker);
    }
    for sig in scan_content_signals(input) {
        push_unique(&mut signals, sig);
    }

    if let Some(hint) = opts.dialect_hint {
        return DialectSignals {
            recognition: DialectRecognition {
                dialect: hint,
                method: RecognitionMethod::ExplicitOption,
                signals,
            },
        };
    }

    if has_signal(&opts.folder_markers, RecognitionSignal::FolderSqlProj) {
        return DialectSignals {
            recognition: DialectRecognition {
                dialect: SqlDialect::TSql,
                method: RecognitionMethod::FolderMarker,
                signals,
            },
        };
    }

    let mut scores = [0u32; 5];
    let dialects = [
        SqlDialect::Postgres,
        SqlDialect::TSql,
        SqlDialect::MySql,
        SqlDialect::Oracle,
        SqlDialect::Db2,
    ];
    for &sig in &signals {
        if let Some((d, weight)) = score_signal(sig)
            && let Some(idx) = dialects.iter().position(|&x| x == d)
        {
            scores[idx] += weight;
        }
    }

    let max_score = scores.iter().copied().max().unwrap_or(0);
    if max_score == 0 {
        return DialectSignals {
            recognition: DialectRecognition {
                dialect: SqlDialect::General,
                method: RecognitionMethod::FallbackGeneral,
                signals,
            },
        };
    }

    let top: Vec<SqlDialect> = dialects
        .iter()
        .zip(scores.iter())
        .filter_map(|(&d, &s)| (s == max_score).then_some(d))
        .collect();
    if top.len() == 1 {
        DialectSignals {
            recognition: DialectRecognition {
                dialect: top[0],
                method: RecognitionMethod::FileContentSignals,
                signals,
            },
        }
    } else {
        DialectSignals {
            recognition: DialectRecognition {
                dialect: SqlDialect::General,
                method: RecognitionMethod::FallbackGeneral,
                signals,
            },
        }
    }
}
