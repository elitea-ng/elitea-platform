//! Level-1 SQL client/batch lexer and AST dispatcher (`sql_ast::parse_sql_file`).
//!
//! Splits raw SQL files into statements/batches using dialect-accurate strings, comments, quotes,
//! migration directives, client meta-commands (`psql`, `sqlcmd`, `SQL*Plus`), `DELIMITER`, `GO`,
//! lone `/`, `--#SET TERMINATOR`, and Postgres `COPY ... FROM stdin;` data blocks. Dispatches
//! `TSql` batches to [`super::tsql`] and `Postgres` statements to [`super::postgres`].

use super::ast_support::{
    SqlBuildCtx, parse_name_segment, recompute_context_certainty, span_range_in_chunk,
    unescape_sql_string_literal,
};
use super::dialect::{dialect_provenance_name, recognize_dialect, rules_for_dialect};
use super::model::{
    DroppedCounts, DynamicSqlForm, DynamicSqlSite, EnclosingScope, LimitHit, MigrationMarker,
    MigrationSection, MigrationTool, NamePart, NameSegment, ParserProvenance,
    SQL_RESULT_SCHEMA_VERSION, SQL_RULES_VERSION, SkipReason, SkippedStatement, SqlDialect,
    SqlFileParseResult, SqlOrigin, SqlParseOptions, SqlSpan, StatementContext, StatementCounts,
    StatementMeta, StatementOutcome, UncertaintyReason, UnreadDataBlock,
};
use super::postgres::{PgSessionState, parse_postgres_statement};
use super::tsql::parse_tsql_batch;
use std::time::Instant;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum SkipLexResult {
    Advanced(usize),
    Unterminated(usize),
}

/// ASCII lowercase helper usable in `const` contexts.
#[must_use]
pub(crate) const fn lower_ascii(b: u8) -> u8 {
    if b >= b'A' && b <= b'Z' { b + 32 } else { b }
}

/// Bounded UTF-8 safe subslice helper (returns empty slice if out of bounds or not char-aligned).
#[must_use]
pub(crate) fn slice_str(text: &str, start: usize, end: usize) -> &str {
    text.get(start..end).unwrap_or("")
}

/// Bounded byte subslice helper (returns empty slice if out of bounds).
#[must_use]
pub(crate) fn slice_bytes(bytes: &[u8], start: usize, end: usize) -> &[u8] {
    bytes.get(start..end).unwrap_or(&[])
}

/// Checks whether `bytes` contains `needle` without calling `.contains(...)` (keeps `ast_text_ratchet` clean).
#[must_use]
pub(crate) fn slice_has_byte(bytes: &[u8], needle: u8) -> bool {
    for &b in bytes {
        if b == needle {
            return true;
        }
    }
    false
}

/// Case-insensitive equality against an already-lowercase ASCII byte slice.
#[must_use]
pub(crate) fn bytes_eq_icase(a: &[u8], b_lower: &[u8]) -> bool {
    if a.len() != b_lower.len() {
        return false;
    }
    a.iter()
        .zip(b_lower.iter())
        .all(|(&x, &y)| lower_ascii(x) == y)
}

/// Case-insensitive prefix check against an already-lowercase ASCII byte slice.
#[must_use]
pub(crate) fn bytes_starts_with_icase(haystack: &[u8], needle_lower: &[u8]) -> bool {
    if haystack.len() < needle_lower.len() {
        return false;
    }
    slice_bytes(haystack, 0, needle_lower.len())
        .iter()
        .zip(needle_lower.iter())
        .all(|(&x, &y)| lower_ascii(x) == y)
}

/// Returns `(trimmed_start, trimmed_end)` stripping ASCII whitespace on `[start, end)`.
#[must_use]
pub(crate) fn trim_ascii_range(bytes: &[u8], start: usize, end: usize) -> (usize, usize) {
    let mut s = start.min(bytes.len());
    let mut e = end.min(bytes.len());
    while s < e && bytes[s].is_ascii_whitespace() {
        s += 1;
    }
    while e > s && bytes[e - 1].is_ascii_whitespace() {
        e -= 1;
    }
    (s, e)
}

/// Trims ASCII whitespace from a byte slice.
#[must_use]
pub(crate) fn trim_ascii_slice(bytes: &[u8]) -> &[u8] {
    let (s, e) = trim_ascii_range(bytes, 0, bytes.len());
    slice_bytes(bytes, s, e)
}

pub(super) fn matches_any_icase(word: &[u8], candidates: &[&[u8]]) -> bool {
    candidates.iter().any(|cand| bytes_eq_icase(word, cand))
}

/// Returns starting byte offset past an optional UTF-8 BOM.
#[must_use]
pub(super) fn bom_start_offset(bytes: &[u8]) -> usize {
    if bytes.len() >= 3 && bytes[0] == 0xEF && bytes[1] == 0xBB && bytes[2] == 0xBF {
        3
    } else {
        0
    }
}

/// Precomputed UTF-8 byte offsets of every line start for O(log N) line/col span construction.
#[derive(Debug, Clone)]
pub(crate) struct LineIndex {
    line_starts: Vec<u32>,
}

/// The size of one entry of the line table.
const LINE_START_BYTES: usize = std::mem::size_of::<u32>();

impl LineIndex {
    /// Indexes all line breaks in `input`.
    #[must_use]
    pub(crate) fn new(input: &str) -> Self {
        let bytes = AsRef::<[u8]>::as_ref(input);
        let mut line_starts = Vec::with_capacity(Self::table_bytes(input) / LINE_START_BYTES);
        line_starts.push(0);
        for (idx, &b) in bytes.iter().enumerate() {
            if b == b'\n' {
                line_starts.push(u32::try_from(idx + 1).unwrap_or(u32::MAX));
            }
        }
        Self { line_starts }
    }

    /// The memory the index of `input` takes, to be counted against a limit
    /// before the index is built.
    #[must_use]
    pub(crate) fn table_bytes(input: &str) -> usize {
        let mut newlines = 0usize;
        for &b in AsRef::<[u8]>::as_ref(input) {
            if b == b'\n' {
                newlines += 1;
            }
        }
        newlines.saturating_add(1).saturating_mul(LINE_START_BYTES)
    }

    /// Converts a byte offset into 1-based `line` and 0-based byte `col`.
    #[must_use]
    pub(crate) fn line_col(&self, byte_offset: usize) -> (u32, u32) {
        let target = u32::try_from(byte_offset).unwrap_or(u32::MAX);
        let idx = match self.line_starts.binary_search(&target) {
            Ok(i) => i,
            Err(i) => i.saturating_sub(1),
        };
        let line_start = usize::try_from(self.line_starts[idx]).unwrap_or(usize::MAX);
        let line = u32::try_from(idx + 1).unwrap_or(u32::MAX);
        let col = u32::try_from(byte_offset.saturating_sub(line_start)).unwrap_or(u32::MAX);
        (line, col)
    }

    /// Constructs a [`SqlSpan`] from raw byte bounds.
    #[must_use]
    pub(crate) fn span(&self, start_byte: usize, end_byte: usize) -> SqlSpan {
        let (start_line, start_col) = self.line_col(start_byte);
        let (end_line, end_col) = self.line_col(end_byte);
        SqlSpan {
            start_byte: u32::try_from(start_byte).unwrap_or(u32::MAX),
            end_byte: u32::try_from(end_byte).unwrap_or(u32::MAX),
            start_line,
            start_col,
            end_line,
            end_col,
        }
    }
}

#[must_use]
pub(super) fn is_ident_start(b: u8) -> bool {
    b.is_ascii_alphabetic() || b == b'_' || b >= 0x80
}

#[must_use]
pub(super) fn is_ident_cont(b: u8) -> bool {
    b.is_ascii_alphanumeric() || b == b'_' || b == b'$' || b >= 0x80
}

#[must_use]
pub(super) fn line_end(bytes: &[u8], pos: usize) -> usize {
    let mut p = pos;
    while p < bytes.len() && bytes[p] != b'\n' {
        p += 1;
    }
    p
}

#[must_use]
pub(super) fn line_is_tsql_go(trimmed: &[u8]) -> bool {
    if !bytes_starts_with_icase(trimmed, b"go") {
        return false;
    }
    let mut p = 2;
    if p == trimmed.len() {
        return true;
    }
    if !matches!(trimmed[p], b' ' | b'\t') {
        return false;
    }
    while p < trimmed.len() && matches!(trimmed[p], b' ' | b'\t') {
        p += 1;
    }
    if p == trimmed.len() {
        return true;
    }
    if trimmed[p] == b'-' && trimmed.get(p + 1) == Some(&b'-') {
        return true;
    }
    if !trimmed[p].is_ascii_digit() {
        return false;
    }
    while p < trimmed.len() && trimmed[p].is_ascii_digit() {
        p += 1;
    }
    while p < trimmed.len() && matches!(trimmed[p], b' ' | b'\t') {
        p += 1;
    }
    p == trimmed.len() || (trimmed[p] == b'-' && trimmed.get(p + 1) == Some(&b'-'))
}

#[must_use]
pub(super) fn parse_mysql_delimiter_directive(trimmed: &[u8]) -> Option<Vec<u8>> {
    if !bytes_starts_with_icase(trimmed, b"delimiter") {
        return None;
    }
    let mut p = 9;
    if p >= trimmed.len() || !matches!(trimmed[p], b' ' | b'\t') {
        return None;
    }
    while p < trimmed.len() && matches!(trimmed[p], b' ' | b'\t') {
        p += 1;
    }
    if p >= trimmed.len() {
        return None;
    }
    let start = p;
    while p < trimmed.len() && !trimmed[p].is_ascii_whitespace() {
        p += 1;
    }
    (p > start).then(|| slice_bytes(trimmed, start, p).to_vec())
}

#[must_use]
pub(super) fn match_custom_delim(
    bytes: &[u8],
    pos: usize,
    limit: usize,
    delim: &[u8],
) -> Option<usize> {
    if delim.is_empty() || pos + delim.len() > limit {
        return None;
    }
    (slice_bytes(bytes, pos, pos + delim.len()) == delim).then_some(pos + delim.len())
}

pub(super) fn skip_single_quote(
    bytes: &[u8],
    start: usize,
    backslash_escapes: bool,
) -> SkipLexResult {
    let mut p = start + 1;
    while p < bytes.len() {
        let b = bytes[p];
        if backslash_escapes && b == b'\\' {
            p = (p + 2).min(bytes.len());
            continue;
        }
        if b == b'\'' {
            if bytes.get(p + 1) == Some(&b'\'') {
                p += 2;
                continue;
            }
            return SkipLexResult::Advanced(p + 1);
        }
        p += 1;
    }
    SkipLexResult::Unterminated(bytes.len())
}

pub(super) fn skip_quoted_ident(bytes: &[u8], start: usize, close: u8) -> SkipLexResult {
    let mut p = start + 1;
    while p < bytes.len() {
        if bytes[p] == close {
            if bytes.get(p + 1) == Some(&close) {
                p += 2;
                continue;
            }
            return SkipLexResult::Advanced(p + 1);
        }
        p += 1;
    }
    SkipLexResult::Unterminated(bytes.len())
}

