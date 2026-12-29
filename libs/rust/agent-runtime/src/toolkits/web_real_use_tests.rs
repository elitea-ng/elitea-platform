//! What a real use of the search tools showed: today's date, empty options
//! read as not given, Tavily's date, country, language and credits.

use serde_json::{Value, json};

use super::families::web::tavily_catalogue::tool_args_schema;
use super::web_test_support::{
    FakeMeter, FixtureTransport, TODAY, all_web_providers, call, fixture, fixture_credits, origin,
    tavily_settings, tavily_toolset, tool, web_toolset,
};

fn tavily_only() -> Value {
    json!({"providers": {"tavily": {"api_key": "k"}}, "platform_default_search_provider": "tavily"})
}

fn sent_body(transport: &FixtureTransport) -> Value {
    transport
        .sent()
        .pop()
        .and_then(|(_, _, body)| body)
        .expect("a JSON body")
}

#[tokio::test]
async fn a_search_result_carries_todays_date_and_the_description_does_not() {
    let web = web_toolset(
        &tavily_only(),
        Some(&FakeMeter::new()),
        &FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]),
        Vec::new(),
    );
    let result = call(&web, "web_search", json!({"query": "postgresql release"})).await;
    assert_eq!(result["today"], TODAY);
    let description = tool(&web, "web_search").await.description().to_owned();
    assert!(description.len() <= 1_000, "{}", description.len());
    assert!(description.contains("`today`"));
    assert!(description.contains("`freshness`"));
    assert!(
        !description.chars().any(|c| c.is_ascii_digit()),
        "a tool definition is cached: no date or year in it: {description}"
    );
}

#[tokio::test]
async fn the_tavily_toolkit_leads_with_todays_date_and_hands_the_result_date_on() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]);
    let toolset = tavily_toolset(
        &tavily_settings("tv-real-1", &json!({})),
        Some(&FakeMeter::new()),
        &transport,
    );
    let result = call(&toolset, "web_search", json!({"query": "tokio"})).await;
    let text = result.as_str().expect("text");
    assert!(text.contains("Today (UTC): 2026-12-29\n\n[1]"), "{text}");
    assert!(text.contains("Published: 2026-09-30T00:00:00Z\n"));
    assert!(
        text.contains("[2] tokio - docs.rs\nURL: https://docs.rs/tokio/latest/tokio/\nA runtime"),
        "a result without a date has no date line: {text}"
    );
    assert_eq!(sent_body(&transport)["include_published_date"], true);
    let description = tool(&toolset, "web_search").await.description().to_owned();
    assert!(description.len() <= 1_000, "{}", description.len());
    assert!(
        !description.chars().any(|c| c.is_ascii_digit()),
        "{description}"
    );
    // The SDK's argument schema is unchanged.
    assert_eq!(
        tool(&toolset, "web_search").await.parameters_schema(),
        tool_args_schema("web_search")
    );
}

#[tokio::test]
async fn tavily_search_in_the_web_family_asks_for_the_result_date_and_hands_it_on() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]);
    let web = web_toolset(
        &tavily_only(),
        Some(&FakeMeter::new()),
        &transport,
        Vec::new(),
    );
    let result = call(&web, "web_search", json!({"query": "tokio"})).await;
    assert_eq!(sent_body(&transport)["include_published_date"], true);
    assert_eq!(result["results"][0]["published_at"], "2026-09-30T00:00:00Z");
    assert_eq!(result["results"][1]["published_at"], Value::Null);
}

#[tokio::test]
async fn an_empty_optional_string_is_not_given() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]);
    let web = web_toolset(
        &all_web_providers(),
        Some(&FakeMeter::new()),
        &transport,
        Vec::new(),
    );
    let result = call(
        &web,
        "web_search",
        json!({"query": "tokio", "provider": "tavily", "freshness": "", "country": "  ",
               "language": "", "topic": "", "exclude_domains": [], "include_domains": []}),
    )
    .await;
    assert!(result["results"].is_array(), "{result}");
    let body = sent_body(&transport);
    assert_eq!(body["topic"], "general");
    assert!(body.get("time_range").is_none());
    assert!(body.get("country").is_none());
    assert!(body.get("language").is_none());
    // A wrong, non-empty value is still refused.
    for (key, value) in [
        ("freshness", "decade"),
        ("country", "DEU"),
        ("topic", "sports"),
    ] {
        let refused = call(
            &web,
            "web_search",
            json!({"query": "tokio", "provider": "tavily", (key): value}),
        )
        .await;
        assert_eq!(refused["error"]["code"], "invalid_arguments", "{key}");
    }
}

