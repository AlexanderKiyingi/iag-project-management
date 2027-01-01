package handlers

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/alvor-technologies/iag-platform-go/apierr"
	"github.com/iag/project-management/backend/internal/models"
)

func (h *Entities) listProjects(c *gin.Context) {
	uid, ok := requireUserID(c)
	if !ok {
		return
	}
	doc, _, err := h.Svc.LoadDocument(c.Request.Context(), uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return
	}
	projects := make([]models.Project, 0, len(doc.Projects))
	for _, p := range doc.Projects {
		projects = append(projects, p)
	}
	sort.Slice(projects, func(i, j int) bool {
		return projects[i].Name < projects[j].Name
	})
	c.JSON(http.StatusOK, gin.H{"projects": projects})
}

func (h *Entities) deleteProject(c *gin.Context) {
	id := c.Param("id")
	if id == "" {
		apierr.JSONStatus(c, http.StatusBadRequest, "invalid id")
		return
	}
	mutate(c, h.Svc, func(d *models.Document) error { return removeProject(d, id) })
}

// removeProject deletes a project and detaches its tasks, unless
// Contract Management still links contracts to it.
func removeProject(d *models.Document, id string) error {
	if d.Projects == nil {
		return fmt.Errorf("project not found")
	}
	p, ok := d.Projects[id]
	if !ok {
		return fmt.Errorf("project not found")
	}
	// Contract-management contracts and requisitions hold this project's id
	// (gov_contracts.pm_project_id). Deleting it would leave them pointing at
	// nothing, so a linked project is refused until the contracts are
	// unlinked or moved in Contract Management.
	if len(p.LinkedContracts) > 0 {
		nos := make([]string, 0, len(p.LinkedContracts))
		for _, l := range p.LinkedContracts {
			nos = append(nos, l.No)
		}
		return &refusedError{msg: fmt.Sprintf(
			"project %s is linked to contract(s) %s in Contract Management; unlink or move them there before deleting the project",
			p.Name, strings.Join(nos, ", "))}
	}
	delete(d.Projects, id)
	// Detach tasks from the removed project.
	for i := range d.Tasks {
		normalizeTaskProjects(&d.Tasks[i])
		out := d.Tasks[i].Projects[:0]
		for _, p := range d.Tasks[i].Projects {
			if p != id {
				out = append(out, p)
			}
		}
		d.Tasks[i].Projects = out
		if d.Tasks[i].Project == id {
			d.Tasks[i].Project = ""
		}
		normalizeTaskProjects(&d.Tasks[i])
	}
	return nil
}

func (h *Entities) listRequisitions(c *gin.Context) {
	uid, ok := requireUserID(c)
	if !ok {
		return
	}
	doc, _, err := h.Svc.LoadDocument(c.Request.Context(), uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return
	}
	c.JSON(http.StatusOK, gin.H{"requisitions": doc.Requisitions})
}