fn skip_double_quote_backslash(bytes: &[u8], start: usize) -> SkipLexResult {
    let mut p = start + 1;
    while p < bytes.len() {
        let b = bytes[p];
        if b == b'\\' {
            p = (p + 2).min(bytes.len());
            continue;
        }
        if b == b'"' {
            if bytes.get(p + 1) == Some(&b'"') {
                p += 2;
                continue;
            }
            return SkipLexResult::Advanced(p + 1);
        }
        p += 1;
    }
    SkipLexResult::Unterminated(bytes.len())
}

/// The longest `[name]` read as one token (an identifier has at most 128 characters).
const MAX_BRACKET_NAME_BYTES: usize = 1024;

fn skip_bracket_single_line(bytes: &[u8], start: usize) -> Option<usize> {
    let mut p = start + 1;
    let limit = bytes
        .len()
        .min(start.saturating_add(MAX_BRACKET_NAME_BYTES));
    while p < limit {
        let b = bytes[p];
        if b == b'\n' || b == b'\r' {
            return None;
        }
        if b == b']' {
            if bytes.get(p + 1) == Some(&b']') {
                p += 2;
                continue;
            }
            return Some(p + 1);
        }
        p += 1;
    }
    None
}

pub(super) fn skip_block_comment(bytes: &[u8], start: usize, allow_nested: bool) -> SkipLexResult {
    let mut p = start + 2;
    let mut depth = 1u32;
    while p < bytes.len() {
        if allow_nested && bytes[p] == b'/' && bytes.get(p + 1) == Some(&b'*') {
            depth = depth.saturating_add(1);
            p += 2;
            continue;
        }
        if bytes[p] == b'*' && bytes.get(p + 1) == Some(&b'/') {
            depth -= 1;
            p += 2;
            if depth == 0 {
                return SkipLexResult::Advanced(p);
            }
            continue;
        }
        p += 1;
    }
    SkipLexResult::Unterminated(bytes.len())
}

#[must_use]
pub(super) fn match_dollar_quote_tag(bytes: &[u8], pos: usize) -> Option<usize> {
    if bytes.get(pos) != Some(&b'$') {
        return None;
    }
    let mut p = pos + 1;
    if p < bytes.len() && bytes[p] == b'$' {
        return Some(2);
    }
    if p >= bytes.len() || !is_ident_start(bytes[p]) {
        return None;
    }
    p += 1;
    while p < bytes.len() && is_ident_cont(bytes[p]) && bytes[p] != b'$' {
        p += 1;
    }
    (bytes.get(p) == Some(&b'$')).then_some(p + 1 - pos)
}

pub(super) fn skip_dollar_quote(bytes: &[u8], pos: usize, tag_len: usize) -> SkipLexResult {
    let tag = slice_bytes(bytes, pos, pos + tag_len);
    let mut p = pos + tag_len;
    while p + tag_len <= bytes.len() {
        if slice_bytes(bytes, p, p + tag_len) == tag {
            return SkipLexResult::Advanced(p + tag_len);
        }
        p += 1;
    }
    SkipLexResult::Unterminated(bytes.len())
}

#[must_use]
pub(super) fn match_oracle_q_quote(bytes: &[u8], pos: usize) -> Option<u8> {
    // `q'[...]'`, and `nq'[...]'` for a national character string.
    let q = if matches!(bytes.get(pos), Some(b'n' | b'N'))
        && matches!(bytes.get(pos + 1), Some(b'q' | b'Q'))
    {
        pos + 1
    } else {
        pos
    };
    if !matches!(bytes.get(q), Some(b'q' | b'Q')) || bytes.get(q + 1) != Some(&b'\'') {
        return None;
    }
    if pos > 0 && is_ident_cont(bytes[pos - 1]) {
        return None;
    }
    let open = *bytes.get(q + 2)?;
    if open.is_ascii_whitespace() {
        return None;
    }
    Some(match open {
        b'[' => b']',
        b'(' => b')',
        b'{' => b'}',
        b'<' => b'>',
        other => other,
    })
}

pub(super) fn skip_oracle_q_quote(bytes: &[u8], pos: usize, close: u8) -> SkipLexResult {
    let national = matches!(bytes.get(pos), Some(b'n' | b'N'));
    let mut p = pos + if national { 4 } else { 3 };
    while p + 1 < bytes.len() {
        if bytes[p] == close && bytes[p + 1] == b'\'' {
            return SkipLexResult::Advanced(p + 2);
        }
        p += 1;
    }
    SkipLexResult::Unterminated(bytes.len())
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum CopyHeaderState {
    NotCopy,
    Scanning { prev_from: bool },
    Confirmed,
}

#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Default)]
pub(crate) enum TsqlFlowSkip {
    #[default]
    None,
    Conditional,
    Uncertain,
}

/// Tracks T-SQL transaction nesting (`@@TRANCOUNT`) and savepoints within a batch or routine.
#[derive(Debug, Clone, Default)]
pub(crate) struct TsqlTxState {
    pub(crate) depth: u32,
    pub(crate) savepoints_overflowed: bool,
    pub(crate) outer_start: Option<(usize, usize)>,
    pub(crate) outer_name: Option<Vec<u8>>,
    pub(crate) savepoints: Vec<(Vec<u8>, (usize, usize))>,
}

pub(crate) struct ParseSession<'a> {
    pub(crate) dialect: SqlDialect,
    pub(crate) current_context: &'a mut StatementContext,
    pub(crate) current_section: MigrationSection,
    pub(crate) tsql_quoted_identifier_off: &'a mut bool,
    pub(crate) tsql_noexec: &'a mut TsqlFlowSkip,
    pub(crate) tsql_tx: &'a mut TsqlTxState,
    pub(crate) tsql_cond_start: &'a mut Option<(usize, usize)>,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum StmtProgress {
    Empty,
    Active { unterminated: bool },
}

const LEX_FLAG_GOOSE_BLOCK: u8 = 1 << 0;
const LEX_FLAG_PREV_WAS_END: u8 = 1 << 1;
const LEX_FLAG_COMPOUND_HEADER: u8 = 1 << 2;
const LEX_FLAG_MYSQL_COND_COMMENT: u8 = 1 << 3;

#[derive(Default, Clone, Copy)]
struct LexFlags(u8);

impl LexFlags {
    const fn has(self, bit: u8) -> bool {
        (self.0 & bit) != 0
    }

    const fn set(&mut self, bit: u8, val: bool) {
        if val {
            self.0 |= bit;
        } else {
            self.0 &= !bit;
        }
    }
}

struct LexState<'a> {
    src: &'a str,
    bytes: &'a [u8],
    dialect: SqlDialect,
    lines: &'a LineIndex,
    current_section: MigrationSection,
    active_delim: Vec<u8>,
    block_depth: u32,
    case_depth: u32,
    paren_depth: u32,
    flags: LexFlags,
    stmt: StmtProgress,
    stmt_start: usize,
    stmt_last_end: usize,
    prefix_words: Vec<(usize, usize)>,
    copy_state: CopyHeaderState,
    pg_session: PgSessionState,
    current_context: StatementContext,
    liquibase_end_delim: Option<Vec<u8>>,
    tsql_quoted_identifier_off: bool,
    tsql_noexec: TsqlFlowSkip,
    tsql_tx: TsqlTxState,
    tsql_cond_start: Option<(usize, usize)>,
}

impl<'a> LexState<'a> {
    fn new(src: &'a str, bytes: &'a [u8], dialect: SqlDialect, lines: &'a LineIndex) -> Self {
        Self {
            src,
            bytes,
            dialect,
            lines,
            current_section: MigrationSection::None,
            active_delim: b";".to_vec(),
            block_depth: 0,
            case_depth: 0,
            paren_depth: 0,
            flags: LexFlags::default(),
            stmt: StmtProgress::Empty,
            stmt_start: 0,
            stmt_last_end: 0,
            prefix_words: Vec::with_capacity(6),
            copy_state: CopyHeaderState::NotCopy,
            pg_session: PgSessionState::default(),
            current_context: StatementContext::default(),
            liquibase_end_delim: None,
            tsql_quoted_identifier_off: false,
            tsql_noexec: TsqlFlowSkip::None,
            tsql_tx: TsqlTxState::default(),
            tsql_cond_start: None,
        }
    }

    const fn in_goose_stmt_block(&self) -> bool {
        self.flags.has(LEX_FLAG_GOOSE_BLOCK)
    }

    const fn in_mysql_cond_comment(&self) -> bool {
        self.flags.has(LEX_FLAG_MYSQL_COND_COMMENT)
    }

    const fn has_code(&self) -> bool {
        !matches!(self.stmt, StmtProgress::Empty)
    }

    const fn is_unterminated(&self) -> bool {
        matches!(self.stmt, StmtProgress::Active { unterminated: true })
    }

    const fn mark_unterminated(&mut self) {
        self.stmt = StmtProgress::Active { unterminated: true };
    }

    fn reset_stmt(&mut self) {
        self.stmt = StmtProgress::Empty;
        self.stmt_start = 0;
        self.stmt_last_end = 0;
        self.prefix_words.clear();
        self.block_depth = 0;
        self.case_depth = 0;
        self.paren_depth = 0;
        self.flags.set(LEX_FLAG_PREV_WAS_END, false);
        self.flags.set(LEX_FLAG_COMPOUND_HEADER, false);
        self.copy_state = CopyHeaderState::NotCopy;
        self.flags.set(LEX_FLAG_MYSQL_COND_COMMENT, false);
    }

    fn mark_token(&mut self, start: usize, end: usize) {
        if !self.has_code() {
            self.stmt = StmtProgress::Active {
                unterminated: false,
            };
            self.stmt_start = start;
        }
        self.stmt_last_end = end;
    }

    fn observe_word(&mut self, start: usize, end: usize) {
        let word = slice_bytes(self.bytes, start, end);
        if self.prefix_words.len() < 6 {
            self.prefix_words.push((start, end));
        }
        if self.paren_depth == 0
            && bytes_eq_icase(self.word_slice(0), b"create")
            && matches_any_icase(word, &[b"trigger", b"procedure", b"function", b"event"])
        {
            self.flags.set(LEX_FLAG_COMPOUND_HEADER, true);
        }
        if matches!(
            self.dialect,
            SqlDialect::General | SqlDialect::Postgres | SqlDialect::MySql | SqlDialect::Db2
        ) {
            self.observe_compound_keyword(word, end);
        }
        if matches!(self.dialect, SqlDialect::Postgres | SqlDialect::General) {
            if self.prefix_words.len() == 1 {
                self.copy_state = if bytes_eq_icase(word, b"copy") {
                    CopyHeaderState::Scanning { prev_from: false }
                } else {
                    CopyHeaderState::NotCopy
                };
            } else if let CopyHeaderState::Scanning { prev_from } = self.copy_state {
                self.copy_state = if prev_from && bytes_eq_icase(word, b"stdin") {
                    CopyHeaderState::Confirmed
                } else {
                    CopyHeaderState::Scanning {
                        prev_from: bytes_eq_icase(word, b"from"),
                    }
                };
            }
        }
    }

