package portfolio

import (
	"math"
	"testing"
)

func approxEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestNewCleanStateHasZeroShareholdersAndNoDemoData(t *testing.T) {
	st := NewCleanState()
	if st.Meta.IsDemo {
		t.Fatal("expected IsDemo=false")
	}
	if st.Cash.USD != 0 || st.Cash.EUR != 0 {
		t.Fatalf("expected zero cash, got %+v", st.Cash)
	}
	if len(st.Shareholders) != 0 || len(st.Projects) != 0 || len(st.Expenses) != 0 || len(st.Journal) != 0 || len(st.Contributions) != 0 {
		t.Fatal("expected completely empty shareholders, projects, expenses, journal, contributions")
	}
}

func TestShareholderCRUDAndDepositWithdrawExpenseStorno(t *testing.T) {
	st := NewCleanState()
	st.Meta.EurToUsd = 1.10

	if err := ApplyCreateShareholder(&st, CreateShareholderReq{Name: "Partner A"}); err != nil {
		t.Fatalf("ApplyCreateShareholder failed: %v", err)
	}
	if err := ApplyCreateShareholder(&st, CreateShareholderReq{Name: "Partner B"}); err != nil {
		t.Fatalf("ApplyCreateShareholder B failed: %v", err)
	}
	if err := ApplyCreateShareholder(&st, CreateShareholderReq{Name: "partner a"}); err == nil {
		t.Fatal("expected duplicate shareholder error")
	}

	shAID := st.Shareholders[0].ID
	if err := ApplyUpdateShareholder(&st, UpdateShareholderReq{ID: shAID, Name: "Partner Alpha"}); err != nil {
		t.Fatalf("ApplyUpdateShareholder failed: %v", err)
	}
	if st.Shareholders[0].Name != "Partner Alpha" {
		t.Fatalf("expected renamed shareholder, got %s", st.Shareholders[0].Name)
	}

	if err := ApplyDeposit(&st, DepositReq{
		Target:   shAID,
		Date:     "2026-12-01",
		Amount:   1000,
		Currency: "EUR",
		Note:     "Initial",
	}); err != nil {
		t.Fatalf("ApplyDeposit EUR failed: %v", err)
	}
	if !approxEqual(st.Cash.EUR, 1000, 1e-6) {
		t.Fatalf("expected 1000 EUR cash, got %v", st.Cash.EUR)
	}
	if !approxEqual(st.Shareholders[0].DepositsUSD, 1100, 1e-6) {
		t.Fatalf("expected 1100 USD deposit, got %v", st.Shareholders[0].DepositsUSD)
	}
	if st.Journal[0].Entity != "Partner Alpha" {
		t.Fatalf("expected journal entity Partner Alpha, got %s", st.Journal[0].Entity)
	}

	if err := ApplyDeposit(&st, DepositReq{
		Target:   "NEUTRAL",
		Date:     "2026-12-01",
		Amount:   500,
		Currency: "USD",
	}); err != nil {
		t.Fatalf("ApplyDeposit NEUTRAL failed: %v", err)
	}
	if len(st.NeutralDeposits) != 1 || !approxEqual(st.Cash.USD, 500, 1e-6) {
		t.Fatalf("unexpected neutral deposit state: %+v", st.NeutralDeposits)
	}

	if err := ApplyExpense(&st, ExpenseReq{
		Date:     "2026-12-01",
		Text:     "Too big",
		Amount:   600,
		Currency: "USD",
	}); err == nil {
		t.Fatal("expected insufficient cash error")
	}

	if err := ApplyExpense(&st, ExpenseReq{
		Date:     "2026-12-01",
		Text:     "Filing Fee",
		Amount:   200,
		Currency: "USD",
	}); err != nil {
		t.Fatalf("ApplyExpense failed: %v", err)
	}
	if !approxEqual(st.Cash.USD, 300, 1e-6) {
		t.Fatalf("expected 300 USD cash after expense, got %v", st.Cash.USD)
	}

	expID := st.Expenses[0].ID
	if err := ApplyCancelExpense(&st, CancelExpenseReq{ID: expID}); err != nil {
		t.Fatalf("ApplyCancelExpense failed: %v", err)
	}
	if !approxEqual(st.Cash.USD, 500, 1e-6) {
		t.Fatalf("expected 500 USD cash after expense storno, got %v", st.Cash.USD)
	}

	if err := ApplyWithdraw(&st, WithdrawReq{
		Target:   shAID,
		Date:     "2026-12-01",
		Amount:   100,
		Currency: "EUR",
	}); err != nil {
		t.Fatalf("ApplyWithdraw failed: %v", err)
	}
	if !approxEqual(st.Cash.EUR, 900, 1e-6) || !approxEqual(st.Shareholders[0].WithdrawalsUSD, 110, 1e-6) {
		t.Fatalf("unexpected state after withdraw: cash=%+v sh=%+v", st.Cash, st.Shareholders[0])
	}

	shBID := st.Shareholders[1].ID
	if err := ApplyDeleteShareholder(&st, DeleteShareholderReq{ID: shBID}); err != nil {
		t.Fatalf("ApplyDeleteShareholder failed: %v", err)
	}
	if len(st.Shareholders) != 1 {
		t.Fatalf("expected 1 shareholder left, got %d", len(st.Shareholders))
	}
}

