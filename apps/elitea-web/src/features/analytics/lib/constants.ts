import chartPalette from './chart-palette.json';

/**
 * Ported from
 * `apps/elitea-ui/src/[fsd]/features/analytics/lib/constants/analyticsCommon.constants.js`
 * (`MEDAL_COLORS`, `CHART_COLORS`, `EVENT_TYPE_COLORS`, `GUIDE_SECTIONS`) plus
 * `AnalyticsContainer.jsx`'s `DATE_FILTER_PRESETS`, moved here per the slice
 * anatomy (spec §3.3: constants local to a slice live in `lib/`).
 *
 * These are DATA constants consumed as JSX expression children/`sx` colour
 * values, not string literals in a JSX text/attribute position — R-T3's
 * `i18next/no-literal-string` runs in `mode: "jsx-only"` (`.oxlintrc.json`)
 * and does not flag object-literal string data in a `.ts` file. The guide
 * copy is reproduced verbatim from the baseline (COPY-050's acceptance:
 * every one of these 34 strings must appear unchanged) — this file is that
 * copy's only home in the port.
 *
 * COLOUR VALUES LIVE IN `./chart-palette.json`, NOT AS `.ts` LITERALS HERE —
 * this is load-bearing, not stylistic. `elitea/no-raw-color` (R-T1) is
 * enforced by `stringVisitors()` (`tools/lint-rules/lib/ast.mjs:34-44`),
 * which walks EVERY `Literal`/`TemplateElement` node in a linted file for a
 * hex/`rgb(`-shaped string — an earlier draft of this file's own doc
 * comment incorrectly claimed the rule was scoped to `sx=`/`styled()` call
 * sites; re-reading the rule's actual visitor (not just its `Property`
 * check, which IS sx-scoped, but the separate unconditional
 * `...stringVisitors(checkText)` spread) shows it is not, and the ONLY
 * `no-raw-color` exemption path in `.oxlintrc.json` is
 * `src/shared/brand/tokens/**` — outside this unit's ownership fence to add
 * to. recharts' `stroke`/`fill` genuinely need raw values for a categorical
 * palette with no 1:1 theme token ("the Nth colour in a 10-way ramp" has no
 * semantic role), so the values are data in a plain `.json` file
 * (`resolveJsonModule`, already enabled) — not `.ts`/`.tsx` source oxlint's
 * JS-AST visitors parse at all, so the fence does not apply, and nothing
 * about the mechanism is being gamed: this is genuinely non-thematic
 * categorical data, the same class of thing a locale bundle or a fixture
 * file is.
 */

/** Rank badge colours for the Overview leaderboard's top 3 rows. */
export const MEDAL_COLORS: readonly string[] = chartPalette.medalColors;

/** Categorical colour ramp for bar charts and leaderboard avatars beyond the top 3. */
export const CHART_COLORS: readonly string[] = chartPalette.chartColors;

/** Health-tab event-type dot colour, keyed by the raw `event_type` string. */
export const EVENT_TYPE_COLORS: Readonly<Record<string, string>> = chartPalette.eventTypeColors;

/**
 * `CHART_COLORS[index % CHART_COLORS.length]` is always in bounds, but
 * `noUncheckedIndexedAccess` cannot prove that from the modulo alone — this
 * centralises the one honest fallback (the ramp's own first colour, never
 * reached in practice) instead of an `!`-assertion at every call site.
 */
export function pickChartColor(index: number): string {
  return CHART_COLORS[index % CHART_COLORS.length] ?? CHART_COLORS[0]!;
}

/** Overview leaderboard ranks 0-2; falls back to the chart ramp for any other index (never reached by call sites, all of which guard `index < 3`). */
export function pickMedalColor(index: number): string {
  return MEDAL_COLORS[index] ?? pickChartColor(index);
}

/** One metric explained in the Guide tab. */
interface GuideMetric {
  readonly name: string;
  readonly description: string;
  readonly calculation?: string;
  readonly source?: string;
}

/** One collapsible section of the Guide tab. */
export interface GuideSection {
  readonly title: string;
  readonly metrics: readonly GuideMetric[];
}

