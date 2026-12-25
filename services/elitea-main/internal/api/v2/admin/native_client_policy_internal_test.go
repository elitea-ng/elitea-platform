package admin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateNativeClientPolicyValues(t *testing.T) {
	cases := []struct {
		name   string
		values string
		reason string // substring; "" means accepted
	}{
		{"empty", `{}`, ""},
		{"all valid", `{"require_device_lock":true,"idle_lock_seconds":300,"allow_screenshots":false,
			"offline_retention_days":90,"offline_max_mb":0,"offline_attachments":true,"min_client_version":"2.1.0-rc.1"}`, ""},
		{"version at the contract minimum", `{"min_client_version":"2.0.0"}`, ""},
		{"version below the contract minimum", `{"min_client_version":"1.4.0"}`, "cannot be lower than 2.0.0"},
		{"pre-release of the contract minimum", `{"min_client_version":"2.0.0-rc.1"}`, "cannot be lower than 2.0.0"},
		{"empty version clears the minimum", `{"min_client_version":""}`, ""},
		{"idle lock above the cap", `{"idle_lock_seconds":86401}`, "idle_lock_seconds"},
		{"negative idle lock", `{"idle_lock_seconds":-1}`, "idle_lock_seconds"},
		{"fractional retention", `{"offline_retention_days":1.5}`, "offline_retention_days"},
		{"retention above the cap", `{"offline_retention_days":91}`, "offline_retention_days"},
		{"storage above the cap", `{"offline_max_mb":102401}`, "offline_max_mb"},
		{"version not semver", `{"min_client_version":"1.4"}`, "min_client_version"},
		{"version with junk", `{"min_client_version":"latest"}`, "min_client_version"},
		{"data controls valid", `{"allow_share_out":false,"allow_share_in":false,"allow_cloud_stt":true,
			"notification_preview":"title","allow_notification_actions":false,"allow_system_surfaces":true}`, ""},
		{"preview none", `{"notification_preview":"none"}`, ""},
		{"support contact", `{"support_contact":"IT Service Desk, +1 555 0100"}`, ""},
		{"support contact empty", `{"support_contact":""}`, ""},
		{"support contact two lines", `{"support_contact":"IT\nDesk"}`, "support_contact"},
		{"support contact too long", `{"support_contact":"` + strings.Repeat("é", 201) + `"}`, "support_contact"},
		{"support contact not a string", `{"support_contact":5}`, "support_contact"},
		{"preview body is not offered", `{"notification_preview":"body"}`, "notification_preview"},
		{"preview not a string", `{"notification_preview":true}`, "notification_preview"},
		{"local work valid", `{"local_work_allowed":true,"local_work_shell":false,
			"local_work_max_sandbox_mode":"full-access","local_work_network":true,
			"local_work_command_allow":["cargo test"],"local_work_command_deny":["rm -rf *"],
			"local_work_path_deny":["**/.env"],"local_work_local_mcp":true,"local_work_local_index":false,
			"local_work_cloud_sync":true,"local_work_memory_write":false,
			"local_work_index_local_embeddings":false,"local_work_index_remote_embeddings":true,
			"local_work_index_model_mirror_url":"https://mirror.example.com/hf"}`, ""},
		{"mirror not https", `{"local_work_index_model_mirror_url":"http://mirror.example.com"}`, "local_work_index_model_mirror_url"},
		{"mirror with credentials", `{"local_work_index_model_mirror_url":"https://u:p@mirror.example.com"}`, "local_work_index_model_mirror_url"},
		{"mirror with query", `{"local_work_index_model_mirror_url":"https://mirror.example.com/?a=1"}`, "local_work_index_model_mirror_url"},
		{"mirror not a string", `{"local_work_index_model_mirror_url":7}`, "local_work_index_model_mirror_url"},
		{"mirror empty", `{"local_work_index_model_mirror_url":""}`, ""},
		{"sandbox mode unknown", `{"local_work_max_sandbox_mode":"root"}`, "local_work_max_sandbox_mode"},
		{"sandbox mode not exact", `{"local_work_max_sandbox_mode":"Read-Only"}`, "local_work_max_sandbox_mode"},
		{"blank pattern", `{"local_work_command_deny":["ok","  "]}`, "local_work_command_deny"},
		{"control character in pattern", `{"local_work_path_deny":["a\nb"]}`, "local_work_path_deny"},
		{"pattern not a string", `{"local_work_command_allow":[1]}`, "local_work_command_allow"},
		{"pattern too long", `{"local_work_command_allow":["` + strings.Repeat("x", 513) + `"]}`, "local_work_command_allow"},
		{"too many patterns", `{"local_work_path_deny":[` + strings.TrimSuffix(strings.Repeat(`"p",`, 201), ",") + `]}`, "local_work_path_deny"},
		{"computer use valid", `{"local_work_computer_use":true,
			"local_work_computer_use_apps_allow":["com.apple.mail","com.example.*"],
			"local_work_computer_use_apps_deny":["com.apple.Notes"]}`, ""},
		{"computer use empty lists", `{"local_work_computer_use_apps_allow":[],"local_work_computer_use_apps_deny":[]}`, ""},
		{"app allow not a list", `{"local_work_computer_use_apps_allow":"com.apple.mail"}`, "local_work_computer_use_apps_allow"},
		{"app allow with a path", `{"local_work_computer_use_apps_allow":["/Applications/Mail.app"]}`, "local_work_computer_use_apps_allow"},
		{"app deny with a space", `{"local_work_computer_use_apps_deny":["com.apple mail"]}`, "local_work_computer_use_apps_deny"},
		{"app deny bare wildcard", `{"local_work_computer_use_apps_deny":["*"]}`, "local_work_computer_use_apps_deny"},
		{"app deny inner wildcard", `{"local_work_computer_use_apps_deny":["com.*.mail"]}`, "local_work_computer_use_apps_deny"},
		{"app deny not a string", `{"local_work_computer_use_apps_deny":[3]}`, "local_work_computer_use_apps_deny"},
		{"app id too long", `{"local_work_computer_use_apps_deny":["` + strings.Repeat("a", 256) + `"]}`, "local_work_computer_use_apps_deny"},
		{"browser valid", `{"local_work_browser":false,"local_work_browser_agent":false,"local_work_browser_http":true,
			"local_work_browser_private_network":true,"local_work_folder_trust":false,"local_work_full_auto":false,
			"local_work_browser_allow_domains":["example.com","*.example.org"],
			"local_work_browser_deny_domains":["Ads.Example.com"]}`, ""},
		{"browser domains not a list", `{"local_work_browser_allow_domains":"example.com"}`, "local_work_browser_allow_domains"},
		{"browser domain with a scheme", `{"local_work_browser_allow_domains":["https://example.com"]}`, "local_work_browser_allow_domains"},
		{"browser domain with a port", `{"local_work_browser_deny_domains":["example.com:8080"]}`, "local_work_browser_deny_domains"},
		{"browser domain an address", `{"local_work_browser_deny_domains":["10.0.0.1"]}`, "local_work_browser_deny_domains"},
		{"browser domain one label", `{"local_work_browser_deny_domains":["localhost"]}`, "local_work_browser_deny_domains"},
		{"browser domain not a string", `{"local_work_browser_deny_domains":[1]}`, "local_work_browser_deny_domains"},
		{"too many browser domains", `{"local_work_browser_allow_domains":[` + strings.TrimSuffix(strings.Repeat(`"a.b",`, 201), ",") + `]}`, "local_work_browser_allow_domains"},
		{"too many apps", `{"local_work_computer_use_apps_allow":[` + strings.TrimSuffix(strings.Repeat(`"a.b",`, 201), ",") + `]}`, "local_work_computer_use_apps_allow"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var values map[string]any
			if err := json.Unmarshal([]byte(tc.values), &values); err != nil {
				t.Fatal(err)
			}
			got := validateNativeClientPolicyValues(values)
			if tc.reason == "" && got != "" {
				t.Fatalf("refused: %s", got)
			}
			if tc.reason != "" && !strings.Contains(got, tc.reason) {
				t.Fatalf("reason = %q, want one naming %q", got, tc.reason)
			}
		})
	}
}