    fn word_slice(&self, idx: usize) -> &[u8] {
        self.prefix_words
            .get(idx)
            .map_or(&[], |&(s, e)| slice_bytes(self.bytes, s, e))
    }

    /// Whether the word at `start` follows `AS` or a `.`.
    fn follows_as_or_dot(&self, start: usize) -> bool {
        let mut end = start;
        while end > 0 && self.bytes[end - 1].is_ascii_whitespace() {
            end -= 1;
        }
        if end > 0 && self.bytes[end - 1] == b'.' {
            return true;
        }
        end >= 2
            && bytes_eq_icase(slice_bytes(self.bytes, end - 2, end), b"as")
            && (end == 2 || !is_ident_cont(self.bytes[end - 3]))
    }

    /// `CREATE [OR REPLACE] RULE ...`: its action list may hold `;` inside parentheses.
    fn is_pg_create_rule(&self) -> bool {
        if self.dialect != SqlDialect::Postgres || !bytes_eq_icase(self.word_slice(0), b"create") {
            return false;
        }
        let rule_at = if bytes_eq_icase(self.word_slice(1), b"or") {
            3
        } else {
            1
        };
        bytes_eq_icase(self.word_slice(rule_at), b"rule")
    }

    fn is_oracle_plsql_block(&self) -> bool {
        if self.dialect != SqlDialect::Oracle {
            return false;
        }
        let w0 = self.word_slice(0);
        if bytes_eq_icase(w0, b"begin") || bytes_eq_icase(w0, b"declare") {
            return true;
        }
        if !bytes_eq_icase(w0, b"create") {
            return false;
        }
        let mut idx = 1;
        if bytes_eq_icase(self.word_slice(idx), b"or")
            && bytes_eq_icase(self.word_slice(idx + 1), b"replace")
        {
            idx += 2;
        }
        if matches_any_icase(self.word_slice(idx), &[b"editionable", b"noneditionable"]) {
            idx += 1;
        }
        matches_any_icase(
            self.word_slice(idx),
            &[b"procedure", b"function", b"package", b"trigger", b"type"],
        )
    }

    fn observe_compound_keyword(&mut self, word: &[u8], word_end: usize) {
        if bytes_eq_icase(word, b"case") && self.follows_as_or_dot(word_end - word.len()) {
            // `SELECT 1 AS case`, `t.case`: a name, not the start of a `CASE`.
            self.flags.set(LEX_FLAG_PREV_WAS_END, false);
            return;
        }
        if bytes_eq_icase(word, b"case") {
            if self.flags.has(LEX_FLAG_PREV_WAS_END) {
                self.flags.set(LEX_FLAG_PREV_WAS_END, false);
            } else {
                self.case_depth = self.case_depth.saturating_add(1);
            }
            return;
        }
        if bytes_eq_icase(word, b"end") {
            let nw = next_word_after(self.bytes, word_end, self.dialect);
            if nw.is_some_and(|w| {
                matches_any_icase(w, &[b"if", b"loop", b"while", b"repeat", b"for"])
            }) {
                self.flags.set(LEX_FLAG_PREV_WAS_END, false);
            } else if nw.is_some_and(|w| bytes_eq_icase(w, b"case")) {
                self.case_depth = self.case_depth.saturating_sub(1);
                self.flags.set(LEX_FLAG_PREV_WAS_END, true);
            } else if self.case_depth > 0 {
                self.case_depth -= 1;
                self.flags.set(LEX_FLAG_PREV_WAS_END, false);
            } else if self.block_depth > 0 {
                self.block_depth -= 1;
                self.flags.set(LEX_FLAG_PREV_WAS_END, false);
            } else {
                self.flags.set(LEX_FLAG_PREV_WAS_END, false);
            }
            return;
        }
        self.flags.set(LEX_FLAG_PREV_WAS_END, false);
        if bytes_eq_icase(word, b"begin") && self.paren_depth == 0 {
            let is_atomic = next_word_after(self.bytes, word_end, self.dialect)
                .is_some_and(|w| bytes_eq_icase(w, b"atomic"));
            let opens_block = if self.dialect == SqlDialect::Postgres {
                self.block_depth > 0 || is_atomic
            } else {
                self.block_depth > 0 || is_atomic || self.flags.has(LEX_FLAG_COMPOUND_HEADER)
            };
            if opens_block {
                self.block_depth = self.block_depth.saturating_add(1);
            }
        }
    }
}

fn next_word_after(bytes: &[u8], start: usize, dialect: SqlDialect) -> Option<&[u8]> {
    let mut p = start;
    while p < bytes.len() {
        if let Some(next) = skip_head_trivia(bytes, p, bytes.len(), dialect) {
            if next <= p {
                break;
            }
            p = next;
            continue;
        }
        break;
    }
    if p < bytes.len() && is_ident_start(bytes[p]) {
        let ws = p;
        p += 1;
        while p < bytes.len() && is_ident_cont(bytes[p]) {
            p += 1;
        }
        return Some(slice_bytes(bytes, ws, p));
    }
    None
}

fn limit_hit_result(
    file_path: &str,
    opts: &SqlParseOptions,
    limit: LimitHit,
) -> SqlFileParseResult {
    let rec = recognize_dialect("", opts).recognition;
    let dialect = rec.dialect;
    let mut res = SqlFileParseResult {
        file_path: file_path.to_owned(),
        provenance: ParserProvenance {
            schema_version: SQL_RESULT_SCHEMA_VERSION,
            rules_version: SQL_RULES_VERSION,
            grammar_name: format!("sql-level1-{}", dialect_provenance_name(dialect)),
            grammar_version: env!("CARGO_PKG_VERSION").to_owned(),
        },
        origin: SqlOrigin::StandaloneFile,
        recognition: rec,
        rules: rules_for_dialect(dialect),
        scopes: vec![EnclosingScope::LooseStatement],
        contexts: vec![StatementContext::default()],
        counts: StatementCounts::default(),
        limits_hit: Vec::new(),
        dropped: DroppedCounts {
            statements: 1,
            ..DroppedCounts::default()
        },
        migration_markers: Vec::new(),
        statements: Vec::new(),
        unread_data: Vec::new(),
        skipped: Vec::new(),
        dynamic_sql: Vec::new(),
        declarations: Vec::new(),
        usages: Vec::new(),
        lineage: Vec::new(),
        descriptions: Vec::new(),
    };
    res.record_limit_hit(limit);
    res
}

/// The longest statement delimiter taken from a `DELIMITER` or `--#SET TERMINATOR`
/// line. Every identifier byte of the file is compared with the delimiter, so a
/// delimiter of megabytes (a line written to be one) would cost megabytes per byte
/// of the rest of the file, inside one token, where the deadline is not checked.
const MAX_DELIMITER_BYTES: usize = 32;

fn is_valid_delimiter_token(tok: &[u8]) -> bool {
    !tok.is_empty() && tok.len() <= MAX_DELIMITER_BYTES && !matches!(tok[0], b'\'' | b'"' | b'`')
}

