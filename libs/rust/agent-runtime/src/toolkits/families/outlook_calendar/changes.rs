//! The changes: create, update, respond and cancel. Microsoft writes to the
//! other people of an event for each of them.

use chrono::{DateTime, NaiveDateTime, NaiveTime, Utc};
use reqwest::Method;
use ring::rand::{SecureRandom as _, SystemRandom};
use serde_json::{Map, Value, json};

use super::reads::{Calendar, Span, attendees_of, format_event, is_all_day};
use super::times::{Period, Zone};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::is_address;
use crate::toolkits::families::microsoft_delegated::graph::{
    address_text, field, item_id, parse_local, when_unclear,
};
use crate::toolkits::families::microsoft_delegated::named::check_title;
use crate::toolkits::families::microsoft_delegated::toolset::Failure;
use crate::toolkits::families::microsoft_graph_common::GraphError;

const WRITE: &str = "Calendars.ReadWrite";
/// The limit Exchange Online puts on one event.
const MAX_ATTENDEES: usize = 500;
const MAYBE_DONE: &str = "Microsoft gave no clear answer: the change may have been made, and the other people may have been told. Do not repeat the call; ask the person to look at the calendar first";

/// The start and the end that a change gives an event.
struct Times {
    start: DateTime<Utc>,
    end: DateTime<Utc>,
    /// Whole days, as dates at midnight.
    dates: Option<(NaiveDateTime, NaiveDateTime)>,
}

impl Times {
    fn read(arguments: &Arguments, zone: &Zone) -> Result<Self, Failure> {
        let start = zone.read("start", arguments.required("start")?)?;
        let end = zone.read("end", arguments.required("end")?)?;
        let period = Period::of_view(start, end)?;
        Ok(Self {
            start: period.start,
            end: period.end,
            dates: None,
        })
    }

    /// The dates of an event of whole days. A time of the day is refused: it
    /// would be dropped in silence.
    fn whole_days(arguments: &Arguments, zone: &Zone) -> Result<Self, Failure> {
        let date = |name: &str| -> Result<NaiveDateTime, Failure> {
            parse_local(arguments.required(name)?.trim())
                .filter(|time| time.time() == NaiveTime::MIN)
                .ok_or_else(|| {
                    Failure::Input(format!(
                        "{name} must be a date (YYYY-MM-DD) for an event of whole days"
                    ))
                })
        };
        let dates = (date("start")?, date("end")?);
        if dates.1 <= dates.0 {
            return Err(Failure::Input(
                "end must be the day after the last day of the event".to_owned(),
            ));
        }
        Ok(Self {
            start: zone.instant(dates.0)?,
            end: zone.instant(dates.1)?,
            dates: Some(dates),
        })
    }

    /// The fields for Graph: local times and the name of the zone, or UTC.
    fn put(&self, body: &mut Value, zone: Option<&Zone>) {
        let shown = |time: DateTime<Utc>, date: Option<NaiveDateTime>| {
            let local =
                date.unwrap_or_else(|| zone.map_or(time.naive_utc(), |zone| zone.local(time)));
            json!({
                "dateTime": local.format("%Y-%m-%dT%H:%M:%S").to_string(),
                "timeZone": zone.map_or("UTC", Zone::name),
            })
        };
        body["start"] = shown(self.start, self.dates.map(|dates| dates.0));
        body["end"] = shown(self.end, self.dates.map(|dates| dates.1));
    }
}

impl Calendar {
    async fn change(
        &self,
        method: Method,
        path: &[&str],
        body: Option<Value>,
    ) -> Result<Map<String, Value>, Failure> {
        let url = self.graph.url(path, &[])?;
        self.graph
            .change(method, url, &[], body, WRITE)
            .await
            .map_err(|failure| when_unclear(failure, MAYBE_DONE))
    }

    /// A change with times. Microsoft knows fewer zone names than there are:
    /// a refused name changed nothing, so the same times go again in UTC.
    async fn change_with_times(
        &self,
        method: Method,
        path: &[&str],
        mut body: Value,
        times: Option<&Times>,
        zone: &Zone,
    ) -> Result<Map<String, Value>, Failure> {
        let Some(times) = times else {
            return self.change(method, path, Some(body)).await;
        };
        times.put(&mut body, Some(zone));
        match self.change(method.clone(), path, Some(body.clone())).await {
            Err(Failure::Graph(error)) if zone_refused(&error) => {
                times.put(&mut body, None);
                self.change(method, path, Some(body)).await
            }
            answer => answer,
        }
    }

