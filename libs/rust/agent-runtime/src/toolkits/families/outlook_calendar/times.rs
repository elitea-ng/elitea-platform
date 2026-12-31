//! Time zones and periods. The zone rules are the ones built into the worker
//! (`jiff`), so an answer does not depend on the files of the machine.

use std::sync::OnceLock;

use chrono::{DateTime, Datelike as _, NaiveDate, NaiveDateTime, TimeDelta, Timelike as _, Utc};
use jiff::Timestamp;
use jiff::civil;
use jiff::tz::{TimeZone, TimeZoneDatabase};

use crate::toolkits::families::microsoft_delegated::graph::parse_local;
use crate::toolkits::families::microsoft_delegated::toolset::Failure;

/// The longest period one call covers.
const MAX_PERIOD_DAYS: i64 = 366;

/// A time zone by its IANA name.
#[derive(Clone, Debug)]
pub(in crate::toolkits) struct Zone {
    name: Box<str>,
    rules: TimeZone,
}

impl Zone {
    fn utc() -> Self {
        Self {
            name: "UTC".into(),
            rules: TimeZone::UTC,
        }
    }

    fn find(name: &str) -> Option<Self> {
        static ZONES: OnceLock<TimeZoneDatabase> = OnceLock::new();
        let rules = ZONES
            .get_or_init(TimeZoneDatabase::bundled)
            .get(name.trim())
            .ok()?;
        let name = rules.iana_name()?.into();
        Some(Self { name, rules })
    }

    /// The zone of the person who runs the agent; UTC when it is not known.
    pub(in crate::toolkits) fn of_run(name: Option<&str>) -> Self {
        name.and_then(Self::find).unwrap_or_else(Self::utc)
    }

    pub(super) fn named(name: &str) -> Result<Self, Failure> {
        Self::find(name).ok_or_else(|| {
            let shown: String = name.chars().take(64).collect();
            Failure::Input(format!(
                "'{shown}' is not a time zone. Use an IANA name, e.g. Europe/Berlin or UTC"
            ))
        })
    }

    pub(super) fn name(&self) -> &str {
        &self.name
    }

    /// The instant of a local time. A time that the clocks skip is the same
    /// time after the change; one they show twice is the first of the two.
    pub(super) fn instant(&self, local: NaiveDateTime) -> Result<DateTime<Utc>, Failure> {
        civil_time(local)
            .and_then(|local| self.rules.to_ambiguous_timestamp(local).compatible().ok())
            .and_then(|time| DateTime::from_timestamp(time.as_second(), 0))
            .ok_or_else(|| Failure::Input(format!("{local} is out of range")))
    }

    fn offset_seconds(&self, time: DateTime<Utc>) -> i32 {
        Timestamp::from_second(time.timestamp())
            .map_or(0, |time| self.rules.to_offset(time).seconds())
    }

    pub(super) fn local(&self, time: DateTime<Utc>) -> NaiveDateTime {
        time.naive_utc() + TimeDelta::seconds(i64::from(self.offset_seconds(time)))
    }

    /// The local time with its offset, for example `2026-09-23T10:00:00-04:00`.
    pub(super) fn text(&self, time: DateTime<Utc>) -> String {
        let minutes = self.offset_seconds(time) / 60;
        let sign = if minutes < 0 { '-' } else { '+' };
        let minutes = minutes.abs();
        format!(
            "{}{sign}{:02}:{:02}",
            self.local(time).format("%Y-%m-%dT%H:%M:%S"),
            minutes / 60,
            minutes % 60
        )
    }

    /// An argument's time: with an offset as it is, without one local.
    pub(super) fn read(&self, name: &str, value: &str) -> Result<DateTime<Utc>, Failure> {
        let text = value.trim();
        if let Ok(time) = DateTime::parse_from_rfc3339(text) {
            return Ok(time.with_timezone(&Utc));
        }
        let local = parse_local(text).ok_or_else(|| {
            let shown: String = text.chars().take(40).collect();
            Failure::Input(format!(
                "{name}: '{shown}' is not a date or time. Use ISO 8601, e.g. 2026-09-23T10:15 or 2026-09-23"
            ))
        })?;
        self.instant(local)
    }
}

