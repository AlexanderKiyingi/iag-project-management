package handlers

import (
	"encoding/json"
	"testing"

	"github.com/iag/project-management/backend/internal/models"
)

func TestCheckProjectDetails(t *testing.T) {
	num := func(v float64) *float64 { return &v }
	for name, c := range map[string]struct {
		in   *models.ProjectDetails
		want string
	}{
		"none":             {nil, ""},
		"blank":            {&models.ProjectDetails{}, ""},
		"full":             {&models.ProjectDetails{StartDate: "2026-12-01", EndDate: "2026-12-01", Value: num(0), ProgressPercent: num(100)}, ""},
		"only due date":    {&models.ProjectDetails{EndDate: "2026-12-01"}, ""},
		"bad start":        {&models.ProjectDetails{StartDate: "01/12/2026"}, "The start date is not a valid date."},
		"impossible due":   {&models.ProjectDetails{EndDate: "2026-02-30"}, "The due date is not a valid date."},
		"due before start": {&models.ProjectDetails{StartDate: "2026-12-02", EndDate: "2026-12-01"}, "The due date is before the start date."},
		"negative value":   {&models.ProjectDetails{Value: num(-1)}, "The contract value cannot be below zero."},
		"progress":         {&models.ProjectDetails{ProgressPercent: num(101)}, "Overall progress must be between 0 and 100."},
	} {
		got := ""
		if err := checkProjectDetails(c.in); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}

	d := &models.ProjectDetails{Contractor: " Acme ", StartDate: " 2026-12-01 ", Currency: "ugx"}
	if err := checkProjectDetails(d); err != nil || d.Contractor != "Acme" || d.StartDate != "2026-12-01" || d.Currency != "UGX" {
		t.Fatalf("not tidied: %+v, %v", d, err)
	}
}

// Leaving details out keeps them; sending them, even empty, replaces them.
func TestKeepProjectDetails(t *testing.T) {
	stored := models.Project{Details: &models.ProjectDetails{Contractor: "Acme", EndDate: "2026-12-01"}}
	for body, want := range map[string]string{
		`{"name":"P"}`:                                "Acme",
		`{"name":"P","details":{}}`:                   "",
		`{"name":"P","details":{"contractor":"Two"}}`: "Two",
	} {
		var p models.Project
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		keepProjectDetails(&p, stored)
		if p.Details == nil || p.Details.Contractor != want {
			t.Errorf("%s: got %+v, want contractor %q", body, p.Details, want)
		}
	}
}
