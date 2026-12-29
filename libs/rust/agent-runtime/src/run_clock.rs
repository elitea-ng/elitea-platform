//! The date of one run (issue 4932).
//!
//! An agent that is not told today's date guesses it from its training. A run
//! has ONE date, fixed when Main admits it and carried unchanged through every
//! resume (the `run_clock` member of `AgentExecutionInputV1.application`): the person's calendar date in
//! the person's time zone, or UTC. Every agent of the run reads it from here:
//! a turn's own message, a sub-agent, a nested agent, an orchestrator child, a
//! pipeline model node, and `{{current_date}}` in instructions, so two of them
//! never disagree.
//!
//! # Where the date goes, and why
//!
//! The system text and the tool list are cached by the provider, and a
//! provider may bind a thinking block to them and to every earlier message.
//! So the date never goes into either of them for a conversation. It is one
//! short platform note, a trailing text part of the NEW user message
//! ([`RunClock::append_note`]); the part is stored with the message, so every
//! later request rebuilds the message byte for byte as it was sent. A message
//! stored before this existed has no note and is not changed. A pipeline model
//! node is one prompt of text people wrote with care and has no history: its
//! note goes to the end of its system text ([`RunClock::append_to_system`]).
//!
//! The text is the same everywhere ([`RunClock::note`]): it says when the
//! message was SENT, which stays true for ever, and that it is the platform's
//! and not the person's.

use adk_core::{Content, Part};
use chrono::{DateTime, Datelike, NaiveDate, Utc, Weekday};

/// The longest zone name taken from the wire. IANA names are shorter.
pub const MAX_ZONE_BYTES: usize = 64;

/// The zone used when none is known.
pub const UTC_ZONE: &str = "UTC";

/// The calendar date of a run and the zone it is in.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct RunClock {
    date: NaiveDate,
    zone: String,
}

impl RunClock {
    /// The date of `now` in UTC. Tests pass a fixed instant: nothing here
    /// reads the clock except [`Self::utc_now`].
    #[must_use]
    pub fn utc_on(now: DateTime<Utc>) -> Self {
        Self {
            date: now.date_naive(),
            zone: UTC_ZONE.to_owned(),
        }
    }

    /// The date now, in UTC: the worker's own clock, for a run whose input
    /// carries none.
    #[must_use]
    pub fn utc_now() -> Self {
        Self::utc_on(Utc::now())
    }

    /// A clock for `date` in `zone`, or `None` when the zone is not a plain
    /// IANA-style name (a device of the desktop names its own zone this way).
    #[must_use]
    pub fn in_zone(date: NaiveDate, zone: &str) -> Option<Self> {
        valid_zone(zone).then(|| Self {
            date,
            zone: zone.to_owned(),
        })
    }

    /// The clock of the wire form: `local_date` as `YYYY-MM-DD` and a zone
    /// name. `None` for anything else: the caller then uses its own clock, so
    /// a malformed value never stops a run.
    #[must_use]
    pub fn from_wire(local_date: &str, zone: &str) -> Option<Self> {
        let bytes = local_date.as_bytes();
        if bytes.len() != 10
            || bytes[4] != b'-'
            || bytes[7] != b'-'
            || !bytes
                .iter()
                .enumerate()
                .all(|(index, byte)| matches!(index, 4 | 7) || byte.is_ascii_digit())
        {
            return None;
        }
        let year = local_date[0..4].parse::<i32>().ok()?;
        let month = local_date[5..7].parse::<u32>().ok()?;
        let day = local_date[8..10].parse::<u32>().ok()?;
        Self::in_zone(NaiveDate::from_ymd_opt(year, month, day)?, zone)
    }

    /// The date as `YYYY-MM-DD`: what `{{current_date}}` renders.
    #[must_use]
    pub fn date_text(&self) -> String {
        format!(
            "{:04}-{:02}-{:02}",
            self.date.year(),
            self.date.month(),
            self.date.day()
        )
    }

    /// The zone name: an IANA name or `UTC`.
    #[must_use]
    pub fn zone(&self) -> &str {
        &self.zone
    }

    /// The one note, in English whatever the person's language: constant, so
    /// it costs a few tokens and never differs between two builds of the same
    /// message. It is the platform's, not part of the message.
    #[must_use]
    pub fn note(&self) -> String {
        let weekday = match self.date.weekday() {
            Weekday::Mon => "Monday",
            Weekday::Tue => "Tuesday",
            Weekday::Wed => "Wednesday",
            Weekday::Thu => "Thursday",
            Weekday::Fri => "Friday",
            Weekday::Sat => "Saturday",
            Weekday::Sun => "Sunday",
        };
        format!(
            "[Platform note, not part of the message: sent on {weekday}, {} ({}).]",
            self.date_text(),
            self.zone
        )
    }

