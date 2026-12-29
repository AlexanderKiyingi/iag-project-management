package consumer

import (
	"encoding/json"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/iag/project-management/backend/internal/models"
)

func syncedEvent(t *testing.T, asOf, payments string) platformevents.Envelope {
	t.Helper()
	raw := `{"contractId":"c-1","number":"CT-1","name":"Borehole","status":"Active","value":1000,"currency":"UGX",
	  "otherValues":{"USD":50},"managerName":"Ann Akello","pmProjectId":"PRJ-1","paymentPosition":{"asOf":"` + asOf + `",
	  "currencies":[{"currency":"UGX","value":1000,"scheduled":700,"inApproval":90,"authorized":630,"paid":360,"retentionHeld":45,"retentionReleased":25},
	                {"currency":"USD","value":50,"scheduled":50}],"payments":` + payments + `}}`
	env := platformevents.Envelope{Type: TypeGovContractSynced, Time: "2026-12-29T12:00:00Z"}
	if err := json.Unmarshal([]byte(raw), &env.Data); err != nil {
		t.Fatal(err)
	}
	return env
}

const threePayments = `[{"paymentId":"p1","milestone":"Slab","currency":"UGX","amount":400,"retentionAmount":40,"payable":360,"status":"Paid","at":"2026-12-01T00:00:00Z"},
  {"paymentId":"p2","milestone":"Roof","currency":"UGX","amount":300,"retentionAmount":30,"payable":270,"status":"Authorized","at":"2026-12-02T00:00:00Z"},
  {"paymentId":"p3","milestone":"Paint","currency":"UGX","amount":100,"retentionAmount":10,"payable":90,"status":"In approval","at":"2026-12-03T00:00:00Z"}]`

// A contract linked after it had already been paid arrives with everything.
func TestContractSyncedFillsALateLink(t *testing.T) {
	d := &models.Document{Projects: map[string]models.Project{"p1": {ID: "p1", Code: "PRJ-1"}}}
	if !applyContractSynced(d, "PRJ-1", "CT-1", syncedEvent(t, "2026-12-29T12:00:00Z", threePayments)) {
		t.Fatal("changed nothing")
	}
	l := linkOf(t, d, "CT-1")
	// A payment still in approval is listed but is not authorized money.
	if l.Authorized != 630 || l.Paid != 360 || l.Value != 1000 || l.OtherValues["USD"] != 50 || len(l.Payments) != 3 {
		t.Fatalf("link = %+v", l)
	}
	if l.Name != "Borehole" || l.ManagerName != "Ann Akello" || l.ContractID != "c-1" || l.LinkedAt == "" || l.Payments[0].Milestone != "Slab" {
		t.Fatalf("link = %+v", l)
	}
	if len(l.Position) != 2 || l.Position[0].InApproval != 90 || l.Position[0].RetentionHeld != 45 || l.Position[0].RetentionReleased != 25 {
		t.Fatalf("position = %+v", l.Position)
	}
}

func TestContractSyncedReplacesAndIgnoresOlder(t *testing.T) {
	d := moneyDoc()
	applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", models.ProjectContractPayment{ID: "gone", Payable: 5, Status: "Authorized"})
	applyContractSynced(d, "PRJ-1", "CT-1", syncedEvent(t, "2026-12-29T12:00:00Z", threePayments))
	if l := linkOf(t, d, "CT-1"); len(l.Payments) != 3 || l.Authorized != 630 {
		t.Fatalf("a payment no longer on the contract stayed: %+v", l)
	}
	if applyContractSynced(d, "PRJ-1", "CT-1", syncedEvent(t, "2026-12-29T11:59:59.5Z", `[]`)) || len(linkOf(t, d, "CT-1").Payments) != 3 {
		t.Fatal("an older event replaced a newer position")
	}
	// The one-step events still apply on top: in approval becomes authorized.
	if !applyContractPayment(d, "PRJ-1", "CT-1", "c-1", "UGX", models.ProjectContractPayment{ID: "p3", Payable: 90, Status: "Authorized", Currency: "UGX"}) {
		t.Fatal("authorization changed nothing")
	}
	if l := linkOf(t, d, "CT-1"); l.Authorized != 720 {
		t.Fatalf("authorized = %v", l.Authorized)
	}
	// All payments gone.
	applyContractSynced(d, "PRJ-1", "CT-1", syncedEvent(t, "2026-12-29T13:00:00Z", `[]`))
	if l := linkOf(t, d, "CT-1"); len(l.Payments) != 0 || l.Paid != 0 || l.Authorized != 0 {
		t.Fatalf("link = %+v", l)
	}
}

// Without a position (it could not be read) the money stays; an unknown
// project changes nothing.
func TestContractSyncedWithoutPosition(t *testing.T) {
	d := moneyDoc()
	applyContractSynced(d, "PRJ-1", "CT-1", syncedEvent(t, "2026-12-29T12:00:00Z", threePayments))
	env := syncedEvent(t, "2026-12-29T13:00:00Z", `[]`)
	delete(env.Data, "paymentPosition")
	env.Data["status"] = "Completed"
	applyContractSynced(d, "PRJ-1", "CT-1", env)
	if l := linkOf(t, d, "CT-1"); l.Status != "Completed" || l.Paid != 360 || len(l.Position) != 2 {
		t.Fatalf("link = %+v", l)
	}
	if applyContractSynced(d, "PRJ-none", "CT-1", env) {
		t.Fatal("unknown project changed")
	}
}

// A lifecycle event after the position keeps the position.
func TestContractLifecycleKeepsPosition(t *testing.T) {
	d := moneyDoc()
	applyContractSynced(d, "PRJ-1", "CT-1", syncedEvent(t, "2026-12-29T12:00:00Z", threePayments))
	upsertProjectContractLink(d, "p1", models.ProjectContractLink{No: "CT-1", Name: "Borehole", Status: "Active"}, false)
	if l := linkOf(t, d, "CT-1"); len(l.Position) != 2 || l.PositionAt == "" || l.Authorized != 630 {
		t.Fatalf("link = %+v", l)
	}
}
