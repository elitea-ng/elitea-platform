package admin

// Texts of the Configuration forms, in one place (issue 4788).
//
// Rules, enforced by config_form_texts_test.go: a field label is two to four
// words and does not repeat the section title; help is one or two short
// sentences that say what the setting does for people; no code words, key
// syntax or history. A fact an operator needs that does not fit beside the
// field belongs on the docs page "Features and configuration".
//
// A section with more than five fields gives each field a group, which the
// page shows as a small title above the fields that belong together.
//
// Server texts are English only. The web shows them as the server sends them.

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"

type formFieldText struct {
	title       string
	description string
	group       string
}

type formSectionText struct {
	title       string
	description string
	fields      map[string]formFieldText
}

var formTexts = map[string]formSectionText{
	"agent_lifecycle": {
		title:       "Agent lifecycle",
		description: "What each risk tier needs before an agent release is published, and how often it is certified again. A tier can go above these minimums, never below.",
		fields: map[string]formFieldText{
			"low_approvals":                     {title: "Low: approvals", description: "People other than the author who must approve a release. 0 to 5.", group: "Low risk tier"},
			"low_governance_approvals":          {title: "Low: governance approvals", description: "How many of those must hold the governance role. 0 to 5.", group: "Low risk tier"},
			"low_recertify_days":                {title: "Low: recertify days", description: "Days until the release must be certified again. 0 sets no deadline. Up to 1095.", group: "Low risk tier"},
			"low_attestations":                  {title: "Low: attestations", description: "Attestation kinds a release needs, valid and not revoked.", group: "Low risk tier"},
			"medium_approvals":                  {title: "Medium: approvals", description: "People other than the author who must approve a release. 1 to 5.", group: "Medium risk tier"},
			"medium_governance_approvals":       {title: "Medium: governance approvals", description: "How many of those must hold the governance role. 0 to 5.", group: "Medium risk tier"},
			"medium_recertify_days":             {title: "Medium: recertify days", description: "Days until the release must be certified again. 0 sets no deadline. Up to 1095.", group: "Medium risk tier"},
			"medium_attestations":               {title: "Medium: attestations", description: "Attestation kinds a release needs, valid and not revoked.", group: "Medium risk tier"},
			"high_approvals":                    {title: "High: approvals", description: "People other than the author who must approve a release. 1 to 5.", group: "High risk tier"},
			"high_governance_approvals":         {title: "High: governance approvals", description: "How many of those must hold the governance role. 1 to 5.", group: "High risk tier"},
			"high_recertify_days":               {title: "High: recertify days", description: "Days until the release must be certified again. 0 sets no deadline. Up to 1095.", group: "High risk tier"},
			"high_attestations":                 {title: "High: attestations", description: "Attestation kinds a release needs, valid and not revoked.", group: "High risk tier"},
			"critical_approvals":                {title: "Critical: approvals", description: "People other than the author who must approve a release. 2 to 5.", group: "Critical risk tier"},
			"critical_governance_approvals":     {title: "Critical: governance approvals", description: "How many of those must hold the governance role. 1 to 5.", group: "Critical risk tier"},
			"critical_recertify_days":           {title: "Critical: recertify days", description: "Days until the release must be certified again. 0 sets no deadline. Up to 1095.", group: "Critical risk tier"},
			"critical_attestations":             {title: "Critical: attestations", description: "Attestation kinds a release needs, valid and not revoked.", group: "Critical risk tier"},
			"lapse_action":                      {title: "When it lapses", description: "Warn shows the lapse and lets the agent run. Suspend stops every run until it is certified again.", group: "Other rules"},
			"memory_auto_max_tier":              {title: "Automatic memory up to", description: "An agent above this tier cannot save notes to memory automatically.", group: "Other rules"},
			"marketplace_personal_self_approve": {title: "Self-approve hires", description: "In a personal project, the person approves their own marketplace hire. Off needs a shared project.", group: "Other rules"},
		},
	},
	"agent_monitoring": {
		title:       "Agent monitoring",
		description: "Scores agent answers from stored chats. It is off until you turn it on, and each project then agrees for itself.",
		fields: map[string]formFieldText{
			"chat_history_enabled":                 {title: "Score from chat history", description: "Turning it off stops all scoring and withdraws every project's consent. Turning it on does not bring the consent back.", group: "Switch"},
			"lookback_days":                        {title: "Look-back days", description: "Only turns from the last days are scored. 1 to 90.", group: "Which chats are scored"},
			"max_turns_per_agent":                  {title: "Turns per agent", description: "The most turns judged for one agent in one run. 3 to 200.", group: "Which chats are scored"},
			"max_turns_per_conversation":           {title: "Turns per conversation", description: "Keeps one long conversation from dominating a run. 1 to 10.", group: "Which chats are scored"},
			"max_user_share_percent":               {title: "One user's share (%)", description: "The most one user's turns may take of a run. 10 to 50.", group: "Which chats are scored"},
			"min_turns":                            {title: "Fewest turns", description: "An agent with fewer turns is not evaluated. 1 to 200.", group: "Which chats are scored"},
			"max_judged_turns_per_project_per_day": {title: "Judged turns per day", description: "The most turns judged for one project in a day. This caps the spend. 50 to 5000.", group: "Limits for a project"},
			"max_analyses_per_project_per_day":     {title: "Analyses per day", description: "The most Analyze with AI runs for one project in a day. 1 to 100.", group: "Limits for a project"},
			"max_watched_agents":                   {title: "Watched agents", description: "The most agents one project can watch. 1 to 25.", group: "Limits for a project"},
			"reevaluate_days":                      {title: "Score again after", description: "A watched agent is scored again after this many days. A project can only raise it. 1 to 30.", group: "Limits for a project"},
			"health_probes":                        {title: "Health check prompts", description: "The prompts an agent without a dataset is tested with. Empty uses the four built-in ones.", group: "Health checks"},
		},
	},
	"agent_publishing": {
		title:       "Agent publishing",
		description: "Who may publish agents, and into which categories.",
		fields: map[string]formFieldText{
			"is_publish_blocked":            {title: "Block publishing", description: "Nobody can publish agents, except from the projects listed below."},
			"publish_whitelist_project_ids": {title: "Allowed projects", description: "Projects that may still publish while publishing is blocked. Empty blocks every project."},
			"agent_categories":              {title: "Extra categories", description: "Categories offered next to the built-in ones. The built-in ones cannot be removed."},
			"publish_validation_rules":      {title: "Validation rules", description: "Your own criteria for the AI check before an agent is published."},
		},
	},
	"agentic_administration": {
		title:       "Agentic administration",
		description: "Administering this deployment through an MCP client or the assistant. Everything is off until a global administrator turns it on.",
		fields: map[string]formFieldText{
			"enabled":                      {title: "Enable", description: "Off hides the administration endpoint and the assistant. Turning it on is recorded as a widening.", group: "Switches"},
			"writes_enabled":               {title: "Allow plans", description: "Off gives read tools only. On lets clients prepare plans that a person applies, a critical change.", group: "Switches"},
			"assistant_enabled":            {title: "Assistant panel", description: "The assistant in the console. It needs agentic administration on.", group: "Switches"},
			"critical_in_client":           {title: "Apply critical plans", description: "Off applies critical plans in the console only. It needs plans allowed, and is a critical change.", group: "Switches"},
			"personal_data_external":       {title: "Personal data to external", description: "Lets external clients, and an external assistant model, call reads that return personal data.", group: "Assistant model"},
			"assistant_model":              {title: "Model", description: "The model the assistant uses. Empty uses the default model.", group: "Assistant model"},
			"assistant_model_internal":     {title: "Model is internal", description: "Say the model runs inside this deployment. It is never detected, and marking an external model internal sends personal data out.", group: "Assistant model"},
			"rate_limit_plans_per_hour":    {title: "Plans per hour", description: "The most plans one person's client may prepare. 1 to 120, default 30. Raising it is a dangerous change.", group: "Limits"},
			"rate_limit_applies_per_hour":  {title: "Applies per hour", description: "The most plans one person may apply. 1 to 40, default 10. Raising it is a dangerous change.", group: "Limits"},
			"rate_limit_reads_per_hour":    {title: "Reads per hour", description: "The most reads one person's client may make. 1 to 2400, default 600. Raising it is a dangerous change.", group: "Limits"},
			"pending_plans_per_person":     {title: "Waiting plans per person", description: "The most plans one person may have waiting. 1 to 20, default 20.", group: "Limits"},
			"pending_plans_per_deployment": {title: "Waiting plans in total", description: "The most plans this deployment may have waiting. 1 to 500, default 500.", group: "Limits"},
		},
	},
	"agents": {
		description: "Ceilings on the tools of every agent. They can only narrow what an agent may do.",
		fields: map[string]formFieldText{
			"max_tool_limit":             {title: "Calls of one tool", description: "The most calls of any one tool in a turn. 0 sets no limit beyond the run limits. Up to 10000."},
			"unattended_tools_allowlist": {title: "Unattended write tools", description: "Tools that change something and may still run with nobody present. Empty allows none."},
			"subagents_max_depth":        {title: "Sub-agent depth", description: "How deep sub-agents may nest. 1 means a sub-agent cannot start another. Up to 6."},
		},
	},
	"ai_disclosure": {
		title:       "AI disclosure",
		description: "Outbound tools add a marker to the text they send outside the platform, such as a Jira comment or an e-mail. A project can change the text but not remove it.",
		fields: map[string]formFieldText{
			"marker_text":           {title: "Marker text", description: "Added at the end of what the tools send. Empty uses \"" + toolcategory.DefaultDisclosureMarkerText + "\"."},
			"opt_out_toolkit_types": {title: "Projects can opt out", description: "A project may turn the marker off for these toolkit types only. An empty list is recommended."},
		},
	},
	"analytics": {
		description: "The Analytics tab in project settings.",
		fields: map[string]formFieldText{
			"analytics_enabled": {title: "Show analytics", description: "Off hides the tab for everyone and refuses its data."},
		},
	},
	"approval_policy": {
		title:       "Approval policy",
		description: "Which tool calls need a person's approval, by the agent's risk tier. The default asks for delete, send and payment at high and critical.",
		fields: map[string]formFieldText{
			"low_approval_categories":       {title: "Low: needs approval", description: "Tool categories that stop and ask a person first, for agents of this tier. Undeclared tools count as write.", group: "Categories by tier"},
			"medium_approval_categories":    {title: "Medium: needs approval", description: "Tool categories that stop and ask a person first, for agents of this tier. Undeclared tools count as write.", group: "Categories by tier"},
			"high_approval_categories":      {title: "High: needs approval", description: "Tool categories that stop and ask a person first, for agents of this tier. Undeclared tools count as write.", group: "Categories by tier"},
			"critical_approval_categories":  {title: "Critical: needs approval", description: "Tool categories that stop and ask a person first, for agents of this tier. Undeclared tools count as write.", group: "Categories by tier"},
			"require_hitl_tiers":            {title: "Pipelines need a person", description: "Pipelines of these tiers must pass a human step before a tool that sends outside or pays. High and critical are recommended.", group: "Pipelines and chats"},
			"untrusted_read_then_act_tiers": {title: "Read, then act", description: "For these tiers, a delete, send or payment tool call asks for approval when it follows a tool result in the same turn. High and critical by default.", group: "Pipelines and chats"},
		},
	},
	"approvals": {
		description: "What happens when a step needs an approval and nobody is there, and the limits of long and webhook-started runs.",
		fields: map[string]formFieldText{
			"unattended_default":                   {title: "Default action", description: "What a schedule or trigger does when a step needs approval and nobody is there. The step can fail, be skipped, or wait with a notice to its owner.", group: "Unattended runs"},
			"unattended_wait_hours":                {title: "Wait for owner (hours)", description: "How long notify and wait waits before the run ends. 1 to 720.", group: "Unattended runs"},
			"unattended_grants":                    {title: "Allow unattended grants", description: "Lets a person answer limits and name sensitive tools before a run starts. Off refuses every grant.", group: "Unattended runs"},
			"unattended_withheld_categories":       {title: "Withheld categories", description: "A grant cannot name a tool in these categories. The default withholds payment.", group: "Unattended runs"},
			"run_brief":                            {title: "Brief and goal check", description: "A small model writes a brief and checks it before a long run ends. Each call costs a little.", group: "Unattended runs"},
			"chain_default_continuations":          {title: "Default continuations", description: "How many automatic continuations a chain gets when its grant names none. Default 20.", group: "Long chains"},
			"chain_max_continuations":              {title: "Most continuations", description: "The largest number a grant may name. Default 200.", group: "Long chains"},
			"chain_spend_multiplier":               {title: "Spend multiplier", description: "A chain's default spend limit is the run limit of the agent's tier times this. Default 10.", group: "Long chains"},
			"chain_max_spend_usd":                  {title: "Largest chain spend (USD)", description: "The most a grant may name. 0 sets no maximum.", group: "Long chains"},
			"chain_default_deadline_hours":         {title: "Default deadline (hours)", description: "How long a chain may run when its grant names no deadline. Default 12.", group: "Long chains"},
			"chain_max_deadline_hours":             {title: "Longest deadline (hours)", description: "The longest deadline a grant may name. Default 168.", group: "Long chains"},
			"external_waits":                       {title: "Allow waiting for CI", description: "A run can wait for a pull request's checks without holding a worker. Off refuses new waits.", group: "Waiting for CI"},
			"external_wait_max_minutes":            {title: "Longest wait (minutes)", description: "The longest a run may wait. Default 360, up to 2880.", group: "Waiting for CI"},
			"external_wait_default_minutes":        {title: "Default wait (minutes)", description: "How long a run waits when the tool names none. Default 180.", group: "Waiting for CI"},
			"external_wait_max_parked_per_project": {title: "Waits per project", description: "The most runs of one project that may wait at once. Default 25.", group: "Waiting for CI"},
			"external_wait_webhook_recheck":        {title: "Recheck on webhook", description: "A signed GitHub webhook may bring the next check of a waiting run forward. Off by default.", group: "Waiting for CI"},
			"webhook_max_in_flight":                {title: "Running per webhook", description: "The most runs of one webhook running at once. Default 4.", group: "Webhooks"},
			"webhook_max_in_flight_ceiling":        {title: "Running ceiling", description: "The largest value a webhook may set for running runs. Default 20.", group: "Webhooks"},
			"webhook_max_per_window":               {title: "Started per 10 minutes", description: "The most runs one webhook starts in 10 minutes. Default 30.", group: "Webhooks"},
			"webhook_max_per_window_ceiling":       {title: "Started ceiling", description: "The largest value a webhook may set for runs started in 10 minutes. Default 300.", group: "Webhooks"},
			"webhook_max_in_flight_per_project":    {title: "Running per project", description: "The most runs all webhooks of one project keep running together. Default 10.", group: "Webhooks"},
			"webhook_max_waiting_approval":         {title: "Waiting for approval", description: "The most runs of one webhook waiting for approval at once. Default 10.", group: "Webhooks"},
			"webhook_max_waiting_approval_ceiling": {title: "Waiting ceiling", description: "The largest value a webhook may set for waiting runs. Default 100.", group: "Webhooks"},
			"webhook_grants":                       {title: "Webhook grants", description: "Not allowed refuses every grant and ends existing ones. Projects may allow lets a project turn grants on for itself.", group: "Webhook grants"},
			"webhook_grant_max_runs_per_hour":      {title: "Grant runs per hour", description: "The most runs one grant lets start in an hour. Default 20.", group: "Webhook grants"},
			"webhook_grant_max_uses_per_day":       {title: "Grant uses per day", description: "The most uses of the named tools one grant allows in a day. Default 100.", group: "Webhook grants"},
			"webhook_grant_spend_multiplier":       {title: "Grant spend multiplier", description: "A grant's daily spend is the agent tier's run limit times this. Default 10.", group: "Webhook grants"},
			"webhook_grant_default_days":           {title: "Grant default days", description: "How long a grant lasts when its owner names no time. Default 30.", group: "Webhook grants"},
			"webhook_grant_max_days":               {title: "Grant longest days", description: "The longest a grant may last. Default 90.", group: "Webhook grants"},
		},
	},
	"auth": {
		description: "The identity providers people sign in with.",
	},
	"branding": {
		description: "Your organization's name, colours and type. Changes reach every user on their next page load, and empty fields keep the default.",
		fields: map[string]formFieldText{
			"product_name":       {title: "Product name", description: "Shown in the page title, on the sign-in page and in e-mail.", group: "Names and links"},
			"product_short_name": {title: "Short name", description: "Used where the full name does not fit.", group: "Names and links"},
			"product_tagline":    {title: "Tagline", description: "A short line under the name on the sign-in page.", group: "Names and links"},
			"docs_url":           {title: "Documentation link", description: "The web address the help links open.", group: "Names and links"},
			"support_url":        {title: "Support link", description: "The web address the support links open.", group: "Names and links"},
			"support_email":      {title: "Support e-mail", description: "The address used for contacting support and in e-mail footers.", group: "Names and links"},
			"sender_name":        {title: "E-mail sender", description: "The name outgoing e-mail comes from. Empty uses the product name.", group: "Names and links"},
			"brand_hue":          {title: "Brand colour", description: "A six-digit hex colour such as #1A73E8. Accents and tints are derived from it.", group: "Colours"},
			"brand_on_brand":     {title: "Text on brand colour", description: "A six-digit hex colour for text placed on the brand colour.", group: "Colours"},
			"scheme_tokens":      {title: "Colour overrides", description: "Fine-tuned colours for the light, dark and high-contrast schemes. They win over the brand colour.", group: "Colours"},
			"font_family":        {title: "Font", description: "The font list for text, such as \"Inter\", Arial, sans-serif.", group: "Type and shape"},
			"font_family_mono":   {title: "Code font", description: "The font list for code.", group: "Type and shape"},
			"font_faces":         {title: "Uploaded fonts", description: "Up to two uploaded WOFF2 fonts the app can use.", group: "Type and shape"},
			"base_size":          {title: "Base text size", description: "In pixels, 12 to 18. 0 keeps the default.", group: "Type and shape"},
			"scale":              {title: "Heading scale", description: "The step between heading sizes, 1.05 to 1.5. 0 keeps the default.", group: "Type and shape"},
			"radius_sm":          {title: "Small corners", description: "In pixels. 0 keeps the default.", group: "Type and shape"},
			"radius_md":          {title: "Medium corners", description: "In pixels. 0 keeps the default.", group: "Type and shape"},
			"radius_lg":          {title: "Large corners", description: "In pixels. 0 keeps the default.", group: "Type and shape"},
			"radius_pill":        {title: "Pill corners", description: "In pixels. 9999 gives a full pill. 0 keeps the default.", group: "Type and shape"},
			"density":            {title: "Density", description: "Comfortable or compact.", group: "Type and shape"},
			"logo_full":          {title: "Logo", description: "The path of the uploaded logo on this site.", group: "Images"},
			"logo_mark":          {title: "Small logo", description: "The path of the compact logo.", group: "Images"},
			"favicon":            {title: "Favicon", description: "The path of the browser tab icon.", group: "Images"},
			"login_art":          {title: "Sign-in image", description: "The path of the picture on the sign-in page.", group: "Images"},
			"logo_email":         {title: "E-mail logo", description: "The path of an uploaded PNG or WebP logo for e-mail.", group: "Images"},
		},
	},
	"break_glass": {
		description: "How long emergency access lasts and who must approve it. Values can be lowered, and raised only up to fixed ceilings.",
		fields: map[string]formFieldText{
			"approval_required":        {title: "Require approval", description: "A second person approves every request. Switching it off needs a super administrator and waits for the delay below.", group: "Approval"},
			"approval_off_delay_hours": {title: "Approval-off delay (hours)", description: "Switching approval off takes effect this long after the save. 1 to 168.", group: "Approval"},
			"refuse_form_admin":        {title: "Refuse password admin", description: "While single sign-on is on, a password session holds no administration rights. Turn it on only after a sealed credential exists.", group: "Approval"},
			"online_default_minutes":   {title: "Online default (minutes)", description: "The length of an online elevation when the request names none. 1 to 480.", group: "Duration"},
			"online_max_minutes":       {title: "Online longest (minutes)", description: "The longest an online elevation may ask for. 1 to 480.", group: "Duration"},
			"sealed_default_minutes":   {title: "Sealed default (minutes)", description: "The length of an elevation started with the sealed credential. 1 to 240.", group: "Duration"},
			"sealed_max_minutes":       {title: "Sealed longest (minutes)", description: "The longest the sealed credential may start. 1 to 240.", group: "Duration"},
			"request_lifetime_minutes": {title: "Request lifetime (minutes)", description: "A request nobody answers in this time expires. 1 to 1440.", group: "Review"},
			"review_hours_online":      {title: "Review online (hours)", description: "An online elevation not reviewed in this time is overdue. 1 to 720.", group: "Review"},
			"review_hours_sealed":      {title: "Review sealed (hours)", description: "A sealed elevation not reviewed in this time is overdue. 1 to 720.", group: "Review"},
			"reauthentication_minutes": {title: "Sign-in window (minutes)", description: "A start needs a sign-in within this time. It can be lowered, not raised. 1 to 15.", group: "Review"},
		},
	},
	"browser": {
		title:       "Cloud browser",
		description: "Limits for the cloud browser. A project turns it on in its own settings.",
		fields: map[string]formFieldText{
			"browser_egress":        {title: "Browser egress", description: "Only listed hosts keeps the browser to the allowed hosts and the project's browser domains. Any public host lifts that and must be chosen on purpose."},
			"max_run_seconds":       {title: "Seconds per run", description: "The most browser time one run may use. 0 is no limit."},
			"monthly_quota_seconds": {title: "Seconds per month", description: "The most browser time one project may use in a month. 0 is no quota."},
		},
	},
	"catalogue": {
		title:       "Connector catalogue",
		description: "Which toolkits and MCP servers projects may use. Governed runs always use approved only.",
		fields: map[string]formFieldText{
			"mode":                             {title: "Mode", description: "Everything the policy allows offers every toolkit the policy allows. Approved requests only limits a connector to the projects an approved request names."},
			"require_architecture_attestation": {title: "Require attestation", description: "A request is approved only while its project holds a valid architecture attestation of it."},
			"toolkit_target_scope":             {title: "Toolkit targets", description: "Required refuses to save a GitHub, Bitbucket, Azure DevOps or qTest toolkit that can write unless it lists its allowed targets."},
		},
	},
	"circuit_breaker": {
		title:       "Circuit breaker",
		description: "Stops an agent that misbehaves, by rule and risk tier. Every trip is audited and notifies the owners.",
		fields: map[string]formFieldText{
			"enabled":                               {title: "Turned on", description: "Every minute it checks each agent against the rules below. A tripped agent refuses new runs and its runs in flight are cancelled, until an administrator resumes it.", group: "Switch"},
			"error_rate_window_runs":                {title: "Window (runs)", description: "How many of an agent's latest runs the error rate reads. 5 to 200.", group: "Switch"},
			"storm_limit":                           {title: "Storm limit", description: "When more agents than this would trip in one pass, a shared cause is likely, so none is stopped and an alert is raised. 0 is no limit.", group: "Switch"},
			"low_error_rate_percent":                {title: "Low: error rate (%)", description: "Trips when more than this share of the window's runs failed. 0 turns the rule off.", group: "Low risk tier"},
			"low_spend_per_hour_usd":                {title: "Low: spend per hour", description: "Trips when spend in the last hour is over this amount in USD. 0 turns the rule off.", group: "Low risk tier"},
			"low_tool_failure_streak":               {title: "Low: failing tool streak", description: "Trips when one tool fails this many times in a row in one run. 0 turns the rule off.", group: "Low risk tier"},
			"low_runs_per_hour":                     {title: "Low: runs per hour", description: "Trips when more runs ended in the last hour. 0 turns the rule off.", group: "Low risk tier"},
			"low_guardrail_block_rate_percent":      {title: "Low: guardrail blocks (%)", description: "Trips when guardrails blocked more than this share of the window's runs. A trip is never resumed automatically. 0 turns the rule off.", group: "Low risk tier"},
			"low_resume_requires":                   {title: "Low: who resumes", description: "Any admin, a platform administrator, or two different platform administrators.", group: "Low risk tier"},
			"medium_error_rate_percent":             {title: "Medium: error rate (%)", description: "Trips when more than this share of the window's runs failed. 0 turns the rule off.", group: "Medium risk tier"},
			"medium_spend_per_hour_usd":             {title: "Medium: spend per hour", description: "Trips when spend in the last hour is over this amount in USD. 0 turns the rule off.", group: "Medium risk tier"},
			"medium_tool_failure_streak":            {title: "Medium: failing tool streak", description: "Trips when one tool fails this many times in a row in one run. 0 turns the rule off.", group: "Medium risk tier"},
			"medium_runs_per_hour":                  {title: "Medium: runs per hour", description: "Trips when more runs ended in the last hour. 0 turns the rule off.", group: "Medium risk tier"},
			"medium_guardrail_block_rate_percent":   {title: "Medium: guardrail blocks (%)", description: "Trips when guardrails blocked more than this share of the window's runs. A trip is never resumed automatically. 0 turns the rule off.", group: "Medium risk tier"},
			"medium_resume_requires":                {title: "Medium: who resumes", description: "Any admin, a platform administrator, or two different platform administrators.", group: "Medium risk tier"},
			"high_error_rate_percent":               {title: "High: error rate (%)", description: "Trips when more than this share of the window's runs failed. 0 turns the rule off.", group: "High risk tier"},
			"high_spend_per_hour_usd":               {title: "High: spend per hour", description: "Trips when spend in the last hour is over this amount in USD. 0 turns the rule off.", group: "High risk tier"},
			"high_tool_failure_streak":              {title: "High: failing tool streak", description: "Trips when one tool fails this many times in a row in one run. 0 turns the rule off.", group: "High risk tier"},
			"high_runs_per_hour":                    {title: "High: runs per hour", description: "Trips when more runs ended in the last hour. 0 turns the rule off.", group: "High risk tier"},
			"high_guardrail_block_rate_percent":     {title: "High: guardrail blocks (%)", description: "Trips when guardrails blocked more than this share of the window's runs. A trip is never resumed automatically. 0 turns the rule off.", group: "High risk tier"},
			"high_resume_requires":                  {title: "High: who resumes", description: "Any admin, a platform administrator, or two different platform administrators.", group: "High risk tier"},
			"critical_error_rate_percent":           {title: "Critical: error rate (%)", description: "Trips when more than this share of the window's runs failed. 0 turns the rule off.", group: "Critical risk tier"},
			"critical_spend_per_hour_usd":           {title: "Critical: spend per hour", description: "Trips when spend in the last hour is over this amount in USD. 0 turns the rule off.", group: "Critical risk tier"},
			"critical_tool_failure_streak":          {title: "Critical: failing tool streak", description: "Trips when one tool fails this many times in a row in one run. 0 turns the rule off.", group: "Critical risk tier"},
			"critical_runs_per_hour":                {title: "Critical: runs per hour", description: "Trips when more runs ended in the last hour. 0 turns the rule off.", group: "Critical risk tier"},
			"critical_guardrail_block_rate_percent": {title: "Critical: guardrail blocks (%)", description: "Trips when guardrails blocked more than this share of the window's runs. A trip is never resumed automatically. 0 turns the rule off.", group: "Critical risk tier"},
			"critical_resume_requires":              {title: "Critical: who resumes", description: "Any admin, a platform administrator, or two different platform administrators.", group: "Critical risk tier"},
		},
	},
	"client_telemetry": {
		title:       "Client telemetry",
		description: "Whether the apps may report errors to this deployment. Reports never carry conversation text.",
		fields: map[string]formFieldText{
			"web_policy":     {title: "Web app", description: "Not allowed sends nothing and Always on cannot be turned off. The two defaults let people change it."},
			"desktop_policy": {title: "Desktop app", description: "The same choices for the desktop app, which also covers the web pages it shows."},
			"mobile_policy":  {title: "Mobile app", description: "The same choices for the mobile app. A managed device takes its level from device management."},
			"default_level":  {title: "Level", description: "What an app reports when reporting is on: errors, or errors and performance."},
		},
	},
	"cloud_executor": {
		description: "Whether desktop threads can be sent to a cloud executor, and its limits. Projects can only narrow them.",
		fields: map[string]formFieldText{
			"enabled":                  {title: "Enable", description: "Lets people send a thread to the cloud from the desktop app.", group: "Switches"},
			"project_default_enabled":  {title: "Default for projects", description: "Whether a project that has not chosen has it on. A project can still change it.", group: "Switches"},
			"shell":                    {title: "Allow shell commands", description: "Whether cloud turns may run shell commands.", group: "Switches"},
			"network":                  {title: "Allow network", description: "Whether the cloud sandbox may reach the internet.", group: "Switches"},
			"network_allowlist":        {title: "Allowed hosts", description: "The hosts the sandbox may reach. Empty allows the public internet.", group: "Switches"},
			"pull_requests":            {title: "Allow pull requests", description: "Whether a cloud turn may push its changes and open a pull or merge request. The sandbox never sees the token.", group: "Pull requests"},
			"pull_request_approval":    {title: "Approve each request", description: "A person approves each push and request before it is made. A project can require it, but cannot waive it.", group: "Pull requests"},
			"history_full_allowed":     {title: "Allow full history", description: "Whether a send may carry the repository history, not only the current files.", group: "What a send carries"},
			"exclusions":               {title: "Excluded files", description: "Files a send never uploads, such as .env or *.pem. A project can add patterns but not remove these.", group: "What a send carries"},
			"allow_user_include":       {title: "Allow explicit include", description: "Whether a person may send a file that the exclusions match.", group: "What a send carries"},
			"env_harvest":              {title: "Allow environment variables", description: "Whether a person may send chosen environment variables. They are stored in the vault.", group: "What a send carries"},
			"env_deny":                 {title: "Denied variables", description: "Variable names that are never offered, such as SSH_*. A project can add names.", group: "What a send carries"},
			"env_allow":                {title: "Allowed variables", description: "When set, the only variable names that can be sent.", group: "What a send carries"},
			"max_segment_mb":           {title: "Largest upload (MB)", description: "The biggest bundle one send uploads.", group: "Size and storage"},
			"max_file_mb":              {title: "Largest file (MB)", description: "The biggest single file a send carries.", group: "Size and storage"},
			"max_files":                {title: "Most files", description: "The most files a send carries.", group: "Size and storage"},
			"max_unpacked_mb":          {title: "Largest tree (MB)", description: "The biggest working tree a send carries.", group: "Size and storage"},
			"max_project_workspace_gb": {title: "Storage per project (GB)", description: "What all cloud copies of one project may use. It does not count against the artifact quota.", group: "Size and storage"},
			"idle_retention_days":      {title: "Erase unused after (days)", description: "A cloud copy nobody used for this long is erased.", group: "Size and storage"},
			"return_grace_days":        {title: "Keep after return (days)", description: "How long a cloud copy is kept after the thread was taken back.", group: "Size and storage"},
		},
	},
	"code_packages": {
		title:       "Code packages",
		description: "Which outside packages a Code node may use. A change reaches new runs within seconds.",
		fields: map[string]formFieldText{
			"mode":             {title: "Mode", description: "Any public package allows every public package, Only listed packages allows only the packages below, Only from your mirrors takes packages from your own mirrors.", group: "Rules"},
			"allow":            {title: "Allowed packages", description: "Packages Code nodes may use, written as npm:lodash, jsr:@std/path, crates:serde or pypi:numpy. Add @ and a version to allow only that version.", group: "Rules"},
			"npm_registry":     {title: "npm mirror", description: "Mirror mode only. The address of your npm mirror, ending with /.", group: "Mirrors"},
			"jsr_registry":     {title: "JSR mirror", description: "Mirror mode only. The address of your JSR mirror, ending with /.", group: "Mirrors"},
			"crates_registry":  {title: "crates mirror", description: "Mirror mode only. The address of your crates mirror, ending with /.", group: "Mirrors"},
			"pyodide_registry": {title: "Pyodide mirror", description: "Mirror mode only. Python needs this and the PyPI mirror.", group: "Mirrors"},
			"pypi_registry":    {title: "PyPI mirror", description: "Mirror mode only. Python needs this and the Pyodide mirror.", group: "Mirrors"},
		},
	},
	"coding_clients": {
		description: "Coding clients that sign in to a project's MCP server or the model endpoint. Everything is off until a global administrator turns it on.",
		fields: map[string]formFieldText{
			"project_mcp_enabled":      {title: "Project MCP sign-in", description: "Lets coding clients sign in to a project's MCP server. Off ends those sessions at once, and turning it on is a widening.", group: "Sign-in"},
			"llm_enabled":              {title: "Model endpoint sign-in", description: "Lets coding clients sign in to the model endpoint, billed to the project the person picks. Off ends those sessions at once.", group: "Sign-in"},
			"project_mcp_issuer":       {title: "MCP issuer", description: "Whose sign-in the project MCP server accepts: this deployment's own, or the external issuer of governed inbound MCP.", group: "Sign-in"},
			"dynamic_registration":     {title: "Self-registration", description: "Whether clients may register themselves. It is stored, but the registration endpoint is not available yet.", group: "Sign-in"},
			"consent_max_age_minutes":  {title: "Recent sign-in needed", description: "How recently a person must have signed in to approve a client. 15 to 1440, default 480.", group: "Sign-in"},
			"project_mcp_idle_days":    {title: "MCP: idle days", description: "Days without use before a project MCP sign-in ends. 1 to 90, default 14.", group: "Session length"},
			"project_mcp_session_days": {title: "MCP: longest sign-in", description: "The longest a project MCP sign-in lasts, whatever its use. 1 to 90, default 30.", group: "Session length"},
			"llm_idle_days":            {title: "Model: idle days", description: "Days without use before a model endpoint sign-in ends. 1 to 90, default 14.", group: "Session length"},
			"llm_session_days":         {title: "Model: longest sign-in", description: "The longest a model endpoint sign-in lasts, whatever its use. 1 to 90, default 30.", group: "Session length"},
		},
	},
	"credential_review": {
		title:       "Credential review",
		description: "When a credential counts as stale, and what happens to it. Only personal tokens and use grants can be revoked.",
		fields: map[string]formFieldText{
			"stale_after_days":     {title: "Stale after (days)", description: "A credential not used for this long, or never used and this old, is stale. 1 to 3650."},
			"stale_action":         {title: "Stale credentials", description: "Flag lists it and tells its owner. Revoke also revokes a stale personal token or use grant."},
			"trimming_window_days": {title: "Unused access (days)", description: "Access an agent did not use for this long becomes a candidate for removal. 1 to 365."},
		},
	},
	"dedicated_banner": {
		description: "A notice shown to every user at the top of the app.",
		fields: map[string]formFieldText{
			"banner_enabled":     {title: "Show banner", description: "Shows the banner to every user."},
			"banner_dismissible": {title: "Dismissible", description: "People can close it. It stays closed until a new banner is set or they sign out."},
			"banner_icon":        {title: "Icon", description: "The icon next to the message."},
			"banner_style":       {title: "Style", description: "The look of the banner."},
			"banner_message":     {title: "Message", description: "The text of the banner. Markdown works, and an empty message shows nothing."},
		},
	},
	"default_secrets": {
		title:       "Default secrets",
		description: "Choose which secret names are treated as defaults, and whether project secrets need a list of allowed hosts.",
		fields: map[string]formFieldText{
			"default_secret_keys":       {title: "Default secret names", description: "Names that count as default secrets. The values stay in the project vault."},
			"ignore_default_secret_api": {title: "Restrict access", description: "Hides the default names and blocks changes to them through the API, unless the request carries the project secret header."},
			"require_secret_hosts":      {title: "Require allowed hosts", description: "When on, a reference to a project secret that has no list of allowed hosts is refused wherever the value is sent to a host. A secret that has a list is used only for the hosts on it, whatever this setting is."},
		},
	},
	"delegation": {
		description: "What an agent may hand to another agent. The other agent never gets more than both of them hold.",
		fields: map[string]formFieldText{
			"max_depth":               {title: "Longest chain", description: "How many agents deep a run may go. The first agent is 0. 1 to 16.", group: "Limits"},
			"mode":                    {title: "Mode", description: "Refuse stops a delegation that needs a missing grant. Allow and record lets it run and notes it, for a short migration window.", group: "Limits"},
			"principal_bound":         {title: "Bound by the person", description: "A delegated agent never exceeds what the person who started the run may use. Turn it off only while an older worker still runs.", group: "Grants"},
			"require_second_approver": {title: "Second approver", description: "Another person must approve a delegation grant. Governed runs always need one.", group: "Grants"},
		},
	},
	"email": {
		description: "The mail server that sends invitations and notices.",
	},
	"entitlement_export": {
		title:       "Entitlement export",
		description: "Which SCIM clients may read who holds which role, for access reviews.",
		fields: map[string]formFieldText{
			"scim_client_ids": {title: "Allowed SCIM clients", description: "Other clients keep their provisioning access but cannot read the export. Empty refuses every client."},
		},
	},
	"governance": {
		description: "Budgets, rate limits and routing rules for the model gateway.",
		fields: map[string]formFieldText{
			"budget_is_unlimited":         {title: "No spend limit", description: "Turn it on to ignore the budget fields below.", group: "Budget"},
			"budget_limit_usd":            {title: "Spend limit (USD)", description: "The most that can be spent in each period.", group: "Budget"},
			"budget_period":               {title: "Period", description: "How long the spend limit runs before it starts again.", group: "Budget"},
			"budget_soft_alert_pct":       {title: "Alert at (%)", description: "Send an alert when this share of the limit is used. 1 to 100.", group: "Budget"},
			"budget_nats_fail_mode":       {title: "When counting fails", description: "What the gateway does if it cannot count spend: degrade, allow all traffic, or block it.", group: "Budget"},
			"rate_limit_tokens_per_min":   {title: "Tokens per minute", description: "Empty means no limit.", group: "Rate limits"},
			"rate_limit_requests_per_min": {title: "Requests per minute", description: "Empty means no limit.", group: "Rate limits"},
			"rate_policy":                 {title: "Billing", description: "How usage counts: billed normally, recorded at zero cost, or left out of budgets.", group: "Rate limits"},
			"scope_providers":             {title: "Providers", description: "Providers this rule covers. Empty covers all.", group: "What a rule covers"},
			"scope_models":                {title: "Models", description: "Models this rule covers. Empty covers all.", group: "What a rule covers"},
			"scope_project_ids":           {title: "Projects", description: "Projects this rule covers. Empty covers all.", group: "What a rule covers"},
			"scope_agent_ids":             {title: "Throttled agents", description: "Rate limits only: each agent of the project above gets its own count. Up to 100.", group: "What a rule covers"},
			"scope_user_ids":              {title: "Throttled users", description: "Rate limits only: each user gets their own count. Up to 100.", group: "What a rule covers"},
			"mcp_allowlist":               {title: "Allowed MCP servers", description: "The MCP servers that may be used through the gateway. Empty allows all.", group: "Access and routing"},
			"egress_allowlist":            {title: "Allowed hosts", description: "Hosts a provider may be set to, such as host, host:port, *.domain or an address range. The first entry turns the limit on for every provider.", group: "Access and routing"},
			"routing_rules":               {title: "Routing rules", description: "Send requests to weighted targets by a rule. The weights of a rule add up to 1.", group: "Access and routing"},
			"validate_cel":                {title: "Check rule", description: "Check a rule without saving it.", group: "Access and routing"},
		},
	},
	"guardrails": {
		description: "Block toolkits and tools, and ask people before a risky tool runs.",
		fields: map[string]formFieldText{
			"blocked_toolkits":                  {title: "Blocked toolkits", description: "Toolkit types nobody can use. Existing toolkits of a blocked type stay visible so you can review and delete them, but they stop working."},
			"blocked_tools":                     {title: "Blocked tools", description: "Single tools that are blocked inside a toolkit that is otherwise allowed. Spelling and case do not matter."},
			"sensitive_tools":                   {title: "Tools that need approval", description: "The agent asks the person before each call of these tools. Use * as the toolkit to cover every toolkit."},
			"sensitive_action_company_name":     {title: "Organization name", description: "The name shown in the approval question. Empty shows \"Your organization\"."},
			"sensitive_action_message_template": {title: "Approval message", description: "The question people see; empty shows the default. Use {company_name}, {action_name}, {tool_name} and {toolkit_name} for the names."},
		},
	},
	"llm_proxy": {
		title:       "LLM gateway",
		description: "The model gateway: status, prices and the budget alert.",
	},
	"maintenance": {
		description: "Refuses the app to everyone without administration access and shows them a splash screen. Administrators can always turn it off here.",
		fields: map[string]formFieldText{
			"maintenance_enabled": {title: "Turned on", description: "Every request from a person without administration access is refused with the splash screen."},
			"maintenance_title":   {title: "Splash title", description: "The heading on the splash screen. Empty uses a default."},
			"maintenance_message": {title: "Splash message", description: "What is happening and when it ends. Markdown works, empty uses a default."},
			"maintenance_html":    {title: "Splash HTML", description: "Optional page body for a link or table. It replaces the message, and scripts, styles and frames are refused."},
		},
	},
	"markdown_images": {
		title:       "Markdown image hosts",
		description: "Which hosts the web and desktop apps load images from when an answer shows one. The mobile app never loads a remote image.",
		fields: map[string]formFieldText{
			"mode":  {title: "Mode", description: "Only listed hosts loads images from this deployment and the hosts below; Any host loads them from anywhere. Other images show as links."},
			"hosts": {title: "Allowed hosts", description: "Hosts to load images from, such as images.example.com or *.example.com. This deployment needs no entry."},
		},
	},
	"mcp_configuration": {
		title:       "MCP settings",
		description: "Turn MCP on or off for the whole platform.",
		fields: map[string]formFieldText{
			"mcp_enabled": {title: "Enable MCP", description: "Off hides every MCP entry point and refuses the MCP endpoints."},
			"mcp_in_menu": {title: "Show in menu", description: "Off hides MCP in the app but leaves the endpoints working."},
		},
	},
	"mcp_servers": {
		title:       "MCP servers",
		description: "The MCP servers every project can add from a ready-made list.",
	},
	"microsoft_apps": {
		description: "The Microsoft apps people sign in with for Outlook, Teams and other services.",
	},
	"native_client_policy": {
		description: "What this deployment requires of its mobile and desktop apps. A change reaches signed-in devices within one token lifetime.",
		fields: map[string]formFieldText{
			"require_device_lock":                {title: "Require device lock", description: "The app will not run on a device without a passcode or biometric lock.", group: "Device and data"},
			"idle_lock_seconds":                  {title: "Lock after (seconds)", description: "Lock the app after this long in the background. 0 never locks.", group: "Device and data"},
			"allow_screenshots":                  {title: "Allow screenshots", description: "Off blocks screenshots and screen recording where the system allows it.", group: "Device and data"},
			"offline_retention_days":             {title: "Keep offline (days)", description: "How long the app keeps conversations without reaching the server. 0 turns offline storage off. Up to 90.", group: "Device and data"},
			"offline_max_mb":                     {title: "Offline storage (MB)", description: "The most the app may store for offline use.", group: "Device and data"},
			"offline_attachments":                {title: "Keep attachments offline", description: "Off keeps messages only.", group: "Device and data"},
			"min_client_version":                 {title: "Minimum app version", description: "Older apps are told to update and refused. Empty uses 2.0.0, the lowest version that works.", group: "Device and data"},
			"allow_share_out":                    {title: "Allow copy and export", description: "Whether people can copy, share or export messages out of the app.", group: "Sharing and notices"},
			"allow_share_in":                     {title: "Allow share into app", description: "Whether other apps can send text, files or photos to an agent.", group: "Sharing and notices"},
			"allow_cloud_stt":                    {title: "Allow cloud dictation", description: "Off keeps dictation on the device. On may send audio off the device.", group: "Sharing and notices"},
			"notification_preview":               {title: "Lock screen preview", description: "Generic text shows a generic notice, Conversation title shows the conversation title. Message text is never shown.", group: "Sharing and notices"},
			"allow_notification_actions":         {title: "Allow notification actions", description: "Whether a notification offers actions such as Mark as read. A decision still needs the app unlocked.", group: "Sharing and notices"},
			"allow_system_surfaces":              {title: "Titles on widgets", description: "Off shows counts only on widgets and quick actions. On may show titles outside the app lock.", group: "Sharing and notices"},
			"support_contact":                    {title: "IT support contact", description: "Shown in the apps as who to ask for help. An address, phone number or link becomes a link.", group: "Sharing and notices"},
			"local_work_allowed":                 {title: "Allow local work", description: "Lets the desktop app run agents on the user's machine. Off refuses every local turn.", group: "Local work: commands"},
			"local_work_shell":                   {title: "Allow shell commands", description: "Whether local turns may run shell commands.", group: "Local work: commands"},
			"local_work_max_sandbox_mode":        {title: "Widest sandbox", description: "The least confined mode a command may use: Read-only, Write in the workspace or Full access. A person can always pick a narrower one.", group: "Local work: commands"},
			"local_work_network":                 {title: "Allow network", description: "Whether sandboxed commands may reach the network.", group: "Local work: commands"},
			"local_work_folder_trust":            {title: "Allow trusted folders", description: "People may trust a folder so its commands run outside the sandbox, still with approvals. Off suspends every trusted folder.", group: "Local work: commands"},
			"local_work_full_auto":               {title: "Allow full auto", description: "People may let the agent answer approval questions on its own. Dangerous commands still ask.", group: "Local work: commands"},
			"local_work_command_allow":           {title: "Allowed commands", description: "Command patterns that run without asking.", group: "Local work: commands"},
			"local_work_command_deny":            {title: "Denied commands", description: "Command patterns that never run. A deny wins over an allow.", group: "Local work: commands"},
			"local_work_path_deny":               {title: "Denied paths", description: "Paths that local tools must not read or write, such as **/.env.", group: "Local work: commands"},
			"local_work_local_mcp":               {title: "Allow local MCP servers", description: "Whether people may add MCP servers that run on their machine.", group: "Local work: features"},
			"local_work_local_index":             {title: "Allow local index", description: "Whether the app may index a workspace folder on the device.", group: "Local work: features"},
			"local_work_cloud_sync":              {title: "Allow folder sync", description: "Whether a workspace folder may be synced to an artifact bucket. This sends its files to this deployment.", group: "Local work: features"},
			"local_work_memory_write":            {title: "Allow saving memories", description: "Whether a local turn may save to the user's cloud memory. Reading memory is always allowed.", group: "Local work: features"},
			"local_work_cloud_handoff":           {title: "Allow send to cloud", description: "Whether a thread may be sent to the cloud executor, which uploads the folder's files.", group: "Local work: features"},
			"local_work_index_local_embeddings":  {title: "On-device embeddings", description: "People may add vectors to a local index with a model on their own machine. Nothing leaves the device.", group: "Local work: features"},
			"local_work_index_remote_embeddings": {title: "Embeddings through server", description: "People may embed a local index through this deployment. It receives the text and uses their budget.", group: "Local work: features"},
			"local_work_index_model_mirror_url":  {title: "Embedding model mirror", description: "An https address to download embedding models from instead of Hugging Face. Empty uses Hugging Face.", group: "Local work: features"},
			"local_work_web":                     {title: "Allow web search", description: "Whether a local turn may use web search. Its queries go to the search providers you enabled.", group: "Local work: features"},
			"local_work_host_intel":              {title: "Allow host intelligence", description: "Whether a local turn may look up internet hosts.", group: "Local work: features"},
			"local_work_computer_use":            {title: "Allow computer use", description: "Whether a local turn may see and use the user's other apps. The person also turns it on per device and approves each app.", group: "Local work: computer use"},
			"local_work_computer_use_apps_allow": {title: "Allowed apps", description: "When set, the only apps computer use may touch, by bundle id.", group: "Local work: computer use"},
			"local_work_computer_use_apps_deny":  {title: "Denied apps", description: "Apps computer use never touches. They add to a built-in list that cannot be removed.", group: "Local work: computer use"},
			"local_work_browser":                 {title: "Allow browser pane", description: "Whether the desktop app shows a browser beside a local thread. Off removes it for the person and the agent.", group: "Local work: browser"},
			"local_work_browser_agent":           {title: "Agent drives browser", description: "Whether the agent may open and act on pages. Risky actions are always asked.", group: "Local work: browser"},
			"local_work_browser_allow_domains":   {title: "Allowed sites", description: "When set, the only sites the browser loads. example.com includes its subdomains.", group: "Local work: browser"},
			"local_work_browser_deny_domains":    {title: "Denied sites", description: "Sites the browser never loads. A deny wins over an allow.", group: "Local work: browser"},
			"local_work_browser_http":            {title: "Allow plain HTTP", description: "Off loads https pages only.", group: "Local work: browser"},
			"local_work_browser_private_network": {title: "Allow private addresses", description: "Lets the browser load local and private network addresses, for developers testing a local app.", group: "Local work: browser"},
		},
	},
	"native_clients": {
		description: "The mobile and desktop apps that may sign people in.",
	},
	"notifications": {
		description: "How the platform tells people that a run ended or waits for them. The bell always shows these.",
		fields: map[string]formFieldText{
			"web_push": {title: "Web push", description: "Sends a browser notification, with no message text, when a run ends or waits for an answer. Off sends none; the bell is unchanged."},
		},
	},
	"platform_preamble": {
		title:       "Platform preamble",
		description: "Instructions placed before the system prompt of every agent. Authors cannot change or remove them.",
		fields: map[string]formFieldText{
			"text": {title: "Preamble", description: "Plain text, up to 8 KiB. Keep it short: every model call sends it."},
		},
	},
	"proactivity": {
		description: "Proactive agents wake on a timer and may notify their owner or start a run. These are the platform maximums.",
		fields: map[string]formFieldText{
			"enabled":               {title: "Allow proactive agents", description: "Off stops every heartbeat at its next wake. Each agent keeps its settings.", group: "Platform"},
			"max_wakes_per_day":     {title: "Wakes per day", description: "The most wakes of one agent in a day. 1 to 96.", group: "Limits for one agent"},
			"max_acts_per_day":      {title: "Runs per day", description: "The most runs one agent may start in a day. 0 lets it notify but never act. Up to 96.", group: "Limits for one agent"},
			"max_spend_per_day_usd": {title: "Spend per day (USD)", description: "The most one agent may spend in a day. Up to 1000.", group: "Limits for one agent"},
			"personal_self_approve": {title: "Self-approve in personal", description: "The one member of a personal project may turn on an agent heartbeat without a review. Off makes personal agents non-proactive.", group: "Personal projects"},
			"personal_acts_per_day": {title: "Personal runs per day", description: "The most runs one personal-project agent may start in a day. Up to 96.", group: "Personal projects"},
		},
	},
	"remote_agents": {
		title:       "Remote agents",
		description: "How agents prove who they are when they call remote MCP servers, and whose proof this deployment accepts.",
		fields: map[string]formFieldText{
			"outbound_assertions": {title: "Send proof", description: "Never sends none, Only to listed origins sends it to the origins below, To every remote server sends it to all. Governed runs always send it."},
			"assertion_audiences": {title: "Origins that get proof", description: "With allowlist: the https origins that receive it."},
			"trusted_issuers":     {title: "Trusted issuers", description: "Deployments whose proof the MCP endpoint accepts."},
		},
	},
	"resources": {
		title:       "Help center",
		description: "The cards on the Help center page.",
		fields: map[string]formFieldText{
			"resources_information_enabled":           {title: "Show Information card", description: "Shows or hides the Information card on the Help center page.", group: "Information card"},
			"resources_information_title":             {title: "Information card title", description: "The title of the card.", group: "Information card"},
			"resources_information_description":       {title: "Information card text", description: "One short line under the title.", group: "Information card"},
			"resources_information_links":             {title: "Information card links", description: "The links shown on the card.", group: "Information card"},
			"resources_documentation_enabled":         {title: "Show Documentation card", description: "Shows or hides the Documentation card on the Help center page.", group: "Documentation card"},
			"resources_documentation_title":           {title: "Documentation card title", description: "The title of the card.", group: "Documentation card"},
			"resources_documentation_description":     {title: "Documentation card text", description: "One short line under the title.", group: "Documentation card"},
			"resources_documentation_links":           {title: "Documentation card links", description: "The links shown on the card.", group: "Documentation card"},
			"resources_release_notes_enabled":         {title: "Show Release notes card", description: "Shows or hides the Release notes card on the Help center page.", group: "Release notes card"},
			"resources_release_notes_title":           {title: "Release notes card title", description: "The title of the card.", group: "Release notes card"},
			"resources_release_notes_description":     {title: "Release notes card text", description: "One short line under the title.", group: "Release notes card"},
			"resources_release_notes_links":           {title: "Release notes card links", description: "The links shown on the card.", group: "Release notes card"},
			"resources_video_library_enabled":         {title: "Show Video library card", description: "Shows or hides the Video library card on the Help center page.", group: "Video library card"},
			"resources_video_library_title":           {title: "Video library card title", description: "The title of the card.", group: "Video library card"},
			"resources_video_library_description":     {title: "Video library card text", description: "One short line under the title.", group: "Video library card"},
			"resources_video_library_links":           {title: "Video library card links", description: "The links shown on the card.", group: "Video library card"},
			"resources_tutorials_enabled":             {title: "Show Tutorials card", description: "Shows or hides the Tutorials card on the Help center page.", group: "Tutorials card"},
			"resources_tutorials_title":               {title: "Tutorials card title", description: "The title of the card.", group: "Tutorials card"},
			"resources_tutorials_description":         {title: "Tutorials card text", description: "One short line under the title.", group: "Tutorials card"},
			"resources_tutorials_links":               {title: "Tutorials card links", description: "The links shown on the card.", group: "Tutorials card"},
			"resources_interactive_tours_enabled":     {title: "Show Interactive tours card", description: "Shows or hides the Interactive tours card on the Help center page.", group: "Interactive tours card"},
			"resources_interactive_tours_title":       {title: "Interactive tours card title", description: "The title of the card.", group: "Interactive tours card"},
			"resources_interactive_tours_description": {title: "Interactive tours card text", description: "One short line under the title.", group: "Interactive tours card"},
			"resources_interactive_tours_links":       {title: "Interactive tours card links", description: "The links shown on the card.", group: "Interactive tours card"},
			"resources_information_version":           {title: "Version shown", description: "The version text on the Information card.", group: "Information card"},
			"resources_information_upgrade_date":      {title: "Last upgrade shown", description: "The last upgrade date on the Information card.", group: "Information card"},
		},
	},
	"run_caps": {
		title:       "Run caps",
		description: "Limits on one agent run, set for each risk tier. A run that reaches a limit stops and says which one.",
		fields: map[string]formFieldText{
			"max_wall_seconds":          {title: "Longest run (seconds)", description: "A run stops this long after it started. Time waiting for an approval counts. 0 is off. 1 minute to 7 days.", group: "All tiers"},
			"low_max_tool_calls":        {title: "Low: tool calls", description: "The most tool calls in one run, nested agents included. An agent author can set a lower value, never a higher one. 0 is no limit.", group: "Low risk tier"},
			"low_max_model_turns":       {title: "Low: model turns", description: "The most model calls in one run. An agent's own step limit still applies. 0 is no limit.", group: "Low risk tier"},
			"low_max_spend":             {title: "Low: spend (USD)", description: "The most one run may spend, checked every 30 seconds, so a run can pass it a little. 0 is no limit.", group: "Low risk tier"},
			"low_max_records_read":      {title: "Low: records read", description: "The most records one run may read from toolkits that count them. 0 is no limit.", group: "Low risk tier"},
			"medium_max_tool_calls":     {title: "Medium: tool calls", description: "The most tool calls in one run, nested agents included. An agent author can set a lower value, never a higher one. 0 is no limit.", group: "Medium risk tier"},
			"medium_max_model_turns":    {title: "Medium: model turns", description: "The most model calls in one run. An agent's own step limit still applies. 0 is no limit.", group: "Medium risk tier"},
			"medium_max_spend":          {title: "Medium: spend (USD)", description: "The most one run may spend, checked every 30 seconds, so a run can pass it a little. 0 is no limit.", group: "Medium risk tier"},
			"medium_max_records_read":   {title: "Medium: records read", description: "The most records one run may read from toolkits that count them. 0 is no limit.", group: "Medium risk tier"},
			"high_max_tool_calls":       {title: "High: tool calls", description: "The most tool calls in one run, nested agents included. An agent author can set a lower value, never a higher one. 0 is no limit.", group: "High risk tier"},
			"high_max_model_turns":      {title: "High: model turns", description: "The most model calls in one run. An agent's own step limit still applies. 0 is no limit.", group: "High risk tier"},
			"high_max_spend":            {title: "High: spend (USD)", description: "The most one run may spend, checked every 30 seconds, so a run can pass it a little. 0 is no limit.", group: "High risk tier"},
			"high_max_records_read":     {title: "High: records read", description: "The most records one run may read from toolkits that count them. 0 is no limit.", group: "High risk tier"},
			"critical_max_tool_calls":   {title: "Critical: tool calls", description: "The most tool calls in one run, nested agents included. An agent author can set a lower value, never a higher one. 0 is no limit.", group: "Critical risk tier"},
			"critical_max_model_turns":  {title: "Critical: model turns", description: "The most model calls in one run. An agent's own step limit still applies. 0 is no limit.", group: "Critical risk tier"},
			"critical_max_spend":        {title: "Critical: spend (USD)", description: "The most one run may spend, checked every 30 seconds, so a run can pass it a little. 0 is no limit.", group: "Critical risk tier"},
			"critical_max_records_read": {title: "Critical: records read", description: "The most records one run may read from toolkits that count them. 0 is no limit.", group: "Critical risk tier"},
		},
	},
	"security_signals": {
		title:       "Security signals",
		description: "How security signals are rated and exported, and what they may carry. A saved value applies to new signals within 15 seconds.",
		fields: map[string]formFieldText{
			"enabled_categories":            {title: "Recorded categories", description: "The signal categories that are recorded. Turning one off is recorded as a signal itself.", group: "What is recorded"},
			"severity_overrides":            {title: "Severity overrides", description: "Written as type=severity or type:disposition=severity, with info, low, medium, high or critical. At most 256; lowering one is recorded as a signal itself.", group: "What is recorded"},
			"coalescing_window_seconds":     {title: "Repeat window (seconds)", description: "Repeats of one signal inside this window become one row. 10 to 3600; a longer window is recorded as a signal itself.", group: "What is recorded"},
			"content_level_ceiling":         {title: "Content ceiling", description: "The most an export may carry: metadata, a reference, or an excerpt. A sink above it exports at the ceiling.", group: "Privacy"},
			"default_identity_mode":         {title: "Default identity mode", description: "Whether a new sink names people or uses pseudonyms. Naming people needs a reason.", group: "Privacy"},
			"address_truncation":            {title: "Address truncation", description: "Exports keep part of an IP address or all of it. Keeping all of it raises a signal.", group: "Privacy"},
			"disclosure_text":               {title: "Sign-in notice", description: "The sentence under the sign-in form that says security events are recorded. Up to 500 characters, empty shows none.", group: "Privacy"},
			"notice_show_control_name":      {title: "Name the control", description: "Chat notices also show the name an administrator gave the control that stopped a request. Never what it matched.", group: "Privacy"},
			"project_sinks_enabled":         {title: "Project export sinks", description: "Lets a project administrator add webhook sinks that receive only that project's events. Off keeps existing events waiting.", group: "Project sinks"},
			"project_sink_identity_ceiling": {title: "Project sink identity", description: "The most identifying mode a project sink may have. Pseudonyms by default.", group: "Project sinks"},
			"project_sink_content_ceiling":  {title: "Project sink content", description: "The most a project sink may carry: metadata, a reference, or an excerpt.", group: "Project sinks"},
		},
	},
	"service_descriptors": {
		title:       "Service descriptors",
		description: "The provider services registered for this deployment.",
	},
	"session_policy": {
		title:       "Session policy",
		description: "The longest a browser session may last. 0 sets no maximum. A maximum also ends sessions that already pass it.",
		fields: map[string]formFieldText{
			"max_idle_timeout_seconds":      {title: "Idle limit (seconds)", description: "Sign a browser out after this long without a request. 1 minute to 30 days."},
			"max_absolute_lifetime_seconds": {title: "Session limit (seconds)", description: "Sign a browser out this long after sign-in, whatever it does. 1 minute to 365 days."},
		},
	},
	"project_backups": {
		title:       "Project backups",
		description: "What a project backup may hold besides the definitions. Both switches are off by default.",
		fields: map[string]formFieldText{
			"allow_secrets":         {title: "Passwords and keys", description: "Off: a backup and a restore never carry a password or a key. On: a person who may manage the secrets of a project can put them in a backup that is encrypted with a passphrase."},
			"allow_chats_of_others": {title: "Chats of other members", description: "Off: a backup holds only the shared chats and the private chats of the person who makes it."},
		},
	},
	"chat_discovery": {
		title:       "Auto-discovery",
		description: "Whether a chat with no agent may find and start the agents, pipelines and toolkits of its project on its own. Each project and each item can also switch it off.",
		fields: map[string]formFieldText{
			"chat":                      {title: "Availability", description: "Forbidden ends Auto-discovery for every project from the next turn. Chats keep working as plain model chats.", group: "Switch"},
			"mode":                      {title: "Release guard", description: "Legacy keeps the behaviour of earlier releases. Leave it on legacy until told otherwise.", group: "Switch"},
			"launches_per_turn":         {title: "Starts per turn", description: "Agents and pipelines one answer may start. 1 to 12.", group: "Limits (not used by Legacy)"},
			"launches_per_conversation": {title: "Starts per conversation", description: "Agents and pipelines one conversation may start in all its turns. 1 to 200.", group: "Limits (not used by Legacy)"},
			"searches_per_turn":         {title: "Searches per turn", description: "Searches for agents and pipelines in one answer. 1 to 20.", group: "Limits (not used by Legacy)"},
			"describes_per_turn":        {title: "Descriptions per turn", description: "Agents and pipelines whose details one answer may read. 1 to 20.", group: "Limits (not used by Legacy)"},
			"child_tokens_per_turn":     {title: "Child tokens per turn", description: "Tokens that all agents and pipelines started in one answer may use together, 10000 to 1000000. The one that passes the limit still finishes.", group: "Limits (not used by Legacy)"},
		},
	},
	"share_links": {
		title:       "Share links",
		description: "How long a link that shares a conversation may live. It limits links created from now on.",
		fields: map[string]formFieldText{
			"share_link_max_lifetime": {title: "Longest lifetime", description: "Anyone with a link can read the conversation until it expires or is revoked. No expiry lets links stay readable until someone revokes them."},
		},
	},
	"skill_publishing": {
		title:       "Skill publishing",
		description: "Who may publish skills, and into which categories.",
		fields: map[string]formFieldText{
			"is_skill_publish_blocked":            {title: "Block publishing", description: "Nobody can publish skills, except from the projects listed below. Admin publishing from the public project always works."},
			"skill_publish_whitelist_project_ids": {title: "Allowed projects", description: "Projects that may still publish while publishing is blocked. Empty blocks every project."},
			"trusted_skill_publisher_project_ids": {title: "Trusted publishers", description: "Skills from these projects are applied in every project without a review. Use it only for your own skill library."},
			"skill_categories":                    {title: "Extra categories", description: "Categories offered next to the built-in ones. The built-in ones cannot be removed."},
			"skill_publish_validation_rules":      {title: "Validation rules", description: "Your own criteria for the AI check before a skill is published."},
		},
	},
	"support_assistant": {
		title:       "Support assistant",
		description: "The in-app assistant that answers support questions for all users.",
		fields: map[string]formFieldText{
			"support_assistant_enabled": {title: "Enable assistant", description: "Shows the assistant to all users once an agent is chosen below.", group: "Switch"},
			"support_project_id":        {title: "Support project", description: "Leave empty to create a hidden project, which is recommended. Naming a project adds every user to it as a viewer.", group: "Where it runs"},
			"support_agent_project_id":  {title: "Agent's project", description: "The project that holds the agent. Empty uses the support project.", group: "Where it runs"},
			"support_agent_id":          {title: "Agent", description: "The agent that answers. The assistant stays hidden until this is set.", group: "Where it runs"},
			"support_welcome_message":   {title: "Welcome message", description: "The first message in the widget.", group: "Wording"},
			"support_assistant_name":    {title: "Assistant name", description: "The name people see.", group: "Wording"},
			"support_placeholder":       {title: "Input hint", description: "The hint inside the message box.", group: "Wording"},
		},
	},
	"voice_features": {
		title:       "Voice features",
		description: "Voice input and spoken answers for everyone.",
		fields: map[string]formFieldText{
			"vite_voice_features_enabled":              {title: "Enable voice", description: "Off hides every voice feature."},
			"vite_voice_features_temporarily_disabled": {title: "Show but disable", description: "Voice buttons stay visible but do nothing, with a tooltip for the reason."},
		},
	},
	"web_search": {
		title:       "Search and fetch limits",
		description: "How many results a search returns, and which pages an agent may download directly. The providers, their keys and the default provider are in the table above.",
		fields: map[string]formFieldText{
			"enabled_providers":       {title: "Enabled providers", description: "Providers agents may call. None is enabled by default.", group: "Providers"},
			"default_search_provider": {title: "Default provider", description: "Used when neither the call nor the toolkit names one.", group: "Providers"},
			"max_results_cap":         {title: "Search results", description: "The most results one web search returns.", group: "Results"},
			"host_max_results_cap":    {title: "Host results", description: "The most hosts one host search returns.", group: "Results"},
			"direct_fetch_enabled":    {title: "Allow direct fetch", description: "Whether a page may be downloaded directly, through the platform's egress guard, not through a provider.", group: "Direct fetch"},
			"fetch_allow_domains":     {title: "Allowed domains", description: "When set, the only hosts a direct fetch may reach, such as docs.rs or *.github.com.", group: "Direct fetch"},
			"fetch_deny_domains":      {title: "Denied domains", description: "Hosts a direct fetch may never reach.", group: "Direct fetch"},
			"allow_http":              {title: "Allow plain HTTP", description: "Off allows https only.", group: "Direct fetch"},
		},
	},
	"worker_egress": {
		title:       "Worker egress",
		description: "Which public hosts agents, toolkits and MCP servers may reach. Runs under the governed profile always use the allowlist.",
		fields: map[string]formFieldText{
			"mode":           {title: "Mode", description: "Any public host lets runs reach every public host. Only listed hosts limits each run to the hosts below, its project's hosts and its own toolkits."},
			"allowlist":      {title: "Allowed hosts", description: "Hosts every run may reach in allowlist mode, such as example.com, *.example.com or an address range."},
			"private_permit": {title: "Private hosts", description: "On-premises hosts that toolkits and MCP servers may reach in either mode, such as jira.corp.example. Cloud metadata addresses are never allowed."},
		},
	},
}

