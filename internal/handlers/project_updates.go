package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-platform-go/apierr"
	"github.com/iag/project-management/backend/internal/auth"
	"github.com/iag/project-management/backend/internal/models"
	"github.com/iag/project-management/backend/internal/workspace"
)

// Project updates: a progress report on one activity. Posting one sets the
// activity's progress; a later post, or superseding it, marks it Superseded.
// Nothing is deleted once posted, so the history of who reported what, and
// when, stays.

type ProjectUpdates struct {
	Svc *workspace.Service
}

type updateRow struct {
	ID               string `json:"id"`
	Reference        string `json:"reference"`
	ProjectID        string `json:"projectId"`
	PhaseID          string `json:"phaseId"`
	ActivityID       string `json:"activityId"`
	ProgressPercent  int    `json:"progressPercent"`
	PreviousProgress *int   `json:"previousProgress,omitempty"`
	Date             string `json:"date"`
	UpdatedBy        string `json:"updatedBy"`
	Description      string `json:"description"`
	Attachments      string `json:"attachments"`
	Status           string `json:"status"`
	PostedBy         string `json:"postedBy,omitempty"`
	PostedAt         string `json:"postedAt,omitempty"`
	SupersededBy     string `json:"supersededBy,omitempty"`
	SupersededAt     string `json:"supersededAt,omitempty"`
	SupersededNote   string `json:"supersededNote,omitempty"`
	CreatedBy        string `json:"createdBy"`
	CreatedAt        string `json:"createdAt"`
	UpdatedAt        string `json:"updatedAt"`
}

const updateCols = `id, project_id, phase_id, activity_id, progress_percent, previous_progress, update_date,
	updated_by, description, attachments, status, posted_by, posted_at, superseded_by, superseded_at,
	superseded_note, created_by, created_at, updated_at`

func scanUpdate(row pgx.Row) (updateRow, error) {
	var r updateRow
	var postedAt, supAt *time.Time
	var created, updated time.Time
	err := row.Scan(&r.ID, &r.ProjectID, &r.PhaseID, &r.ActivityID, &r.ProgressPercent, &r.PreviousProgress, &r.Date,
		&r.UpdatedBy, &r.Description, &r.Attachments, &r.Status, &r.PostedBy, &postedAt, &r.SupersededBy, &supAt,
		&r.SupersededNote, &r.CreatedBy, &created, &updated)
	if err != nil {
		return r, err
	}
	r.Reference = r.ID
	if postedAt != nil {
		r.PostedAt = postedAt.UTC().Format(time.RFC3339)
	}
	if supAt != nil {
		r.SupersededAt = supAt.UTC().Format(time.RFC3339)
	}
	r.CreatedAt, r.UpdatedAt = created.UTC().Format(time.RFC3339), updated.UTC().Format(time.RFC3339)
	return r, nil
}

func (h *ProjectUpdates) Register(rg *gin.RouterGroup) {
	read, write := auth.RequireWorkspaceRead(), auth.RequireWorkspaceWrite()
	g := rg.Group("/project-updates")
	g.GET("", read, h.list)
	g.GET("/:id", read, h.get)
	g.POST("", write, h.create)
	g.PATCH("/:id", write, h.patch)
	g.DELETE("/:id", write, h.remove)
	g.POST("/:id/post", write, h.post)
	g.POST("/:id/supersede", write, h.supersede)
}

func (h *ProjectUpdates) workspaceID(c *gin.Context) (uuid.UUID, bool) {
	uid, ok := requireUserID(c)
	if !ok {
		return uuid.Nil, false
	}
	ws, err := h.Svc.Repo.ResolveForUser(c.Request.Context(), uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return uuid.Nil, false
	}
	return ws.ID, true
}

