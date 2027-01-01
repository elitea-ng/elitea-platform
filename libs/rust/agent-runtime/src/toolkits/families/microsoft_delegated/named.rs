//! What a person reads before they approve a change is true.
//!
//! The question before a change shows the arguments of the call. An id says
//! nothing to a person, so such a tool also takes the name of the thing: the
//! subject of a mail, the title of an event, the people who get a reply. The
//! tool reads the real thing first and compares. When they differ nothing is
//! changed, and the failure gives the real name.

use std::collections::{BTreeMap, BTreeSet};

use serde_json::Value;

use super::graph::{address_text, cut};
use super::toolset::Failure;

/// The name a caller gives for a thing that has none.
const UNNAMED: &str = "(no subject)";
/// How much of a real name a failure shows.
const MAX_SHOWN_CHARS: usize = 300;
/// More people than this, or a longer list, are told by domain.
const MAX_LISTED: usize = 20;
const MAX_LISTED_BYTES: usize = 500;
/// What mail programs put before the subject of a reply or a forward.
const PREFIXES: &[&str] = &[
    "re", "aw", "sv", "vs", "antw", "odp", "ynt", "ref", "res", "rif", "r", "fw", "fwd", "wg",
    "vb", "vl", "doorst", "pd", "ilt", "enc", "tr", "i", "回复", "回覆", "答复", "转发", "轉寄",
];

/// The part of a subject or title that is compared: no leading run of `RE:`
/// and the like, one space between words, lower case.
fn compared(title: &str) -> String {
    let title = title
        .split_whitespace()
        .collect::<Vec<_>>()
        .join(" ")
        .to_lowercase();
    let mut rest = title.as_str();
    while let Some((prefix, after)) = rest.split_once([':', '：']) {
        // Some programs count: `RE[2]:`.
        let word = prefix.split('[').next().unwrap_or_default().trim();
        if !PREFIXES.contains(&word) {
            break;
        }
        rest = after.trim_start();
    }
    rest.to_owned()
}

/// Refuse when `given`, the argument `name`, is not the title `real` of
/// `thing` ("message", "event").
pub(in crate::toolkits) fn check_title(
    name: &str,
    given: &str,
    thing: &str,
    real: Option<&str>,
) -> Result<(), Failure> {
    let real = real.map(str::trim).filter(|real| !real.is_empty());
    if compared(given) == compared(real.unwrap_or(UNNAMED)) {
        return Ok(());
    }
    let (shown, _) = cut(real.unwrap_or(UNNAMED), MAX_SHOWN_CHARS);
    Err(Failure::Input(format!(
        "{name} is not the one of this {thing}, so nothing was changed. The {thing} is \"{shown}\". If that is the {thing} the person means, call again with its real {name}"
    )))
}

/// The addresses of Graph recipients, in lower case.
pub(in crate::toolkits) fn addresses(recipients: Option<&Value>) -> BTreeSet<String> {
    recipients
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .map(|recipient| address_text(Some(recipient)).to_lowercase())
        .filter(|address| !address.is_empty())
        .collect()
}

/// The people as a question shows them: each address, or for many people the
/// number for each domain (`18 at example.com`).
fn shown_people(people: &BTreeSet<String>) -> BTreeSet<String> {
    let bytes: usize = people.iter().map(|address| address.len() + 2).sum();
    if people.len() <= MAX_LISTED && bytes <= MAX_LISTED_BYTES {
        return people.clone();
    }
    let mut domains: BTreeMap<&str, usize> = BTreeMap::new();
    for address in people {
        let domain = address.rsplit_once('@').map_or("", |(_, domain)| domain);
        *domains.entry(domain).or_default() += 1;
    }
    domains
        .into_iter()
        .map(|(domain, count)| format!("{count} at {domain}"))
        .collect()
}

/// What a caller's list of people is, beside the real people.
#[derive(Debug, Eq, PartialEq)]
pub(in crate::toolkits) enum People {
    /// The same people.
    Same,
    /// All are real people, and these real ones are not in the list.
    Without(BTreeSet<String>),
    /// The list names somebody who is not one of the real people.
    Others,
}

pub(in crate::toolkits) fn compare_people(given: &[&str], real: &BTreeSet<String>) -> People {
    let given: BTreeSet<String> = given
        .iter()
        .map(|entry| entry.split_whitespace().collect::<Vec<_>>().join(" "))
        .map(|entry| entry.to_lowercase())
        .collect();
    if given == *real || given == shown_people(real) {
        return People::Same;
    }
    if given.is_subset(real) {
        return People::Without(real.difference(&given).cloned().collect());
    }
    People::Others
}

/// The failure for a list of people that is not the real one.
pub(in crate::toolkits) fn wrong_people(name: &str, real: &BTreeSet<String>) -> Failure {
    let shown: Vec<String> = shown_people(real).into_iter().collect();
    Failure::Input(format!(
        "{name} does not name the people who would get it, so nothing was sent. They are: {}. If the person wants that, call again with {name} as this list",
        shown.join(", ")
    ))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn set(people: &[&str]) -> BTreeSet<String> {
        people.iter().map(|&address| address.to_owned()).collect()
    }

    #[test]
    fn a_title_is_compared_as_a_person_reads_it() {
        for (given, real) in [
            ("Plan", Some("Plan")),
            (" plan  for May ", Some("Plan for\u{a0}May")),
            ("Plan", Some("RE: Fwd: AW: Plan")),
            ("RE: Plan", Some("Plan")),
            ("Plan", Some("Re[2]: Plan")),
            ("Plan", Some("回复：Plan")),
            ("Costs: May", Some("RE: Costs: May")),
            ("(no subject)", None),
            ("(No subject)", Some("  ")),
        ] {
            assert!(
                check_title("subject", given, "message", real).is_ok(),
                "{given} / {real:?}"
            );
        }
        for (given, real) in [
            ("Plan", Some("Plan B")),
            ("May", Some("Costs: May")),
            ("Plan", None),
            ("RE:", Some("Plan")),
        ] {
            let Err(Failure::Input(sentence)) = check_title("subject", given, "message", real)
            else {
                panic!("{given} / {real:?}");
            };
            assert!(sentence.contains(real.unwrap_or(UNNAMED)), "{sentence}");
        }
    }

    #[test]
    fn people_are_compared_as_a_set() {
        let real = set(&["a@x.test", "b@x.test"]);
        assert_eq!(
            compare_people(&["B@x.test", "a@X.test"], &real),
            People::Same
        );
        assert_eq!(
            compare_people(&["a@x.test"], &real),
            People::Without(set(&["b@x.test"]))
        );
        assert_eq!(
            compare_people(&["a@x.test", "c@x.test"], &real),
            People::Others
        );
        assert_eq!(compare_people(&["2 at x.test"], &real), People::Others);
    }

    #[test]
    fn many_people_are_told_by_domain() {
        let mut real: BTreeSet<String> = (0..20).map(|n| format!("p{n}@x.test")).collect();
        real.insert("boss@y.test".to_owned());
        assert_eq!(
            compare_people(&["1 at y.test", "20 at x.test"], &real),
            People::Same
        );
        assert_eq!(
            compare_people(&["1 at y.test", "19 at x.test"], &real),
            People::Others
        );
        let Failure::Input(sentence) = wrong_people("to", &real) else {
            panic!("an input failure");
        };
        assert!(sentence.contains("They are: 1 at y.test, 20 at x.test."));
    }
}