// applyFormTexts puts the texts above on every section the page serves. A
// section or field without an entry keeps what its builder wrote, and the
// test refuses that for every section the page serves.
func applyFormTexts(sections []map[string]any) []map[string]any {
	for _, section := range sections {
		id, _ := section["id"].(string)
		text, ok := formTexts[id]
		if !ok {
			continue
		}
		if text.title != "" {
			section["title"] = text.title
		}
		section["description"] = text.description
		fields, _ := section["fields"].([]map[string]any)
		for _, field := range fields {
			key, _ := field["key"].(string)
			ft, found := text.fields[key]
			if !found {
				continue
			}
			field["title"] = ft.title
			field["description"] = ft.description
			if ft.group != "" {
				field["group"] = ft.group
			}
			if choice, named := formChoices[id+"."+key]; named {
				field["enum_labels"] = choice.labels
				if len(choice.locked) > 0 {
					field["enum_locked"] = choice.locked
				}
			}
		}
		if id == "circuit_breaker" {
			applyCircuitBreakerTable(section)
		}
	}
	return orderConfiguration(sections)
}

// The sections of Configuration in the order people reach for them: what is
// used often first. Only the relative order of these sections changes.
var configurationOrder = []string{
	"dedicated_banner", "maintenance", "resources", "support_assistant", "voice_features",
	"analytics", "share_links", "markdown_images", "agentic_administration", "coding_clients",
}

