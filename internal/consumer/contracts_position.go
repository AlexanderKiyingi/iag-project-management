package consumer

import (
	"context"
	"fmt"
	"strings"
	"time"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/iag/project-management/backend/internal/models"
)

// TypeGovContractSynced carries a contract whole, with where its payments
// stand (paymentPosition), after every change to either and whenever Contract
// Management sends all its contracts again. The payment events in
// contracts_money.go tell PM about one step each; this one puts the project
// right when a step was missed, or happened before the contract was linked.
const TypeGovContractSynced = "contracts.governance_contract.synced"

// handleContractSynced refreshes the contract on its project. A contract with
// no project, or on one PM does not have, is skipped. Moving a contract off a
// project is handleContractUpdated's job: this event does not say where it was.
func (h *Handler) handleContractSynced(ctx context.Context, env platformevents.Envelope) error {
	no := strings.TrimSpace(stringField(env.Data, "number"))
	if no == "" {
		return nil
	}
	owner, projectID, ok := h.resolveContractProject(ctx, env.Data)
	if !ok {
		return nil
	}
	_, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
		isNew := projectKnown(d, projectID) && !projectHasContract(d, projectID, no)
		if applyContractSynced(d, projectID, no, env) && isNew {
			models.AppendAudit(d, "contracts", env.Type,
				fmt.Sprintf("Contract %s (%s) linked to project %s", no, stringField(env.Data, "name"), projectID), nil)
		}
		return nil
	})
	return err
}

func projectKnown(d *models.Document, ref string) bool {
	_, ok := projectKey(d, ref)
	return ok
}

// applyContractSynced writes the contract and its payments onto the project's
// link, adding the link when there is none. An event older than what the link
// holds changes nothing.
func applyContractSynced(d *models.Document, projectID, no string, env platformevents.Envelope) bool {
	pos, hasPos := env.Data["paymentPosition"].(map[string]any)
	asOf := stringField(pos, "asOf")
	if key, ok := projectKey(d, projectID); ok {
		for _, l := range d.Projects[key].LinkedContracts {
			if l.No == no && olderTime(asOf, l.PositionAt) {
				return false
			}
		}
	}
	others, hasOthers := currencyMapField(env.Data, "otherValues")
	return withProjectContract(d, projectID, no, func(l *models.ProjectContractLink) bool {
		if l.LinkedAt == "" {
			l.LinkedAt = env.Time
		}
		l.Name = stringField(env.Data, "name")
		l.Status = stringField(env.Data, "status")
		if _, ok := env.Data["managerName"]; ok {
			l.ManagerName = strings.TrimSpace(stringField(env.Data, "managerName"))
		}
		applyContractValues(l, stringField(env.Data, "contractId"), numberField(env.Data, "value"),
			currencyCode(stringField(env.Data, "currency")), others, hasOthers)
		if hasPos {
			l.PositionAt = asOf
			l.Payments = positionPayments(pos)
			l.Position = positionFigures(pos)
			sumContractPayments(l)
		}
		return true
	})
}

// olderTime reports whether a is before b; unreadable times are never older.
func olderTime(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	return errA == nil && errB == nil && ta.Before(tb)
}

func positionPayments(pos map[string]any) []models.ProjectContractPayment {
	var out []models.ProjectContractPayment
	for _, p := range objects(pos, "payments") {
		id := stringField(p, "paymentId")
		if id == "" {
			continue
		}
		out = append(out, models.ProjectContractPayment{
			ID: id, Payable: numberField(p, "payable"), Status: stringField(p, "status"),
			At: stringField(p, "at"), Currency: currencyCode(stringField(p, "currency")),
			Milestone: stringField(p, "milestone"), Retention: numberField(p, "retentionAmount"),
		})
	}
	return out
}

func positionFigures(pos map[string]any) []models.ProjectContractPosition {
	var out []models.ProjectContractPosition
	for _, c := range objects(pos, "currencies") {
		out = append(out, models.ProjectContractPosition{
			Currency: currencyCode(stringField(c, "currency")), Scheduled: numberField(c, "scheduled"),
			InApproval: numberField(c, "inApproval"), RetentionHeld: numberField(c, "retentionHeld"),
			RetentionReleased: numberField(c, "retentionReleased"),
		})
	}
	return out
}

// objects reads an array of JSON objects, skipping anything else.
func objects(data map[string]any, key string) []map[string]any {
	raw, _ := data[key].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
