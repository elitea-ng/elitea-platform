//! The command line of `graph-quality`: `--name value` pairs and a few
//! flags without a value.

use std::collections::{HashMap, HashSet};
use std::path::PathBuf;

use super::Res;

/// Flags that take no value.
const FLAGS: [&str; 3] = ["no-answers", "reload", "allow-extraction"];

/// The parsed arguments after the command.
#[derive(Debug, Default)]
pub struct Args {
    values: HashMap<String, String>,
    flags: HashSet<String>,
}

impl Args {
    /// Parses `--name value` pairs and the flags of [`FLAGS`].
    ///
    /// # Errors
    /// A message for an argument that is not a flag, or a name without a value.
    pub fn parse(rest: &[String]) -> Res<Self> {
        let mut args = Self::default();
        let mut items = rest.iter();
        while let Some(item) = items.next() {
            let name = item
                .strip_prefix("--")
                .ok_or_else(|| format!("expected a --flag, found {item}"))?;
            if FLAGS.contains(&name) {
                args.flags.insert(name.to_owned());
                continue;
            }
            let value = items
                .next()
                .ok_or_else(|| format!("--{name} needs a value"))?;
            args.values.insert(name.to_owned(), value.clone());
        }
        Ok(args)
    }

    /// A value that must be given.
    ///
    /// # Errors
    /// A message naming the flag.
    pub fn required(&self, name: &str) -> Res<&str> {
        self.values
            .get(name)
            .map(String::as_str)
            .ok_or_else(|| format!("--{name} is required"))
    }

    /// A value that may be absent.
    #[must_use]
    pub fn optional(&self, name: &str) -> Option<&str> {
        self.values.get(name).map(String::as_str)
    }

    /// A path that must be given.
    ///
    /// # Errors
    /// A message naming the flag.
    pub fn path(&self, name: &str) -> Res<PathBuf> {
        self.required(name).map(PathBuf::from)
    }

    /// Whether a flag without a value is there.
    #[must_use]
    pub fn has(&self, name: &str) -> bool {
        self.flags.contains(name)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn words(items: &[&str]) -> Vec<String> {
        items.iter().map(|s| (*s).to_owned()).collect()
    }

    #[test]
    fn pairs_and_flags_are_read() {
        let a = Args::parse(&words(&["--split", "tune", "--no-answers", "--ids", "a,b"]))
            .expect("parse");
        assert_eq!(a.required("split").expect("split"), "tune");
        assert!(a.has("no-answers"));
        assert!(!a.has("reload"));
        assert_eq!(a.optional("ids"), Some("a,b"));
        assert!(a.required("out").is_err());
    }

    #[test]
    fn a_name_without_a_value_or_a_bare_word_is_refused() {
        assert!(Args::parse(&words(&["--split"])).is_err());
        assert!(Args::parse(&words(&["split", "tune"])).is_err());
    }
}
