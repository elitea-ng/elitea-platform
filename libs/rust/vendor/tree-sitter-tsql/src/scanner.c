#include "tree_sitter/parser.h"

#include <stdint.h>
#include <stdlib.h>
#include <wctype.h>

enum TokenType {
    COMMENT,
    BRACKET_NAME,
    QUOTED_NAME,
    GO,
    SEMICOLON_BEFORE_GO,
    LABEL_NAME,
    ERROR_SENTINEL,
    NEVER,
};

typedef struct {
    // Set while the last `;` or comment is followed by a `GO` that ends the batch. Serialized.
    bool go_follows;
    // Set once a comment has been read: nothing after it is at the start of the file. Serialized.
    bool past_start;
    // Of the current scan: the characters consumed, and whether a newline was among them.
    uint32_t consumed;
    bool consumed_newline;
} Scanner;

void *tree_sitter_tsql_external_scanner_create(void) { return calloc(1, sizeof(Scanner)); }

void tree_sitter_tsql_external_scanner_destroy(void *payload) { free(payload); }

unsigned tree_sitter_tsql_external_scanner_serialize(void *payload, char *buffer) {
    Scanner *scanner = payload;
    buffer[0] = (char)((scanner->go_follows ? 1 : 0) | (scanner->past_start ? 2 : 0));
    return 1;
}

void tree_sitter_tsql_external_scanner_deserialize(void *payload, const char *buffer, unsigned length) {
    Scanner *scanner = payload;
    scanner->go_follows = length > 0 && (buffer[0] & 1) != 0;
    scanner->past_start = length > 0 && (buffer[0] & 2) != 0;
}

static void advance(Scanner *scanner, TSLexer *lexer) {
    scanner->consumed_newline = scanner->consumed_newline || lexer->lookahead == '\n' || lexer->lookahead == '\r';
    scanner->consumed++;
    lexer->advance(lexer, false);
}

// The rest of a block comment after its opening `/`. Block comments nest; only the depth is counted.
static bool block_comment(Scanner *scanner, TSLexer *lexer) {
    if (lexer->lookahead != '*') {
        return false;
    }
    advance(scanner, lexer);
    uint32_t depth = 1;
    while (depth > 0) {
        if (lexer->eof(lexer)) {
            return false;
        }
        int32_t c = lexer->lookahead;
        advance(scanner, lexer);
        if (c == '*' && lexer->lookahead == '/') {
            advance(scanner, lexer);
            depth--;
        } else if (c == '/' && lexer->lookahead == '*') {
            advance(scanner, lexer);
            depth++;
        }
    }
    return true;
}

// The text between the delimiters of `[name]` or `"name"`, where a doubled closing delimiter stands for itself.
static bool delimited_name(Scanner *scanner, TSLexer *lexer, int32_t close) {
    bool empty = true;
    while (!lexer->eof(lexer)) {
        if (lexer->lookahead == close) {
            lexer->mark_end(lexer);
            advance(scanner, lexer);
            if (lexer->lookahead != close) {
                return !empty;
            }
        }
        advance(scanner, lexer);
        empty = false;
    }
    return false;
}

// A letter outside ASCII: `iswalpha` knows only ASCII in the C locale of some C libraries.
static bool is_wide_letter(int32_t c) { return c >= 0x80 && !iswspace(c) && c != 0xA0 && c != 0xFEFF; }

static bool is_name_start(int32_t c) { return iswalpha(c) || is_wide_letter(c) || c == '_' || c == '#'; }

static bool is_name_character(int32_t c) {
    return iswalnum(c) || is_wide_letter(c) || c == '_' || c == '#' || c == '$' || c == '@';
}

static bool is_blank(int32_t c) { return c == ' ' || c == '\t'; }

static bool at_line_end(TSLexer *lexer) {
    return lexer->eof(lexer) || lexer->lookahead == '\r' || lexer->lookahead == '\n';
}

// Whether a word of `length` characters that begins with `first` and `second` is `GO`.
static bool is_go(uint32_t length, int32_t first, int32_t second) {
    return length == 2 && (first == 'g' || first == 'G') && (second == 'o' || second == 'O');
}

// Whether the `GO` just read ends its line: a repeat count, `;` and comments may follow it.
static bool ends_line(Scanner *scanner, TSLexer *lexer) {
    while (is_blank(lexer->lookahead) || iswdigit(lexer->lookahead)) {
        advance(scanner, lexer);
    }
    if (lexer->lookahead == ';') {
        while (is_blank(lexer->lookahead) || lexer->lookahead == ';') {
            advance(scanner, lexer);
        }
    }
    bool newline = scanner->consumed_newline;
    while (lexer->lookahead == '/') {
        advance(scanner, lexer);
        if (!block_comment(scanner, lexer)) {
            return false;
        }
        // A comment that runs onto another line ends this one.
        if (scanner->consumed_newline != newline) {
            return true;
        }
        while (is_blank(lexer->lookahead)) {
            advance(scanner, lexer);
        }
    }
    if (at_line_end(lexer)) {
        return true;
    }
    if (lexer->lookahead != '-') {
        return false;
    }
    advance(scanner, lexer);
    return lexer->lookahead == '-';
}

