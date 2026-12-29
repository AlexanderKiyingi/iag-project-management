package consumer

import (
	"testing"

	"github.com/iag/project-management/backend/internal/models"
)

func moneyDoc() *models.Document {
	return &models.Document{Projects: map[string]models.Project{
		"p1": {ID: "p1", Code: "PRJ-1", LinkedContracts: []models.ProjectContractLink{{No: "CT-1", Name: "Borehole", Status: "Active"}}},
	}}
}

func linkOf(t *testing.T, d *models.Document, no string) models.ProjectContractLink {
	t.Helper()
	for _, l := range d.Projects["p1"].LinkedContracts {
		if l.No == no {
			return l
		}
	}
	t.Fatalf("no link %s", no)
	return models.ProjectContractLink{}
}

func TestApplyContractPaymentAuthorizedThenPaid(t *testing.T) {
	d := moneyDoc()
	auth := models.ProjectContractPayment{ID: "pay-1", Payable: 400, Status: "Authorized"}
	if !applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", auth) {
		t.Fatal("authorized changed nothing")
	}
	if applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", auth) {
		t.Fatal("redelivered authorization changed the project")
	}
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", models.ProjectContractPayment{ID: "pay-2", Payable: 100, Status: "Authorized"})
	if !applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", models.ProjectContractPayment{ID: "pay-1", Payable: 400, Status: "Paid"}) {
		t.Fatal("paid changed nothing")
	}
	// A late authorization does not undo the payment.
	if applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", auth) {
		t.Fatal("late authorization changed a paid payment")
	}
	l := linkOf(t, d, "CT-1")
	if l.Authorized != 500 || l.Paid != 400 || l.ContractID != "c-1" || l.Currency != "UGX" || len(l.Payments) != 2 || l.Name != "Borehole" {
		t.Fatalf("link = %+v", l)
	}
}

func TestApplyContractPaymentAddsMissingLinkAndIgnoresUnknownProject(t *testing.T) {
	d := moneyDoc()
	if applyContractPayment(d, "PRJ-unknown", "CT-9", "", "UGX", models.ProjectContractPayment{ID: "x", Payable: 1, Status: "Paid"}) {
		t.Fatal("unknown project changed")
	}
	if !applyContractPayment(d, "p1", "CT-9", "c-9", "USD", models.ProjectContractPayment{ID: "x", Payable: 7, Status: "Paid"}) {
		t.Fatal("payment on an unlinked contract was dropped")
	}
	if l := linkOf(t, d, "CT-9"); l.Paid != 7 || l.Authorized != 7 || l.Currency != "USD" {
		t.Fatalf("link = %+v", l)
	}
}

func TestContractLifecycleKeepsMoney(t *testing.T) {
	d := moneyDoc()
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", models.ProjectContractPayment{ID: "pay-1", Payable: 250, Status: "Paid"})
	p := d.Projects["p1"]
	p.LinkedContracts[0].Value = 1000
	d.Projects["p1"] = p
	upsertProjectContractLink(d, "p1", models.ProjectContractLink{No: "CT-1", Name: "Borehole (renamed)", Status: "Completed"}, false)
	l := linkOf(t, d, "CT-1")
	if l.Paid != 250 || l.Value != 1000 || len(l.Payments) != 1 || l.Status != "Completed" || l.Name != "Borehole (renamed)" {
		t.Fatalf("link = %+v", l)
	}
}

func TestWithProjectContractVariationValue(t *testing.T) {
	d := moneyDoc()
	set := func(v float64) bool {
		return withProjectContract(d, "PRJ-1", "CT-1", func(l *models.ProjectContractLink) bool {
			if l.Value == v {
				return false
			}
			l.Value = v
			return true
		})
	}
	if !set(1200) || set(1200) {
		t.Fatal("variation value not idempotent")
	}
	if linkOf(t, d, "CT-1").Value != 1200 {
		t.Fatal("value not set")
	}
}

func TestNumberField(t *testing.T) {
	data := map[string]any{"a": 12.5, "b": "7", "c": true}
	if numberField(data, "a") != 12.5 || numberField(data, "b") != 7 || numberField(data, "c") != 0 || numberField(data, "z") != 0 {
		t.Fatal("numberField")
	}
}

func TestContractPaymentsKeepCurrenciesApart(t *testing.T) {
	d := moneyDoc()
	ugx := func(id string, n float64, st string) models.ProjectContractPayment {
		return models.ProjectContractPayment{ID: id, Payable: n, Status: st, Currency: "UGX"}
	}
	usd := func(id string, n float64, st string) models.ProjectContractPayment {
		return models.ProjectContractPayment{ID: id, Payable: n, Status: st, Currency: "USD"}
	}
	// The first event is a USD payment on a UGX contract: the link takes
	// the contract's currency, not the payment's.
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", usd("u1", 300, "Paid"))
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", usd("u2", 200, "Authorized"))
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", ugx("g1", 1000, "Authorized"))
	l := linkOf(t, d, "CT-1")
	if l.Currency != "UGX" || l.Authorized != 1000 || l.Paid != 0 {
		t.Fatalf("main = %+v", l)
	}
	if l.OtherAuthorized["USD"] != 500 || l.OtherPaid["USD"] != 300 || len(l.OtherAuthorized) != 1 {
		t.Fatalf("other = %v / %v", l.OtherAuthorized, l.OtherPaid)
	}
	// An event without contractCurrency (older contract-management) does not
	// move the main currency.
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "", usd("u3", 50, "Authorized"))
	if l = linkOf(t, d, "CT-1"); l.Currency != "UGX" || l.OtherAuthorized["USD"] != 550 {
		t.Fatalf("after legacy event = %+v", l)
	}
	// The contract's main currency changes to USD: the sums swap sides.
	if !applyContractValues(&l, "", 0, "USD", nil, false) {
		t.Fatal("currency change not applied")
	}
	if l.Authorized != 550 || l.Paid != 300 || l.OtherAuthorized["UGX"] != 1000 || l.OtherPaid != nil {
		t.Fatalf("after switch = %+v", l)
	}
}