func (h *ProjectUpdates) list(c *gin.Context) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	rows, err := h.Svc.Repo.Pool().Query(c.Request.Context(), `SELECT `+updateCols+` FROM pm_project_updates
		WHERE workspace_id = $1 ORDER BY created_at DESC, id DESC`, wsID)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load updates")
		return
	}
	defer rows.Close()
	out := []updateRow{}
	for rows.Next() {
		r, err := scanUpdate(rows)
		if err != nil {
			apierr.JSONStatus(c, http.StatusInternalServerError, "could not read updates")
			return
		}
		out = append(out, r)
	}
	c.JSON(http.StatusOK, gin.H{"updates": out})
}

func (h *ProjectUpdates) get(c *gin.Context) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	r, err := scanUpdate(h.Svc.Repo.Pool().QueryRow(c.Request.Context(), `SELECT `+updateCols+` FROM pm_project_updates
		WHERE workspace_id = $1 AND id = $2`, wsID, c.Param("id")))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "update not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load the update")
		return
	}
	c.JSON(http.StatusOK, gin.H{"update": r})
}

type updateInput struct {
	ActivityID      *string `json:"activityId"`
	ProgressPercent *int    `json:"progressPercent"`
	Date            *string `json:"date"`
	UpdatedBy       *string `json:"updatedBy"`
	Description     *string `json:"description"`
	Attachments     *string `json:"attachments"`
	Status          *string `json:"status"`
}

func (in updateInput) apply(r *updateRow) {
	if in.ActivityID != nil {
		r.ActivityID = strings.TrimSpace(*in.ActivityID)
	}
	if in.ProgressPercent != nil {
		r.ProgressPercent = models.ClampProgress(*in.ProgressPercent)
	}
	if in.Date != nil {
		r.Date = strings.TrimSpace(*in.Date)
	}
	if in.UpdatedBy != nil {
		r.UpdatedBy = strings.TrimSpace(*in.UpdatedBy)
	}
	if in.Description != nil {
		r.Description = strings.TrimSpace(*in.Description)
	}
	if in.Attachments != nil {
		r.Attachments = *in.Attachments
	}
}

// fillLinks sets the project and phase from the activity it reports on, so a
// report can never point at a phase the activity is not in.
func fillLinks(doc models.Document, r *updateRow) string {
	if r.ActivityID == "" {
		return "Choose the activity this update is about."
	}
	for _, a := range doc.Activities {
		if a.ID == r.ActivityID {
			r.ProjectID, r.PhaseID = a.ProjectID, a.PhaseID
			return ""
		}
	}
	return "That activity no longer exists."
}

func validateUpdate(r updateRow) string {
	if r.Description == "" {
		return "Say what changed on this activity."
	}
	return ""
}

func (h *ProjectUpdates) create(c *gin.Context) {
	var in updateInput
	if err := bindJSONCoerced(c, &in); err != nil {
		apierr.JSONStatus(c, http.StatusBadRequest, "invalid body")
		return
	}
	uid, ok := requireUserID(c)
	if !ok {
		return
	}
	doc, ws, err := h.Svc.LoadDocument(c.Request.Context(), uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return
	}
	r := updateRow{Status: "Draft", CreatedBy: actorName(c), Date: time.Now().UTC().Format("2006-01-02")}
	in.apply(&r)
	if r.UpdatedBy == "" {
		r.UpdatedBy = r.CreatedBy
	}
	if msg := fillLinks(doc, &r); msg != "" {
		apierr.JSONStatus(c, http.StatusBadRequest, msg)
		return
	}
	if msg := validateUpdate(r); msg != "" {
		apierr.JSONStatus(c, http.StatusBadRequest, msg)
		return
	}
	ctx := c.Request.Context()
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	defer tx.Rollback(ctx)
	if r.ID, err = nextNumber(ctx, tx, ws.ID, "UPD"); err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO pm_project_updates
			(id, workspace_id, project_id, phase_id, activity_id, progress_percent, update_date, updated_by,
			 description, attachments, status, created_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'Draft',$11)`,
			r.ID, ws.ID, r.ProjectID, r.PhaseID, r.ActivityID, r.ProgressPercent, r.Date, r.UpdatedBy,
			r.Description, r.Attachments, r.CreatedBy)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	h.respond(c, ws.ID, r.ID, http.StatusCreated)
}

func (h *ProjectUpdates) respond(c *gin.Context, wsID uuid.UUID, id string, status int) {
	r, err := scanUpdate(h.Svc.Repo.Pool().QueryRow(c.Request.Context(), `SELECT `+updateCols+` FROM pm_project_updates
		WHERE workspace_id = $1 AND id = $2`, wsID, id))
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load the update")
		return
	}
	c.JSON(status, gin.H{"update": r})
}

func lockUpdate(ctx context.Context, tx pgx.Tx, wsID uuid.UUID, id string) (updateRow, error) {
	return scanUpdate(tx.QueryRow(ctx, `SELECT `+updateCols+` FROM pm_project_updates
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, wsID, id))
}

