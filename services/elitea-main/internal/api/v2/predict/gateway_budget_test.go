package predict

import (
	"net/http"
	"strings"
	"testing"
)

func TestBudgetRefusalKeepsTheGatewaysCode(t *testing.T) {
	t.Parallel()

	member := budgetRefusal(http.StatusPaymentRequired, strings.NewReader(`{"error":{"message":"member budget exhausted for this billing period","code":"member_budget_exceeded"}}`))
	if !member.BudgetRefused() || !member.MemberBudget() || member.EstimateOnly {
		t.Errorf("member refusal = %+v", member)
	}
	estimate := budgetRefusal(http.StatusPaymentRequired, strings.NewReader(`{"error":{"message":"the estimated cost of this request exceeds the remaining project budget for this billing period","code":"insufficient_quota"}}`))
	if !estimate.EstimateOnly || estimate.MemberBudget() {
		t.Errorf("estimate refusal = %+v", estimate)
	}
	if other := budgetRefusal(http.StatusBadGateway, strings.NewReader(`{"error":{"code":"x"}}`)); other.BudgetRefused() || other.Code != "" {
		t.Errorf("a 502 is not a budget refusal: %+v", other)
	}
	if bad := budgetRefusal(http.StatusPaymentRequired, strings.NewReader(`not json`)); !bad.BudgetRefused() || bad.EstimateOnly {
		t.Errorf("an unreadable body is still a budget refusal: %+v", bad)
	}
}

// A 402 the model provider answered (scope "provider") is not a budget of this
// platform: BudgetRefused and BudgetExhausted are false, so no caller names a
// budget and the run brief keeps its retries. The estimate refusal is a budget
// refusal that is not exhausted (issue 4904).
func TestAProviderRefusalIsNotAPlatformBudgetRefusal(t *testing.T) {
	provider := budgetRefusal(http.StatusPaymentRequired, strings.NewReader(`{"error":{"message":"quota","code":"insufficient_quota","scope":"provider"}}`))
	if provider.Scope != "provider" || provider.BudgetRefused() || provider.BudgetExhausted() {
		t.Fatalf("provider refusal read as a budget refusal: %+v", provider)
	}
	project := budgetRefusal(http.StatusPaymentRequired, strings.NewReader(`{"error":{"message":"project budget exhausted","code":"insufficient_quota","scope":"project"}}`))
	if !project.BudgetRefused() || !project.BudgetExhausted() {
		t.Fatalf("project refusal: %+v", project)
	}
	estimate := budgetRefusal(http.StatusPaymentRequired, strings.NewReader(`{"error":{"message":"the estimated cost of this request exceeds the remaining project budget","code":"insufficient_quota","scope":"project"}}`))
	if !estimate.BudgetRefused() || estimate.BudgetExhausted() {
		t.Fatalf("estimate refusal: %+v", estimate)
	}
}
