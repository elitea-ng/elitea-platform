//! Tavily (`api.tavily.com`): `/search`, `/extract`, `/crawl` and `/map`,
//! billed in credits (basic search 1; one extracted URL 1; a crawl is a map
//! plus an extract of what it found). The `tavily` toolkit type
//! (`tavily_toolkit.rs`) reuses [`Tavily::send`] and the request bodies here.

use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use serde_json::{Map, Value, json};

use super::{
    FETCH_TIMEOUT, MAX_FETCH_RESPONSE_BYTES, MAX_QUERY_RESPONSE_BYTES, QUERY_TIMEOUT, host_of,
    object, post_json, text, web_url,
};
use crate::toolkits::families::web::capability::{
    CrawlPage, CrawlProvider, CrawlResponse, FetchFormat, FetchProvider, FetchRequest, FetchResult,
    MapProvider, MapResponse, ProviderFailure, SearchOptions, SearchProvider, SearchRequest,
    SearchResponse, SearchResult, SiteRequest, Topic,
};
use crate::toolkits::families::web::config::ProviderConfig;
use crate::toolkits::families::web::meter::Units;
use crate::toolkits::families::web::registry::ProviderHandle;
use crate::toolkits::families::web::transport::{HttpAnswer, ProviderError, Transport};

pub(crate) const ORIGINS: &[&str] = &["https://api.tavily.com"];
const SEARCH_URL: &str = "https://api.tavily.com/search";
const EXTRACT_URL: &str = "https://api.tavily.com/extract";
pub(crate) const CRAWL_URL: &str = "https://api.tavily.com/crawl";
pub(crate) const MAP_URL: &str = "https://api.tavily.com/map";
/// The limit Tavily is told for a crawl or a map; we wait a little longer so
/// its answer, and the usage it reports, still arrives.
pub(crate) const SITE_TIMEOUT_SECS: u64 = 60;
pub(crate) const HTTP_GRACE: Duration = Duration::from_secs(15);

const OPTIONS: SearchOptions = SearchOptions {
    news: true,
    freshness: true,
    include_domains: true,
    exclude_domains: true,
    domains_exclusive: false,
    country: true,
    language: true,
    safe_search: true,
    max_results_option: true,
    max_results: 20,
};

