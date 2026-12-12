package consumer

import (
	"context"
	"fmt"
	"math"
	"strings"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/iag/project-management/backend/internal/models"
)

// Contract money on projects. contract-management's payment and variation
// events name the contract's Project Management project (pmProjectId); PM
// records them on the project's linked contract so the project shows what the
// contract is worth, what has been authorized and what has been paid.
const (
	TypeContractPaymentAuthorized = "contracts.payment.authorized"
	TypeContractPaymentPaid       = "contracts.payment.paid"
	TypeContractVariationApproved = "contracts.variation.approved"
)

// handleContractPayment records an authorized or paid contract payment on its
// project. Events with no project are not PM's and are skipped.
func (h *Handler) handleContractPayment(ctx context.Context, env platformevents.Envelope, status string) error {
	owner, projectID, ok := h.resolveContractProject(ctx, env.Data)
	if !ok {
		return nil
	}
	no := stringField(env.Data, "contractNumber")
	paymentID := stringField(env.Data, "paymentId")
	if no == "" || paymentID == "" {
		return platformevents.Permanent(fmt.Errorf("%s missing contractNumber or paymentId", env.Type))
	}
	pay := models.ProjectContractPayment{
		ID: paymentID, Payable: numberField(env.Data, "payable"), Status: status, At: env.Time,
	}
	contractID, currency := stringField(env.Data, "contractId"), stringField(env.Data, "currency")
	_, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
		if applyContractPayment(d, projectID, no, contractID, currency, pay) {
			models.AppendAudit(d, "contracts", env.Type,
				fmt.Sprintf("Contract %s payment %s %s: %s %.2f", no, paymentID, strings.ToLower(status), currency, pay.Payable), nil)
		}
		return nil
	})
	return err
}

// handleContractVariation sets the linked contract's value to the value after
// an approved variation.
func (h *Handler) handleContractVariation(ctx context.Context, env platformevents.Envelope) error {
	owner, projectID, ok := h.resolveContractProject(ctx, env.Data)
	if !ok {
		return nil
	}
	no := stringField(env.Data, "contractNumber")
	if no == "" {
		return platformevents.Permanent(fmt.Errorf("%s missing contractNumber", env.Type))
	}
	value := numberField(env.Data, "contractValue")
	_, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
		changed := withProjectContract(d, projectID, no, func(l *models.ProjectContractLink) bool {
			if l.ContractID == "" {
				l.ContractID = stringField(env.Data, "contractId")
			}
			if c := stringField(env.Data, "currency"); c != "" {
				l.Currency = c
			}
			if value == 0 || l.Value == value {
				return false
			}
			l.Value = value
			return true
		})
		if changed {
			models.AppendAudit(d, "contracts", env.Type,
				fmt.Sprintf("Contract %s variation %s approved: value now %.2f", no, stringField(env.Data, "number"), value), nil)
		}
		return nil
	})
	return err
}

// applyContractPayment records one payment on the project's linked contract,
// creating the link if the contract's link event never arrived. It reports
// whether anything changed: a redelivery, or Authorized arriving after Paid,
// changes nothing.
func applyContractPayment(d *models.Document, projectID, no, contractID, currency string, pay models.ProjectContractPayment) bool {
	return withProjectContract(d, projectID, no, func(l *models.ProjectContractLink) bool {
		if l.ContractID == "" {
			l.ContractID = contractID
		}
		if l.Currency == "" {
			l.Currency = currency
		}
		for i, existing := range l.Payments {
			if existing.ID != pay.ID {
				continue
			}
			if existing.Status == "Paid" || existing.Status == pay.Status {
				return false
			}
			if pay.Payable == 0 {
				pay.Payable = existing.Payable
			}
			l.Payments[i] = pay
			sumContractPayments(l)
			return true
		}
		l.Payments = append(l.Payments, pay)
		sumContractPayments(l)
		return true
	})
}

// sumContractPayments recomputes Authorized (every payment, since a paid one
// was authorized first) and Paid from Payments.
func sumContractPayments(l *models.ProjectContractLink) {
	var authorized, paid float64
	for _, p := range l.Payments {
		authorized += p.Payable
		if p.Status == "Paid" {
			paid += p.Payable
		}
	}
	l.Authorized = math.Round(authorized*100) / 100
	l.Paid = math.Round(paid*100) / 100
}

// withProjectContract runs fn on the project's link to contract no (by
// project id or code), adding a bare link first when there is none. It
// returns fn's verdict, or false when the project is unknown.
func withProjectContract(d *models.Document, projectID, no string, fn func(*models.ProjectContractLink) bool) bool {
	if d.Projects == nil {
		return false
	}
	key := projectID
	p, ok := d.Projects[key]
	if !ok {
		for id, proj := range d.Projects {
			if strings.EqualFold(proj.Code, projectID) || strings.EqualFold(proj.ID, projectID) {
				key, p, ok = id, proj, true
				break
			}
		}
	}
	if !ok {
		return false
	}
	idx := -1
	for i := range p.LinkedContracts {
		if p.LinkedContracts[i].No == no {
			idx = i
			break
		}
	}
	if idx < 0 {
		p.LinkedContracts = append(p.LinkedContracts, models.ProjectContractLink{No: no})
		idx = len(p.LinkedContracts) - 1
	}
	changed := fn(&p.LinkedContracts[idx])
	if changed {
		d.Projects[key] = p
	}
	return changed
}

// numberField reads a JSON number (or numeric string) from an event payload.
func numberField(data map[string]any, key string) float64 {
	switch v := data[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%g", &f); err == nil {
			return f
		}
	}
	return 0
}
