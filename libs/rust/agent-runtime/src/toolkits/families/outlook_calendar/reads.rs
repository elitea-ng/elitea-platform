//! The reads: calendars, events and one event.

use chrono::{DateTime, NaiveDateTime, TimeDelta, Utc};
use serde_json::{Map, Value, json};

use super::times::{Period, Zone};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::graph::{
    GraphAccount, Predicate, TEXT_BODIES, cut, field, instant_text, item_id, mail_address,
    parse_instant, parse_local,
};
use crate::toolkits::families::microsoft_delegated::toolset::Failure;
use crate::toolkits::families::microsoft_graph_common::Collected;

pub(super) const READ: &str = "Calendars.Read";
const PAGE_SIZE: usize = 100;
/// The most events one call looks at.
pub(super) const MAX_SCAN: usize = 1_000;
const PREVIEW_CHARS: usize = 200;
const SEARCH_DAYS_BACK: i64 = 30;
const SEARCH_DAYS_AHEAD: i64 = 180;

const LIST_FIELDS: &str = "id,subject,start,end,isAllDay,isCancelled,isOrganizer,organizer,location,showAs,responseStatus,type,seriesMasterId,isOnlineMeeting,onlineMeeting";
const EVENT_FIELDS: &str = "id,subject,start,end,isAllDay,isCancelled,isOrganizer,organizer,location,showAs,responseStatus,type,seriesMasterId,isOnlineMeeting,onlineMeeting,attendees,recurrence,webLink,hasAttachments,importance,sensitivity";

/// The calendar of one account.
pub(in crate::toolkits) struct Calendar {
    pub(super) graph: GraphAccount,
    run_zone: Zone,
    now: fn() -> DateTime<Utc>,
}

impl Calendar {
    pub(super) const fn new(
        graph: GraphAccount,
        run_zone: Zone,
        now: fn() -> DateTime<Utc>,
    ) -> Self {
        Self {
            graph,
            run_zone,
            now,
        }
    }

    pub(super) fn now(&self) -> DateTime<Utc> {
        (self.now)()
    }

    /// The zone of a call: the one it names, else the run's.
    pub(super) fn zone(&self, arguments: &Arguments) -> Result<Zone, Failure> {
        arguments
            .text("time_zone")
            .map_or_else(|| Ok(self.run_zone.clone()), Zone::named)
    }

    pub(super) async fn list_calendars(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let limit = arguments.count("limit");
        let url = self.graph.url(
            &["calendars"],
            &[
                ("$top", &limit.min(PAGE_SIZE).to_string()),
                ("$select", "id,name,owner,canEdit,isDefaultCalendar"),
            ],
        )?;
        let found = self
            .graph
            .collect(url, &[], READ, (limit, limit.max(PAGE_SIZE)), None)
            .await?;
        let calendars: Vec<Value> = found
            .items
            .iter()
            .map(|calendar| {
                json!({
                    "id": field(calendar, "id"),
                    "name": field(calendar, "name"),
                    "owner": field(calendar, "owner"),
                    "can_edit": field(calendar, "canEdit"),
                    "is_default": field(calendar, "isDefaultCalendar"),
                })
            })
            .collect();
        Ok(json!({
            "count": calendars.len(),
            "calendars": calendars,
            "truncated": found.has_more,
        }))
    }

    /// The events and the occurrences of repeating events in a period, in the
    /// order they start.
    pub(super) async fn view(
        &self,
        calendar: Option<&str>,
        period: &Period,
        zone: &Zone,
        fields: &str,
        limit: usize,
        matches: Option<Predicate<'_>>,
    ) -> Result<Collected, Failure> {
        let path = match calendar {
            Some(id) => vec!["calendars", item_id("calendar_id", id)?, "calendarView"],
            None => vec!["calendarView"],
        };
        let url = self.graph.url(
            &path,
            &[
                ("startDateTime", &instant_text(period.start)),
                ("endDateTime", &instant_text(period.end)),
                ("$top", &limit.clamp(1, PAGE_SIZE).to_string()),
                ("$orderby", "start/dateTime"),
                ("$select", fields),
            ],
        )?;
        let wanted = |event: &Value| {
            let in_period = !is_all_day(event)
                || Span::of(event).is_none_or(|span| {
                    period.holds_dates(zone, span.start.date(), span.end.date())
                });
            in_period && matches.is_none_or(|matches| matches(event))
        };
        self.graph
            .collect(url, &[], READ, (limit, MAX_SCAN), Some(&wanted))
            .await
    }