fn line_has_migration_comment(trimmed: &[u8]) -> bool {
    trimmed.len() >= 2 && trimmed[0] == b'-' && trimmed[1] == b'-'
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum GooseBlockAction {
    None,
    Begin,
    End,
}

fn first_word_eq(rest: &[u8], expected_lower: &[u8]) -> bool {
    if !bytes_starts_with_icase(rest, expected_lower) {
        return false;
    }
    rest.len() == expected_lower.len() || rest[expected_lower.len()].is_ascii_whitespace()
}

fn parse_plus_section_marker(
    after_dashes: &[u8],
    prefix_lower: &[u8],
    tool: MigrationTool,
    span: SqlSpan,
) -> Option<(Option<MigrationMarker>, MigrationSection, GooseBlockAction)> {
    if !bytes_starts_with_icase(after_dashes, prefix_lower) {
        return None;
    }
    let after_len = after_dashes.len();
    let plen = prefix_lower.len();
    if after_len > plen && !after_dashes[plen].is_ascii_whitespace() {
        return None;
    }
    let rest = trim_ascii_slice(slice_bytes(after_dashes, plen, after_len));
    if first_word_eq(rest, b"up") {
        return Some((
            Some(MigrationMarker {
                section: MigrationSection::Up,
                tool,
                span,
            }),
            MigrationSection::Up,
            GooseBlockAction::None,
        ));
    }
    if first_word_eq(rest, b"down") {
        return Some((
            Some(MigrationMarker {
                section: MigrationSection::Down,
                tool,
                span,
            }),
            MigrationSection::Down,
            GooseBlockAction::None,
        ));
    }
    if first_word_eq(rest, b"statementbegin") {
        return Some((None, MigrationSection::None, GooseBlockAction::Begin));
    }
    if first_word_eq(rest, b"statementend") {
        return Some((None, MigrationSection::None, GooseBlockAction::End));
    }
    None
}

fn parse_goose_or_dbmate_marker(
    after_dashes: &[u8],
    span: SqlSpan,
) -> Option<(Option<MigrationMarker>, MigrationSection, GooseBlockAction)> {
    if let Some(hit) =
        parse_plus_section_marker(after_dashes, b"+goose", MigrationTool::Goose, span)
    {
        return Some(hit);
    }
    if let Some(hit) = parse_plus_section_marker(
        after_dashes,
        b"+migrate",
        MigrationTool::GenericComment,
        span,
    ) {
        return Some(hit);
    }

    if bytes_starts_with_icase(after_dashes, b"migrate:up")
        && (after_dashes.len() == 10 || after_dashes[10].is_ascii_whitespace())
    {
        return Some((
            Some(MigrationMarker {
                section: MigrationSection::Up,
                tool: MigrationTool::DbMate,
                span,
            }),
            MigrationSection::Up,
            GooseBlockAction::None,
        ));
    }
    if bytes_starts_with_icase(after_dashes, b"migrate:down")
        && (after_dashes.len() == 12 || after_dashes[12].is_ascii_whitespace())
    {
        return Some((
            Some(MigrationMarker {
                section: MigrationSection::Down,
                tool: MigrationTool::DbMate,
                span,
            }),
            MigrationSection::Down,
            GooseBlockAction::None,
        ));
    }
    None
}

fn parse_liquibase_marker(
    trimmed: &[u8],
    after_dashes: &[u8],
    span: SqlSpan,
) -> Option<(MigrationMarker, MigrationSection)> {
    if bytes_starts_with_icase(after_dashes, b"liquibase")
        && (after_dashes.len() == 9 || after_dashes[9].is_ascii_whitespace())
    {
        return Some((
            MigrationMarker {
                section: MigrationSection::None,
                tool: MigrationTool::Liquibase,
                span,
            },
            MigrationSection::None,
        ));
    }
    if bytes_starts_with_icase(after_dashes, b"changeset")
        && (after_dashes.len() == 9 || after_dashes[9].is_ascii_whitespace())
    {
        return Some((
            MigrationMarker {
                section: MigrationSection::Up,
                tool: MigrationTool::Liquibase,
                span,
            },
            MigrationSection::Up,
        ));
    }
    // Exact `--rollback` with no whitespace between `--` and `rollback`.
    let raw_after = slice_bytes(trimmed, 2, trimmed.len());
    if bytes_starts_with_icase(raw_after, b"rollback")
        && (raw_after.len() == 8 || matches!(raw_after[8], b' ' | b'\t'))
    {
        return Some((
            MigrationMarker {
                section: MigrationSection::Down,
                tool: MigrationTool::Liquibase,
                span,
            },
            MigrationSection::None,
        ));
    }
    None
}

fn parse_oracle_sqlplus_client_line(trimmed: &[u8]) -> bool {
    if trimmed.is_empty() {
        return false;
    }
    if trimmed[0] == b'@' {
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
    let at_word_end = end == trimmed.len() || matches!(trimmed[end], b' ' | b'\t');
    if !at_word_end {
        return false;
    }
    if bytes_eq_icase(cmd, b"set") {
        let rest = trim_ascii_slice(slice_bytes(trimmed, end, trimmed.len()));
        if rest.is_empty() {
            return false;
        }
        let mut r_end = 0;
        while r_end < rest.len() && rest[r_end].is_ascii_alphabetic() {
            r_end += 1;
        }
        let second = slice_bytes(rest, 0, r_end);
        return !matches_any_icase(
            second,
            &[b"transaction", b"role", b"constraints", b"constraint"],
        );
    }
    matches_any_icase(
        cmd,
        &[
            b"prompt",
            b"spool",
            b"whenever",
            b"show",
            b"define",
            b"undefine",
            b"pause",
            b"remark",
            b"rem",
            b"exit",
            b"quit",
            b"host",
            b"clear",
            b"column",
            b"break",
            b"compute",
            b"connect",
            b"conn",
            b"accept",
            b"start",
            b"timing",
        ],
    )
}

fn is_psql_client_line(trimmed: &[u8], dialect: SqlDialect) -> bool {
    matches!(dialect, SqlDialect::Postgres | SqlDialect::General)
        && !trimmed.is_empty()
        && trimmed[0] == b'\\'
        && trimmed != b"\\."
}

fn is_sqlcmd_client_line(trimmed: &[u8], dialect: SqlDialect) -> bool {
    if !matches!(dialect, SqlDialect::TSql | SqlDialect::General)
        || trimmed.len() < 2
        || trimmed[0] != b':'
    {
        return false;
    }
    if trimmed[1] == b'!' {
        return true;
    }
    if !trimmed[1].is_ascii_alphabetic() {
        return false;
    }
    let mut p = 1;
    while p < trimmed.len() && trimmed[p].is_ascii_alphabetic() {
        p += 1;
    }
    if p < trimmed.len() && !trimmed[p].is_ascii_whitespace() {
        return false;
    }
    let cmd = slice_bytes(trimmed, 1, p);
    matches_any_icase(
        cmd,
        &[
            b"r",
            b"setvar",
            b"on",
            b"connect",
            b"out",
            b"error",
            b"ed",
            b"reset",
            b"quit",
            b"exit",
            b"list",
            b"listvar",
            b"serverlist",
            b"perftrace",
            b"xml",
            b"help",
        ],
    )
}

fn reset_pg_session_on_connect(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    new_db: Option<NameSegment>,
) {
    if let Some((d0, desc0)) = state.pg_session.tx_start.take() {
        if has_truncating_limit(ctx) || state.pg_session.savepoints_overflowed {
            ctx.mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
        } else {
            ctx.mark_all_range_uncertain_unsupported(d0, desc0);
        }
    }
    state.current_context.search_path.clear();
    state.current_context.schema = None;
    state.pg_session = PgSessionState::default();
    if let Some(seg) = new_db {
        state.current_context.database = Some(seg);
    }
    state.current_context.certainty = recompute_context_certainty(&state.current_context);
}

fn maybe_update_psql_connect(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    line_start: usize,
    line_end_pos: usize,
) {
    let (ts, te) = trim_ascii_range(state.bytes, line_start, line_end_pos);
    let trimmed = slice_bytes(state.bytes, ts, te);
    if trimmed.first() != Some(&b'\\') {
        return;
    }
    let mut p = ts + 1;
    let cmd_start = p;
    while p < te && state.bytes[p].is_ascii_alphabetic() {
        p += 1;
    }
    let cmd = slice_bytes(state.bytes, cmd_start, p);
    if !(bytes_eq_icase(cmd, b"c") || bytes_eq_icase(cmd, b"connect")) {
        return;
    }
    while p < te && state.bytes[p].is_ascii_whitespace() {
        p += 1;
    }
    while p + 1 < te && state.bytes[p] == b'-' && !state.bytes[p + 1].is_ascii_whitespace() {
        while p < te && !state.bytes[p].is_ascii_whitespace() {
            p += 1;
        }
        while p < te && state.bytes[p].is_ascii_whitespace() {
            p += 1;
        }
    }
    if p >= te {
        return;
    }
    let keep_current_db =
        state.bytes[p] == b'-' && (p + 1 >= te || state.bytes[p + 1].is_ascii_whitespace());
    if keep_current_db {
        reset_pg_session_on_connect(ctx, state, None);
    } else if let Some((seg, _)) = parse_name_segment(state.src, p, te, state.lines) {
        reset_pg_session_on_connect(ctx, state, Some(seg));
    }
}

fn emit_client_command_line(
    ctx: &mut SqlBuildCtx<'_>,
    state: &LexState<'_>,
    start: usize,
    end: usize,
) -> bool {
    let (ts, te) = trim_ascii_range(state.bytes, start, end);
    if ts >= te {
        return true;
    }
    if ctx.hit_max_statements() {
        return false;
    }
    if ctx.is_budget_exhausted() {
        ctx.drop_statement_due_to_budget();
        return false;
    }
    let stmt_cp = ctx.begin_stmt();
    let context_idx = ctx.intern_context_ref(&state.current_context);
    let span = state.lines.span(ts, te);
    let idx = u32::try_from(ctx.result.statements.len()).unwrap_or(u32::MAX);
    ctx.result.counts.seen = ctx.result.counts.seen.saturating_add(1);
    let pushed = ctx.push_stmt_meta(StatementMeta {
        statement_idx: idx,
        span,
        outcome: StatementOutcome::ReadNoGraphFacts,
        migration_section: state.current_section,
        context_idx,
    });
    if pushed {
        ctx.result.counts.read_no_graph_facts =
            ctx.result.counts.read_no_graph_facts.saturating_add(1);
    } else {
        ctx.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
    }
    pushed
}

fn handle_migration_comment_directive(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    trimmed: &[u8],
    ts: usize,
    te: usize,
    next_line: usize,
) -> Option<usize> {
    let marker_span = state.lines.span(ts, te);
    if state.dialect == SqlDialect::Db2 && bytes_starts_with_icase(trimmed, b"--#set terminator ") {
        flush_current_chunk(ctx, state);
        let tok = trim_ascii_slice(slice_bytes(trimmed, 18, trimmed.len()));
        if is_valid_delimiter_token(tok) {
            state.active_delim = tok.to_vec();
        }
        return Some(next_line);
    }
    let after = trim_ascii_slice(slice_bytes(trimmed, 2, trimmed.len()));
    if let Some((marker_opt, sec, goose_act)) = parse_goose_or_dbmate_marker(after, marker_span) {
        if goose_act == GooseBlockAction::End {
            state.flags.set(LEX_FLAG_GOOSE_BLOCK, false);
            flush_current_chunk(ctx, state);
        } else if goose_act == GooseBlockAction::Begin {
            flush_current_chunk(ctx, state);
            state.flags.set(LEX_FLAG_GOOSE_BLOCK, true);
        } else if sec != MigrationSection::None && sec != state.current_section && state.has_code()
        {
            flush_current_chunk(ctx, state);
        }
        if sec != MigrationSection::None {
            state.current_section = sec;
        }
        if let Some(marker) = marker_opt {
            ctx.push_marker(marker);
        }
        return Some(next_line);
    }
    if let Some((marker, sec)) = parse_liquibase_marker(trimmed, after, marker_span) {
        if marker.section == MigrationSection::Up {
            if state.has_code() {
                flush_current_chunk(ctx, state);
            }
            state.liquibase_end_delim = extract_liquibase_end_delimiter(after);
        } else if sec != MigrationSection::None && sec != state.current_section && state.has_code()
        {
            flush_current_chunk(ctx, state);
        }
        if sec != MigrationSection::None {
            state.current_section = sec;
        }
        ctx.push_marker(marker);
        return Some(next_line);
    }
    None
}

fn extract_liquibase_end_delimiter(after_dashes: &[u8]) -> Option<Vec<u8>> {
    let mut p = 0usize;
    while p < after_dashes.len() {
        while p < after_dashes.len() && after_dashes[p].is_ascii_whitespace() {
            p += 1;
        }
        let s = p;
        while p < after_dashes.len() && !after_dashes[p].is_ascii_whitespace() {
            p += 1;
        }
        let tok = slice_bytes(after_dashes, s, p);
        if tok.len() > 13 && bytes_eq_icase(slice_bytes(tok, 0, 13), b"enddelimiter:") {
            let val = slice_bytes(tok, 13, tok.len());
            if !val.is_empty() && val != b";" {
                return Some(val.to_vec());
            }
        }
    }
    None
}

fn liquibase_line_matches_delim(trimmed: &[u8], delim: &[u8]) -> bool {
    if !delim.is_empty() && delim.iter().all(u8::is_ascii_alphabetic) {
        bytes_eq_icase(trimmed, delim)
    } else {
        trimmed == delim
    }
}

fn handle_line_start_directive(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    cur: usize,
) -> Option<usize> {
    let is_line_start = cur == bom_start_offset(state.bytes)
        || state.bytes.get(cur.saturating_sub(1)) == Some(&b'\n');
    if !is_line_start {
        return None;
    }
    let le = line_end(state.bytes, cur);
    let (ts, te) = trim_ascii_range(state.bytes, cur, le);
    let trimmed = slice_bytes(state.bytes, ts, te);
    let next_line = if le < state.bytes.len() { le + 1 } else { le };

    if line_has_migration_comment(trimmed)
        && let Some(next) =
            handle_migration_comment_directive(ctx, state, trimmed, ts, te, next_line)
    {
        return Some(next);
    }

    if !state.in_goose_stmt_block()
        && let Some(ref delim) = state.liquibase_end_delim
        && liquibase_line_matches_delim(trimmed, delim)
    {
        flush_current_chunk(ctx, state);
        return Some(next_line);
    }

    if state.dialect == SqlDialect::TSql && !state.in_goose_stmt_block() && line_is_tsql_go(trimmed)
    {
        flush_current_chunk(ctx, state);
        return Some(next_line);
    }

    if state.dialect == SqlDialect::Oracle && !state.in_goose_stmt_block() && trimmed == b"/" {
        flush_current_chunk(ctx, state);
        return Some(next_line);
    }

    if state.dialect == SqlDialect::MySql
        && !state.has_code()
        && let Some(delim) = parse_mysql_delimiter_directive(trimmed)
        && is_valid_delimiter_token(&delim)
    {
        state.active_delim = delim;
        state.reset_stmt();
        return Some(next_line);
    }

    if is_psql_client_line(trimmed, state.dialect) && !state.has_code() {
        maybe_update_psql_connect(ctx, state, ts, te);
        emit_client_command_line(ctx, state, ts, te);
        state.reset_stmt();
        return Some(next_line);
    }

    if is_sqlcmd_client_line(trimmed, state.dialect)
        && ((state.dialect == SqlDialect::TSql && state.paren_depth == 0)
            || (state.dialect == SqlDialect::General && !state.has_code()))
    {
        if state.has_code() {
            flush_current_chunk(ctx, state);
        }
        emit_client_command_line(ctx, state, ts, te);
        state.reset_stmt();
        return Some(next_line);
    }

    if state.dialect == SqlDialect::Oracle
        && !state.has_code()
        && parse_oracle_sqlplus_client_line(trimmed)
    {
        emit_client_command_line(ctx, state, ts, te);
        state.reset_stmt();
        return Some(next_line);
    }

    None
}

fn skip_head_trivia(bytes: &[u8], cur: usize, end: usize, dialect: SqlDialect) -> Option<usize> {
    let b = bytes[cur];
    if b.is_ascii_whitespace() {
        return Some(cur + 1);
    }
    if b == b'-' && cur + 1 < end && bytes[cur + 1] == b'-' {
        let is_mysql_comment = cur + 2 >= end
            || bytes[cur + 2].is_ascii_whitespace()
            || bytes[cur + 2].is_ascii_control();
        if dialect != SqlDialect::MySql || is_mysql_comment {
            return Some(line_end(bytes, cur).min(end));
        }
    }
    if dialect == SqlDialect::MySql && b == b'#' {
        return Some(line_end(bytes, cur).min(end));
    }
    if b == b'/' && cur + 1 < end && bytes[cur + 1] == b'*' {
        if dialect == SqlDialect::MySql
            && cur + 2 < end
            && bytes[cur + 2] == b'!'
            && bytes.get(cur + 3).is_some_and(u8::is_ascii_digit)
        {
            let mut p = cur + 3;
            while p < end && bytes[p].is_ascii_digit() {
                p += 1;
            }
            return Some(p);
        }
        let nested = matches!(
            dialect,
            SqlDialect::Postgres | SqlDialect::TSql | SqlDialect::Db2
        );
        return Some(match skip_block_comment(bytes, cur, nested) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n.min(end),
        });
    }
    if b == b'*' && cur + 1 < end && bytes[cur + 1] == b'/' {
        return Some(cur + 2);
    }
    None
}

fn collect_head_placeholder_or_quoted(
    bytes: &[u8],
    cur: usize,
    start: usize,
    end: usize,
    dialect: SqlDialect,
) -> Option<((usize, usize), usize)> {
    let b = bytes[cur];
    if b == b'"' && dialect == SqlDialect::MySql {
        let next = match skip_double_quote_backslash(bytes, cur) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n.min(end),
        };
        return Some(((cur, next), next));
    }
    if matches!(b, b'"' | b'`' | b'[') {
        let close = if b == b'[' { b']' } else { b };
        let next = match skip_quoted_ident(bytes, cur, close) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n.min(end),
        };
        return Some(((cur, next), next));
    }
    if b == b'$' && matches!(bytes.get(cur + 1).copied(), Some(b'(' | b'{')) {
        let close = if bytes[cur + 1] == b'(' { b')' } else { b'}' };
        let mut p = cur + 2;
        while p < end && bytes[p] != close {
            p += 1;
        }
        let next = if p < end { p + 1 } else { p };
        return Some(((cur, next), next));
    }
    if b == b'{' && bytes.get(cur + 1).copied() == Some(b'{') {
        let mut p = cur + 2;
        while p + 1 < end && !(bytes[p] == b'}' && bytes[p + 1] == b'}') {
            p += 1;
        }
        let next = if p + 1 < end { p + 2 } else { end };
        return Some(((cur, next), next));
    }
    if b == b'&'
        || (b == b':'
            && (cur == start || bytes[cur - 1] != b':')
            && bytes.get(cur + 1).copied().is_some_and(is_ident_start))
    {
        let mut p = cur + 1;
        while p < end && is_ident_cont(bytes[p]) {
            p += 1;
        }
        if p > cur + 1 {
            return Some(((cur, p), p));
        }
    }
    None
}

