//! `find_free_time`: the parts of working days in which nobody is busy.
//!
//! The person's own time comes from the calendar view, so it is exact and
//! needs no more than the read permission. Other people's time comes from
//! Graph's free/busy answer, which shows no event. A person whose time cannot
//! be read is named in the answer: they are never taken as free in silence.

use chrono::{DateTime, Datelike as _, NaiveDateTime, NaiveTime, TimeDelta, Utc, Weekday};
use serde_json::{Value, json};

use super::reads::{Calendar, MAX_SCAN, READ, Span, is_all_day};
use super::times::{Period, Zone};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::is_address;
use crate::toolkits::families::microsoft_delegated::graph::instant_text;
use crate::toolkits::families::microsoft_delegated::toolset::Failure;

const MAX_DAYS: i64 = 31;
const MAX_ATTENDEES: usize = 20;
/// Graph gives other people's time in steps of this many minutes.
const STEP_MINUTES: i64 = 15;

/// A start and an end.
type Slot = (DateTime<Utc>, DateTime<Utc>);

/// Other people's busy time, and the ones that could not be read.
#[derive(Default)]
struct Others {
    busy: Vec<Slot>,
    unknown: Vec<Value>,
}

impl Calendar {
    pub(super) async fn find_free_time(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let zone = self.zone(arguments)?;
        let start = zone.read("start", arguments.required("start")?)?;
        let end = zone.read("end", arguments.required("end")?)?;
        // Time that has passed is not free time.
        let period =
            Period::new(start.max(next_step(self.now())), end, MAX_DAYS).map_err(|failure| {
                if end > start && end <= self.now() {
                    Failure::Input("the period is in the past".to_owned())
                } else {
                    failure
                }
            })?;
        let day = (
            clock_minutes("day_start", arguments.required("day_start")?)?,
            clock_minutes("day_end", arguments.required("day_end")?)?,
        );
        if day.1 <= day.0 {
            return Err(Failure::Input("day_end must be after day_start".to_owned()));
        }
        let attendees = arguments.list("attendees");
        check_attendees(&attendees)?;

        let mut busy = self.own_busy_time(&period, &zone).await?;
        let others = if attendees.is_empty() {
            Others::default()
        } else {
            self.others(&attendees, &period).await?
        };
        busy.extend(others.busy);
        busy.sort_unstable();

        let minutes = i64::try_from(arguments.count("duration_minutes")).unwrap_or(i64::MAX);
        let windows = day_windows(&period, &zone, day, arguments.flag("include_weekends"))?;
        let mut free = gaps(&windows, &busy);
        free.retain(|(start, end)| (*end - *start).num_minutes() >= minutes);
        let limit = arguments.count("limit");
        let truncated = free.len() > limit;
        free.truncate(limit);
        let free: Vec<Value> = free
            .iter()
            .map(|(start, end)| {
                json!({
                    "start": zone.text(*start),
                    "end": zone.text(*end),
                    "minutes": (*end - *start).num_minutes(),
                })
            })
            .collect();
        let mut result = json!({
            "time_zone": zone.name(),
            "start": zone.text(period.start),
            "end": zone.text(period.end),
            "count": free.len(),
            "free": free,
            "truncated": truncated,
        });
        if !others.unknown.is_empty() {
            result["not_checked"] = json!(others.unknown);
            result["note"] = json!(
                "The free time of the people in not_checked could not be read: they can be busy at these times"
            );
        }
        Ok(result)
    }

    async fn own_busy_time(&self, period: &Period, zone: &Zone) -> Result<Vec<Slot>, Failure> {
        let blocks = |event: &Value| {
            event.get("isCancelled") != Some(&Value::Bool(true))
                && !matches!(
                    event.get("showAs").and_then(Value::as_str),
                    Some("free" | "workingElsewhere")
                )
        };
        let found = self
            .view(
                None,
                period,
                zone,
                "id,start,end,isAllDay,isCancelled,showAs",
                MAX_SCAN,
                Some(&blocks),
            )
            .await?;
        if found.has_more {
            return Err(Failure::Input(format!(
                "there are more than {MAX_SCAN} events in the period: ask for a shorter one"
            )));
        }
        found
            .items
            .iter()
            .map(|event| {
                let span = Span::of(event).ok_or_else(|| {
                    Failure::Input("an event of the period has no readable time".to_owned())
                })?;
                if is_all_day(event) {
                    Ok((zone.instant(span.start)?, zone.instant(span.end)?))
                } else {
                    Ok((span.start.and_utc(), span.end.and_utc()))
                }
            })
            .collect()
    }

