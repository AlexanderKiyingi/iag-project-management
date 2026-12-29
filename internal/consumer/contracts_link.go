package consumer

import (
	"context"
	"fmt"
	"strings"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/iag/project-management/backend/internal/models"
)

func (h *Handler) resolveContractProject(ctx context.Context, data map[string]any) (owner, projectID string, ok bool) {
	owner = stringField(data, "workspaceOwnerUserId")
	projectID = strings.TrimSpace(stringField(data, "pmProjectId"))
	if projectID == "" {
		projectID = strings.TrimSpace(stringField(data, "zone"))
	}
	if projectID == "" {
		return "", "", false
	}
	if owner != "" {
		return owner, projectID, true
	}
	owner, ok = h.Repo.FindOwnerByProjectRef(ctx, projectID)
	return owner, projectID, ok
}

// upsertProjectContractLink adds or refreshes a contract on its project. Fields
// the event did not carry keep what is there. The manager's name is one of
// them, and can also be cleared, so the caller says whether it was carried.
func upsertProjectContractLink(d *models.Document, projectID string, link models.ProjectContractLink, hasManager bool) bool {
	if d.Projects == nil {
		return false
	}
	p, ok := d.Projects[projectID]
	if !ok {
		for id, proj := range d.Projects {
			if strings.EqualFold(proj.Code, projectID) || strings.EqualFold(proj.ID, projectID) {
				projectID = id
				p = proj
				ok = true
				break
			}
		}
	}
	if !ok {
		return false
	}
	for i, existing := range p.LinkedContracts {
		if existing.No == link.No {
			// Lifecycle events carry no payments; keep what the money events
			// recorded.
			link.Payments = existing.Payments
			link.Position, link.PositionAt = existing.Position, existing.PositionAt
			if link.OtherValues == nil {
				link.OtherValues = existing.OtherValues
			}
			if link.ContractID == "" {
				link.ContractID = existing.ContractID
			}
			if !hasManager {
				link.ManagerName = existing.ManagerName
			}
			if link.Value == 0 {
				link.Value = existing.Value
			}
			if link.Currency == "" {
				link.Currency = existing.Currency
			}
			if link.LinkedAt == "" {
				link.LinkedAt = existing.LinkedAt
			}
			// Re-sum rather than copy: the main currency may have changed.
			sumContractPayments(&link)
			p.LinkedContracts[i] = link
			d.Projects[projectID] = p
			return true
		}
	}
	p.LinkedContracts = append(p.LinkedContracts, link)
	d.Projects[projectID] = p
	return true
}

func (h *Handler) linkContractOnProject(ctx context.Context, env platformevents.Envelope, auditAction string) error {
	owner, projectID, ok := h.resolveContractProject(ctx, env.Data)
	if !ok {
		return nil
	}
	no := stringField(env.Data, "no")
	name := stringField(env.Data, "name")
	status := stringField(env.Data, "status")
	zone := stringField(env.Data, "zone")
	link := models.ProjectContractLink{
		No:         no,
		Name:       name,
		Status:     status,
		Zone:       zone,
		LinkedAt:   env.Time,
		ContractID: stringField(env.Data, "contractId"),
		Value:      numberField(env.Data, "value"),
		Currency:   currencyCode(stringField(env.Data, "currency")),
	}
	_, hasManager := env.Data["managerName"]
	link.ManagerName = strings.TrimSpace(stringField(env.Data, "managerName"))
	if others, ok := currencyMapField(env.Data, "otherValues"); ok {
		// Non-nil even when empty, so an emptied map replaces the old one.
		link.OtherValues = nonEmpty(others)
		if link.OtherValues == nil {
			link.OtherValues = map[string]float64{}
		}
	}
	_, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
		// Notify only when the contract is new on the project: updates to a
		// linked contract (name, status, value) arrive on every edit.
		isNew := !projectHasContract(d, projectID, no)
		if upsertProjectContractLink(d, projectID, link, hasManager) && isNew {
			d.Notifications = append(d.Notifications, models.WorkspaceNotification{
				ID:    nextNotificationID(d),
				Icon:  "contract",
				Title: fmt.Sprintf("Contract %s linked to project", no),
				Meta:  env.Time,
				Body:  fmt.Sprintf("%s linked to project %s", name, projectID),
			})
		}
		if isNew {
			models.AppendAudit(d, "contracts", auditAction,
				fmt.Sprintf("Contract %s (%s) linked to project %s", no, name, projectID), nil)
		}
		return nil
	})
	return err
}

