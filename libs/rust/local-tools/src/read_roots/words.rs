//! The words of a command line that may name a path, as the scan reads
//! them ([`super::ReadRoots::scan`]).
//!
//! One pass over the text, POSIX-style quoting: unlike the classifier's
//! split (`crate::command`), it keeps every word whole, `$HOME`, `${HOME}`
//! and the words of a brace group included, so a path is never lost to an
//! operator. What it gives:
//!
//! | Word | Given |
//! |---|---|
//! | The program of each command (after `;`, `&&`, `\|`, `(`, `` ` ``, `$(`, `<(`, a newline, a keyword such as `if` or `{`) | no: a program is not a path the command reads; the words after a substitution's end are what they were before it |
//! | A leading assignment (`FOO=/x cmd`) | yes (the scan reads its value) |
//! | Every other word: operands, options with their values | yes |
//! | The target of an input redirect (`< x`, `0<x`) | yes |
//! | The target of an output redirect (`> x`, `2>>x`, `>&2`), a here-document's delimiter, a here-string | no: writes stay in the sandbox's writable roots |
//! | A quoted word that holds a space or a substitution (`sh -c 'cat /x'`, `"$(cat /x)"`) | yes, and its own words too, as a command line (three levels deep) |

/// How deep quoted command lines are read.
const MAX_DEPTH: usize = 3;

/// Words after which the next word is again a program.
const KEYWORDS: &[&str] = &[
    "{", "}", "!", "if", "then", "else", "elif", "fi", "do", "done", "while", "until", "case",
    "esac", "time",
];

/// What the next word is.
#[derive(Clone, Copy, Eq, PartialEq)]
enum Next {
    Program,
    Argument,
}

/// What a redirect operator makes of the next word.
#[derive(Clone, Copy, Eq, PartialEq)]
enum Redirect {
    /// It is read: the scan sees it.
    Read,
    /// It is written, or not a file: left out.
    Skip,
}

/// The words of `command` the scan reads, as the shell would pass them
/// (quotes removed; `$` and braces kept).
pub(super) fn words(command: &str) -> Vec<String> {
    let mut out = Vec::new();
    Splitter::new(0).run(command, &mut out);
    out
}

struct Splitter {
    depth: usize,
    word: String,
    /// A quote opened this word (`''` is a word).
    quoted: bool,
    /// The word holds a space or a substitution in quotes.
    nested: bool,
    next: Next,
    redirect: Option<Redirect>,
    /// What `next` was outside each open `(` or `` ` ``: restored when it
    /// closes (`cat <(true) /x` still reads `/x`).
    outer: Vec<Next>,
    /// Whether a `` ` `` is open.
    backtick: bool,
}

impl Splitter {
    const fn new(depth: usize) -> Self {
        Self {
            depth,
            word: String::new(),
            quoted: false,
            nested: false,
            next: Next::Program,
            redirect: None,
            outer: Vec::new(),
            backtick: false,
        }
    }

    fn run(mut self, text: &str, out: &mut Vec<String>) {
        let mut chars = text.chars().peekable();
        let mut single = false;
        let mut double = false;
        while let Some(c) = chars.next() {
            if single {
                if c == '\'' {
                    single = false;
                } else {
                    self.nested |= c.is_whitespace();
                    self.word.push(c);
                }
                continue;
            }
            if double {
                match c {
                    '"' => double = false,
                    '\\' => self.word.extend(chars.next()),
                    _ => {
                        self.nested |=
                            c.is_whitespace() || c == '`' || (c == '(' && self.word.ends_with('$'));
                        self.word.push(c);
                    }
                }
                continue;
            }
            match c {
                '\'' => (single, self.quoted) = (true, true),
                '"' => (double, self.quoted) = (true, true),
                '\\' => match chars.next() {
                    Some('\n') | None => {}
                    Some(escaped) => self.word.push(escaped),
                },
                '(' => {
                    if self.word.ends_with('$') {
                        // `$(`: a command substitution, not the word `$`.
                        self.word.pop();
                    }
                    self.open(out);
                }
                ')' => self.close(out),
                '`' if self.backtick => {
                    self.backtick = false;
                    self.close(out);
                }
                '`' => {
                    self.backtick = true;
                    self.open(out);
                }
                '\n' | ';' | '|' | '&' => {
                    self.finish(out);
                    self.next = Next::Program;
                }
                '<' | '>' => {
                    // `2>`, `0<`: the descriptor is not a word.
                    if !self.quoted
                        && !self.word.is_empty()
                        && self.word.bytes().all(|b| b.is_ascii_digit())
                    {
                        self.word.clear();
                    }
                    self.finish(out);
                    let mut kind = if c == '<' {
                        Redirect::Read
                    } else {
                        Redirect::Skip
                    };
                    match chars.peek() {
                        // `<(…)`, `>(…)`: a process substitution.
                        Some('(') => {
                            chars.next();
                            self.open(out);
                            continue;
                        }
                        // `<<`, `<<-`, `<<<`, `>>`, `<&3`, `>&2`, `>|`.
                        Some('<' | '>' | '&' | '|') => {
                            kind = Redirect::Skip;
                            while chars
                                .next_if(|n| matches!(n, '<' | '>' | '&' | '|' | '-'))
                                .is_some()
                            {}
                        }
                        _ => {}
                    }
                    self.redirect = Some(kind);
                }
                c if c.is_whitespace() => self.finish(out),
                _ => self.word.push(c),
            }
        }
        self.finish(out);
    }

    /// A `(` or `` ` ``: a command inside.
    fn open(&mut self, out: &mut Vec<String>) {
        self.finish(out);
        self.outer.push(self.next);
        self.next = Next::Program;
    }

    /// Its end: the words after it are what they were before it.
    fn close(&mut self, out: &mut Vec<String>) {
        self.finish(out);
        self.next = self.outer.pop().unwrap_or(Next::Program);
    }

    fn finish(&mut self, out: &mut Vec<String>) {
        if self.word.is_empty() && !self.quoted {
            return;
        }
        let word = std::mem::take(&mut self.word);
        if std::mem::take(&mut self.nested) && self.depth < MAX_DEPTH {
            Self::new(self.depth + 1).run(&word, out);
        }
        self.quoted = false;
        match self.redirect.take() {
            Some(Redirect::Read) => out.push(word),
            Some(Redirect::Skip) => {}
            None if self.next == Next::Argument => out.push(word),
            None if KEYWORDS.contains(&word.as_str()) => {}
            None if is_assignment(&word) => out.push(word),
            None => self.next = Next::Argument,
        }
    }
}

/// `NAME=value`: an assignment before the program.
fn is_assignment(word: &str) -> bool {
    word.split_once('=').is_some_and(|(name, _)| {
        !name.is_empty()
            && !name.starts_with(|c: char| c.is_ascii_digit())
            && name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_')
    })
}