pub(crate) fn collect_head_words(
    bytes: &[u8],
    start: usize,
    end: usize,
    dialect: SqlDialect,
    max_words: usize,
) -> Vec<(usize, usize)> {
    // Nothing past the statement is read, whatever a helper looks ahead for.
    let end = end.min(bytes.len());
    let bytes = slice_bytes(bytes, 0, end);
    let mut out = Vec::new();
    let mut cur = start;
    while cur < end && out.len() < max_words {
        if let Some(next) = skip_head_trivia(bytes, cur, end, dialect) {
            cur = next;
            continue;
        }
        if let Some((tok, next)) =
            collect_head_placeholder_or_quoted(bytes, cur, start, end, dialect)
        {
            out.push(tok);
            cur = next;
            continue;
        }
        let b = bytes[cur];
        if is_ident_start(b) {
            let ws = cur;
            cur += 1;
            while cur < end && is_ident_cont(bytes[cur]) {
                cur += 1;
            }
            out.push((ws, cur));
            continue;
        }
        if matches!(b, b';' | b',' | b'=' | b'(' | b')' | b'.' | b':') {
            out.push((cur, cur + 1));
        }
        cur += 1;
    }
    out
}

fn skip_non_ast_string_or_quote(
    bytes: &[u8],
    cur: usize,
    end: usize,
    dialect: SqlDialect,
) -> Option<usize> {
    let b = bytes[cur];
    if dialect == SqlDialect::Postgres
        && matches!(b, b'e' | b'E')
        && bytes.get(cur + 1) == Some(&b'\'')
    {
        return Some(
            match skip_single_quote(bytes, cur + 1, true) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(end),
        );
    }
    if b == b'\'' {
        let backslash = dialect == SqlDialect::MySql;
        return Some(
            match skip_single_quote(bytes, cur, backslash) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(end),
        );
    }
    if b == b'"' {
        let res = if dialect == SqlDialect::MySql {
            skip_double_quote_backslash(bytes, cur)
        } else {
            skip_quoted_ident(bytes, cur, b'"')
        };
        return Some(
            match res {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(end),
        );
    }
    if b == b'`' || (b == b'[' && matches!(dialect, SqlDialect::TSql | SqlDialect::General)) {
        let close = if b == b'[' { b']' } else { b };
        return Some(
            match skip_quoted_ident(bytes, cur, close) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(end),
        );
    }
    if b == b'$'
        && dialect != SqlDialect::MySql
        && let Some(tag_len) = match_dollar_quote_tag(bytes, cur)
    {
        return Some(
            match skip_dollar_quote(bytes, cur, tag_len) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(end),
        );
    }
    if matches!(b, b'q' | b'Q' | b'n' | b'N')
        && let Some(close) = match_oracle_q_quote(bytes, cur)
    {
        return Some(
            match skip_oracle_q_quote(bytes, cur, close) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            }
            .min(end),
        );
    }
    None
}

fn has_lexical_syntax_error(bytes: &[u8], start: usize, end: usize, dialect: SqlDialect) -> bool {
    let end = end.min(bytes.len());
    let bytes = slice_bytes(bytes, 0, end);
    let mut cur = start;
    let mut paren_depth = 0usize;
    let mut prev_comma = false;
    while cur < end {
        if let Some(next) = skip_head_trivia(bytes, cur, end, dialect) {
            cur = next;
            continue;
        }
        if let Some(next) = skip_non_ast_string_or_quote(bytes, cur, end, dialect) {
            prev_comma = false;
            cur = next;
            continue;
        }
        let b = bytes[cur];
        if b == b'(' {
            paren_depth += 1;
            prev_comma = false;
        } else if b == b')' {
            let Some(next_depth) = paren_depth.checked_sub(1) else {
                return true;
            };
            paren_depth = next_depth;
            prev_comma = false;
        } else if b == b',' {
            if prev_comma {
                return true;
            }
            prev_comma = true;
        } else {
            prev_comma = false;
        }
        cur += 1;
    }
    paren_depth != 0
}

fn select_has_graph_target(bytes: &[u8], start: usize, end: usize, dialect: SqlDialect) -> bool {
    let mut cur = start;
    let mut prev_ident: Option<&[u8]> = None;
    while cur < end {
        if let Some(next) = skip_head_trivia(bytes, cur, end, dialect) {
            cur = next;
            continue;
        }
        if let Some(next) = skip_non_ast_string_or_quote(bytes, cur, end, dialect) {
            prev_ident = None;
            cur = next;
            continue;
        }
        let b = bytes[cur];
        if is_ident_start(b) {
            let s = cur;
            cur += 1;
            while cur < end && is_ident_cont(bytes[cur]) {
                cur += 1;
            }
            let w = slice_bytes(bytes, s, cur);
            if bytes_eq_icase(w, b"from") || bytes_eq_icase(w, b"into") {
                return true;
            }
            prev_ident = Some(w);
            continue;
        }
        if b == b'('
            && prev_ident.is_some_and(|w| {
                !matches_any_icase(
                    w,
                    &[
                        b"select",
                        b"distinct",
                        b"all",
                        b"case",
                        b"cast",
                        b"coalesce",
                        b"nullif",
                        b"exists",
                        b"not",
                        b"and",
                        b"or",
                        b"trim",
                        b"substring",
                        b"extract",
                        b"position",
                    ],
                )
            })
        {
            return true;
        }
        prev_ident = None;
        cur += 1;
    }
    false
}

fn is_no_graph_fact_head(w0: &[u8], w1: Option<&[u8]>) -> bool {
    const NO_FACT_VERBS: &[&[u8]] = &[
        b"use",
        b"set",
        b"reset",
        b"grant",
        b"revoke",
        b"deny",
        b"commit",
        b"rollback",
        b"savepoint",
        b"release",
        b"show",
        b"explain",
        b"describe",
        b"desc",
        b"help",
        b"print",
        b"vacuum",
        b"analyze",
        b"checkpoint",
        b"pragma",
        b"whenever",
        b"spool",
        b"prompt",
        b"define",
        b"undefine",
        b"rem",
        b"remark",
        b"accept",
        b"exit",
        b"quit",
    ];
    if matches_any_icase(w0, NO_FACT_VERBS) {
        return true;
    }
    if bytes_eq_icase(w0, b"alter")
        && w1.is_some_and(|t| matches_any_icase(t, &[b"session", b"system", b"database"]))
    {
        return true;
    }
    if (bytes_eq_icase(w0, b"begin") || bytes_eq_icase(w0, b"end"))
        && w1.is_none_or(|t| matches_any_icase(t, &[b";", b"tran", b"transaction", b"work"]))
    {
        return true;
    }
    bytes_eq_icase(w0, b"start")
        && w1.is_some_and(|t| matches_any_icase(t, &[b";", b"tran", b"transaction", b"work"]))
}