/// The countries Tavily boosts results for: our two-letter code and the name
/// its API takes (`country`, general searches only).
const COUNTRIES: &[(&str, &str)] = &[
    ("AF", "afghanistan"),
    ("AL", "albania"),
    ("DZ", "algeria"),
    ("AD", "andorra"),
    ("AO", "angola"),
    ("AR", "argentina"),
    ("AM", "armenia"),
    ("AU", "australia"),
    ("AT", "austria"),
    ("AZ", "azerbaijan"),
    ("BS", "bahamas"),
    ("BH", "bahrain"),
    ("BD", "bangladesh"),
    ("BB", "barbados"),
    ("BY", "belarus"),
    ("BE", "belgium"),
    ("BZ", "belize"),
    ("BJ", "benin"),
    ("BT", "bhutan"),
    ("BO", "bolivia"),
    ("BA", "bosnia and herzegovina"),
    ("BW", "botswana"),
    ("BR", "brazil"),
    ("BN", "brunei"),
    ("BG", "bulgaria"),
    ("BF", "burkina faso"),
    ("BI", "burundi"),
    ("KH", "cambodia"),
    ("CM", "cameroon"),
    ("CA", "canada"),
    ("CV", "cape verde"),
    ("CF", "central african republic"),
    ("TD", "chad"),
    ("CL", "chile"),
    ("CN", "china"),
    ("CO", "colombia"),
    ("KM", "comoros"),
    ("CG", "congo"),
    ("CR", "costa rica"),
    ("HR", "croatia"),
    ("CU", "cuba"),
    ("CY", "cyprus"),
    ("CZ", "czech republic"),
    ("DK", "denmark"),
    ("DJ", "djibouti"),
    ("DO", "dominican republic"),
    ("EC", "ecuador"),
    ("EG", "egypt"),
    ("SV", "el salvador"),
    ("GQ", "equatorial guinea"),
    ("ER", "eritrea"),
    ("EE", "estonia"),
    ("ET", "ethiopia"),
    ("FJ", "fiji"),
    ("FI", "finland"),
    ("FR", "france"),
    ("GA", "gabon"),
    ("GM", "gambia"),
    ("GE", "georgia"),
    ("DE", "germany"),
    ("GH", "ghana"),
    ("GR", "greece"),
    ("GT", "guatemala"),
    ("GN", "guinea"),
    ("HT", "haiti"),
    ("HN", "honduras"),
    ("HU", "hungary"),
    ("IS", "iceland"),
    ("IN", "india"),
    ("ID", "indonesia"),
    ("IR", "iran"),
    ("IQ", "iraq"),
    ("IE", "ireland"),
    ("IL", "israel"),
    ("IT", "italy"),
    ("JM", "jamaica"),
    ("JP", "japan"),
    ("JO", "jordan"),
    ("KZ", "kazakhstan"),
    ("KE", "kenya"),
    ("KW", "kuwait"),
    ("KG", "kyrgyzstan"),
    ("LV", "latvia"),
    ("LB", "lebanon"),
    ("LS", "lesotho"),
    ("LR", "liberia"),
    ("LY", "libya"),
    ("LI", "liechtenstein"),
    ("LT", "lithuania"),
    ("LU", "luxembourg"),
    ("MG", "madagascar"),
    ("MW", "malawi"),
    ("MY", "malaysia"),
    ("MV", "maldives"),
    ("ML", "mali"),
    ("MT", "malta"),
    ("MR", "mauritania"),
    ("MU", "mauritius"),
    ("MX", "mexico"),
    ("MD", "moldova"),
    ("MC", "monaco"),
    ("MN", "mongolia"),
    ("ME", "montenegro"),
    ("MA", "morocco"),
    ("MZ", "mozambique"),
    ("MM", "myanmar"),
    ("NA", "namibia"),
    ("NP", "nepal"),
    ("NL", "netherlands"),
    ("NZ", "new zealand"),
    ("NI", "nicaragua"),
    ("NE", "niger"),
    ("NG", "nigeria"),
    ("KP", "north korea"),
    ("MK", "north macedonia"),
    ("NO", "norway"),
    ("OM", "oman"),
    ("PK", "pakistan"),
    ("PA", "panama"),
    ("PG", "papua new guinea"),
    ("PY", "paraguay"),
    ("PE", "peru"),
    ("PH", "philippines"),
    ("PL", "poland"),
    ("PT", "portugal"),
    ("QA", "qatar"),
    ("RO", "romania"),
    ("RU", "russia"),
    ("RW", "rwanda"),
    ("SA", "saudi arabia"),
    ("SN", "senegal"),
    ("RS", "serbia"),
    ("SG", "singapore"),
    ("SK", "slovakia"),
    ("SI", "slovenia"),
    ("SO", "somalia"),
    ("ZA", "south africa"),
    ("KR", "south korea"),
    ("SS", "south sudan"),
    ("ES", "spain"),
    ("LK", "sri lanka"),
    ("SD", "sudan"),
    ("SE", "sweden"),
    ("CH", "switzerland"),
    ("SY", "syria"),
    ("TW", "taiwan"),
    ("TJ", "tajikistan"),
    ("TZ", "tanzania"),
    ("TH", "thailand"),
    ("TG", "togo"),
    ("TT", "trinidad and tobago"),
    ("TN", "tunisia"),
    ("TR", "turkey"),
    ("TM", "turkmenistan"),
    ("UG", "uganda"),
    ("UA", "ukraine"),
    ("AE", "united arab emirates"),
    ("GB", "united kingdom"),
    ("US", "united states"),
    ("UY", "uruguay"),
    ("UZ", "uzbekistan"),
    ("VE", "venezuela"),
    ("VN", "vietnam"),
    ("YE", "yemen"),
    ("ZM", "zambia"),
    ("ZW", "zimbabwe"),
];