    async fn others(&self, attendees: &[&str], period: &Period) -> Result<Others, Failure> {
        let time =
            |time| json!({"dateTime": instant_text(time).trim_end_matches('Z'), "timeZone": "UTC"});
        let url = self.graph.url(&["calendar", "getSchedule"], &[])?;
        let answer = self
            .graph
            .query(
                url,
                &[],
                json!({
                    "schedules": attendees,
                    "startTime": time(period.start),
                    "endTime": time(period.end),
                    "availabilityViewInterval": STEP_MINUTES,
                }),
                READ,
            )
            .await?;
        let schedules = answer
            .get("value")
            .and_then(Value::as_array)
            .map_or(&[][..], Vec::as_slice);
        let mut others = Others::default();
        for attendee in attendees {
            let view = schedules
                .iter()
                .find(|schedule| {
                    schedule
                        .get("scheduleId")
                        .and_then(Value::as_str)
                        .is_some_and(|id| id.eq_ignore_ascii_case(attendee))
                })
                .filter(|schedule| schedule.get("error").is_none_or(Value::is_null))
                .and_then(|schedule| schedule.get("availabilityView"))
                .and_then(Value::as_str)
                .filter(|view| covers(view, period));
            match view {
                Some(view) => others.busy.extend(busy_steps(view, period)),
                None => others.unknown.push(json!(attendee)),
            }
        }
        Ok(others)
    }
}

fn check_attendees(attendees: &[&str]) -> Result<(), Failure> {
    if attendees.len() > MAX_ATTENDEES {
        return Err(Failure::Input(format!(
            "attendees names more than {MAX_ATTENDEES} people"
        )));
    }
    match attendees.iter().position(|address| !is_address(address)) {
        Some(position) => Err(Failure::Input(format!(
            "entry {} of attendees is not a mail address",
            position + 1
        ))),
        None => Ok(()),
    }
}

/// The time now, up to the next step.
fn next_step(now: DateTime<Utc>) -> DateTime<Utc> {
    let step = STEP_MINUTES * 60;
    let seconds = now.timestamp();
    let over = seconds.rem_euclid(step);
    let next = if over == 0 {
        seconds
    } else {
        seconds - over + step
    };
    DateTime::from_timestamp(next, 0).unwrap_or(now)
}

/// Whether the view has a step for the whole period.
fn covers(view: &str, period: &Period) -> bool {
    let steps = (period.end - period.start).num_minutes() / STEP_MINUTES;
    i64::try_from(view.len()).is_ok_and(|length| length >= steps)
}

/// The steps in which a person is not free. `0` is free, and `4` is working
/// elsewhere.
fn busy_steps(view: &str, period: &Period) -> Vec<Slot> {
    let mut at = period.start;
    view.chars()
        .filter_map(|status| {
            let start = at;
            at += TimeDelta::minutes(STEP_MINUTES);
            (!matches!(status, '0' | '4')).then_some((start, at))
        })
        .collect()
}

/// `HH:MM` as minutes of the day; 24:00 is the end of the day.
fn clock_minutes(name: &str, value: &str) -> Result<i64, Failure> {
    let value = value.trim();
    if value == "24:00" {
        return Ok(24 * 60);
    }
    NaiveTime::parse_from_str(value, "%H:%M")
        .map(|time| (time - NaiveTime::MIN).num_minutes())
        .map_err(|_| Failure::Input(format!("{name} must be a time of the day, e.g. 09:00")))
}

/// The hours of each day that are inside the period.
fn day_windows(
    period: &Period,
    zone: &Zone,
    (day_start, day_end): (i64, i64),
    weekends: bool,
) -> Result<Vec<Slot>, Failure> {
    let last = zone.local(period.end).date();
    let mut windows = Vec::new();
    let mut date = zone.local(period.start).date();
    while date <= last {
        if weekends || !matches!(date.weekday(), Weekday::Sat | Weekday::Sun) {
            let at = |minutes: i64| -> Result<DateTime<Utc>, Failure> {
                let local: NaiveDateTime =
                    date.and_time(NaiveTime::MIN) + TimeDelta::minutes(minutes);
                zone.instant(local)
            };
            let window = (
                at(day_start)?.max(period.start),
                at(day_end)?.min(period.end),
            );
            if window.0 < window.1 {
                windows.push(window);
            }
        }
        date += TimeDelta::days(1);
    }
    Ok(windows)
}

/// The parts of the windows outside the busy time, which is sorted by start.
fn gaps(windows: &[Slot], busy: &[Slot]) -> Vec<Slot> {
    let mut free = Vec::new();
    for (start, end) in windows {
        let mut from = *start;
        for (busy_start, busy_end) in busy {
            if busy_start >= end {
                break;
            }
            if *busy_start > from {
                free.push((from, *busy_start));
            }
            from = from.max(*busy_end);
        }
        if from < *end {
            free.push((from, *end));
        }
    }
    free
}