fn is_recognized_sql_verb(w0: &[u8]) -> bool {
    const KNOWN_VERBS: &[&[u8]] = &[
        b"create",
        b"alter",
        b"drop",
        b"truncate",
        b"rename",
        b"comment",
        b"label",
        b"select",
        b"with",
        b"insert",
        b"replace",
        b"update",
        b"delete",
        b"merge",
        b"upsert",
        b"call",
        b"exec",
        b"execute",
        b"declare",
        b"open",
        b"fetch",
        b"close",
        b"copy",
        b"bulk",
        b"load",
        b"refresh",
        b"lock",
        b"values",
        b"do",
        b"begin",
        b"for",
        b"while",
        b"loop",
        b"if",
        b"deallocate",
    ];
    matches_any_icase(w0, KNOWN_VERBS)
}

fn classify_non_ast_outcome(
    bytes: &[u8],
    start: usize,
    end: usize,
    dialect: SqlDialect,
) -> (StatementOutcome, Option<DynamicSqlForm>) {
    let words = collect_head_words(bytes, start, end, dialect, 6);
    if words.is_empty() || has_lexical_syntax_error(bytes, start, end, dialect) {
        return (StatementOutcome::NotRead, None);
    }
    let w0 = slice_bytes(bytes, words[0].0, words[0].1);
    let w1 = words.get(1).map(|&(s, e)| slice_bytes(bytes, s, e));

    if bytes_eq_icase(w0, b"prepare") {
        return (
            StatementOutcome::KnownUnsupported,
            Some(DynamicSqlForm::PrepareExecute),
        );
    }
    if bytes_eq_icase(w0, b"execute") && w1.is_some_and(|t| bytes_eq_icase(t, b"immediate")) {
        return (
            StatementOutcome::KnownUnsupported,
            Some(DynamicSqlForm::ExecuteImmediate),
        );
    }
    if (bytes_eq_icase(w0, b"exec") || bytes_eq_icase(w0, b"execute"))
        && w1.is_some_and(|t| bytes_eq_icase(t, b"sp_executesql"))
    {
        return (
            StatementOutcome::KnownUnsupported,
            Some(DynamicSqlForm::SpExecuteSql),
        );
    }
    if bytes_eq_icase(w0, b"select") && !select_has_graph_target(bytes, start, end, dialect) {
        return (StatementOutcome::ReadNoGraphFacts, None);
    }
    if is_no_graph_fact_head(w0, w1) {
        return (StatementOutcome::ReadNoGraphFacts, None);
    }
    if is_recognized_sql_verb(w0) {
        return (StatementOutcome::KnownUnsupported, None);
    }
    (StatementOutcome::NotRead, None)
}

fn count_insert_values_tuples(
    chunk_bytes: &[u8],
    dialect: SqlDialect,
    cap: usize,
) -> Option<usize> {
    let end = chunk_bytes.len();
    let mut p = 0;
    while p < end {
        if let Some(next) = skip_head_trivia(chunk_bytes, p, end, dialect) {
            p = next;
            continue;
        }
        break;
    }
    if p >= end || !is_ident_start(chunk_bytes[p]) {
        return None;
    }
    let first_start = p;
    p += 1;
    while p < end && is_ident_cont(chunk_bytes[p]) {
        p += 1;
    }
    if !bytes_eq_icase(slice_bytes(chunk_bytes, first_start, p), b"insert") {
        return None;
    }

    let mut found_values = false;
    while p < end {
        if let Some(next) = skip_head_trivia(chunk_bytes, p, end, dialect) {
            p = next;
            continue;
        }
        if let Some(next) = skip_non_ast_string_or_quote(chunk_bytes, p, end, dialect) {
            p = next;
            continue;
        }
        if is_ident_start(chunk_bytes[p]) {
            let ws = p;
            p += 1;
            while p < end && is_ident_cont(chunk_bytes[p]) {
                p += 1;
            }
            if bytes_eq_icase(slice_bytes(chunk_bytes, ws, p), b"values") {
                found_values = true;
                break;
            }
            continue;
        }
        p += 1;
    }
    if !found_values {
        return None;
    }

    let mut rows = 0usize;
    let mut depth = 0usize;
    while p < end {
        if let Some(next) = skip_head_trivia(chunk_bytes, p, end, dialect) {
            p = next;
            continue;
        }
        if let Some(next) = skip_non_ast_string_or_quote(chunk_bytes, p, end, dialect) {
            p = next;
            continue;
        }
        let b = chunk_bytes[p];
        if b == b'(' {
            if depth == 0 {
                rows = rows.saturating_add(1);
                if rows > cap {
                    return Some(rows);
                }
            }
            depth += 1;
        } else if b == b')' && depth > 0 {
            depth -= 1;
        }
        p += 1;
    }
    Some(rows)
}

pub(crate) fn check_bulk_insert_limit(
    stmt_bytes: &[u8],
    dialect: SqlDialect,
    max_bulk_rows: u32,
) -> Option<usize> {
    let cap = usize::try_from(max_bulk_rows).unwrap_or(usize::MAX);
    let rows = count_insert_values_tuples(stmt_bytes, dialect, cap)?;
    (rows > cap).then_some(rows)
}

fn update_non_ast_context(state: &mut LexState<'_>, start: usize, end: usize) {
    let w0 = state.word_slice(0);
    let w1 = state.word_slice(1);
    if bytes_eq_icase(w0, b"use") && !state.prefix_words.is_empty() {
        let (_, w0_end) = state.prefix_words[0];
        if let Some((seg, _)) = parse_name_segment(state.src, w0_end, end, state.lines) {
            state.current_context.database = Some(seg);
            state.current_context.certainty = recompute_context_certainty(&state.current_context);
        }
        return;
    }
    if bytes_eq_icase(w0, b"set") && bytes_eq_icase(w1, b"search_path") {
        let (_, w1_end) = state.prefix_words[1];
        let mut p = w1_end;
        while p < end && (state.bytes[p].is_ascii_whitespace() || state.bytes[p] == b'=') {
            p += 1;
        }
        if p < end
            && let Some(first_word_end) = find_word_end(state.bytes, p, end)
            && bytes_eq_icase(slice_bytes(state.bytes, p, first_word_end), b"to")
        {
            p = first_word_end;
            while p < end && state.bytes[p].is_ascii_whitespace() {
                p += 1;
            }
        }
        let mut list = Vec::new();
        while p < end {
            if let Some((seg, next)) = parse_search_path_item(state.src, p, end, state.lines) {
                list.push(seg);
                p = next;
                while p < end && (state.bytes[p].is_ascii_whitespace() || state.bytes[p] == b',') {
                    p += 1;
                }
            } else {
                break;
            }
        }
        state.current_context.schema = None;
        state.current_context.search_path = list;
        state.current_context.certainty = recompute_context_certainty(&state.current_context);
    } else if bytes_eq_icase(w0, b"alter")
        && bytes_eq_icase(w1, b"session")
        && let Some(after_kw) = find_icase_keyword_after(state.bytes, start, end, b"current_schema")
    {
        let mut p = after_kw;
        while p < end && (state.bytes[p].is_ascii_whitespace() || state.bytes[p] == b'=') {
            p += 1;
        }
        if let Some((seg, _)) = parse_name_segment(state.src, p, end, state.lines) {
            state.current_context.schema = Some(seg);
            state.current_context.certainty = recompute_context_certainty(&state.current_context);
        }
    }
}

fn parse_search_path_item(
    src: &str,
    pos: usize,
    end: usize,
    lines: &LineIndex,
) -> Option<(NameSegment, usize)> {
    let bytes = AsRef::<[u8]>::as_ref(src);
    if pos < end && bytes[pos] == b'\'' {
        let next = match skip_single_quote(bytes, pos, false) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n.min(end),
        };
        let raw = slice_str(src, pos, next);
        if let Some((decoded, rel_s, rel_e)) = unescape_sql_string_literal(raw) {
            return Some((
                NameSegment::Identifier(NamePart {
                    text: decoded,
                    quoted: false,
                    span: span_range_in_chunk(lines, 0, pos + rel_s, pos + rel_e),
                }),
                next,
            ));
        }
    }
    parse_name_segment(src, pos, end, lines)
}

fn find_word_end(bytes: &[u8], start: usize, limit: usize) -> Option<usize> {
    if start >= limit || !is_ident_start(bytes[start]) {
        return None;
    }
    let mut p = start + 1;
    while p < limit && is_ident_cont(bytes[p]) {
        p += 1;
    }
    Some(p)
}

fn find_icase_keyword_after(
    bytes: &[u8],
    start: usize,
    end: usize,
    kw_lower: &[u8],
) -> Option<usize> {
    let mut p = start;
    while p < end {
        if is_ident_start(bytes[p]) {
            let ws = p;
            p += 1;
            while p < end && is_ident_cont(bytes[p]) {
                p += 1;
            }
            if bytes_eq_icase(slice_bytes(bytes, ws, p), kw_lower) {
                return Some(p);
            }
            continue;
        }
        p += 1;
    }
    None
}

fn record_skipped_statement(
    ctx: &mut SqlBuildCtx<'_>,
    section: MigrationSection,
    context: &StatementContext,
    span: SqlSpan,
    reason: SkipReason,
) {
    if ctx.hit_max_statements() {
        return;
    }
    if ctx.is_budget_exhausted() {
        ctx.drop_statement_due_to_budget();
        return;
    }
    let stmt_cp = ctx.begin_stmt();
    let context_idx = ctx.intern_context(context.clone());
    let stmt_idx = u32::try_from(ctx.result.statements.len()).unwrap_or(u32::MAX);
    ctx.result.counts.seen = ctx.result.counts.seen.saturating_add(1);
    if ctx.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span,
        outcome: StatementOutcome::NotRead,
        migration_section: section,
        context_idx,
    }) {
        ctx.push_skipped(SkippedStatement {
            statement_idx: stmt_idx,
            span,
            reason,
        });
        if let Some(limit) = ctx.stmt_limit_hit() {
            ctx.rollback_stmt(stmt_cp, limit);
        } else {
            ctx.result.counts.not_read = ctx.result.counts.not_read.saturating_add(1);
        }
    } else {
        ctx.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
    }
}