    pub(super) async fn create_event(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let zone = self.zone(arguments)?;
        let subject = arguments.required("subject")?;
        let all_day = arguments.flag("is_all_day");
        let times = if all_day {
            Times::whole_days(arguments, &zone)?
        } else {
            Times::read(arguments, &zone)?
        };
        let mut attendees = invited("attendees", "required", arguments)?;
        attendees.extend(invited("optional_attendees", "optional", arguments)?);
        check_count(attendees.len())?;
        let count = attendees.len();
        let mut body = json!({
            "subject": subject,
            "isAllDay": all_day,
            "attendees": attendees,
        });
        if let Some(id) = transaction_id() {
            body["transactionId"] = json!(id);
        }
        put_text(&mut body, arguments);
        if let Some(show_as) = arguments.text("show_as") {
            body["showAs"] = json!(show_as);
        }
        if arguments.flag("is_online_meeting") {
            body["isOnlineMeeting"] = json!(true);
        }
        let path = match arguments.text("calendar_id") {
            Some(id) => vec!["calendars", item_id("calendar_id", id)?, "events"],
            None => vec!["events"],
        };
        let created = Value::Object(
            self.change_with_times(Method::POST, &path, body, Some(&times), &zone)
                .await?,
        );
        let mut result = changed("created", &created, &zone);
        result["invited"] = json!(count);
        Ok(result)
    }

    pub(super) async fn update_event(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let zone = self.zone(arguments)?;
        let id = item_id("event_id", arguments.required("event_id")?)?;
        let moves = match (arguments.text("start"), arguments.text("end")) {
            (None, None) => false,
            (Some(_), Some(_)) => true,
            _ => return Err(Failure::Input("give start and end together".to_owned())),
        };
        let add = invited("add_attendees", "required", arguments)?;
        let remove = arguments.list("remove_attendees");
        let mut body = json!({});
        if let Some(subject) = arguments.text("subject") {
            body["subject"] = json!(subject);
        }
        put_text(&mut body, arguments);
        if body == json!({}) && !moves && add.is_empty() && remove.is_empty() {
            return Err(Failure::Input(
                "give at least one thing to change".to_owned(),
            ));
        }

        let event = self
            .named_event(
                arguments,
                "id,subject,start,end,isOrganizer,isAllDay,isOnlineMeeting,attendees",
            )
            .await?;
        only_as_organizer(&event)?;
        check_start(arguments, &event, &zone)?;
        if body.get("body").is_some() && event.get("isOnlineMeeting") == Some(&json!(true)) {
            return Err(Failure::Input(
                "the event has an online meeting, and the link to join is a part of its text: a new text would remove it. Change the text in Outlook".to_owned(),
            ));
        }
        let times = if moves {
            let whole_days = event.get("isAllDay") == Some(&json!(true));
            let dates = Times::whole_days(arguments, &zone);
            Some(match dates {
                Ok(dates) if whole_days => dates,
                _ => {
                    body["isAllDay"] = json!(false);
                    Times::read(arguments, &zone)?
                }
            })
        } else {
            None
        };
        if !add.is_empty() || !remove.is_empty() {
            body["attendees"] = json!(new_attendees(attendees_of(&event), add, &remove)?);
        }
        let updated = Value::Object(
            self.change_with_times(Method::PATCH, &["events", id], body, times.as_ref(), &zone)
                .await?,
        );
        Ok(changed("updated", &updated, &zone))
    }

    /// The event a call names with its id and its title. The person who
    /// approves the call reads the title, so it must be the real one.
    async fn named_event(&self, arguments: &Arguments, fields: &str) -> Result<Value, Failure> {
        let id = item_id("event_id", arguments.required("event_id")?)?;
        let title = arguments.required("event_title")?;
        let url = self.graph.url(&["events", id], &[("$select", fields)])?;
        let event = Value::Object(self.graph.get(url, &[], WRITE).await?);
        check_title(
            "event_title",
            title,
            "event",
            event.get("subject").and_then(Value::as_str),
        )?;
        Ok(event)
    }

    pub(super) async fn respond_to_event(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let id = item_id("event_id", arguments.required("event_id")?)?;
        let response = arguments.required("response")?;
        let zone = self.zone(arguments)?;
        let event = self
            .named_event(arguments, "id,subject,start,end,isAllDay")
            .await?;
        check_start(arguments, &event, &zone)?;
        let action = match response {
            "accept" => "accept",
            "tentative" => "tentativelyAccept",
            _ => "decline",
        };
        let send = arguments.flag("send_response");
        let mut body = json!({"sendResponse": send});
        if let Some(comment) = arguments.text("comment").filter(|_| send) {
            body["comment"] = json!(comment);
        }
        self.change(Method::POST, &["events", id, action], Some(body))
            .await?;
        Ok(json!({"status": "answered", "response": response, "organizer_told": send}))
    }

    pub(super) async fn cancel_event(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let id = item_id("event_id", arguments.required("event_id")?)?;
        let zone = self.zone(arguments)?;
        let event = self
            .named_event(arguments, "id,subject,start,end,isAllDay,isOrganizer")
            .await?;
        only_as_organizer(&event)?;
        check_start(arguments, &event, &zone)?;
        let body = json!({"comment": arguments.text("comment").unwrap_or_default()});
        self.change(Method::POST, &["events", id, "cancel"], Some(body))
            .await?;
        Ok(json!({"status": "cancelled", "event_id": id}))
    }
}

