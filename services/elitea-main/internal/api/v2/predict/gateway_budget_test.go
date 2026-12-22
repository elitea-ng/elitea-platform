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