func TestProjectLifecycleEditAndDelete(t *testing.T) {
	st := NewCleanState()
	st.Meta.EurToUsd = 1.087955
	st.Cash.USD = 5000

	if err := ApplyCreateShareholder(&st, CreateShareholderReq{Name: "Investor 1"}); err != nil {
		t.Fatalf("ApplyCreateShareholder failed: %v", err)
	}
	shID := st.Shareholders[0].ID

	if err := ApplyCreateProject(&st, CreateProjectReq{
		Name:              "Test Bond",
		Date:              "2025-08-01",
		Category:          "Kapitalmandate",
		Mode:              "UNITS",
		Currency:          "USD",
		Horizon:           "Mittel",
		Risk:              2,
		Units:             4000,
		UnitPrice:         1.0,
		Source:            "SHAREHOLDER",
		ShareholderID:     shID,
		InterestMode:      "MONTHLY",
		InterestRate:      1.0,
		InterestStartDate: "2025-08-01",
	}); err != nil {
		t.Fatalf("ApplyCreateProject failed: %v", err)
	}

	projID := st.Projects[0].ID
	if err := ApplyProjectAction(&st, ProjectActionReq{
		ProjectID: projID,
		Type:      "REVALUE",
		Date:      "2026-11-30",
		Units:     4000,
		UnitPrice: 1.0,
		Note:      "Valuation check",
	}); err != nil {
		t.Fatalf("ApplyProjectAction REVALUE failed: %v", err)
	}
	gotUSD := GetProjectTotalUSD(st.Projects[0], st.Meta.EurToUsd, st.Meta.Stichtag)
	if !approxEqual(gotUSD, 4640.0, 0.01) {
		t.Fatalf("expected 4640 USD with 16m linear interest, got %v", gotUSD)
	}

	if err := ApplyProjectAction(&st, ProjectActionReq{
		ProjectID:         projID,
		Type:              "EDIT_META",
		Date:              "2026-12-01",
		Name:              "Test Bond Renamed",
		Category:          "Beteiligungen",
		Horizon:           "Langfristig",
		Risk:              4,
		InterestMode:      "MONTHLY",
		InterestRate:      1.0,
		InterestStartDate: "2025-08-01",
		Note:              "Updated metadata",
	}); err != nil {
		t.Fatalf("EDIT_META failed: %v", err)
	}
	if st.Projects[0].Name != "Test Bond Renamed" || st.Projects[0].Risk != 4 || st.Projects[0].Category != "Beteiligungen" {
		t.Fatalf("metadata update did not persist: %+v", st.Projects[0])
	}

	if err := ApplyProjectAction(&st, ProjectActionReq{
		ProjectID: projID,
		Type:      "TOP_UP_BUY",
		Date:      "2026-12-01",
		TopUpNet:  1000,
		TopUpFee:  50,
	}); err != nil {
		t.Fatalf("TOP_UP_BUY failed: %v", err)
	}
	if !approxEqual(st.Cash.USD, 3950, 1e-6) {
		t.Fatalf("expected 3950 USD cash remaining, got %v", st.Cash.USD)
	}

	histID := st.Projects[0].History[len(st.Projects[0].History)-1].ID
	if err := ApplyCancelProjectHistory(&st, CancelProjectHistoryReq{
		ProjectID: projID,
		HistoryID: histID,
	}); err != nil {
		t.Fatalf("CancelProjectHistory failed: %v", err)
	}

	if err := ApplyChecklist(&st, ChecklistReq{
		Date:       "2026-12-05",
		ProjectIDs: []string{projID},
	}); err != nil {
		t.Fatalf("ApplyChecklist failed: %v", err)
	}
	if st.Projects[0].LastCheckedDate != "2026-12-05" {
		t.Fatalf("expected lastCheckedDate 2026-12-05, got %s", st.Projects[0].LastCheckedDate)
	}

	if err := ApplyDeleteProject(&st, DeleteProjectReq{ProjectID: projID}); err != nil {
		t.Fatalf("ApplyDeleteProject failed: %v", err)
	}
	if len(st.Projects) != 0 {
		t.Fatalf("expected 0 projects after delete, got %d", len(st.Projects))
	}
}