fn civil_time(local: NaiveDateTime) -> Option<civil::DateTime> {
    let part = |value: u32| i8::try_from(value).ok();
    civil::DateTime::new(
        i16::try_from(local.year()).ok()?,
        part(local.month())?,
        part(local.day())?,
        part(local.hour())?,
        part(local.minute())?,
        part(local.second())?,
        0,
    )
    .ok()
}

/// A period between two instants, in the zone it was asked for.
#[derive(Clone, Debug)]
pub(super) struct Period {
    pub(super) start: DateTime<Utc>,
    pub(super) end: DateTime<Utc>,
}

impl Period {
    pub(super) fn new(
        start: DateTime<Utc>,
        end: DateTime<Utc>,
        max_days: i64,
    ) -> Result<Self, Failure> {
        if end <= start {
            return Err(Failure::Input(
                "end must be after start. For one whole day, give the next day as end".to_owned(),
            ));
        }
        // An hour more for a period in which the clocks go back.
        if end - start > TimeDelta::days(max_days) + TimeDelta::hours(1) {
            return Err(Failure::Input(format!(
                "the period is longer than {max_days} days: ask for a shorter one"
            )));
        }
        Ok(Self { start, end })
    }

    pub(super) fn of_view(start: DateTime<Utc>, end: DateTime<Utc>) -> Result<Self, Failure> {
        Self::new(start, end, MAX_PERIOD_DAYS)
    }

    /// Whether a whole-day event of these dates falls in the period. Graph
    /// compares such an event as if it were in UTC, so in another zone its
    /// answer can hold the event of the day before or after.
    pub(super) fn holds_dates(&self, zone: &Zone, first: NaiveDate, after_last: NaiveDate) -> bool {
        first.and_time(chrono::NaiveTime::MIN) < zone.local(self.end)
            && after_last.and_time(chrono::NaiveTime::MIN) > zone.local(self.start)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn read(zone: &str, value: &str) -> String {
        let zone = Zone::named(zone).expect("a zone");
        zone.text(zone.read("start", value).expect("a time"))
    }

    #[test]
    fn a_time_is_read_and_shown_in_its_zone_on_both_sides_of_a_clock_change() {
        for (zone, value, shown) in [
            (
                "America/New_York",
                "2026-01-15T10:00",
                "2026-01-15T10:00:00-05:00",
            ),
            (
                "America/New_York",
                "2026-07-15T10:00",
                "2026-07-15T10:00:00-04:00",
            ),
            (
                "america/new_york",
                "2026-07-15T10:00:00Z",
                "2026-07-15T06:00:00-04:00",
            ),
            ("Asia/Kolkata", "2026-07-15", "2026-07-15T00:00:00+05:30"),
            (
                "America/St_Johns",
                "2026-01-15",
                "2026-01-15T00:00:00-03:30",
            ),
            ("UTC", "2026-07-15T10:00", "2026-07-15T10:00:00+00:00"),
            // The clocks go from 02:00 to 03:00: 02:30 does not exist.
            (
                "America/New_York",
                "2026-03-08T02:30",
                "2026-03-08T03:30:00-04:00",
            ),
            // 01:30 comes twice: the first one.
            (
                "America/New_York",
                "2026-11-01T01:30",
                "2026-11-01T01:30:00-04:00",
            ),
        ] {
            assert_eq!(read(zone, value), shown, "{zone} {value}");
        }
    }

    #[test]
    fn a_wrong_zone_or_time_is_named() {
        let sentence = |failure: Failure| match failure {
            Failure::Input(sentence) => sentence,
            other => panic!("{other:?}"),
        };
        assert!(
            sentence(Zone::named("Eastern Standard Time").expect_err("a Windows name"))
                .contains("IANA name")
        );
        let zone = Zone::of_run(Some("Europe/Berlin"));
        assert!(
            sentence(zone.read("end", "tomorrow").expect_err("not a time"))
                .starts_with("end: 'tomorrow'")
        );
        assert_eq!(Zone::of_run(None).name(), "UTC");
        assert_eq!(Zone::of_run(Some("Mars/Olympus")).name(), "UTC");
    }
}