func (h *ProjectUpdates) patch(c *gin.Context) {
	var in updateInput
	if err := bindJSONCoerced(c, &in); err != nil {
		apierr.JSONStatus(c, http.StatusBadRequest, "invalid body")
		return
	}
	uid, ok := requireUserID(c)
	if !ok {
		return
	}
	doc, ws, err := h.Svc.LoadDocument(c.Request.Context(), uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return
	}
	ctx := c.Request.Context()
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	defer tx.Rollback(ctx)
	cur, err := lockUpdate(ctx, tx, ws.ID, c.Param("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "update not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	// The status moves by posting or superseding; a form that repeats the
	// current one is fine.
	if in.Status != nil && strings.TrimSpace(*in.Status) != "" && !strings.EqualFold(strings.TrimSpace(*in.Status), cur.Status) {
		apierr.JSONStatus(c, http.StatusConflict, "The status changes by posting or superseding the update, not by editing it.")
		return
	}
	next := cur
	in.apply(&next)
	if cur.Status != "Draft" {
		if next.ActivityID != cur.ActivityID || next.ProgressPercent != cur.ProgressPercent || next.Date != cur.Date ||
			next.UpdatedBy != cur.UpdatedBy || next.Description != cur.Description {
			apierr.JSONStatus(c, http.StatusConflict, "A posted update can't be changed. Post a new update instead.")
			return
		}
	} else {
		if msg := fillLinks(doc, &next); msg != "" {
			apierr.JSONStatus(c, http.StatusBadRequest, msg)
			return
		}
		if msg := validateUpdate(next); msg != "" {
			apierr.JSONStatus(c, http.StatusBadRequest, msg)
			return
		}
	}
	_, err = tx.Exec(ctx, `UPDATE pm_project_updates SET project_id=$3, phase_id=$4, activity_id=$5, progress_percent=$6,
		update_date=$7, updated_by=$8, description=$9, attachments=$10, updated_at=now()
		WHERE workspace_id=$1 AND id=$2`, ws.ID, cur.ID, next.ProjectID, next.PhaseID, next.ActivityID,
		next.ProgressPercent, next.Date, next.UpdatedBy, next.Description, next.Attachments)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	h.respond(c, ws.ID, cur.ID, http.StatusOK)
}

func (h *ProjectUpdates) remove(c *gin.Context) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	tag, err := h.Svc.Repo.Pool().Exec(c.Request.Context(), `DELETE FROM pm_project_updates
		WHERE workspace_id = $1 AND id = $2 AND status = 'Draft'`, wsID, c.Param("id"))
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not delete the update")
		return
	}
	if tag.RowsAffected() == 0 {
		apierr.JSONStatus(c, http.StatusConflict, "Only a draft can be deleted. A posted update stays as the record; it can be superseded.")
		return
	}
	c.Status(http.StatusNoContent)
}

// setActivityProgress writes an activity's progress and returns what it was.
func (h *ProjectUpdates) setActivityProgress(ctx context.Context, uid, activityID string, progress int) (int, error) {
	prev := 0
	_, err := h.Svc.Mutate(ctx, uid, func(d *models.Document) error {
		for i := range d.Activities {
			if d.Activities[i].ID != activityID {
				continue
			}
			prev = d.Activities[i].Progress
			d.Activities[i].Progress = models.ClampProgress(progress)
			d.Activities[i].UpdatedAt = today()
			return nil
		}
		return fmt.Errorf("activity not found")
	})
	return prev, err
}