    /// `content` with the note as its last text part. A part of its own, after
    /// the typed text and the attachment blocks: the text the person typed is
    /// never changed, and the note is never quoted as part of it.
    #[must_use]
    pub fn append_note(&self, mut content: Content) -> Content {
        content.parts.push(Part::Text { text: self.note() });
        content
    }

    /// `system` with the note at its end, on a line of its own; the note alone
    /// when there is no system text.
    #[must_use]
    pub fn append_to_system(&self, system: &str) -> String {
        if system.is_empty() {
            self.note()
        } else {
            format!("{system}\n\n{}", self.note())
        }
    }
}

fn valid_zone(zone: &str) -> bool {
    !zone.is_empty()
        && zone.len() <= MAX_ZONE_BYTES
        && zone.as_bytes()[0].is_ascii_alphabetic()
        && zone
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'/' | b'_' | b'+' | b'-'))
}

#[cfg(test)]
mod tests {
    use chrono::TimeZone;

    use super::*;

    fn clock(date: &str, zone: &str) -> RunClock {
        RunClock::from_wire(date, zone).expect("a valid clock")
    }

    #[test]
    fn the_note_names_the_weekday_the_date_and_the_zone() {
        assert_eq!(
            clock("2026-12-28", "America/New_York").note(),
            "[Platform note, not part of the message: sent on Monday, 2026-12-28 (America/New_York).]"
        );
        assert_eq!(
            clock("2027-01-03", "UTC").note(),
            "[Platform note, not part of the message: sent on Sunday, 2027-01-03 (UTC).]"
        );
    }

    #[test]
    fn the_two_sides_of_midnight_have_two_dates() {
        let before = Utc.with_ymd_and_hms(2026, 12, 28, 23, 59, 59).unwrap();
        let after = Utc.with_ymd_and_hms(2026, 12, 29, 0, 0, 0).unwrap();
        assert_eq!(RunClock::utc_on(before).date_text(), "2026-12-28");
        assert_eq!(RunClock::utc_on(after).date_text(), "2026-12-29");
    }

    #[test]
    fn a_malformed_wire_value_is_no_clock() {
        for date in [
            "",
            "2026-12-2",
            "2026/12/28",
            "2026-13-01",
            "2026-02-30",
            "26-12-2800",
        ] {
            assert!(RunClock::from_wire(date, "UTC").is_none(), "{date}");
        }
        let too_long = "Z".repeat(65);
        for zone in ["", "1UTC", "Europe/Berlin\n", "A B", too_long.as_str()] {
            assert!(
                RunClock::from_wire("2026-12-28", zone).is_none(),
                "{zone:?}"
            );
        }
        assert!(RunClock::from_wire("2026-12-28", "Etc/GMT+5").is_some());
    }

    #[test]
    fn the_note_is_the_last_part_and_the_typed_text_is_unchanged() {
        let content = Content::new("user")
            .with_text("what is today's date?")
            .with_text("attachment block");
        let noted = clock("2026-12-28", "UTC").append_note(content);
        let texts: Vec<_> = noted
            .parts
            .iter()
            .filter_map(|part| match part {
                Part::Text { text } => Some(text.as_str()),
                _ => None,
            })
            .collect();
        assert_eq!(texts.len(), 3);
        assert_eq!(texts[0], "what is today's date?");
        assert_eq!(texts[1], "attachment block");
        assert_eq!(texts[2], clock("2026-12-28", "UTC").note());
    }

    #[test]
    fn the_same_clock_builds_the_same_bytes_every_time() {
        let one = clock("2026-12-28", "Asia/Tokyo");
        let two = clock("2026-12-28", "Asia/Tokyo");
        assert_eq!(one.note(), two.note());
        assert_eq!(
            one.append_to_system("Translate."),
            two.append_to_system("Translate.")
        );
    }

    #[test]
    fn a_system_text_gets_the_note_after_a_blank_line_and_none_gets_the_note_alone() {
        let clock = clock("2026-12-28", "UTC");
        assert_eq!(
            clock.append_to_system("Classify."),
            format!("Classify.\n\n{}", clock.note())
        );
        assert_eq!(clock.append_to_system(""), clock.note());
    }
}