#[tokio::test]
async fn empty_provider_and_format_fall_back_to_the_defaults_in_fetch_crawl_and_map() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "crawl_ok")]);
    let mut settings = tavily_only();
    settings["selected_tools"] = json!(["web_search", "web_fetch", "web_crawl", "web_map"]);
    let web = web_toolset(&settings, Some(&FakeMeter::new()), &transport, Vec::new());
    let crawled = call(
        &web,
        "web_crawl",
        json!({"url": "https://docs.rs/tokio/", "provider": " ", "instructions": ""}),
    )
    .await;
    assert!(crawled.get("error").is_none(), "{crawled}");
    // The default of a page read is the direct fetch, so an empty provider
    // must reach the page itself.
    let (port, _) = origin().await;
    let web = web_toolset(
        &json!({"allow_http": true}),
        Some(&FakeMeter::new()),
        &transport,
        vec![port],
    );
    let fetched = call(
        &web,
        "web_fetch",
        json!({"url": format!("http://docs.example.com:{port}/page"), "provider": "", "format": ""}),
    )
    .await;
    assert_eq!(fetched["backend"], "direct", "{fetched}");
    let bad = call(
        &web,
        "web_fetch",
        json!({"url": "https://docs.rs/tokio/", "format": "pdf"}),
    )
    .await;
    assert_eq!(bad["error"]["code"], "invalid_arguments");
}

#[tokio::test]
async fn tavily_takes_a_known_country_for_a_general_search_and_a_language() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]);
    let web = web_toolset(
        &tavily_only(),
        Some(&FakeMeter::new()),
        &transport,
        Vec::new(),
    );
    let result = call(
        &web,
        "web_search",
        json!({"query": "tokio", "country": "de", "language": "de"}),
    )
    .await;
    assert!(result["results"].is_array(), "{result}");
    let body = sent_body(&transport);
    assert_eq!(body["country"], "germany");
    assert_eq!(body["language"], "de");
    let both = call(
        &web,
        "web_search",
        json!({"query": "tokio", "country": "GB"}),
    )
    .await;
    assert!(both["results"].is_array());
    assert_eq!(sent_body(&transport)["country"], "united kingdom");
}

#[tokio::test]
async fn tavily_refuses_an_unknown_country_and_a_country_for_news_as_before() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]);
    let meter = FakeMeter::new();
    let web = web_toolset(&tavily_only(), Some(&meter), &transport, Vec::new());
    for arguments in [
        json!({"query": "tokio", "country": "XX"}),
        json!({"query": "tokio", "country": "DE", "topic": "news"}),
    ] {
        let refused = call(&web, "web_search", arguments).await;
        assert_eq!(refused["error"]["code"], "unsupported_option");
        assert_eq!(refused["error"]["option"], "country");
    }
    assert_eq!(transport.count(), 0, "a refused option reaches no provider");
    let mut lenient = tavily_only();
    lenient["strict_options"] = json!(false);
    let web = web_toolset(&lenient, Some(&meter), &transport, Vec::new());
    let result = call(
        &web,
        "web_search",
        json!({"query": "tokio", "country": "XX"}),
    )
    .await;
    assert_eq!(result["ignored_options"], json!(["country"]));
    assert!(sent_body(&transport).get("country").is_none());
}

/// A web toolset whose only fetch backend is Tavily, answering `answers` in order.
fn tavily_fetcher(
    meter: &std::sync::Arc<FakeMeter>,
    answers: &[super::web_test_support::Fixture],
) -> adk_tool::BasicToolset {
    let mut settings = tavily_only();
    settings["direct_fetch_enabled"] = json!(false);
    settings["default_fetch_backend"] = json!("tavily");
    web_toolset(
        &settings,
        Some(meter),
        &FixtureTransport::answering(answers),
        Vec::new(),
    )
}