/// Tavily's name for a two-letter country code, when it knows the country.
fn country_name(code: &str) -> Option<&'static str> {
    COUNTRIES
        .iter()
        .find(|(known, _)| known.eq_ignore_ascii_case(code))
        .map(|(_, name)| *name)
}

pub(crate) struct Tavily {
    key: String,
    transport: Arc<dyn Transport>,
}

impl Tavily {
    pub(crate) fn new(key: &str, transport: Arc<dyn Transport>) -> Self {
        Self {
            key: key.to_owned(),
            transport,
        }
    }

    /// Whether a key is set (an empty one would be sent as `Bearer `).
    pub(crate) fn has_key(&self) -> bool {
        !self.key.trim().is_empty()
    }

    /// POST `body` to `url` and read at most `max_bytes` of the answer. The
    /// status is the caller's to judge.
    pub(crate) async fn send(
        &self,
        url: &str,
        body: &Value,
        wait: Duration,
        max_bytes: usize,
    ) -> Result<HttpAnswer, ProviderError> {
        let outgoing = post_json(url, self.key.trim(), body, wait)?;
        self.transport.send(outgoing, max_bytes).await
    }

    /// POST and read a JSON object answer; a non-2xx status is an error.
    async fn post(
        &self,
        url: &str,
        body: &Value,
        wait: Duration,
        max_bytes: usize,
    ) -> Result<Map<String, Value>, ProviderFailure> {
        let answer = self.send(url, body, wait, max_bytes).await?;
        if let Some(error) = answer.error() {
            return Err(error.into());
        }
        let value = answer.json()?;
        Ok(object(&value)?.clone())
    }
}

/// Tavily's crawl and map domain filters are regexes: a domain and its
/// subdomains only.
pub(crate) fn domain_patterns(domains: &[String]) -> Vec<String> {
    domains
        .iter()
        .map(|domain| domain.trim().trim_matches('.').to_ascii_lowercase())
        .filter(|domain| !domain.is_empty())
        .map(|domain| format!("^(.+\\.)?{}$", domain.replace('.', "\\.")))
        .collect()
}

/// A crawl's or map's body: the options both take.
pub(crate) fn site_body(
    url: &str,
    instructions: Option<&str>,
    max_depth: u32,
    limit: u32,
    include: &[String],
    exclude: &[String],
) -> Value {
    let mut body = json!({
        "url": url,
        "max_depth": max_depth,
        "limit": limit,
        "allow_external": false,
        "include_usage": true,
        "timeout": SITE_TIMEOUT_SECS,
    });
    if let Some(instructions) = instructions.filter(|text| !text.is_empty()) {
        body["instructions"] = Value::String(instructions.to_owned());
    }
    if !include.is_empty() {
        body["select_domains"] = json!(domain_patterns(include));
    }
    if !exclude.is_empty() {
        body["exclude_domains"] = json!(domain_patterns(exclude));
    }
    body
}

/// The credits of a map: a started block of ten URLs, doubled when it reads
/// pages for instructions.
pub(crate) fn map_credits(limit: u32, instructions: bool) -> u64 {
    u64::from(limit.div_ceil(10)) * if instructions { 2 } else { 1 }
}

/// The credits of a crawl: its map, plus an extract per started block of five
/// pages (doubled for the advanced depth).
pub(crate) fn crawl_credits(limit: u32, instructions: bool, advanced: bool) -> u64 {
    map_credits(limit, instructions) + u64::from(limit.div_ceil(5)) * if advanced { 2 } else { 1 }
}