// post makes the update the activity's current progress. Earlier posted
// updates for the same activity become Superseded, and are kept.
func (h *ProjectUpdates) post(c *gin.Context) {
	uid, ok := requireUserID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	ws, err := h.Svc.Repo.ResolveForUser(ctx, uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return
	}
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not post the update")
		return
	}
	defer tx.Rollback(ctx)
	cur, err := lockUpdate(ctx, tx, ws.ID, c.Param("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "update not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not post the update")
		return
	}
	if cur.Status != "Draft" {
		apierr.JSONStatus(c, http.StatusConflict, "This update has already been posted.")
		return
	}
	prev, err := h.setActivityProgress(ctx, uid, cur.ActivityID, cur.ProgressPercent)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			apierr.JSONStatus(c, http.StatusConflict, "That activity no longer exists.")
			return
		}
		writeMutationError(c, err)
		return
	}
	who := actorName(c)
	_, err = tx.Exec(ctx, `UPDATE pm_project_updates SET status='Superseded', superseded_by=$3, superseded_at=now(),
		superseded_note='Replaced by a newer update', updated_at=now()
		WHERE workspace_id=$1 AND activity_id=$2 AND status='Posted'`, ws.ID, cur.ActivityID, cur.ID)
	if err == nil {
		_, err = tx.Exec(ctx, `UPDATE pm_project_updates SET status='Posted', previous_progress=$3, posted_by=$4,
			posted_at=now(), updated_at=now() WHERE workspace_id=$1 AND id=$2`, ws.ID, cur.ID, prev, who)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not post the update")
		return
	}
	h.respond(c, ws.ID, cur.ID, http.StatusOK)
}

// supersede withdraws a posted update without deleting it. When it is the
// update the activity's progress came from, the activity goes back to what it
// was before.
func (h *ProjectUpdates) supersede(c *gin.Context) {
	var body verbBody
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&body); err != nil {
			apierr.JSONStatus(c, http.StatusBadRequest, "invalid body")
			return
		}
	}
	note := body.text()
	if note == "" {
		apierr.JSONStatus(c, http.StatusBadRequest, "Say why this update is being replaced.")
		return
	}
	uid, ok := requireUserID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	ws, err := h.Svc.Repo.ResolveForUser(ctx, uid)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "load workspace")
		return
	}
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	defer tx.Rollback(ctx)
	cur, err := lockUpdate(ctx, tx, ws.ID, c.Param("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "update not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	if cur.Status != "Posted" {
		apierr.JSONStatus(c, http.StatusConflict, "Only a posted update can be superseded.")
		return
	}
	// Only the latest posted update decides the figure. If a newer one stands
	// for this activity, withdrawing this one must not put progress back over it.
	var newer int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pm_project_updates WHERE workspace_id=$1 AND activity_id=$2
		AND status='Posted' AND id<>$3 AND posted_at > (SELECT posted_at FROM pm_project_updates WHERE workspace_id=$1 AND id=$3)`,
		ws.ID, cur.ActivityID, cur.ID).Scan(&newer); err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	if cur.PreviousProgress != nil && newer == 0 {
		if _, err := h.setActivityProgress(ctx, uid, cur.ActivityID, *cur.PreviousProgress); err != nil && !strings.Contains(err.Error(), "not found") {
			writeMutationError(c, err)
			return
		}
	}
	_, err = tx.Exec(ctx, `UPDATE pm_project_updates SET status='Superseded', superseded_at=now(),
		superseded_note=$3, updated_at=now() WHERE workspace_id=$1 AND id=$2`, ws.ID, cur.ID, "Withdrawn by "+actorName(c)+": "+note)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the update")
		return
	}
	h.respond(c, ws.ID, cur.ID, http.StatusOK)
}