#[tokio::test]
async fn page_reads_are_billed_as_tavily_reports_them_across_calls() {
    // Tavily bills a read per five pages and reports the credit when it is due:
    // five reads reported 0, 0, 0, 0, 1 bill one credit, not five.
    let meter = FakeMeter::new();
    let answers: Vec<_> = [0, 0, 0, 0, 1]
        .iter()
        .map(|credits| fixture_credits("tavily", "web_fetch_ok", &json!(credits)))
        .collect();
    let web = tavily_fetcher(&meter, &answers);
    for _ in 0..5 {
        let result = call(
            &web,
            "web_fetch",
            json!({"url": "https://docs.rs/tokio/", "provider": "tavily"}),
        )
        .await;
        assert!(result.get("error").is_none(), "{result}");
    }
    let billed: Vec<u64> = meter.settled().iter().map(|s| s.units.credits).collect();
    assert_eq!(billed, [0, 0, 0, 0, 1]);
}

#[tokio::test]
async fn a_read_or_search_without_usage_takes_the_fallback_credit() {
    let meter = FakeMeter::new();
    let web = tavily_fetcher(
        &meter,
        &[fixture_credits("tavily", "web_fetch_ok", &Value::Null)],
    );
    call(
        &web,
        "web_fetch",
        json!({"url": "https://docs.rs/tokio/", "provider": "tavily"}),
    )
    .await;
    assert_eq!(meter.settled()[0].units.credits, 1);
    let meter = FakeMeter::new();
    let transport =
        FixtureTransport::answering(&[fixture_credits("tavily", "web_search_ok", &Value::Null)]);
    let web = web_toolset(&tavily_only(), Some(&meter), &transport, Vec::new());
    call(&web, "web_search", json!({"query": "tokio"})).await;
    assert_eq!(meter.settled()[0].units.credits, 1);
}

#[tokio::test]
async fn the_tavily_toolkit_bills_an_extract_as_tavily_reports_it() {
    let meter = FakeMeter::new();
    let transport =
        FixtureTransport::answering(&[fixture_credits("tavily", "extract_ok", &json!(0))]);
    let toolset = tavily_toolset(
        &tavily_settings("tv-real-2", &json!({})),
        Some(&meter),
        &transport,
    );
    let urls = json!({"urls": ["https://docs.rs/tokio/latest/tokio/"]});
    call(&toolset, "web_extract", urls.clone()).await;
    assert_eq!(meter.settled()[0].units.credits, 0, "reported 0 stays 0");
    let transport =
        FixtureTransport::answering(&[fixture_credits("tavily", "extract_ok", &Value::Null)]);
    let meter = FakeMeter::new();
    let toolset = tavily_toolset(
        &tavily_settings("tv-real-3", &json!({})),
        Some(&meter),
        &transport,
    );
    call(&toolset, "web_extract", urls).await;
    assert_eq!(
        meter.settled()[0].units.credits,
        1,
        "no usage: the estimate"
    );
}

#[tokio::test]
async fn the_tavily_toolkit_reads_empty_optional_strings_as_not_given() {
    let transport = FixtureTransport::answering(&[fixture("tavily", "web_search_ok")]);
    let toolset = tavily_toolset(
        &tavily_settings("tv-real-4", &json!({})),
        Some(&FakeMeter::new()),
        &transport,
    );
    let result = call(
        &toolset,
        "web_search",
        json!({"query": "tokio", "search_depth": "", "topic": " ", "time_range": ""}),
    )
    .await;
    assert!(result.is_string(), "{result}");
    let body = sent_body(&transport);
    assert_eq!(body["search_depth"], "basic");
    assert!(body.get("topic").is_none() && body.get("time_range").is_none());
    let refused = call(
        &toolset,
        "web_search",
        json!({"query": "tokio", "time_range": "decade"}),
    )
    .await;
    assert_eq!(refused["error"]["code"], "invalid_arguments");
}
