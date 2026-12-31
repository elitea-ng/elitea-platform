package toolcategory

import (
	"slices"
	"testing"
)

// discoveryDeclarations is what ADR-0080 decided for the built-in tools that
// a chat can start through auto-discovery: per toolkit type, the tools that
// only read and the tools that create or edit a record inside the connected
// system. A tool in neither list is on the "asks by design" list or is
// declared another category; this table never names it. Each story adds its
// toolkit types here.
var discoveryDeclarations = map[string]struct{ read, write []string }{
	// S5a: Atlassian, wikis, office.
	"jira": {write: []string{
		"create_issue", "update_issue", "modify_labels", "set_issue_status", "link_issues",
		"add_file_to_issue_description",
	}},
	"confluence": {write: []string{
		"create_page", "create_pages", "update_page_by_id", "update_page_by_title", "update_pages",
		"update_labels", "add_file_to_page",
	}},
	"wikis_query": {read: []string{"read_wiki_page", "search_symbols"}},
	"wiki_query":  {read: []string{"list_wikis"}},
	"xlsx": {
		read:  []string{"list_sheets", "read_range", "sheet_to_markdown"},
		write: []string{"create_workbook", "add_sheet", "rename_sheet", "write_cells", "add_chart"},
	},
	"docx": {
		read: []string{"read_document", "list_placeholders"},
		write: []string{
			"create_document", "add_heading", "add_paragraph", "set_paragraph_text", "add_table",
			"set_table_cell", "add_image", "add_chart", "replace_placeholders", "export_pdf", "render_page",
		},
	},
	"pptx": {
		read: []string{"list_placeholders", "design_check", "to_markdown"},
		write: []string{
			"replace_placeholders", "create_presentation", "add_slide", "move_slide", "set_title", "set_text",
			"add_bullets", "add_table", "set_table_cell", "add_chart", "add_image", "set_notes", "apply_theme",
			"render_preview", "export_pdf",
		},
	},
	// S5b: GitHub, GitLab, Bitbucket.
	"github": {write: []string{
		"apply_git_patch", "apply_git_patch_from_file", "create_branch", "create_file", "create_issue",
		"create_issue_on_project", "create_milestone", "create_pull_request", "set_active_branch",
		"update_file", "update_issue", "update_issue_on_project", "update_milestone",
	}},
	"gitlab": {write: []string{
		"create_branch", "create_pull_request", "create_file", "update_file", "append_file", "set_active_branch",
	}},
	"gitlab_org": {write: []string{
		"create_branch", "set_active_branch", "create_pull_request", "create_file", "update_file", "append_file",
	}},
	"bitbucket": {write: []string{
		"create_branch", "create_pull_request", "create_file", "update_file", "set_active_branch",
	}},
	// S5c: Azure DevOps, SharePoint, Slack.
	"ado_boards": {write: []string{
		"create_work_item", "update_work_item", "link_work_items", "link_work_items_to_wiki_page",
	}},
	"ado_repos": {write: []string{
		"create_branch", "create_file", "create_pull_request", "update_file", "set_active_branch",
	}},
	"sharepoint": {write: []string{
		"create_list_item", "upload_file", "onenote_create_notebook", "onenote_create_section",
		"onenote_create_page", "onenote_update_page", "onenote_replace_page_content",
	}},
}

// Every tool of the table resolves to the category the story gave it, and
// is declared (not the default).
func TestDiscoveryDeclarationsResolve(t *testing.T) {
	t.Parallel()
	for toolkit, tools := range discoveryDeclarations {
		for want, names := range map[Category][]string{Read: tools.read, Write: tools.write} {
			for _, name := range names {
				if got := Of(toolkit, name); got != want {
					t.Errorf("Of(%q, %q) = %q, want %q", toolkit, name, got, want)
				}
				if !Declared(toolkit, name) {
					t.Errorf("%s.%s is not declared", toolkit, name)
				}
			}
		}
	}
}

// A tool that notifies people, publishes, removes or takes a raw request or
// a model call stays undeclared: it resolves to the default and is not
// declared. The list is the part of "asks by design" this story decided.
func TestToolsThatAskByDesignStayUndeclared(t *testing.T) {
	t.Parallel()
	for toolkit, names := range map[string][]string{
		"jira":        {"execute_generic_rq"},
		"confluence":  {"execute_generic_confluence"},
		"wikis_query": {"ask", "deep_research", "search_wiki", "search_code", "read_source"},
		"wiki_query":  {"resolve_and_ask", "resolve_and_deep_research", "delete_wiki"},
		"inventory_search": {
			"investigate", "read_file", "search_code", "get_entity_content",
		},
		"ado_boards": {"attach_file_to_work_item", "unlink_work_items_from_wiki_page"},
		"slack":      {"create_slack_channel", "invite_to_conversation"},
		"github":     {"trigger_workflow"},
		"bitbucket":  {"close_pull_request"},
		"xlsx":       {"delete_sheet", "clear_range"},
		"pptx":       {"delete_slide", "fill_template", "translate_presentation"},
	} {
		for _, name := range names {
			if Declared(toolkit, name) || Of(toolkit, name) != Default {
				t.Errorf("%s.%s is declared (%q); it asks by design", toolkit, name, Of(toolkit, name))
			}
		}
	}
}

// Only the two categories of this ADR's stories are added by them: no
// external_send and no delete come from the table.
func TestDiscoveryDeclarationsAreReadOrWrite(t *testing.T) {
	t.Parallel()
	for toolkit, tools := range discoveryDeclarations {
		for _, name := range slices.Concat(tools.read, tools.write) {
			if category := Of(toolkit, name); category != Read && category != Write {
				t.Errorf("%s.%s is %q", toolkit, name, category)
			}
		}
	}
}