func updateLinkedContractStatus(d *models.Document, no, status string) bool {
	changed := false
	for id, p := range d.Projects {
		for i, link := range p.LinkedContracts {
			if link.No != no {
				continue
			}
			p.LinkedContracts[i].Status = status
			d.Projects[id] = p
			changed = true
		}
	}
	return changed
}

func removeLinkedContract(d *models.Document, no string) bool {
	changed := false
	for id, p := range d.Projects {
		kept := p.LinkedContracts[:0]
		for _, link := range p.LinkedContracts {
			if link.No == no {
				changed = true
				continue
			}
			kept = append(kept, link)
		}
		if changed {
			p.LinkedContracts = kept
			d.Projects[id] = p
		}
	}
	return changed
}

// projectKey finds a project by its id, code or map key.
func projectKey(d *models.Document, ref string) (string, bool) {
	if d.Projects == nil || ref == "" {
		return "", false
	}
	if _, ok := d.Projects[ref]; ok {
		return ref, true
	}
	for id, proj := range d.Projects {
		if strings.EqualFold(proj.Code, ref) || strings.EqualFold(proj.ID, ref) {
			return id, true
		}
	}
	return "", false
}

// projectHasContract reports whether contract no is linked on the project.
func projectHasContract(d *models.Document, projectRef, no string) bool {
	key, ok := projectKey(d, projectRef)
	if !ok {
		return false
	}
	for _, l := range d.Projects[key].LinkedContracts {
		if l.No == no {
			return true
		}
	}
	return false
}

// removeProjectContractLink detaches contract no from one project only.
func removeProjectContractLink(d *models.Document, projectRef, no string) bool {
	key, ok := projectKey(d, projectRef)
	if !ok {
		return false
	}
	p := d.Projects[key]
	kept := make([]models.ProjectContractLink, 0, len(p.LinkedContracts))
	for _, l := range p.LinkedContracts {
		if l.No != no {
			kept = append(kept, l)
		}
	}
	if len(kept) == len(p.LinkedContracts) {
		return false
	}
	p.LinkedContracts = kept
	d.Projects[key] = p
	return true
}

// handleContractUpdated keeps a contract's project link in step with
// contract-management: it detaches the contract from the project it left
// (previousPmProjectId, when the link moved or was removed) and upserts it on
// its current project, so linking an existing contract shows up here too, not
// only one created already linked. The workspace audit broadcast follows.
func (h *Handler) handleContractUpdated(ctx context.Context, env platformevents.Envelope) error {
	no := stringField(env.Data, "no")
	name := stringField(env.Data, "name")
	now := strings.TrimSpace(stringField(env.Data, "pmProjectId"))
	if prev := strings.TrimSpace(stringField(env.Data, "previousPmProjectId")); prev != "" && no != "" && !strings.EqualFold(prev, now) {
		if owner, ok := h.Repo.FindOwnerByProjectRef(ctx, prev); ok {
			if _, err := h.Svc.Mutate(ctx, owner, func(d *models.Document) error {
				if removeProjectContractLink(d, prev, no) {
					d.Notifications = append(d.Notifications, models.WorkspaceNotification{
						ID:    nextNotificationID(d),
						Icon:  "contract",
						Title: fmt.Sprintf("Contract %s removed from project", no),
						Meta:  env.Time,
						Body:  fmt.Sprintf("%s is no longer linked to project %s", name, prev),
					})
					models.AppendAudit(d, "contracts", env.Type,
						fmt.Sprintf("Contract %s (%s) unlinked from project %s", no, name, prev), nil)
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
	if now != "" {
		if err := h.linkContractOnProject(ctx, env, env.Type); err != nil {
			return err
		}
	}
	return h.handleContractLifecycle(ctx, env)
}
