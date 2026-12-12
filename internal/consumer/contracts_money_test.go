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
	upsertProjectContractLink(d, "p1", models.ProjectContractLink{No: "CT-1", Name: "Borehole (renamed)", Status: "Completed"})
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