func orderConfiguration(sections []map[string]any) []map[string]any {
	var slots []int
	byID := map[string]map[string]any{}
	for index, section := range sections {
		id, _ := section["id"].(string)
		for _, wanted := range configurationOrder {
			if id == wanted {
				slots = append(slots, index)
				byID[id] = section
			}
		}
	}
	next := 0
	for _, id := range configurationOrder {
		if section, ok := byID[id]; ok {
			sections[slots[next]] = section
			next++
		}
	}
	return sections
}

// The circuit breaker's rules by risk tier are one grid, not twenty-four
// fields: each field names its row and column, and the form draws the table.
var circuitBreakerRows = []struct{ suffix, label, help string }{
	{"error_rate_percent", "Error rate (%)", "Trips when more than this share of the window's runs failed. 0 turns it off."},
	{"spend_per_hour_usd", "Spend per hour (USD)", "Trips when spend in the last hour is over this amount. 0 turns it off."},
	{"tool_failure_streak", "Same tool failing in a row", "Trips when one tool fails this many times in a row in one run. 0 turns it off."},
	{"runs_per_hour", "Runs per hour", "Trips when more runs ended in the last hour. 0 turns it off."},
	{"guardrail_block_rate_percent", "Runs blocked by guardrails (%)", "Trips when guardrails blocked more than this share of the window's runs. A trip is never resumed automatically. 0 turns it off."},
	{"resume_requires", "Who can resume", "Any administrator, a platform administrator, or two different platform administrators."},
}

var riskTiers = []struct{ key, label string }{{"low", "Low"}, {"medium", "Medium"}, {"high", "High"}, {"critical", "Critical"}}

func applyCircuitBreakerTable(section map[string]any) {
	fields, _ := section["fields"].([]map[string]any)
	byKey := map[string]map[string]any{}
	for _, field := range fields {
		key, _ := field["key"].(string)
		byKey[key] = field
	}
	for _, row := range circuitBreakerRows {
		for _, tier := range riskTiers {
			if field, ok := byKey[tier.key+"_"+row.suffix]; ok {
				field["table"] = map[string]any{
					"name":   "Limits by risk tier",
					"row":    row.label,
					"column": tier.label,
					"help":   row.help,
				}
				field["group"] = "Limits by risk tier"
			}
		}
	}
}
