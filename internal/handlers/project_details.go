package handlers

import (
	"errors"
	"strings"
	"time"

	"github.com/iag/project-management/backend/internal/models"
)

// checkProjectDetails tidies the typed details and says, in words a person can
// act on, what is wrong with them.
func checkProjectDetails(d *models.ProjectDetails) error {
	if d == nil {
		return nil
	}
	for _, s := range []*string{&d.Contractor, &d.Manager, &d.SiteEngineer, &d.Category, &d.StartDate, &d.EndDate, &d.Currency} {
		*s = strings.TrimSpace(*s)
	}
	d.Currency = strings.ToUpper(d.Currency)
	for _, f := range []struct{ name, value string }{{"start date", d.StartDate}, {"due date", d.EndDate}} {
		if f.value == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, f.value); err != nil {
			return errors.New("The " + f.name + " is not a valid date.")
		}
	}
	if d.StartDate != "" && d.EndDate != "" && d.EndDate < d.StartDate {
		return errors.New("The due date is before the start date.")
	}
	if d.Value != nil && *d.Value < 0 {
		return errors.New("The contract value cannot be below zero.")
	}
	if d.ProgressPercent != nil && (*d.ProgressPercent < 0 || *d.ProgressPercent > 100) {
		return errors.New("Overall progress must be between 0 and 100.")
	}
	return nil
}

// keepProjectDetails carries the stored details over when a PUT does not
// mention them, as other apps that save a project do not know the field.
func keepProjectDetails(p *models.Project, existing models.Project) {
	if p.Details == nil {
		p.Details = existing.Details
	}
}