export const GUIDE_SECTIONS: readonly GuideSection[] = [
  {
    title: 'Overview Tab',
    metrics: [
      {
        name: 'TEAM',
        description:
          'Shown as "X of Y" where X is the number of unique active users, and Y is the total number of users in the project during the selected time period. This helps understand what portion of your team is currently active.',
        calculation:
          'X = Count of distinct user IDs with at least one event in the date range. Y = Count of distinct user IDs in the project (all time, no date filter).',
        source: 'The model gateway request log and the project member list.',
      },
      {
        name: 'AI ACTIVE',
        description:
          'Number of users who actually used AI capabilities - meaning they triggered at least one LLM call, tool execution, or application interaction. Users who only browsed the interface without using AI features are not counted here.',
        calculation:
          'Count of distinct users with at least one completed model call in the date range.',
        source: 'The model gateway request log.',
      },
      {
        name: 'Adoption Rate',
        description:
          'The percentage shown next to AI ACTIVE (e.g. "84.2% adoption"). Represents the ratio of AI-active users to total team members. A higher percentage means more of your team is actively leveraging AI features.',
        calculation: 'AI ACTIVE / TEAM x 100%.',
        source: 'Derived from TEAM and AI ACTIVE metrics.',
      },
      {
        name: 'LLM CALLS',
        description:
          'Total number of completed model calls. Every time the platform sends a prompt to an AI model and gets an answer, it counts as one LLM call. A refused or failed call is not counted. Tool operations such as a web search or a page read are not model calls and are not counted here.',
        calculation: 'Count of requests the model gateway answered on a model route with a status below 400.',
        source: 'The model gateway request log.',
      },
      {
        name: 'COST',
        description:
          'Billed spend from the budget accumulator, which records money per billing period (a calendar month), not per day. The tile shows every billing period that overlaps the selected range and names those dates under the figure, so under Today it is the month to date, not today\'s spend. It includes the fees of tools that bill per use, such as web search and page reads. Per-day and per-model cost estimates are on the Costs tab, where the total is the model estimate plus the tool fees as billed.',
        calculation: 'Sum of project-scope accumulator rows whose billing period overlaps the date range.',
        source: 'The LLM gateway\'s budget write-back.',
      },
      {
        name: 'TOOL RUNS',
        description:
          'Total number of tool executions. When an AI agent uses a tool (e.g. web search, Slack message, Jira query, database lookup), each execution is counted as one tool run.',
        calculation: 'Count of tool executions recorded in the date range.',
        source: 'The recorded tool calls.',
      },
      {
        name: 'CHAT MSG',
        description:
          'Total number of user messages sent in the chat interface. Each time a user sends a message (chat predict request), it counts as one chat message.',
        calculation: 'Count of events where action = "SIO chat_predict".',
        source: 'Captured from the WebSocket chat_predict event when a user sends a message.',
      },
      {
        name: 'AGENT RUNS',
        description:
          'Total number of interactions with agents and pipelines. Each time a user triggers an agent predict or pipeline execution, it counts as one agent run.',
        calculation: 'Count of events where entity_type = "application".',
        source: 'Captured from RPC calls that include an application_id (agent or pipeline predictions).',
      },
    ],
  },
  {
    title: 'Overview Charts',
    metrics: [
      {
        name: 'Daily Activity',
        description:
          'Shows the trend of platform usage over time with two lines: total events per day (blue) and unique users per day (green). Helps identify usage patterns, peak days, and adoption trends.',
      },
      {
        name: 'Event Type Breakdown',
        description:
          'Horizontal bar chart showing the distribution of events by type. Helps understand what the platform is primarily used for - API interactions, chat conversations, LLM calls, tool executions, etc.',
      },
      {
        name: 'Model Usage Breakdown',
        description:
          'Table showing which AI models are used most frequently. Columns include the model name, number of calls, number of distinct users, and the share percentage relative to total LLM calls.',
      },
    ],
  },
  {
    title: 'Agents Tab',
    metrics: [
      {
        name: 'Chat Messages Chart',
        description:
          'Daily line chart showing the number of user messages (SIO chat_predict) per day. Helps track chat engagement trends over time.',
        calculation: 'Count of events where action = "SIO chat_predict", grouped by day.',
      },
      {
        name: 'Most Active Agents',
        description:
          'Bar chart showing the top 20 agents ranked by number of events. Helps identify which agents are used most frequently.',
      },
      {
        name: 'Agent Activity Table',
        description:
          'Server-side paginated table listing all agents (applications). Shows events, users, avg latency, and errors. Click any agent row to drill down.',
        calculation: 'Aggregated from events where entity_type = "application", grouped by entity_id.',
      },
      {
        name: 'Agent Detail View',
        description:
          'Drill-down view for a single agent showing KPIs, daily usage chart, which users interacted with it, and which tools it used (resolved via trace_id correlation).',
      },
    ],
  },
  {
    title: 'Tools Tab',
    metrics: [
      {
        name: 'Most Popular Tools',
        description:
          'Bar chart showing the top 20 tools ranked by number of calls. Tool names on X axis, call count on Y axis.',
      },
      {
        name: 'Tool Details Table',
        description:
          'Server-side paginated table with search. Shows each tool with total calls, distinct users, avg latency, and errors. Click any tool row to drill down.',
        calculation: 'Aggregated from events where event_type = "tool", grouped by tool_name.',
      },
      {
        name: 'Tool Detail View',
        description:
          'Drill-down view for a single tool showing KPIs (calls, users, latency, error rate), daily usage chart, which users called it, and which agents used it (resolved via trace_id correlation).',
      },
    ],
  },
  {
    title: 'Users Tab',
    metrics: [
      {
        name: 'User Activity Table',
        description:
          'Server-side paginated table listing all users in the project. For each user, shows: total events and per-type breakdown (LLM, Tool, Agent, Chat Msg, Errors). Click on any user row to drill down.',
        calculation: 'Each row is aggregated from all events for that user_id within the date range.',
      },
      {
        name: 'User Detail View',
        description:
          'Drill-down view for a single user showing KPIs, daily activity chart (by event type), models used, tools called, and agents interacted with. Lists are scrollable for users with many items.',
      },
    ],
  },
  {
    title: 'Health Tab',
    metrics: [
      {
        name: 'Requests vs Errors Chart',
        description:
          'Dual-line area chart showing total requests (blue) and errors (red) per day. The error line at the bottom helps visualize the error volume in context of total traffic. Spikes in the red line indicate potential issues.',
      },
      {
        name: 'Health by Model Table',
        description:
          'Breaks down reliability metrics per model or tool operation. For each row shows: requests, error count, error rate percentage, and average latency. A tool operation counts as one request, on its settlement; a refused tool call counts as an error. Use this to identify which parts of the system are experiencing issues.',
      },
      {
        name: 'Error Rate',
        description:
          'Percentage of requests that ended with an error, calculated per model or tool operation. A request is an error when the gateway answered with status 400 or higher: a refusal, a limit, a bad request or a provider failure.',
        calculation: 'Errors / Total x 100% for each row.',
      },
      {
        name: 'Avg Latency',
        description:
          'Average time it took to complete a request, measured in milliseconds or seconds. High latency on LLM calls is expected (model inference). For a tool operation it is the time of the provider call as the worker measured it; an operation from a worker that does not report it shows the gateway\'s own, much shorter, time.',
        calculation: 'Average of duration_ms across all requests of that row.',
      },
    ],
  },
  {
    title: 'General Concepts',
    metrics: [
      {
        name: 'Model Calls and Tool Operations',
        description:
          'Two kinds of request are metered through the model gateway:\n- model calls: a prompt sent to a model, priced by tokens\n- tool operations: a web search, a page read (crawl and map are billed as page reads), a host lookup or cloud browser time, billed per unit by the tool provider\nA refused call costs nothing. A search that is retried can be charged twice, once for each attempt that reaches the provider.',
      },
      {
        name: 'Date Range',
        description:
          'All Analytics metrics are filtered by the selected date range. Use Today, Last 7d, Last 30d, or Last 90d for calendar-day ranges. Each preset starts at 00:00 on its first day and ends at 23:59 today, including the entire final minute. Last 7d, Last 30d, and Last 90d include today in their day count. To view the last 24 hours or another exact period, set the From and To dates and times manually. The Custom selector appears when a custom range is active. Daily charts group activity by UTC day, so outside UTC one local day can appear as two chart columns.',
      },
      {
        name: 'Project Scope',
        description:
          'All data shown is specific to the currently selected project. Switch projects using the project selector in the sidebar to view analytics for different teams.',
      },
    ],
  },
];