fn emit_non_ast_chunk(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    start: usize,
    end: usize,
) {
    if ctx.is_budget_exhausted() {
        if !ctx.hit_max_statements() {
            ctx.drop_statement_due_to_budget();
        }
        return;
    }
    let chunk_len = end.saturating_sub(start);
    let span = state.lines.span(start, end);
    let chunk_bytes = slice_bytes(state.bytes, start, end);
    if check_bulk_insert_limit(chunk_bytes, state.dialect, ctx.limits.max_bulk_insert_rows)
        .is_some()
    {
        ctx.result.record_limit_hit(LimitHit::MaxBulkInsertRows);
        record_skipped_statement(
            ctx,
            state.current_section,
            &state.current_context,
            span,
            SkipReason::BulkInsertDumpTruncated,
        );
        return;
    }
    if chunk_len > ctx.limits.max_statement_bytes {
        ctx.result.record_limit_hit(LimitHit::MaxStatementBytes);
        record_skipped_statement(
            ctx,
            state.current_section,
            &state.current_context,
            span,
            SkipReason::StatementTooLarge,
        );
        return;
    }
    if ctx.hit_max_statements() {
        return;
    }
    update_non_ast_context(state, start, end);
    let (outcome, dyn_form) = classify_non_ast_outcome(state.bytes, start, end, state.dialect);
    if outcome == StatementOutcome::NotRead {
        record_skipped_statement(
            ctx,
            state.current_section,
            &state.current_context,
            span,
            SkipReason::SyntaxError,
        );
        return;
    }
    let stmt_cp = ctx.begin_stmt();
    let context_idx = ctx.intern_context(state.current_context.clone());
    let stmt_idx = u32::try_from(ctx.result.statements.len()).unwrap_or(u32::MAX);
    ctx.result.counts.seen = ctx.result.counts.seen.saturating_add(1);
    if !ctx.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span,
        outcome,
        migration_section: state.current_section,
        context_idx,
    }) {
        ctx.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
        return;
    }
    if let Some(form) = dyn_form {
        ctx.push_dynamic_sql(DynamicSqlSite {
            statement_idx: stmt_idx,
            migration_section: state.current_section,
            scope_idx: 0,
            form,
            span,
            statement_span: span,
        });
        if let Some(limit) = ctx.stmt_limit_hit() {
            ctx.rollback_stmt(stmt_cp, limit);
            return;
        }
    }
    match outcome {
        StatementOutcome::ReadWithFacts => {
            ctx.result.counts.read_with_facts = ctx.result.counts.read_with_facts.saturating_add(1);
        }
        StatementOutcome::ReadNoGraphFacts => {
            ctx.result.counts.read_no_graph_facts =
                ctx.result.counts.read_no_graph_facts.saturating_add(1);
        }
        StatementOutcome::KnownUnsupported => {
            ctx.result.counts.known_unsupported =
                ctx.result.counts.known_unsupported.saturating_add(1);
        }
        StatementOutcome::NotRead => {
            ctx.result.counts.not_read = ctx.result.counts.not_read.saturating_add(1);
        }
    }
}

fn flush_current_chunk(ctx: &mut SqlBuildCtx<'_>, state: &mut LexState<'_>) {
    if !state.has_code() {
        state.reset_stmt();
        return;
    }
    let (start, end) = trim_ascii_range(state.bytes, state.stmt_start, state.stmt_last_end);
    if start >= end {
        state.reset_stmt();
        return;
    }
    if state.is_unterminated() {
        record_skipped_statement(
            ctx,
            state.current_section,
            &state.current_context,
            state.lines.span(start, end),
            SkipReason::UnterminatedStringOrComment,
        );
        state.reset_stmt();
        return;
    }
    let chunk = slice_str(state.src, start, end);
    match state.dialect {
        SqlDialect::TSql => {
            let mut session = ParseSession {
                dialect: state.dialect,
                current_context: &mut state.current_context,
                current_section: state.current_section,
                tsql_quoted_identifier_off: &mut state.tsql_quoted_identifier_off,
                tsql_noexec: &mut state.tsql_noexec,
                tsql_tx: &mut state.tsql_tx,
                tsql_cond_start: &mut state.tsql_cond_start,
            };
            parse_tsql_batch(ctx, chunk, start, &mut session);
        }
        SqlDialect::Postgres if state.copy_state != CopyHeaderState::Confirmed => {
            let mut session = ParseSession {
                dialect: state.dialect,
                current_context: &mut state.current_context,
                current_section: state.current_section,
                tsql_quoted_identifier_off: &mut state.tsql_quoted_identifier_off,
                tsql_noexec: &mut state.tsql_noexec,
                tsql_tx: &mut state.tsql_tx,
                tsql_cond_start: &mut state.tsql_cond_start,
            };
            parse_postgres_statement(ctx, chunk, start, &mut state.pg_session, &mut session);
        }
        _ => emit_non_ast_chunk(ctx, state, start, end),
    }
    state.reset_stmt();
}

pub(crate) fn has_truncating_limit(ctx: &SqlBuildCtx<'_>) -> bool {
    ctx.result.limits_hit.iter().any(|limit| {
        matches!(
            limit,
            LimitHit::MaxStatements
                | LimitHit::MaxFactsPerFile
                | LimitHit::MaxResultBytes
                | LimitHit::MaxParseTimeMs
                | LimitHit::MaxFileBytes
        )
    })
}

fn finalize_open_state_on_limit(ctx: &mut SqlBuildCtx<'_>, state: &mut LexState<'_>) {
    if !has_truncating_limit(ctx) {
        return;
    }
    if let Some((d0, desc0)) = state.tsql_tx.outer_start.take() {
        ctx.mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
    }
    if let Some((d0, desc0)) = state.tsql_cond_start.take() {
        ctx.mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
    }
    if let Some((d0, desc0)) = state.pg_session.tx_start.take() {
        ctx.mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
    }
}

fn flush_and_consume_copy(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    copy_delim_end: usize,
    non_copy_next: usize,
) -> usize {
    let was_copy = state.copy_state == CopyHeaderState::Confirmed;
    let stmts_before = ctx.result.statements.len();
    flush_current_chunk(ctx, state);
    if !was_copy {
        return non_copy_next;
    }
    let hdr_idx = (ctx.result.statements.len() > stmts_before)
        .then(|| ctx.result.statements.last())
        .flatten()
        .filter(|last| last.outcome != StatementOutcome::NotRead)
        .map(|last| last.statement_idx);
    consume_copy_data_block(ctx, state, hdr_idx, copy_delim_end)
}

fn skip_copy_data_block(ctx: &mut SqlBuildCtx<'_>, bytes: &[u8], mut p: usize) -> usize {
    let mut iter = 0usize;
    while p < bytes.len() {
        iter = iter.wrapping_add(1);
        if iter.trailing_zeros() >= 8 && ctx.is_timed_out() {
            ctx.result.record_limit_hit(LimitHit::MaxParseTimeMs);
            return bytes.len();
        }
        let le = line_end(bytes, p);
        let no_cr = if le > p && bytes[le - 1] == b'\r' {
            le - 1
        } else {
            le
        };
        let next_p = if le < bytes.len() {
            le + 1
        } else {
            bytes.len()
        };
        if slice_bytes(bytes, p, no_cr) == b"\\." {
            return next_p;
        }
        p = next_p;
    }
    bytes.len()
}

fn consume_copy_data_block(
    ctx: &mut SqlBuildCtx<'_>,
    state: &LexState<'_>,
    header_stmt_idx: Option<u32>,
    after_semi: usize,
) -> usize {
    let bytes = state.bytes;
    let mut p = after_semi;
    while p < bytes.len() && matches!(bytes[p], b' ' | b'\t' | b'\r') {
        p += 1;
    }
    // `COPY ... FROM stdin; -- note`: a comment may follow the `;` on its line.
    if bytes.get(p) == Some(&b'-') && bytes.get(p + 1) == Some(&b'-') {
        p = line_end(bytes, p);
    }
    if bytes.get(p) != Some(&b'\n') {
        return after_semi;
    }
    p += 1;
    let Some(header_stmt_idx) = header_stmt_idx.filter(|_| !ctx.is_budget_exhausted()) else {
        return skip_copy_data_block(ctx, bytes, p);
    };
    let data_start = p;
    let mut last_data_end = data_start;
    let mut row_count = 0u32;
    let mut iter = 0usize;
    let max_rows = usize::try_from(ctx.limits.max_bulk_insert_rows).unwrap_or(usize::MAX);
    while p < bytes.len() {
        iter += 1;
        if iter.trailing_zeros() >= 8 && ctx.is_timed_out() {
            ctx.result.record_limit_hit(LimitHit::MaxParseTimeMs);
            if row_count > 0 && last_data_end > data_start {
                ctx.push_unread_data(UnreadDataBlock {
                    statement_idx: header_stmt_idx,
                    lines: row_count,
                    span: state.lines.span(data_start, last_data_end),
                });
            }
            return bytes.len();
        }
        let le = line_end(bytes, p);
        let no_cr = if le > p && bytes[le - 1] == b'\r' {
            le - 1
        } else {
            le
        };
        if slice_bytes(bytes, p, no_cr) == b"\\." {
            if row_count > 0 && last_data_end > data_start {
                if usize::try_from(row_count).unwrap_or(usize::MAX) > max_rows {
                    ctx.result.record_limit_hit(LimitHit::MaxBulkInsertRows);
                }
                ctx.push_unread_data(UnreadDataBlock {
                    statement_idx: header_stmt_idx,
                    lines: row_count,
                    span: state.lines.span(data_start, last_data_end),
                });
            }
            return if le < bytes.len() {
                le + 1
            } else {
                bytes.len()
            };
        }
        row_count = row_count.saturating_add(1);
        last_data_end = no_cr;
        p = if le < bytes.len() {
            le + 1
        } else {
            bytes.len()
        };
    }
    if row_count > 0 && last_data_end > data_start {
        if usize::try_from(row_count).unwrap_or(usize::MAX) > max_rows {
            ctx.result.record_limit_hit(LimitHit::MaxBulkInsertRows);
        }
        ctx.push_unread_data(UnreadDataBlock {
            statement_idx: header_stmt_idx,
            lines: row_count,
            span: state.lines.span(data_start, last_data_end),
        });
    }
    bytes.len()
}

fn finish_lex_result(state: &mut LexState<'_>, cur: usize, res: SkipLexResult) -> usize {
    let (SkipLexResult::Advanced(next) | SkipLexResult::Unterminated(next)) = res;
    // The token first: the mark of an unterminated token must not stand in
    // for the start of the statement, or the skipped span would begin at 0.
    state.mark_token(cur, next);
    if matches!(res, SkipLexResult::Unterminated(_)) {
        state.mark_unterminated();
    }
    next
}