    pub(super) async fn list_events(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let zone = self.zone(arguments)?;
        let period = Period::of_view(
            zone.read("start", arguments.required("start")?)?,
            zone.read("end", arguments.required("end")?)?,
        )?;
        let preview = arguments.flag("include_preview");
        let fields = if preview {
            format!("{LIST_FIELDS},bodyPreview")
        } else {
            LIST_FIELDS.to_owned()
        };
        let found = self
            .view(
                arguments.text("calendar_id"),
                &period,
                &zone,
                &fields,
                arguments.count("limit"),
                None,
            )
            .await?;
        Ok(listed(&found, &period, &zone, preview))
    }

    /// Graph has no text search for events: the calendar view of the period is
    /// read and matched here, which also finds the occurrences.
    pub(super) async fn search_events(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let zone = self.zone(arguments)?;
        let words: Vec<String> = arguments
            .required("query")?
            .split_whitespace()
            .map(str::to_lowercase)
            .collect();
        let start = match arguments.text("start") {
            Some(start) => zone.read("start", start)?,
            None => self.now() - TimeDelta::days(SEARCH_DAYS_BACK),
        };
        let end = match arguments.text("end") {
            Some(end) => zone.read("end", end)?,
            None => self.now() + TimeDelta::days(SEARCH_DAYS_AHEAD),
        };
        let period = Period::of_view(start, end)?;
        let matches = |event: &Value| {
            let text = searchable(event);
            words.iter().all(|word| text.contains(word))
        };
        let found = self
            .view(
                arguments.text("calendar_id"),
                &period,
                &zone,
                &format!("{LIST_FIELDS},bodyPreview,attendees"),
                arguments.count("limit"),
                Some(&matches),
            )
            .await?;
        Ok(listed(&found, &period, &zone, true))
    }

    pub(super) async fn get_event(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let zone = self.zone(arguments)?;
        let id = item_id("event_id", arguments.required("event_id")?)?;
        let include_body = arguments.flag("include_body");
        let fields = if include_body {
            format!("{EVENT_FIELDS},body")
        } else {
            EVENT_FIELDS.to_owned()
        };
        let preferences: &[&str] = if include_body { &[TEXT_BODIES] } else { &[] };
        let url = self.graph.url(&["events", id], &[("$select", &fields)])?;
        let event = Value::Object(self.graph.get(url, preferences, READ).await?);
        let mut result = format_event(&event, &zone);
        result.insert("time_zone".to_owned(), json!(zone.name()));
        for (name, source) in [
            ("web_link", "webLink"),
            ("has_attachments", "hasAttachments"),
            ("importance", "importance"),
            ("sensitivity", "sensitivity"),
            ("recurrence", "recurrence"),
        ] {
            result.insert(name.to_owned(), field(&event, source));
        }
        let attendees = attendees_of(&event);
        let shown = arguments.count("max_attendees");
        result.insert("attendees_total".to_owned(), json!(attendees.len()));
        result.insert(
            "attendees".to_owned(),
            attendees
                .iter()
                .take(shown)
                .map(|attendee| {
                    let mut person = mail_address(Some(attendee));
                    person["type"] = field(attendee, "type");
                    person["response"] = attendee
                        .pointer("/status/response")
                        .cloned()
                        .unwrap_or(Value::Null);
                    person
                })
                .collect(),
        );
        if include_body {
            let content = event
                .pointer("/body/content")
                .and_then(Value::as_str)
                .unwrap_or_default();
            let (body, was_cut) = cut(content, arguments.count("max_body_chars"));
            result.insert("body".to_owned(), json!(body));
            if was_cut {
                result.insert("body_truncated".to_owned(), json!(true));
                result.insert(
                    "body_total_chars".to_owned(),
                    json!(content.chars().count()),
                );
            }
        }
        Ok(Value::Object(result))
    }
}