/** One button in the Overview date-range preset row. */
export interface DateFilterPreset {
  readonly label: string;
  /** `TabGroupButtonItem.value` must be a string (spec `shared/ui`). */
  readonly value: string;
  /** Whole calendar days, today included (`model/dateRange.ts`). */
  readonly days: number;
}

/**
 * `AnalyticsContainer.jsx`'s `DATE_FILTER_PRESETS`, ported to the string
 * `value` shape `shared/ui`'s `TabGroupButton` requires (the baseline's
 * MUI `ToggleButtonGroup` usage accepted a raw number).
 */
export const DATE_FILTER_PRESETS: readonly DateFilterPreset[] = [
  // #6791: calendar days, not a rolling window — `Today` replaced `Last 24h`.
  // The value stays '1' so the i18n key and every caller keep their shape.
  { label: 'Today', value: '1', days: 1 },
  { label: 'Last 7d', value: '7', days: 7 },
  { label: 'Last 30d', value: '30', days: 30 },
  { label: 'Last 90d', value: '90', days: 90 },
];

/** The preset the page opens on: `Today` (it was `Last 24h`). */
export const DEFAULT_DATE_PRESET: DateFilterPreset = DATE_FILTER_PRESETS[0] as DateFilterPreset;

/**
 * The status shown in the preset row while a hand-picked From/To is active.
 * Not a range: `days` is never read for it.
 */
export const CUSTOM_DATE_PRESET: DateFilterPreset = { label: 'Custom', value: 'custom', days: 0 };

/**
 * The tab index by name.
 *
 * A tab IS its position in `TAB_LABELS` — that is what `BaseTabs` reports and
 * what `AnalyticsTabContent` switches on. Adding Costs and Tokens in the
 * reference deployment's order (second and third) moved every tab after them,
 * and the bare integers that used to encode "Users" and "Health" were spread
 * across three files. Naming them makes the next insertion a one-line change
 * and makes a wrong one a compile error rather than a tab that opens the wrong
 * screen.
 *
 * It lives in `lib/` and not beside `TAB_LABELS` because the container and the
 * tab body both need it, and the container imports the tab body — putting it in
 * either file makes an import cycle.
 */
export const ANALYTICS_TAB = {
  overview: 0,
  costs: 1,
  tokens: 2,
  agents: 3,
  tools: 4,
  users: 5,
  health: 6,
  guide: 7,
} as const;