pub(crate) fn construct(config: &ProviderConfig, transport: Arc<dyn Transport>) -> ProviderHandle {
    let key = config.api_key().unwrap_or_default().to_owned();
    ProviderHandle {
        web_search: Some(Box::new(Tavily {
            key: key.clone(),
            transport: Arc::clone(&transport),
        })),
        fetch: Some(Box::new(Tavily {
            key: key.clone(),
            transport: Arc::clone(&transport),
        })),
        host_intel: None,
        crawl: Some(Box::new(Tavily {
            key: key.clone(),
            transport: Arc::clone(&transport),
        })),
        map: Some(Box::new(Tavily { key, transport })),
    }
}

/// The credits a crawl or a map is charged: what Tavily reports; when it
/// reports none, or a zero for a call that cost something (it rounds per
/// request), the estimate. Fractions are charged at their ceiling.
pub(crate) fn charged_credits(answer: &Map<String, Value>, estimate: u64) -> u64 {
    let reported = answer
        .get("usage")
        .and_then(|usage| usage.get("credits"))
        .and_then(Value::as_f64);
    match reported {
        Some(credits) if credits > 0.0 || estimate == 0 => {
            #[allow(
                clippy::cast_possible_truncation,
                clippy::cast_sign_loss,
                reason = "a small non-negative credit count"
            )]
            let whole = credits.ceil() as u64;
            whole
        }
        _ => estimate,
    }
}

/// The credits a search or a page read is charged: what Tavily reports, else
/// `fallback` when it reports no usage.
///
/// A reported 0 stays 0. Tavily counts page reads across calls (one credit per
/// five successful extractions) and reports the credit in the call that makes
/// it due, so the reported values add up exactly: twelve reads bill eleven
/// credits. An estimate for every reported 0 would bill about five times the
/// cost. (A crawl or a map is different: see [`charged_credits`].)
pub(crate) fn reported_credits(answer: &Map<String, Value>, fallback: u64) -> u64 {
    answer
        .get("usage")
        .and_then(|usage| usage.get("credits"))
        .and_then(Value::as_u64)
        .unwrap_or(fallback)
}

#[async_trait]
impl SearchProvider for Tavily {
    fn options(&self) -> &SearchOptions {
        &OPTIONS
    }

    fn estimate(&self, _request: &SearchRequest) -> Units {
        Units::credits(1)
    }

    /// Tavily boosts a country only for a general search, and only the
    /// countries it names.
    fn honours_country(&self, code: &str, topic: Option<Topic>) -> bool {
        topic != Some(Topic::News) && country_name(code).is_some()
    }

    async fn search(&self, request: &SearchRequest) -> Result<SearchResponse, ProviderFailure> {
        let mut body = json!({
            "query": request.query,
            "max_results": request.max_results,
            "search_depth": "basic",
            "topic": if request.topic == Some(Topic::News) { "news" } else { "general" },
            "include_answer": false,
            "include_raw_content": false,
            "include_published_date": true,
            "include_usage": true,
        });
        if let Some(freshness) = request.freshness {
            body["time_range"] = Value::String(freshness.as_str().to_owned());
        }
        if !request.include_domains.is_empty() {
            body["include_domains"] = json!(request.include_domains);
        }
        if !request.exclude_domains.is_empty() {
            body["exclude_domains"] = json!(request.exclude_domains);
        }
        if let Some(safe) = request.safe_search {
            body["safe_search"] = Value::Bool(safe);
        }
        if let Some(name) = request.country.as_deref().and_then(country_name) {
            body["country"] = Value::String(name.to_owned());
        }
        if let Some(language) = &request.language {
            body["language"] = Value::String(language.clone());
        }
        let outgoing = post_json(SEARCH_URL, &self.key, &body, QUERY_TIMEOUT)?;
        let answer = self
            .transport
            .send(outgoing, MAX_QUERY_RESPONSE_BYTES)
            .await?;
        if let Some(error) = answer.error() {
            return Err(error.into());
        }
        let value = answer.json()?;
        let answer = object(&value)?;
        let results = answer
            .get("results")
            .and_then(Value::as_array)
            .ok_or(ProviderError::InvalidResponse)?
            .iter()
            .filter_map(Value::as_object)
            .filter_map(|result| {
                let url = text(result, "url").filter(|url| web_url(url))?;
                Some(SearchResult {
                    title: text(result, "title").unwrap_or_default(),
                    source: host_of(&url),
                    snippet: text(result, "content").unwrap_or_default(),
                    published_at: text(result, "published_date"),
                    score: result
                        .get("score")
                        .and_then(Value::as_f64)
                        .map(|score| score.clamp(0.0, 1.0)),
                    kind: if request.topic == Some(Topic::News) {
                        "news"
                    } else {
                        "web"
                    },
                    extras: Map::new(),
                    url,
                })
            })
            .take(request.max_results as usize)
            .collect();
        Ok(SearchResponse {
            results,
            notice: None,
            units: Units::credits(reported_credits(answer, 1)),
        })
    }
}