func TestVariationAddsOtherCurrencyValue(t *testing.T) {
	d := moneyDoc()
	set := func(main string, value float64, others map[string]float64, has bool) bool {
		return withProjectContract(d, "PRJ-1", "CT-1", func(l *models.ProjectContractLink) bool {
			return applyContractValues(l, "c-1", value, main, others, has)
		})
	}
	if !set("UGX", 1000, map[string]float64{"USD": 40000}, true) {
		t.Fatal("variation changed nothing")
	}
	if set("UGX", 1000, map[string]float64{"USD": 40000}, true) {
		t.Fatal("redelivered variation changed the project")
	}
	l := linkOf(t, d, "CT-1")
	if l.Value != 1000 || l.Currency != "UGX" || l.OtherValues["USD"] != 40000 {
		t.Fatalf("link = %+v", l)
	}
	// A lifecycle event without otherValues keeps them; one with {} clears.
	upsertProjectContractLink(d, "p1", models.ProjectContractLink{No: "CT-1", Status: "Active"}, false)
	if linkOf(t, d, "CT-1").OtherValues["USD"] != 40000 {
		t.Fatal("lifecycle event dropped other values")
	}
	upsertProjectContractLink(d, "p1", models.ProjectContractLink{No: "CT-1", Status: "Active", OtherValues: map[string]float64{}}, false)
	if len(linkOf(t, d, "CT-1").OtherValues) != 0 {
		t.Fatal("empty otherValues did not clear")
	}
}

func TestCurrencyMapField(t *testing.T) {
	m, ok := currencyMapField(map[string]any{"o": map[string]any{"usd": 5.0, "EUR": "7"}}, "o")
	if !ok || m["USD"] != 5 || m["EUR"] != 7 {
		t.Fatalf("map = %v %v", m, ok)
	}
	if _, ok := currencyMapField(map[string]any{}, "o"); ok {
		t.Fatal("absent key read as present")
	}
	if got := describeValues("UGX", 1000, map[string]float64{"USD": 4, "EUR": 2}); got != "UGX 1000.00 + EUR 2.00 + USD 4.00" {
		t.Fatal(got)
	}
}

func TestMovingAContractBetweenProjects(t *testing.T) {
	d := &models.Document{Projects: map[string]models.Project{
		"p1": {ID: "p1", Code: "PRJ-1", LinkedContracts: []models.ProjectContractLink{{No: "CT-1"}, {No: "CT-2"}}},
		"p2": {ID: "p2", Code: "PRJ-2"},
	}}
	if !projectHasContract(d, "PRJ-1", "CT-1") || projectHasContract(d, "p2", "CT-1") || projectHasContract(d, "nope", "CT-1") {
		t.Fatal("projectHasContract")
	}
	// Link on the new project (by code), then detach from the old one only.
	if !upsertProjectContractLink(d, "PRJ-2", models.ProjectContractLink{No: "CT-1", Name: "Pumps"}, false) {
		t.Fatal("link on new project")
	}
	if !removeProjectContractLink(d, "PRJ-1", "CT-1") {
		t.Fatal("detach from old project")
	}
	if removeProjectContractLink(d, "PRJ-1", "CT-1") {
		t.Fatal("second detach changed something")
	}
	if got := d.Projects["p1"].LinkedContracts; len(got) != 1 || got[0].No != "CT-2" {
		t.Fatalf("old project = %+v", got)
	}
	if !projectHasContract(d, "p2", "CT-1") {
		t.Fatal("new project lost the contract")
	}
	if removeProjectContractLink(d, "nope", "CT-2") {
		t.Fatal("unknown project changed")
	}
}

// The manager's name follows contract-management: an event without one (an
// older service) keeps it, and an empty one clears it.
func TestContractManagerFollows(t *testing.T) {
	d := &models.Document{Projects: map[string]models.Project{"p1": {ID: "p1"}}}
	steps := []struct {
		name string
		sent bool
		want string
	}{{"Ann Akello", true, "Ann Akello"}, {"", false, "Ann Akello"}, {"Ben Okot", true, "Ben Okot"}, {"", true, ""}}
	for i, s := range steps {
		upsertProjectContractLink(d, "p1", models.ProjectContractLink{No: "CT-1", ManagerName: s.name}, s.sent)
		if got := d.Projects["p1"].LinkedContracts[0].ManagerName; got != s.want {
			t.Fatalf("step %d: %q, want %q", i, got, s.want)
		}
	}
}