// TestNativeClientPolicySectionIsLiveAndShared — no unavailable_reason (three
// consumers read it), the permission both native surfaces share (decision 6),
// and one schema field per policy key.
func TestNativeClientPolicySectionIsLiveAndShared(t *testing.T) {
	section, ok := findConfigSection("native_client_policy")
	if !ok {
		t.Fatal("native_client_policy is not declared in configSections()")
	}
	if _, withheld := section.raw["unavailable_reason"]; withheld {
		t.Fatal("native_client_policy must be live")
	}
	if got := section.raw["required_permission"]; got != "configuration.native_clients" {
		t.Fatalf("required_permission = %v, want configuration.native_clients", got)
	}
	if _, onFeatures := section.raw["page"]; onFeatures {
		t.Fatal("native_client_policy belongs on Configuration, not Features")
	}
	keys := map[string]bool{}
	for _, field := range section.fields {
		keys[field["key"].(string)] = true
	}
	for _, key := range []string{"require_device_lock", "idle_lock_seconds", "allow_screenshots",
		"offline_retention_days", "offline_max_mb", "offline_attachments", "min_client_version",
		"allow_share_out", "allow_share_in", "allow_cloud_stt", "notification_preview",
		"allow_notification_actions", "allow_system_surfaces", "support_contact",
		"local_work_allowed", "local_work_shell", "local_work_max_sandbox_mode", "local_work_network",
		"local_work_command_allow", "local_work_command_deny", "local_work_path_deny",
		"local_work_local_mcp", "local_work_local_index", "local_work_cloud_sync", "local_work_memory_write",
		"local_work_cloud_handoff", "local_work_index_local_embeddings", "local_work_index_remote_embeddings",
		"local_work_index_model_mirror_url", "local_work_web", "local_work_host_intel",
		"local_work_computer_use", "local_work_computer_use_apps_allow", "local_work_computer_use_apps_deny",
		"local_work_browser", "local_work_browser_agent", "local_work_browser_allow_domains",
		"local_work_browser_deny_domains", "local_work_browser_http", "local_work_browser_private_network",
		"local_work_folder_trust", "local_work_full_auto"} {
		if !keys[key] {
			t.Errorf("field %q missing", key)
		}
	}
	if len(keys) != 42 {
		t.Errorf("section declares %d fields, want the ADR's 7, contract 1.3's 6, contract 1.5's 11, ADR-0034's 1, "+
			"contract 1.9's 3, #1238's 2, ADR-0047's 3, ADR-0048's 6, contract 1.45's 1 and ADR-0061's 2", len(keys))
	}
	for _, field := range section.fields {
		if field["key"] == "notification_preview" {
			if enum, _ := field["enum"].([]string); len(enum) != 2 || enum[0] != "none" || enum[1] != "title" {
				t.Errorf("notification_preview enum = %v, want [none title]", field["enum"])
			}
		}
		if field["key"] == "local_work_max_sandbox_mode" {
			enum, _ := field["enum"].([]string)
			if strings.Join(enum, ",") != "read-only,workspace-write,full-access" {
				t.Errorf("local_work_max_sandbox_mode enum = %v", field["enum"])
			}
		}
		// Every local_work field but the switch itself shows only when local
		// work is allowed.
		if key, _ := field["key"].(string); strings.HasPrefix(key, "local_work_") && key != "local_work_allowed" {
			visible, _ := field["visible_when"].(map[string]any)
			if visible["field"] != "local_work_allowed" || visible["value"] != true {
				t.Errorf("%s visible_when = %v, want local_work_allowed=true", key, field["visible_when"])
			}
		}
	}
}
