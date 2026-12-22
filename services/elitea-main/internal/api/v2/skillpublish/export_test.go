package skillpublish

// IssueValidationTokenForTest mints the token publish_skill_validate issued for
// this content before a secret was a critical finding.
func (h *Handler) IssueValidationTokenForTest(versionID, name, description, instructions string) string {
	return h.issueValidationToken(versionID, contentHash(name, description, instructions))
}
