package handlers

import (
	"errors"
	"strings"
	"testing"

	"github.com/iag/project-management/backend/internal/models"
)

// A project Contract Management links contracts to can't be deleted; an
// unlinked one is deleted and its tasks are detached.
func TestRemoveProject(t *testing.T) {
	doc := func() *models.Document {
		return &models.Document{
			Projects: map[string]models.Project{
				"p1": {ID: "p1", Name: "Free"},
				"p2": {ID: "p2", Name: "Linked", LinkedContracts: []models.ProjectContractLink{{No: "GC-7"}, {No: "GC-9"}}},
			},
			Tasks: []models.Task{{Project: "p1", Projects: []string{"p1"}}},
		}
	}

	d := doc()
	if err := removeProject(d, "p1"); err != nil {
		t.Fatalf("unlinked project: %v", err)
	}
	if _, ok := d.Projects["p1"]; ok || d.Tasks[0].Project != "" || len(d.Tasks[0].Projects) != 0 {
		t.Fatalf("p1 not removed or task not detached: %+v", d.Tasks[0])
	}

	d = doc()
	err := removeProject(d, "p2")
	var refused *refusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.msg, "GC-7, GC-9") {
		t.Fatalf("linked project: err = %v, want a refusal naming GC-7, GC-9", err)
	}
	if _, ok := d.Projects["p2"]; !ok {
		t.Fatal("a refused delete removed the project")
	}

	if err := removeProject(doc(), "nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing project: %v", err)
	}
}