#[async_trait]
impl FetchProvider for Tavily {
    fn estimate(&self) -> Units {
        Units::credits(1)
    }

    async fn fetch(&self, request: &FetchRequest) -> Result<FetchResult, ProviderFailure> {
        let body = json!({
            "urls": [request.url.as_str()],
            "format": request.format.as_str(),
            "extract_depth": "basic",
            "include_usage": true,
        });
        let outgoing = post_json(EXTRACT_URL, &self.key, &body, FETCH_TIMEOUT)?;
        let answer = self
            .transport
            .send(outgoing, MAX_FETCH_RESPONSE_BYTES)
            .await?;
        if let Some(error) = answer.error() {
            return Err(error.into());
        }
        let value = answer.json()?;
        let answer = object(&value)?;
        // Tavily answers 200 with the URL in `failed_results`: still read.
        let first = answer
            .get("results")
            .and_then(Value::as_array)
            .and_then(|results| results.first())
            .and_then(Value::as_object);
        let Some(first) = first else {
            let failed = answer
                .get("failed_results")
                .and_then(Value::as_array)
                .is_some_and(|failed| !failed.is_empty());
            return Err(if failed {
                ProviderError::NotFound
            } else {
                ProviderError::InvalidResponse
            }
            .into());
        };
        let content = first
            .get("raw_content")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned();
        Ok(FetchResult {
            url: request.url.to_string(),
            final_url: text(first, "url").unwrap_or_else(|| request.url.to_string()),
            status: 200,
            content_type: None,
            title: None,
            bytes: content.len(),
            content,
            format: match request.format {
                FetchFormat::Markdown => "markdown",
                FetchFormat::Text => "text",
            },
            truncated: false,
            units: Units::credits(reported_credits(answer, 1)),
        })
    }
}

#[async_trait]
impl CrawlProvider for Tavily {
    fn estimate(&self, request: &SiteRequest) -> Units {
        Units::credits(crawl_credits(
            request.limit,
            request.instructions.is_some(),
            false,
        ))
    }

    async fn crawl(&self, request: &SiteRequest) -> Result<CrawlResponse, ProviderFailure> {
        let mut body = site_body(
            request.url.as_str(),
            request.instructions.as_deref(),
            request.max_depth,
            request.limit,
            &request.include_domains,
            &request.exclude_domains,
        );
        body["extract_depth"] = Value::String("basic".to_owned());
        body["format"] = Value::String("markdown".to_owned());
        let answer = self
            .post(
                CRAWL_URL,
                &body,
                Duration::from_secs(SITE_TIMEOUT_SECS) + HTTP_GRACE,
                MAX_FETCH_RESPONSE_BYTES,
            )
            .await?;
        let pages = answer
            .get("results")
            .and_then(Value::as_array)
            .ok_or(ProviderError::InvalidResponse)?
            .iter()
            .filter_map(Value::as_object)
            .filter_map(|page| {
                let url = text(page, "url").filter(|url| web_url(url))?;
                Some(CrawlPage {
                    content: page
                        .get("raw_content")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_owned(),
                    url,
                })
            })
            .take(request.limit as usize)
            .collect();
        let estimate = CrawlProvider::estimate(self, request).credits;
        Ok(CrawlResponse {
            pages,
            units: Units::credits(charged_credits(&answer, estimate)),
        })
    }
}