fn lex_string_or_ident(state: &mut LexState<'_>, cur: usize) -> Option<usize> {
    let bytes = state.bytes;
    let b = bytes[cur];
    if state.dialect == SqlDialect::Postgres
        && matches!(b, b'e' | b'E')
        && bytes.get(cur + 1) == Some(&b'\'')
    {
        return Some(finish_lex_result(
            state,
            cur,
            skip_single_quote(bytes, cur + 1, true),
        ));
    }
    if b == b'\'' {
        let bs = state.dialect == SqlDialect::MySql;
        return Some(finish_lex_result(
            state,
            cur,
            skip_single_quote(bytes, cur, bs),
        ));
    }
    if b == b'"' {
        let res = if state.dialect == SqlDialect::MySql {
            skip_double_quote_backslash(bytes, cur)
        } else {
            skip_quoted_ident(bytes, cur, b'"')
        };
        return Some(finish_lex_result(state, cur, res));
    }
    if b == b'`' && matches!(state.dialect, SqlDialect::MySql | SqlDialect::General) {
        return Some(finish_lex_result(
            state,
            cur,
            skip_quoted_ident(bytes, cur, b'`'),
        ));
    }
    if b == b'[' {
        if state.dialect == SqlDialect::TSql {
            return Some(finish_lex_result(
                state,
                cur,
                skip_quoted_ident(bytes, cur, b']'),
            ));
        }
        if state.dialect == SqlDialect::General
            && let Some(next) = skip_bracket_single_line(bytes, cur)
        {
            state.mark_token(cur, next);
            return Some(next);
        }
    }
    if state.dialect == SqlDialect::Postgres
        && b == b'$'
        && let Some(tag_len) = match_dollar_quote_tag(bytes, cur)
    {
        return Some(finish_lex_result(
            state,
            cur,
            skip_dollar_quote(bytes, cur, tag_len),
        ));
    }
    if state.dialect == SqlDialect::Oracle
        && let Some(close) = match_oracle_q_quote(bytes, cur)
    {
        return Some(finish_lex_result(
            state,
            cur,
            skip_oracle_q_quote(bytes, cur, close),
        ));
    }
    None
}

/// `/*!999999\- enable the sandbox mode */`, the first line of a MariaDB dump: the
/// digits are followed by `\-`, and the whole text is a comment, not code.
fn is_sandbox_mode_comment(bytes: &[u8], digits_start: usize) -> bool {
    let mut p = digits_start;
    while p < bytes.len() && bytes[p].is_ascii_digit() {
        p += 1;
    }
    bytes.get(p) == Some(&b'\\') && bytes.get(p + 1) == Some(&b'-')
}

fn lex_comment_token(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    cur: usize,
) -> Option<usize> {
    let bytes = state.bytes;
    let b = bytes[cur];
    if b == b'-' && bytes.get(cur + 1) == Some(&b'-') {
        let is_mysql_comment = bytes.get(cur + 2).is_none_or(|&c| c.is_ascii_whitespace());
        if state.dialect != SqlDialect::MySql || is_mysql_comment {
            return Some(line_end(bytes, cur));
        }
    }
    if state.dialect == SqlDialect::MySql && b == b'#' {
        return Some(line_end(bytes, cur));
    }
    if b == b'/' && bytes.get(cur + 1) == Some(&b'*') {
        if state.dialect == SqlDialect::MySql
            && bytes.get(cur + 2) == Some(&b'!')
            && bytes.get(cur + 3).is_some_and(u8::is_ascii_digit)
            && !is_sandbox_mode_comment(bytes, cur + 3)
        {
            state.flags.set(LEX_FLAG_MYSQL_COND_COMMENT, true);
            let mut p = cur + 3;
            while p < bytes.len() && bytes[p].is_ascii_digit() {
                p += 1;
            }
            state.mark_token(cur, p);
            return Some(p);
        }
        let allow_nested = matches!(
            state.dialect,
            SqlDialect::Postgres | SqlDialect::TSql | SqlDialect::Db2
        );
        let next = match skip_block_comment(bytes, cur, allow_nested) {
            SkipLexResult::Advanced(n) => n,
            SkipLexResult::Unterminated(n) => {
                if state.dialect == SqlDialect::TSql
                    && state.has_code()
                    && state.paren_depth == 0
                    && !state.is_unterminated()
                {
                    let (ts, te) =
                        trim_ascii_range(state.bytes, state.stmt_start, state.stmt_last_end);
                    if ts < te && state.bytes[te - 1] == b';' {
                        flush_current_chunk(ctx, state);
                    }
                }
                state.mark_token(cur, n);
                state.mark_unterminated();
                n
            }
        };
        return Some(next);
    }
    if state.in_mysql_cond_comment() && b == b'*' && bytes.get(cur + 1) == Some(&b'/') {
        state.flags.set(LEX_FLAG_MYSQL_COND_COMMENT, false);
        state.mark_token(cur, cur + 2);
        return Some(cur + 2);
    }
    None
}

fn lex_quoted_or_comment(
    ctx: &mut SqlBuildCtx<'_>,
    state: &mut LexState<'_>,
    cur: usize,
) -> Option<usize> {
    lex_string_or_ident(state, cur).or_else(|| lex_comment_token(ctx, state, cur))
}

fn is_psql_inline_exec_terminator(bytes: &[u8], cur: usize) -> bool {
    if bytes.get(cur) != Some(&b'\\') {
        return false;
    }
    let mut p = cur + 1;
    while p < bytes.len() && bytes[p].is_ascii_alphabetic() {
        p += 1;
    }
    if p == cur + 1 {
        return false;
    }
    if p < bytes.len() && !bytes[p].is_ascii_whitespace() && bytes[p] != b';' {
        return false;
    }
    let cmd = slice_bytes(bytes, cur + 1, p);
    matches!(
        cmd,
        b"g" | b"gset" | b"gexec" | b"gx" | b"gdesc" | b"crosstabview" | b"watch"
    )
}

fn should_split_on_delim(state: &LexState<'_>) -> bool {
    if state.in_goose_stmt_block() || state.block_depth > 0 || state.case_depth > 0 {
        return false;
    }
    if state.dialect == SqlDialect::TSql {
        return false;
    }
    if state.paren_depth > 0 && state.is_pg_create_rule() {
        return false;
    }
    if state.dialect == SqlDialect::Oracle && state.is_oracle_plsql_block() {
        return false;
    }
    true
}

fn build_initial_result(
    file_path: &str,
    input: &str,
    opts: &SqlParseOptions,
) -> SqlFileParseResult {
    let rec_info = recognize_dialect(input, opts);
    let dialect = rec_info.recognition.dialect;
    let rules = rules_for_dialect(dialect);
    let grammar_name = match dialect {
        SqlDialect::TSql => "tree-sitter-tsql".to_owned(),
        SqlDialect::Postgres => "tree-sitter-postgres".to_owned(),
        _ => format!("sql-level1-{}", dialect_provenance_name(dialect)),
    };
    SqlFileParseResult {
        file_path: file_path.to_owned(),
        provenance: ParserProvenance {
            schema_version: SQL_RESULT_SCHEMA_VERSION,
            rules_version: SQL_RULES_VERSION,
            grammar_name,
            grammar_version: env!("CARGO_PKG_VERSION").to_owned(),
        },
        origin: SqlOrigin::StandaloneFile,
        recognition: rec_info.recognition,
        rules,
        scopes: vec![EnclosingScope::LooseStatement],
        contexts: vec![StatementContext::default()],
        counts: StatementCounts::default(),
        limits_hit: Vec::new(),
        dropped: DroppedCounts::default(),
        migration_markers: Vec::new(),
        statements: Vec::new(),
        unread_data: Vec::new(),
        skipped: Vec::new(),
        dynamic_sql: Vec::new(),
        declarations: Vec::new(),
        usages: Vec::new(),
        lineage: Vec::new(),
        descriptions: Vec::new(),
    }
}

fn finish_parse_timeout(ctx: &mut SqlBuildCtx<'_>, state: &LexState<'_>, bytes_len: usize) {
    ctx.result.record_limit_hit(LimitHit::MaxParseTimeMs);
    if state.has_code() {
        let (s, _) = trim_ascii_range(state.bytes, state.stmt_start, state.stmt_last_end);
        if s < bytes_len {
            record_skipped_statement(
                ctx,
                state.current_section,
                &state.current_context,
                state.lines.span(s, bytes_len),
                SkipReason::ParseTimeout,
            );
        }
    }
}

fn consume_ident_token(bytes: &[u8], state: &mut LexState<'_>, mut cur: usize) -> usize {
    let ws = cur;
    cur += 1;
    while cur < bytes.len()
        && is_ident_cont(bytes[cur])
        && match_custom_delim(bytes, cur, bytes.len(), &state.active_delim).is_none()
    {
        cur += 1;
    }
    state.mark_token(ws, cur);
    state.observe_word(ws, cur);
    cur
}

/// Parses a standalone SQL file using Level-1 batch/client splitting and Level-2 dialect ASTs.
#[must_use]
pub fn parse_sql_file(file_path: &str, input: &str, opts: &SqlParseOptions) -> SqlFileParseResult {
    let bytes = AsRef::<[u8]>::as_ref(input);
    if bytes.len() > opts.limits.max_file_bytes {
        return limit_hit_result(file_path, opts, LimitHit::MaxFileBytes);
    }
    if LineIndex::table_bytes(input) > opts.limits.max_result_bytes {
        return limit_hit_result(file_path, opts, LimitHit::MaxResultBytes);
    }

    let started_at = Instant::now();
    let result = build_initial_result(file_path, input, opts);
    let dialect = result.recognition.dialect;
    let lines = LineIndex::new(input);
    let mut ctx = SqlBuildCtx::new(result, &lines, opts.limits, started_at);
    let mut state = LexState::new(input, bytes, dialect, &lines);
    let mut cur = bom_start_offset(bytes);
    let mut iter = 0usize;

    while cur < bytes.len() {
        iter += 1;
        if iter.trailing_zeros() >= 8 && ctx.is_timed_out() {
            finish_parse_timeout(&mut ctx, &state, bytes.len());
            finalize_open_state_on_limit(&mut ctx, &mut state);
            return ctx.finish();
        }
        if let Some(next) = handle_line_start_directive(&mut ctx, &mut state, cur) {
            cur = next;
            continue;
        }
        if should_split_on_delim(&state)
            && let Some(next) = match_custom_delim(bytes, cur, bytes.len(), &state.active_delim)
        {
            cur = flush_and_consume_copy(&mut ctx, &mut state, next, next);
            continue;
        }
        let b = bytes[cur];
        if b.is_ascii_whitespace() {
            cur += 1;
            continue;
        }
        if let Some(next) = lex_quoted_or_comment(&mut ctx, &mut state, cur) {
            cur = next;
            continue;
        }
        if matches!(state.dialect, SqlDialect::Postgres | SqlDialect::General)
            && !state.in_goose_stmt_block()
            && state.has_code()
            && b == b'\\'
            && is_psql_inline_exec_terminator(bytes, cur)
        {
            let le = line_end(bytes, cur);
            let next_line = if le < bytes.len() { le + 1 } else { le };
            cur = flush_and_consume_copy(&mut ctx, &mut state, le, next_line);
            continue;
        }
        if is_ident_start(b) {
            cur = consume_ident_token(bytes, &mut state, cur);
            continue;
        }
        if b == b'(' {
            state.paren_depth = state.paren_depth.saturating_add(1);
        } else if b == b')' {
            state.paren_depth = state.paren_depth.saturating_sub(1);
        }
        state.mark_token(cur, cur + 1);
        cur += 1;
    }

    flush_current_chunk(&mut ctx, &mut state);
    finalize_open_state_on_limit(&mut ctx, &mut state);
    ctx.finish()
}
