package consumer

import (
	"context"
	"fmt"
	"math"
	"sort"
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
	// currency is the payment's own, which may differ from the contract's
	// main currency when a variation added another one.
	contractID, currency := stringField(env.Data, "contractId"), currencyCode(stringField(env.Data, "currency"))
	main := currencyCode(stringField(env.Data, "contractCurrency"))
	pay := models.ProjectContractPayment{
		ID: paymentID, Payable: numberField(env.Data, "payable"), Status: status, At: env.Time, Currency: currency,
	}
	_, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
		if applyContractPayment(d, projectID, no, contractID, main, pay) {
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
	// contractCurrency is the contract's main currency; currency is the
	// variation's own. Older events sent only currency, and it was the
	// contract's.
	main := currencyCode(stringField(env.Data, "contractCurrency"))
	if main == "" {
		main = currencyCode(stringField(env.Data, "currency"))
	}
	others, hasOthers := currencyMapField(env.Data, "contractOtherValues")
	_, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
		changed := withProjectContract(d, projectID, no, func(l *models.ProjectContractLink) bool {
			return applyContractValues(l, stringField(env.Data, "contractId"), value, main, others, hasOthers)
		})
		if changed {
			models.AppendAudit(d, "contracts", env.Type,
				fmt.Sprintf("Contract %s variation %s approved: value now %s", no, stringField(env.Data, "number"), describeValues(main, value, others)), nil)
		}
		return nil
	})
	return err
}

// applyContractValues sets a linked contract's main value, main currency and
// other-currency values, re-sorting payments when the main currency moved.
// A zero value or empty currency leaves that part alone; others applies only
// when the event carried it. It reports whether anything changed.
func applyContractValues(l *models.ProjectContractLink, contractID string, value float64, main string, others map[string]float64, hasOthers bool) bool {
	changed := false
	if l.ContractID == "" && contractID != "" {
		l.ContractID = contractID
		changed = true
	}
	if main != "" && l.Currency != main {
		l.Currency = main
		sumContractPayments(l)
		changed = true
	}
	if value != 0 && l.Value != value {
		l.Value = value
		changed = true
	}
	if hasOthers && !sameAmounts(l.OtherValues, others) {
		l.OtherValues = nonEmpty(others)
		changed = true
	}
	return changed
}

// applyContractPayment records one payment on the project's linked contract,
// creating the link if the contract's link event never arrived. It reports
// whether anything changed: a redelivery, or Authorized arriving after Paid,
// changes nothing. main is the contract's main currency when the event says
// (contractCurrency); without it, a link with no currency yet takes the
// payment's, as before currencies could differ.
func applyContractPayment(d *models.Document, projectID, no, contractID, main string, pay models.ProjectContractPayment) bool {
	return withProjectContract(d, projectID, no, func(l *models.ProjectContractLink) bool {
		if l.ContractID == "" {
			l.ContractID = contractID
		}
		if main == "" && l.Currency == "" {
			main = pay.Currency
		}
		if main != "" && l.Currency != main {
			l.Currency = main
			sumContractPayments(l)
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
			if pay.Currency == "" {
				pay.Currency = existing.Currency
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

// sumContractPayments recomputes Authorized (every payment past approval,
// since a paid one was authorized first) and Paid from Payments: main-currency payments into
// Authorized and Paid, the rest per currency into OtherAuthorized and
// OtherPaid. Amounts in different currencies are never added together.
func sumContractPayments(l *models.ProjectContractLink) {
	var authorized, paid float64
	oa, op := map[string]float64{}, map[string]float64{}
	for _, p := range l.Payments {
		if p.Status == models.ContractPaymentInApproval {
			continue // raised, but finance has not been told to pay it
		}
		if p.Currency == "" || p.Currency == l.Currency {
			authorized += p.Payable
			if p.Status == "Paid" {
				paid += p.Payable
			}
			continue
		}
		oa[p.Currency] += p.Payable
		if p.Status == "Paid" {
			op[p.Currency] += p.Payable
		}
	}
	l.Authorized = cents(authorized)
	l.Paid = cents(paid)
	l.OtherAuthorized = nonEmpty(oa)
	l.OtherPaid = nonEmpty(op)
}

func cents(v float64) float64 { return math.Round(v*100) / 100 }

// nonEmpty rounds a per-currency map and drops zero entries; nil when empty,
// so the JSON field is left out.
func nonEmpty(m map[string]float64) map[string]float64 {
	var out map[string]float64
	for k, v := range m {
		if v = cents(v); v != 0 {
			if out == nil {
				out = map[string]float64{}
			}
			out[k] = v
		}
	}
	return out
}

func sameAmounts(a, b map[string]float64) bool {
	a, b = nonEmpty(a), nonEmpty(b)
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// currencyCode normalizes an ISO code ("usd " -> "USD").
func currencyCode(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

// currencyMapField reads {"USD": 40000} from an event payload, reporting
// whether the key was there at all (an empty object clears the values).
func currencyMapField(data map[string]any, key string) (map[string]float64, bool) {
	raw, ok := data[key].(map[string]any)
	if !ok {
		return nil, false
	}
	out := map[string]float64{}
	for k, v := range raw {
		if c := currencyCode(k); c != "" {
			out[c] += numberField(map[string]any{"v": v}, "v")
		}
	}
	return out, true
}

// describeValues reads "UGX 1200.00 + USD 40000.00" for the audit trail.
func describeValues(main string, value float64, others map[string]float64) string {
	parts := []string{strings.TrimSpace(fmt.Sprintf("%s %.2f", main, value))}
	keys := make([]string, 0, len(others))
	for k := range others {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if others[k] != 0 {
			parts = append(parts, fmt.Sprintf("%s %.2f", k, others[k]))
		}
	}
	return strings.Join(parts, " + ")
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