#[async_trait]
impl MapProvider for Tavily {
    fn honours_depth(&self) -> bool {
        true
    }

    fn estimate(&self, request: &SiteRequest) -> Units {
        Units::credits(map_credits(request.limit, request.instructions.is_some()))
    }

    async fn map(&self, request: &SiteRequest) -> Result<MapResponse, ProviderFailure> {
        let body = site_body(
            request.url.as_str(),
            request.instructions.as_deref(),
            request.max_depth,
            request.limit,
            &request.include_domains,
            &request.exclude_domains,
        );
        let answer = self
            .post(
                MAP_URL,
                &body,
                Duration::from_secs(SITE_TIMEOUT_SECS) + HTTP_GRACE,
                MAX_QUERY_RESPONSE_BYTES,
            )
            .await?;
        let urls = answer
            .get("results")
            .and_then(Value::as_array)
            .ok_or(ProviderError::InvalidResponse)?
            .iter()
            .filter_map(Value::as_str)
            .filter(|url| web_url(url))
            .map(str::to_owned)
            .take(request.limit as usize)
            .collect();
        let estimate = MapProvider::estimate(self, request).credits;
        Ok(MapResponse {
            urls,
            units: Units::credits(charged_credits(&answer, estimate)),
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn credits_are_what_tavily_reports_else_the_estimate() {
        let usage = |credits: Value| {
            json!({"usage": {"credits": credits}})
                .as_object()
                .cloned()
                .expect("object")
        };
        assert_eq!(charged_credits(&usage(json!(3)), 1), 3);
        assert_eq!(
            charged_credits(&usage(json!(0.2)), 1),
            1,
            "fractions are charged whole"
        );
        assert_eq!(
            charged_credits(&usage(json!(0)), 2),
            2,
            "a zero for a paid call is the estimate"
        );
        assert_eq!(charged_credits(&usage(json!(0)), 0), 0);
        assert_eq!(charged_credits(&Map::new(), 4), 4, "no usage: the estimate");
    }

    #[test]
    fn a_reported_zero_stays_zero_and_a_missing_usage_takes_the_fallback() {
        let usage = |credits: Value| {
            json!({"usage": {"credits": credits}})
                .as_object()
                .cloned()
                .expect("object")
        };
        // Five reads, reported 0, 0, 0, 0, 1: one credit, as Tavily bills it.
        let billed: u64 = [0, 0, 0, 0, 1]
            .into_iter()
            .map(|reported| reported_credits(&usage(json!(reported)), 1))
            .sum();
        assert_eq!(billed, 1);
        assert_eq!(
            reported_credits(&Map::new(), 1),
            1,
            "no usage: the fallback"
        );
        assert_eq!(reported_credits(&usage(json!(2)), 1), 2);
    }

    #[test]
    fn countries_map_to_tavilys_names_once_each() {
        assert_eq!(country_name("DE"), Some("germany"));
        assert_eq!(country_name("gb"), Some("united kingdom"));
        assert_eq!(country_name("BA"), Some("bosnia and herzegovina"));
        assert_eq!(country_name("XX"), None);
        let mut codes: Vec<_> = COUNTRIES.iter().map(|(code, _)| *code).collect();
        let mut names: Vec<_> = COUNTRIES.iter().map(|(_, name)| *name).collect();
        let total = codes.len();
        codes.sort_unstable();
        codes.dedup();
        names.sort_unstable();
        names.dedup();
        assert_eq!((codes.len(), names.len()), (total, total));
        assert!(
            COUNTRIES
                .iter()
                .all(|(code, _)| code.len() == 2 && code.bytes().all(|b| b.is_ascii_uppercase()))
        );
    }
}
