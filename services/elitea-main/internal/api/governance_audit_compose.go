package api

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"

// mustGovernanceAudit is the security audit appender of the governance
// handler (issue 2636). Its only failure is an invalid source name, a
// programming error, so composition stops rather than mounting guardrail
// writes that are not audited.
func mustGovernanceAudit() securityaudit.Appender {
	appender, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		panic("api: the governance security audit appender: " + err.Error())
	}
	return appender
}