// Whether, past blanks, a block comment or a `GO` that ends its line follows. A comment decides for itself what follows
// it, so that a run of them is not read over and over. Used as lookahead only.
static bool go_or_comment_ahead(Scanner *scanner, TSLexer *lexer) {
    while (is_blank(lexer->lookahead)) {
        advance(scanner, lexer);
    }
    int32_t first = lexer->lookahead;
    if (first == '/') {
        advance(scanner, lexer);
        return lexer->lookahead == '*';
    }
    if (first != 'g' && first != 'G') {
        return false;
    }
    advance(scanner, lexer);
    int32_t second = lexer->lookahead;
    if (second != 'o' && second != 'O') {
        return false;
    }
    advance(scanner, lexer);
    return !is_name_character(lexer->lookahead) && ends_line(scanner, lexer);
}

// A label `name:`, or the batch separator `GO`. Either token is the word only.
static bool word(Scanner *scanner, TSLexer *lexer, const bool *valid_symbols, bool new_line, uint32_t skipped) {
    int32_t first = lexer->lookahead;
    int32_t second = 0;
    uint32_t length = 0;
    while (is_name_character(lexer->lookahead)) {
        if (length == 1) {
            second = lexer->lookahead;
        }
        advance(scanner, lexer);
        length++;
    }
    lexer->mark_end(lexer);
    if (valid_symbols[LABEL_NAME] && lexer->lookahead == ':') {
        advance(scanner, lexer);
        lexer->result_symbol = LABEL_NAME;
        scanner->go_follows = false;
        return lexer->lookahead != ':';
    }
    if (!valid_symbols[GO] || !is_go(length, first, second) || !ends_line(scanner, lexer)) {
        return false;
    }
    lexer->result_symbol = GO;
    // The column costs a walk from the start of the line, so it is asked for last. Without a skipped newline, a `;` or a
    // comment before it, the word ends the batch only on the first line with nothing but blanks before it.
    if (!new_line && !scanner->go_follows && lexer->get_column(lexer) != skipped + scanner->consumed) {
        return false;
    }
    scanner->go_follows = false;
    return true;
}

static bool comment(Scanner *scanner, TSLexer *lexer, bool new_line, uint32_t skipped) {
    lexer->result_symbol = COMMENT;
    if (lexer->lookahead == '/') {
        advance(scanner, lexer);
        if (!block_comment(scanner, lexer)) {
            return false;
        }
        lexer->mark_end(lexer);
        bool starts_line = new_line || scanner->go_follows || scanner->consumed_newline;
        // As in `word`, the column is asked for only when it can matter: the comment opens the file. Asking again for
        // each comment of a long line would take quadratic time.
        scanner->go_follows =
            go_or_comment_ahead(scanner, lexer) &&
            (starts_line || (!scanner->past_start && lexer->get_column(lexer) == skipped + scanner->consumed));
        scanner->past_start = true;
        return true;
    }
    if (lexer->lookahead != '-') {
        return false;
    }
    advance(scanner, lexer);
    if (lexer->lookahead != '-') {
        return false;
    }
    while (!at_line_end(lexer)) {
        advance(scanner, lexer);
    }
    scanner->go_follows = false;
    return true;
}

bool tree_sitter_tsql_external_scanner_scan(void *payload, TSLexer *lexer, const bool *valid_symbols) {
    Scanner *scanner = payload;
    scanner->consumed = 0;
    scanner->consumed_newline = false;
    bool recovering = valid_symbols[ERROR_SENTINEL];
    if (!recovering && (valid_symbols[BRACKET_NAME] || valid_symbols[QUOTED_NAME])) {
        bool bracket = valid_symbols[BRACKET_NAME];
        lexer->result_symbol = bracket ? BRACKET_NAME : QUOTED_NAME;
        scanner->go_follows = false;
        return delimited_name(scanner, lexer, bracket ? ']' : '"');
    }
    bool new_line = false;
    uint32_t skipped = 0;
    while (iswspace(lexer->lookahead)) {
        new_line = new_line || lexer->lookahead == '\n' || lexer->lookahead == '\r';
        skipped++;
        lexer->advance(lexer, true);
    }
    if (!recovering && valid_symbols[SEMICOLON_BEFORE_GO] && lexer->lookahead == ';') {
        advance(scanner, lexer);
        lexer->mark_end(lexer);
        lexer->result_symbol = SEMICOLON_BEFORE_GO;
        scanner->go_follows = go_or_comment_ahead(scanner, lexer);
        return scanner->go_follows;
    }
    if ((valid_symbols[GO] || (valid_symbols[LABEL_NAME] && !recovering)) && is_name_start(lexer->lookahead)) {
        return word(scanner, lexer, valid_symbols, new_line, skipped);
    }
    return valid_symbols[COMMENT] && comment(scanner, lexer, new_line, skipped);
}