/// The start and the end of an event, in UTC. For a whole-day event they are
/// dates, whatever the zone.
pub(super) struct Span {
    pub(super) start: NaiveDateTime,
    pub(super) end: NaiveDateTime,
}

impl Span {
    pub(super) fn of(event: &Value) -> Option<Self> {
        let time = |name: &str| {
            let text = event.get(name)?.get("dateTime")?.as_str()?;
            parse_local(text).or_else(|| parse_instant(text).ok().map(|time| time.naive_utc()))
        };
        Some(Self {
            start: time("start")?,
            end: time("end")?,
        })
    }
}

pub(super) fn is_all_day(event: &Value) -> bool {
    event.get("isAllDay") == Some(&Value::Bool(true))
}

pub(super) fn attendees_of(event: &Value) -> &[Value] {
    event
        .get("attendees")
        .and_then(Value::as_array)
        .map_or(&[], Vec::as_slice)
}

/// The text a search looks in, in lower case.
fn searchable(event: &Value) -> String {
    let mut text = String::new();
    let people = attendees_of(event).iter().chain(event.get("organizer"));
    let names = people.flat_map(|person| {
        ["/emailAddress/name", "/emailAddress/address"].map(|path| person.pointer(path))
    });
    for part in ["/subject", "/location/displayName", "/bodyPreview"]
        .map(|path| event.pointer(path))
        .into_iter()
        .chain(names)
        .flatten()
        .filter_map(Value::as_str)
    {
        text.push_str(&part.to_lowercase());
        text.push('\n');
    }
    text
}

fn listed(found: &Collected, period: &Period, zone: &Zone, preview: bool) -> Value {
    let events: Vec<Value> = found
        .items
        .iter()
        .map(|event| {
            let mut item = format_event(event, zone);
            if preview {
                let text = event
                    .get("bodyPreview")
                    .and_then(Value::as_str)
                    .unwrap_or_default();
                item.insert("preview".to_owned(), json!(cut(text, PREVIEW_CHARS).0));
            }
            Value::Object(item)
        })
        .collect();
    json!({
        "time_zone": zone.name(),
        "start": zone.text(period.start),
        "end": zone.text(period.end),
        "count": events.len(),
        "events": events,
        "truncated": found.has_more,
    })
}

/// An event as every tool shows it.
pub(super) fn format_event(event: &Value, zone: &Zone) -> Map<String, Value> {
    let all_day = is_all_day(event);
    let (start, end) = Span::of(event).map_or((Value::Null, Value::Null), |span| {
        let shown = |time: NaiveDateTime| {
            json!(if all_day {
                time.date().to_string()
            } else {
                zone.text(time.and_utc())
            })
        };
        (shown(span.start), shown(span.end))
    });
    let at = |path: &str| event.pointer(path).cloned().unwrap_or(Value::Null);
    let mut item = Map::new();
    for (name, value) in [
        ("id", at("/id")),
        ("subject", at("/subject")),
        ("start", start),
        ("end", end),
        ("is_all_day", json!(all_day)),
        ("location", at("/location/displayName")),
        ("organizer", mail_address(event.get("organizer"))),
        ("is_organizer", at("/isOrganizer")),
        ("my_response", at("/responseStatus/response")),
        ("show_as", at("/showAs")),
        ("is_cancelled", at("/isCancelled")),
        ("is_online_meeting", at("/isOnlineMeeting")),
        ("join_url", at("/onlineMeeting/joinUrl")),
        (
            "repeats",
            json!(
                event
                    .get("type")
                    .and_then(Value::as_str)
                    .is_some_and(|kind| kind != "singleInstance")
            ),
        ),
        ("series_id", at("/seriesMasterId")),
    ] {
        item.insert(name.to_owned(), value);
    }
    item
}