/// Only the organizer can change an event for everyone: a change of an
/// attendee's copy would look done and reach nobody.
fn only_as_organizer(event: &Value) -> Result<(), Failure> {
    if event.get("isOrganizer") == Some(&json!(false)) {
        return Err(Failure::Input(
            "only the organizer can change this event. Use respond_to_event to answer the invitation".to_owned(),
        ));
    }
    Ok(())
}

/// Refuse when `event_start` is not the start of the event: every occurrence
/// of a repeating event has the same title.
fn check_start(arguments: &Arguments, event: &Value, zone: &Zone) -> Result<(), Failure> {
    let given = arguments.required("event_start")?.trim();
    let start = Span::of(event)
        .ok_or_else(|| Failure::Input("the event has no start that can be read".to_owned()))?
        .start;
    let (same, shown) = if is_all_day(event) {
        // A date, whatever the zone.
        let date = match parse_local(given) {
            Some(time) => time.date(),
            None => zone.local(zone.read("event_start", given)?).date(),
        };
        (date == start.date(), start.date().to_string())
    } else {
        let start = start.and_utc();
        (zone.read("event_start", given)? == start, zone.text(start))
    };
    if same {
        return Ok(());
    }
    Err(Failure::Input(format!(
        "event_start is not the start of this event, so nothing was changed. The event starts at {shown}. If that is the event the person means, call again with this event_start"
    )))
}

fn zone_refused(error: &GraphError) -> bool {
    error.status() == Some(400) && error.to_string().contains("TimeZone")
}

/// A new id for one creation. Graph makes one event for one id, also when a
/// request reaches it twice.
fn transaction_id() -> Option<String> {
    let mut random = [0_u8; 16];
    SystemRandom::new().fill(&mut random).ok()?;
    Some(format!("{:032x}", u128::from_be_bytes(random)))
}

fn put_text(body: &mut Value, arguments: &Arguments) {
    if let Some(text) = arguments.text("body") {
        body["body"] = json!({
            "contentType": if arguments.flag("html") { "HTML" } else { "Text" },
            "content": text,
        });
    }
    if let Some(location) = arguments.text("location") {
        body["location"] = json!({"displayName": location});
    }
}

fn invited(name: &str, kind: &str, arguments: &Arguments) -> Result<Vec<Value>, Failure> {
    arguments
        .list(name)
        .iter()
        .enumerate()
        .map(|(position, address)| {
            if is_address(address) {
                Ok(json!({"emailAddress": {"address": address}, "type": kind}))
            } else {
                Err(Failure::Input(format!(
                    "entry {} of {name} is not a mail address",
                    position + 1
                )))
            }
        })
        .collect()
}

fn check_count(count: usize) -> Result<(), Failure> {
    if count > MAX_ATTENDEES {
        return Err(Failure::Input(format!(
            "an event has at most {MAX_ATTENDEES} attendees"
        )));
    }
    Ok(())
}

/// The whole list, as Graph wants it: the ones there are, without the ones to
/// remove, and the new ones.
fn new_attendees(
    current: &[Value],
    add: Vec<Value>,
    remove: &[&str],
) -> Result<Vec<Value>, Failure> {
    let is = |attendee: &Value, address: &str| {
        address_text(Some(attendee)).eq_ignore_ascii_case(address)
    };
    if let Some(position) = remove
        .iter()
        .position(|address| !current.iter().any(|attendee| is(attendee, address)))
    {
        return Err(Failure::Input(format!(
            "entry {} of remove_attendees is not an attendee of the event",
            position + 1
        )));
    }
    let mut attendees: Vec<Value> = current
        .iter()
        .filter(|attendee| !remove.iter().any(|address| is(attendee, address)))
        .map(|attendee| {
            json!({
                "emailAddress": field(attendee, "emailAddress"),
                "type": field(attendee, "type"),
            })
        })
        .collect();
    for person in add {
        if !attendees
            .iter()
            .any(|attendee| is(attendee, address_text(Some(&person))))
        {
            attendees.push(person);
        }
    }
    check_count(attendees.len())?;
    Ok(attendees)
}

fn changed(status: &str, event: &Value, zone: &Zone) -> Value {
    let mut result = format_event(event, zone);
    result.insert("status".to_owned(), json!(status));
    result.insert("time_zone".to_owned(), json!(zone.name()));
    result.insert("web_link".to_owned(), field(event, "webLink"));
    if event.get("id").is_none() {
        result.insert(
            "note".to_owned(),
            json!("The change was made, but Microsoft's description of it could not be read: list the events to see it"),
        );
    }
    Value::Object(result)
}
