//! The date of a local turn (issue 4932): the same platform note the cloud
//! worker adds, from the person's own clock and zone. One clock per turn; it
//! is stored with the turn's user content, so a retry or a resume of the
//! session replays the same bytes.

use chrono::{DateTime, NaiveDate, Utc};
use elitea_agent_runtime::run_clock::RunClock;

/// The clock of a turn started at `now`: the local date in the zone the
/// system names (an IANA name), else the UTC date in UTC. `zone` is what the
/// system answered, `None` when it did not answer or answered a name the
/// platform does not take.
#[must_use]
pub fn clock_of(now: DateTime<Utc>, local_date: NaiveDate, zone: Option<&str>) -> RunClock {
    zone.and_then(|zone| RunClock::in_zone(local_date, zone))
        .unwrap_or_else(|| RunClock::utc_on(now))
}

/// The clock of a turn that starts now, on this machine.
#[must_use]
pub fn clock_now() -> RunClock {
    let now = Utc::now();
    let local = chrono::Local::now().date_naive();
    clock_of(now, local, iana_time_zone::get_timezone().ok().as_deref())
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;

    #[test]
    fn a_named_zone_gives_the_local_date_with_its_name() {
        // 03:30 UTC on Tuesday is still Monday evening in New York.
        let now = Utc.with_ymd_and_hms(2026, 12, 29, 3, 30, 0).unwrap();
        let local = NaiveDate::from_ymd_opt(2026, 12, 28).unwrap();
        assert_eq!(
            clock_of(now, local, Some("America/New_York")).note(),
            "[Platform note, not part of the message: sent on Monday, 2026-12-28 (America/New_York).]"
        );
    }

    #[test]
    fn no_zone_or_an_unusable_one_gives_the_utc_date() {
        let now = Utc.with_ymd_and_hms(2026, 12, 29, 3, 30, 0).unwrap();
        let local = NaiveDate::from_ymd_opt(2026, 12, 28).unwrap();
        let utc = "[Platform note, not part of the message: sent on Tuesday, 2026-12-29 (UTC).]";
        assert_eq!(clock_of(now, local, None).note(), utc);
        assert_eq!(clock_of(now, local, Some("")).note(), utc);
        assert_eq!(clock_of(now, local, Some("Local time!")).note(), utc);
    }
}
