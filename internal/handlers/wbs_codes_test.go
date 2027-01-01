package handlers

import (
	"testing"

	"github.com/iag/project-management/backend/internal/models"
)

func TestCodeGivenWhenBlank(t *testing.T) {
	codeOf := func(p models.Phase) string { return p.Code }
	rows := []models.Phase{{Code: "PH-0003"}, {Code: "Foundations"}, {Code: "PH-x"}, {Code: "0099"}, {}}
	for sent, want := range map[string]string{"": "PH-0004", "  ": "PH-0004", " A1 ": "A1"} {
		if got := codeIfBlank(sent, "PH", rows, codeOf); got != want {
			t.Errorf("codeIfBlank(%q) = %q, want %q", sent, got, want)
		}
	}
	if got := codeIfBlank("", "PH", nil, codeOf); got != "PH-0001" {
		t.Errorf("first = %q", got)
	}
}
