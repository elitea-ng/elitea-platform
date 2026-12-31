package admin

// The names the Configuration forms show for the values of a closed set, and
// the values that stay chosen (issue 4788). A choice shows "Only listed hosts",
// not the stored word "allowlist"; the stored values do not change. Keyed
// "<section>.<field>". Server texts are English only.

type formChoice struct {
	labels map[string]string
	locked map[string]string
}

var formChoices = map[string]formChoice{
	"agent_lifecycle.critical_attestations": {labels: map[string]string{
		"architecture":  "Architecture",
		"legal":         "Legal",
		"model_risk":    "Model risk",
		"data_owner":    "Data owner",
		"data_accuracy": "Data accuracy",
	}},
	"agent_lifecycle.high_attestations": {labels: map[string]string{
		"architecture":  "Architecture",
		"legal":         "Legal",
		"model_risk":    "Model risk",
		"data_owner":    "Data owner",
		"data_accuracy": "Data accuracy",
	}},
	"agent_lifecycle.lapse_action": {labels: map[string]string{
		"warn":    "Warn only",
		"suspend": "Suspend runs",
	}},
	"agent_lifecycle.low_attestations": {labels: map[string]string{
		"architecture":  "Architecture",
		"legal":         "Legal",
		"model_risk":    "Model risk",
		"data_owner":    "Data owner",
		"data_accuracy": "Data accuracy",
	}},
	"agent_lifecycle.medium_attestations": {labels: map[string]string{
		"architecture":  "Architecture",
		"legal":         "Legal",
		"model_risk":    "Model risk",
		"data_owner":    "Data owner",
		"data_accuracy": "Data accuracy",
	}},
	"agent_lifecycle.memory_auto_max_tier": {labels: map[string]string{
		"low":      "Low",
		"medium":   "Medium",
		"high":     "High",
		"critical": "Critical",
	}},
	"approval_policy.critical_approval_categories": {labels: map[string]string{
		"read":           "Read",
		"write":          "Write",
		"delete":         "Delete",
		"external_send":  "Send outside",
		"payment":        "Payment",
		"code_execution": "Run code",
	}},
	"approval_policy.high_approval_categories": {labels: map[string]string{
		"read":           "Read",
		"write":          "Write",
		"delete":         "Delete",
		"external_send":  "Send outside",
		"payment":        "Payment",
		"code_execution": "Run code",
	}},
	"approval_policy.low_approval_categories": {labels: map[string]string{
		"read":           "Read",
		"write":          "Write",
		"delete":         "Delete",
		"external_send":  "Send outside",
		"payment":        "Payment",
		"code_execution": "Run code",
	}},
	"approval_policy.medium_approval_categories": {labels: map[string]string{
		"read":           "Read",
		"write":          "Write",
		"delete":         "Delete",
		"external_send":  "Send outside",
		"payment":        "Payment",
		"code_execution": "Run code",
	}},
	"approval_policy.require_hitl_tiers": {labels: map[string]string{
		"low":      "Low",
		"medium":   "Medium",
		"high":     "High",
		"critical": "Critical",
	}},
	"approval_policy.untrusted_read_then_act_tiers": {labels: map[string]string{
		"low":      "Low",
		"medium":   "Medium",
		"high":     "High",
		"critical": "Critical",
	}},
	"approvals.unattended_default": {labels: map[string]string{
		"fail":            "Fail the step",
		"skip":            "Skip the step",
		"notify_and_wait": "Notify the owner and wait",
	}},
	"approvals.unattended_withheld_categories": {labels: map[string]string{
		"read":           "Read",
		"write":          "Write",
		"delete":         "Delete",
		"external_send":  "Send outside",
		"payment":        "Payment",
		"code_execution": "Run code",
	}},
	"approvals.webhook_grants": {labels: map[string]string{
		"forbidden": "Not allowed",
		"allowed":   "Projects may allow",
	}},
	"browser.browser_egress": {labels: map[string]string{
		"open":      "Any public host",
		"allowlist": "Only listed hosts",
	}},
	"catalogue.mode": {labels: map[string]string{
		"open":          "Everything the policy allows",
		"approved_only": "Approved requests only",
	}},
	"catalogue.toolkit_target_scope": {labels: map[string]string{
		"open":     "Optional",
		"required": "Required",
	}},
	"circuit_breaker.critical_resume_requires": {labels: map[string]string{
		"any_admin":       "Any administrator",
		"governance_role": "A platform administrator",
		"two_person":      "Two platform administrators",
	}},
	"circuit_breaker.high_resume_requires": {labels: map[string]string{
		"any_admin":       "Any administrator",
		"governance_role": "A platform administrator",
		"two_person":      "Two platform administrators",
	}},
	"circuit_breaker.low_resume_requires": {labels: map[string]string{
		"any_admin":       "Any administrator",
		"governance_role": "A platform administrator",
		"two_person":      "Two platform administrators",
	}},
	"circuit_breaker.medium_resume_requires": {labels: map[string]string{
		"any_admin":       "Any administrator",
		"governance_role": "A platform administrator",
		"two_person":      "Two platform administrators",
	}},
	"client_telemetry.default_level": {labels: map[string]string{
		"errors":                 "Errors only",
		"errors_and_performance": "Errors and performance",
	}},
	"client_telemetry.desktop_policy": {labels: map[string]string{
		"forbidden":   "Not allowed",
		"default_off": "Off, people may turn it on",
		"default_on":  "On, people may turn it off",
		"required":    "Always on",
	}},
	"client_telemetry.mobile_policy": {labels: map[string]string{
		"forbidden":   "Not allowed",
		"default_off": "Off, people may turn it on",
		"default_on":  "On, people may turn it off",
		"required":    "Always on",
	}},
	"client_telemetry.web_policy": {labels: map[string]string{
		"forbidden":   "Not allowed",
		"default_off": "Off, people may turn it on",
		"default_on":  "On, people may turn it off",
		"required":    "Always on",
	}},
	"code_packages.mode": {labels: map[string]string{
		"open":      "Any public package",
		"allowlist": "Only listed packages",
		"mirror":    "Only from your mirrors",
	}},
	"coding_clients.project_mcp_issuer": {labels: map[string]string{
		"native":           "This deployment",
		"governed_inbound": "External issuer (governed inbound MCP)",
	}},
	"credential_review.stale_action": {labels: map[string]string{
		"flag":   "Flag it",
		"revoke": "Flag and revoke",
	}},
	"dedicated_banner.banner_icon": {labels: map[string]string{
		"info":    "Information",
		"warning": "Warning",
	}},
	"dedicated_banner.banner_style": {labels: map[string]string{
		"info":    "Information",
		"warning": "Warning",
	}},
	"delegation.mode": {labels: map[string]string{
		"enforce": "Refuse",
		"report":  "Allow and record",
	}},
	"governance.budget_nats_fail_mode": {labels: map[string]string{
		"tiered_hybrid": "Degrade gradually",
		"fail_open":     "Allow all traffic",
		"fail_closed":   "Block all traffic",
	}},
	"governance.budget_period": {labels: map[string]string{
		"daily":   "Daily",
		"weekly":  "Weekly",
		"monthly": "Monthly",
		"yearly":  "Yearly",
	}},
	"governance.rate_policy": {labels: map[string]string{
		"billed":            "Billed",
		"zero-rate-metered": "Recorded at zero cost",
		"excluded":          "Left out of budgets",
	}},
	"markdown_images.mode": {labels: map[string]string{
		"allowlist": "Only listed hosts",
		"open":      "Any host",
	}},
	"native_client_policy.local_work_max_sandbox_mode": {labels: map[string]string{
		"read-only":       "Read-only",
		"workspace-write": "Write in the workspace",
		"full-access":     "Full access",
	}},
	"native_client_policy.notification_preview": {labels: map[string]string{
		"none":  "Generic text",
		"title": "Conversation title",
	}},
	"remote_agents.outbound_assertions": {labels: map[string]string{
		"off":       "Never",
		"allowlist": "Only to listed origins",
		"on":        "To every remote server",
	}},
	"security_signals.address_truncation": {labels: map[string]string{
		"truncated": "Part of the address",
		"full":      "Full address",
	}},
	"security_signals.content_level_ceiling": {labels: map[string]string{
		"metadata":  "Metadata",
		"reference": "Reference",
		"excerpt":   "Excerpt",
	}},
	"security_signals.default_identity_mode": {labels: map[string]string{
		"identified":   "Names people",
		"pseudonymous": "Pseudonyms",
	}},
	"security_signals.enabled_categories": {labels: map[string]string{
		"access":   "Access",
		"content":  "Content",
		"derived":  "Derived",
		"device":   "Device",
		"egress":   "Egress",
		"platform": "Platform",
		"resource": "Resource",
		"sandbox":  "Sandbox",
		"tool":     "Tool",
	}, locked: map[string]string{"platform": "Always on: it holds the signals that cannot be turned off."}},
	"security_signals.project_sink_content_ceiling": {labels: map[string]string{
		"metadata":  "Metadata",
		"reference": "Reference",
		"excerpt":   "Excerpt",
	}},
	"security_signals.project_sink_identity_ceiling": {labels: map[string]string{
		"identified":   "Names people",
		"pseudonymous": "Pseudonyms",
	}},
	"chat_discovery.chat": {labels: map[string]string{
		"allowed":   "Allowed",
		"forbidden": "Forbidden",
	}},
	"chat_discovery.mode": {labels: map[string]string{
		"legacy":            "Legacy",
		"governed":          "Governed",
		"governed_toolkits": "Governed, with toolkits",
	}},
	"share_links.share_link_max_lifetime": {labels: map[string]string{
		"1d":    "1 day",
		"7d":    "7 days",
		"30d":   "30 days",
		"90d":   "90 days",
		"1y":    "1 year",
		"never": "No expiry",
	}},
	"web_search.default_search_provider": {labels: map[string]string{
		"":          "None chosen",
		"tavily":    "Tavily",
		"firecrawl": "Firecrawl",
		"brave":     "Brave",
	}},
	"web_search.enabled_providers": {labels: map[string]string{
		"tavily":      "Tavily",
		"firecrawl":   "Firecrawl",
		"brave":       "Brave",
		"ddg_instant": "DuckDuckGo instant answers",
		"shodan":      "Shodan (host search)",
	}},
	"worker_egress.mode": {labels: map[string]string{
		"open":      "Any public host",
		"allowlist": "Only listed hosts",
	}},
}
