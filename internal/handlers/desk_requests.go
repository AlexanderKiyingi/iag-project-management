package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-platform-go/apierr"
	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
	"github.com/iag/project-management/backend/internal/auth"
	"github.com/iag/project-management/backend/internal/workspace"
)

// Equipment/vehicle requests and document requests: a request a site raises,
// an approver decides, and someone then hands over (issue / provide). They are
// two kinds of one table; the approval walk lives on the row.

const (
	kindEquipment = "equipment"
	kindDocument  = "document"

	stDraft     = "Draft"
	stSubmitted = "Submitted"
	stReturned  = "Returned for Amendment"
	stApproved  = "Approved"
	stRejected  = "Rejected"
	stCancelled = "Cancelled"
	stIssued    = "Issued"
	stBack      = "Returned"
	stProvided  = "Provided"
)

type DeskRequests struct {
	Svc    *workspace.Service
	Chains *chainstore.Store
}

// deskRow is one request as the app reads it.
type deskRow struct {
	ID              string `json:"id"`
	Reference       string `json:"reference"`
	Kind            string `json:"kind"`
	Date            string `json:"date"`
	Project         string `json:"project"`
	Phase           string `json:"phase"`
	RequestedBy     string `json:"requestedBy"`
	RequestType     string `json:"requestType,omitempty"`
	DocumentType    string `json:"documentType,omitempty"`
	Description     string `json:"description"`
	NeededBy        string `json:"neededBy"`
	ReturnDate      string `json:"returnDate,omitempty"`
	Notes           string `json:"notes"`
	Attachments     string `json:"attachments"`
	Status          string `json:"status"`
	AmendmentReason string `json:"amendmentReason"`
	AmendedBy       string `json:"amendedBy"`
	AmendedAt       string `json:"amendedAt"`
	AmendedReturnTo string `json:"amendedReturnTo"`
	RejectionReason string `json:"rejectionReason"`
	RejectedBy      string `json:"rejectedBy"`
	RejectedAt      string `json:"rejectedAt"`
	SentToFleetBy   string `json:"sentToFleetBy,omitempty"`
	SentToFleetAt   string `json:"sentToFleetAt,omitempty"`
	FleetRequestID  string `json:"fleetRequestId,omitempty"`
	CreatedBy       string `json:"createdBy"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
	// Who the request waits on, and whether the caller may decide it now.
	WaitingOn  string `json:"waitingOn,omitempty"`
	CanApprove bool   `json:"canApprove"`

	walk []byte
}

const deskCols = `id, kind, request_date, project, phase, requested_by, request_type, document_type,
	description, needed_by, return_date, notes, attachments, status,
	amendment_reason, amended_by, amended_at, amended_return_to,
	rejection_reason, rejected_by, rejected_at,
	fleet_request_id, sent_to_fleet_by, sent_to_fleet_at, walk, created_by, created_at, updated_at`

func scanDesk(row pgx.Row) (deskRow, error) {
	var r deskRow
	var amendedAt, rejectedAt, fleetAt *time.Time
	var created, updated time.Time
	err := row.Scan(&r.ID, &r.Kind, &r.Date, &r.Project, &r.Phase, &r.RequestedBy, &r.RequestType, &r.DocumentType,
		&r.Description, &r.NeededBy, &r.ReturnDate, &r.Notes, &r.Attachments, &r.Status,
		&r.AmendmentReason, &r.AmendedBy, &amendedAt, &r.AmendedReturnTo,
		&r.RejectionReason, &r.RejectedBy, &rejectedAt,
		&r.FleetRequestID, &r.SentToFleetBy, &fleetAt, &r.walk, &r.CreatedBy, &created, &updated)
	if err != nil {
		return r, err
	}
	r.Reference = r.ID
	day := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format("2006-01-02")
	}
	r.AmendedAt, r.RejectedAt, r.SentToFleetAt = day(amendedAt), day(rejectedAt), day(fleetAt)
	r.CreatedAt, r.UpdatedAt = created.UTC().Format(time.RFC3339), updated.UTC().Format(time.RFC3339)
	return r, nil
}

func (h *DeskRequests) Register(rg *gin.RouterGroup) {
	read, write := auth.RequireWorkspaceRead(), auth.RequireWorkspaceWrite()
	for base, kind := range map[string]string{"/equipment-requests": kindEquipment, "/document-requests": kindDocument} {
		kind := kind
		g := rg.Group(base)
		g.GET("", read, func(c *gin.Context) { h.list(c, kind) })
		g.GET("/:id", read, func(c *gin.Context) { h.get(c, kind) })
		g.GET("/:id/progress", read, func(c *gin.Context) { h.progress(c, kind) })
		g.POST("", write, func(c *gin.Context) { h.create(c, kind) })
		g.PATCH("/:id", write, func(c *gin.Context) { h.patch(c, kind) })
		g.DELETE("/:id", write, func(c *gin.Context) { h.remove(c, kind) })
		for _, verb := range []string{"submit", "approve", "reject", "amend", "cancel", "issue", "return", "provide", "fleet-link"} {
			verb := verb
			g.POST("/:id/"+verb, write, func(c *gin.Context) { h.verb(c, kind, verb) })
		}
	}
}

func chainFor(kind string) string {
	if kind == kindDocument {
		return chainDocument
	}
	return chainEquipment
}

func seriesFor(kind string) string {
	if kind == kindDocument {
		return "DOC"
	}
	return "EQ"
}

// workspaceID is the caller's workspace.
func (h *DeskRequests) workspaceID(c *gin.Context) (uuid.UUID, bool) {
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

// decorate adds who the request waits on and whether the caller may decide it.
func (h *DeskRequests) decorate(ctx context.Context, c *gin.Context, r *deskRow) {
	if h.Chains == nil || len(r.walk) == 0 || r.Status != stSubmitted {
		return
	}
	var s approvalchain.State
	if json.Unmarshal(r.walk, &s) != nil {
		return
	}
	eng, err := h.Chains.Engine(ctx)
	if err != nil {
		return
	}
	if p, err := eng.Progress(s); err == nil {
		r.WaitingOn = p.WaitingOn
	}
	a := chainActor(c)
	r.CanApprove = eng.Actionable(s, a) && !strings.EqualFold(a.ID, s.Requester)
}

func (h *DeskRequests) list(c *gin.Context, kind string) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	rows, err := h.Svc.Repo.Pool().Query(ctx, `SELECT `+deskCols+` FROM pm_desk_requests
		WHERE workspace_id = $1 AND kind = $2 ORDER BY created_at DESC, id DESC`, wsID, kind)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load requests")
		return
	}
	defer rows.Close()
	out := []deskRow{}
	for rows.Next() {
		r, err := scanDesk(rows)
		if err != nil {
			apierr.JSONStatus(c, http.StatusInternalServerError, "could not read requests")
			return
		}
		h.decorate(ctx, c, &r)
		out = append(out, r)
	}
	c.JSON(http.StatusOK, gin.H{"requests": out})
}

func (h *DeskRequests) get(c *gin.Context, kind string) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	r, err := scanDesk(h.Svc.Repo.Pool().QueryRow(ctx, `SELECT `+deskCols+` FROM pm_desk_requests
		WHERE workspace_id = $1 AND kind = $2 AND id = $3`, wsID, kind, c.Param("id")))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "request not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load the request")
		return
	}
	h.decorate(ctx, c, &r)
	c.JSON(http.StatusOK, gin.H{"request": r})
}

// progress is the approval tracker: each desk, who signed, who it waits on.
func (h *DeskRequests) progress(c *gin.Context, kind string) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	r, err := scanDesk(h.Svc.Repo.Pool().QueryRow(ctx, `SELECT `+deskCols+` FROM pm_desk_requests
		WHERE workspace_id = $1 AND kind = $2 AND id = $3`, wsID, kind, c.Param("id")))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "request not found")
		return
	}
	if err != nil || h.Chains == nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load the request")
		return
	}
	if len(r.walk) == 0 {
		apierr.JSONStatus(c, http.StatusNotFound, "this request has not been sent for approval yet")
		return
	}
	var s approvalchain.State
	if err := json.Unmarshal(r.walk, &s); err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not read the approval")
		return
	}
	eng, err := h.Chains.Engine(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "approvals are not ready")
		return
	}
	p, err := eng.Progress(s)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not read the approval")
		return
	}
	a := chainActor(c)
	c.JSON(http.StatusOK, gin.H{
		"progress":   p,
		"canApprove": eng.Actionable(s, a) && !strings.EqualFold(a.ID, s.Requester),
		"history":    s.History,
	})
}

// deskInput is what a create or edit may carry. Pointers tell "not sent" from
// "sent blank", so an edit never blanks a field it did not mention.
type deskInput struct {
	Date         *string `json:"date"`
	Project      *string `json:"project"`
	Phase        *string `json:"phase"`
	RequestedBy  *string `json:"requestedBy"`
	RequestType  *string `json:"requestType"`
	DocumentType *string `json:"documentType"`
	Description  *string `json:"description"`
	NeededBy     *string `json:"neededBy"`
	ReturnDate   *string `json:"returnDate"`
	Notes        *string `json:"notes"`
	Attachments  *string `json:"attachments"`
	Status       *string `json:"status"`
}

func (in deskInput) apply(r *deskRow) {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&r.Date, in.Date)
	set(&r.Project, in.Project)
	set(&r.Phase, in.Phase)
	set(&r.RequestedBy, in.RequestedBy)
	set(&r.RequestType, in.RequestType)
	set(&r.DocumentType, in.DocumentType)
	set(&r.Description, in.Description)
	set(&r.NeededBy, in.NeededBy)
	set(&r.ReturnDate, in.ReturnDate)
	set(&r.Notes, in.Notes)
	// Attachments are kept exactly as the app sends them.
	if in.Attachments != nil {
		r.Attachments = *in.Attachments
	}
}

func validateDesk(r deskRow, kind string) string {
	switch {
	case r.Project == "":
		return "Choose the project this request is for."
	case r.Description == "":
		return "Describe what you need."
	case kind == kindEquipment && r.RequestType == "":
		return "Say whether this is for equipment, a vehicle or both."
	case kind == kindDocument && r.DocumentType == "":
		return "Choose the type of document."
	}
	return ""
}

// nextNumber makes the next reference in a series, e.g. EQ-2027-0001.
func nextNumber(ctx context.Context, tx pgx.Tx, wsID uuid.UUID, prefix string) (string, error) {
	year := time.Now().UTC().Format("2006")
	series := prefix + "-" + year
	var n int
	err := tx.QueryRow(ctx, `INSERT INTO pm_counters (workspace_id, series, n) VALUES ($1, $2, 1)
		ON CONFLICT (workspace_id, series) DO UPDATE SET n = pm_counters.n + 1 RETURNING n`, wsID, series).Scan(&n)
	return fmt.Sprintf("%s-%04d", series, n), err
}

func (h *DeskRequests) create(c *gin.Context, kind string) {
	var in deskInput
	if err := bindJSONCoerced(c, &in); err != nil {
		apierr.JSONStatus(c, http.StatusBadRequest, "invalid body")
		return
	}
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	r := deskRow{Kind: kind, Status: stDraft, CreatedBy: actorName(c), Date: time.Now().UTC().Format("2006-01-02")}
	in.apply(&r)
	if r.RequestedBy == "" {
		r.RequestedBy = r.CreatedBy
	}
	if kind == kindDocument {
		r.RequestType, r.ReturnDate = "", ""
	} else {
		r.DocumentType = ""
	}
	if msg := validateDesk(r, kind); msg != "" {
		apierr.JSONStatus(c, http.StatusBadRequest, msg)
		return
	}
	ctx := c.Request.Context()
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	defer tx.Rollback(ctx)
	// The number is made here, whatever the caller sent.
	if r.ID, err = nextNumber(ctx, tx, wsID, seriesFor(kind)); err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO pm_desk_requests
			(id, workspace_id, kind, request_date, project, phase, requested_by, request_type, document_type,
			 description, needed_by, return_date, notes, attachments, status, created_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			r.ID, wsID, kind, r.Date, r.Project, r.Phase, r.RequestedBy, r.RequestType, r.DocumentType,
			r.Description, r.NeededBy, r.ReturnDate, r.Notes, r.Attachments, stDraft, r.CreatedBy)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	h.respond(c, wsID, kind, r.ID, http.StatusCreated)
}

// respond answers with the stored request.
func (h *DeskRequests) respond(c *gin.Context, wsID uuid.UUID, kind, id string, status int) {
	ctx := c.Request.Context()
	r, err := scanDesk(h.Svc.Repo.Pool().QueryRow(ctx, `SELECT `+deskCols+` FROM pm_desk_requests
		WHERE workspace_id = $1 AND kind = $2 AND id = $3`, wsID, kind, id))
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not load the request")
		return
	}
	h.decorate(ctx, c, &r)
	c.JSON(status, gin.H{"request": r})
}

// lockRow reads a request inside a transaction and holds it until commit.
func lockRow(ctx context.Context, tx pgx.Tx, wsID uuid.UUID, kind, id string) (deskRow, error) {
	return scanDesk(tx.QueryRow(ctx, `SELECT `+deskCols+` FROM pm_desk_requests
		WHERE workspace_id = $1 AND kind = $2 AND id = $3 FOR UPDATE`, wsID, kind, id))
}

func editable(status string) bool { return status == stDraft || status == stReturned }

func (h *DeskRequests) patch(c *gin.Context, kind string) {
	var in deskInput
	if err := bindJSONCoerced(c, &in); err != nil {
		apierr.JSONStatus(c, http.StatusBadRequest, "invalid body")
		return
	}
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	defer tx.Rollback(ctx)
	cur, err := lockRow(ctx, tx, wsID, kind, c.Param("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "request not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	// The status moves only through the verbs. A form that sends the status it
	// already has is fine.
	if in.Status != nil && strings.TrimSpace(*in.Status) != "" && !strings.EqualFold(strings.TrimSpace(*in.Status), cur.Status) {
		apierr.JSONStatus(c, http.StatusConflict, "The status changes by sending, approving, issuing or returning the request, not by editing it.")
		return
	}
	next := cur
	in.apply(&next)
	if kind == kindDocument {
		next.RequestType, next.ReturnDate = "", ""
	} else {
		next.DocumentType = ""
	}
	if !editable(cur.Status) {
		// Once sent, only the notes and files may change.
		locked := next
		locked.Notes, locked.Attachments = cur.Notes, cur.Attachments
		cl := cur
		cl.Notes, cl.Attachments = cur.Notes, cur.Attachments
		if locked.Date != cl.Date || locked.Project != cl.Project || locked.Phase != cl.Phase ||
			locked.RequestedBy != cl.RequestedBy || locked.RequestType != cl.RequestType ||
			locked.DocumentType != cl.DocumentType || locked.Description != cl.Description ||
			locked.NeededBy != cl.NeededBy || locked.ReturnDate != cl.ReturnDate {
			apierr.JSONStatus(c, http.StatusConflict, "This request has been sent, so its details can't be changed. Ask the approver to return it for amendment.")
			return
		}
	} else if msg := validateDesk(next, kind); msg != "" {
		apierr.JSONStatus(c, http.StatusBadRequest, msg)
		return
	}
	_, err = tx.Exec(ctx, `UPDATE pm_desk_requests SET request_date=$4, project=$5, phase=$6, requested_by=$7,
		request_type=$8, document_type=$9, description=$10, needed_by=$11, return_date=$12, notes=$13,
		attachments=$14, updated_at=now() WHERE workspace_id=$1 AND kind=$2 AND id=$3`,
		wsID, kind, cur.ID, next.Date, next.Project, next.Phase, next.RequestedBy, next.RequestType,
		next.DocumentType, next.Description, next.NeededBy, next.ReturnDate, next.Notes, next.Attachments)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	h.respond(c, wsID, kind, cur.ID, http.StatusOK)
}

// remove deletes a draft nobody has seen; anything sent is cancelled instead.
func (h *DeskRequests) remove(c *gin.Context, kind string) {
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	tag, err := h.Svc.Repo.Pool().Exec(ctx, `DELETE FROM pm_desk_requests
		WHERE workspace_id = $1 AND kind = $2 AND id = $3 AND status = $4 AND created_by = $5`,
		wsID, kind, c.Param("id"), stDraft, actorName(c))
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not delete the request")
		return
	}
	if tag.RowsAffected() == 0 {
		apierr.JSONStatus(c, http.StatusConflict, "Only your own draft can be deleted. Cancel a request that has been sent.")
		return
	}
	c.Status(http.StatusNoContent)
}

type verbBody struct {
	Comment        string `json:"comment"`
	Reason         string `json:"reason"`
	FleetRequestID string `json:"fleetRequestId"`
}

func (b verbBody) text() string {
	if s := strings.TrimSpace(b.Reason); s != "" {
		return s
	}
	return strings.TrimSpace(b.Comment)
}

// chainError turns an approval-engine refusal into a status and a plain line.
func chainError(err error) (int, string) {
	switch {
	case errors.Is(err, approvalchain.ErrSelfApproval):
		return http.StatusForbidden, "You can't approve a request you raised."
	case errors.Is(err, approvalchain.ErrForbidden), errors.Is(err, approvalchain.ErrMissingPermission):
		return http.StatusForbidden, "This request is waiting on someone else."
	case errors.Is(err, approvalchain.ErrNotRequester):
		return http.StatusForbidden, "Only the person who raised the request can do that."
	case errors.Is(err, approvalchain.ErrReasonRequired):
		return http.StatusBadRequest, "Give a reason."
	case errors.Is(err, approvalchain.ErrNotWaiting), errors.Is(err, approvalchain.ErrWrongDesk):
		return http.StatusConflict, "This request is not waiting for that step."
	case errors.Is(err, approvalchain.ErrSelfSuccession), errors.Is(err, approvalchain.ErrRepeatApprover):
		return http.StatusForbidden, "Someone else has to sign this step."
	}
	return http.StatusInternalServerError, "The approval could not be recorded."
}

func (h *DeskRequests) verb(c *gin.Context, kind, verb string) {
	var body verbBody
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&body); err != nil {
			apierr.JSONStatus(c, http.StatusBadRequest, "invalid body")
			return
		}
	}
	wsID, ok := h.workspaceID(c)
	if !ok {
		return
	}
	if h.Chains == nil {
		apierr.JSONStatus(c, http.StatusServiceUnavailable, "Approvals are not ready yet. Try again shortly.")
		return
	}
	ctx := c.Request.Context()
	tx, err := h.Svc.Repo.Pool().Begin(ctx)
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	defer tx.Rollback(ctx)
	cur, err := lockRow(ctx, tx, wsID, kind, c.Param("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.JSONStatus(c, http.StatusNotFound, "request not found")
		return
	}
	if err != nil {
		apierr.JSONStatus(c, http.StatusInternalServerError, "could not save the request")
		return
	}
	fail := func(status int, msg string) { apierr.JSONStatus(c, status, msg) }
	actor := chainActor(c)
	who := actor.ID
	now := time.Now().UTC()
	note := body.text()

	var state approvalchain.State
	hasWalk := len(cur.walk) > 0
	if hasWalk {
		if err := json.Unmarshal(cur.walk, &state); err != nil {
			fail(http.StatusInternalServerError, "could not read the approval")
			return
		}
	}
	eng, err := h.Chains.Engine(ctx)
	if err != nil {
		fail(http.StatusServiceUnavailable, "Approvals are not ready yet. Try again shortly.")
		return
	}

	next := cur
	newState := state
	switch verb {
	case "submit":
		if !editable(cur.Status) {
			fail(http.StatusConflict, "This request has already been sent.")
			return
		}
		if msg := validateDesk(cur, kind); msg != "" {
			fail(http.StatusBadRequest, msg)
			return
		}
		if !hasWalk || state.Status.Terminal() {
			key, err := h.Chains.Pin(ctx, chainFor(kind))
			if err != nil {
				fail(http.StatusServiceUnavailable, "Approvals are not ready yet. Try again shortly.")
				return
			}
			state = approvalchain.New(key, cur.CreatedBy, approvalchain.Options{})
		}
		if newState, err = eng.Submit(state, actor); err != nil {
			st, msg := chainError(err)
			fail(st, msg)
			return
		}
		next.Status = stSubmitted
		if newState.Status == approvalchain.StatusApproved {
			next.Status = stApproved
		}
	case "approve", "reject", "amend":
		if cur.Status != stSubmitted || !hasWalk {
			fail(http.StatusConflict, "This request is not waiting for a decision.")
			return
		}
		// Nobody decides their own request, administrators included.
		if strings.EqualFold(strings.TrimSpace(who), strings.TrimSpace(state.Requester)) {
			fail(http.StatusForbidden, "You can't approve a request you raised.")
			return
		}
		switch verb {
		case "approve":
			newState, err = eng.Advance(state, actor, note)
		case "reject":
			newState, err = eng.Reject(state, actor, note)
		default:
			newState, err = eng.Amend(state, actor, note)
		}
		if err != nil {
			st, msg := chainError(err)
			fail(st, msg)
			return
		}
		switch newState.Status {
		case approvalchain.StatusApproved:
			next.Status = stApproved
		case approvalchain.StatusRejected:
			next.Status, next.RejectionReason, next.RejectedBy, next.RejectedAt = stRejected, note, who, now.Format("2006-01-02")
		case approvalchain.StatusReturned:
			next.Status, next.AmendmentReason, next.AmendedBy, next.AmendedAt = stReturned, note, who, now.Format("2006-01-02")
			next.AmendedReturnTo = "Requester"
		}
	case "cancel":
		if cur.Status != stDraft && cur.Status != stSubmitted && cur.Status != stReturned && cur.Status != stApproved {
			fail(http.StatusConflict, "This request can no longer be cancelled.")
			return
		}
		if note == "" {
			fail(http.StatusBadRequest, "Say why the request is cancelled.")
			return
		}
		// The reason stays with the request, after anything already in the notes.
		if strings.TrimSpace(next.Notes) == "" {
			next.Notes = "Cancelled: " + note
		} else {
			next.Notes = next.Notes + "\nCancelled: " + note
		}
		if hasWalk && !state.Status.Terminal() {
			if newState, err = eng.Cancel(state, actor, note); err != nil {
				st, msg := chainError(err)
				fail(st, msg)
				return
			}
		} else if !actor.Admin && !strings.EqualFold(who, cur.CreatedBy) {
			fail(http.StatusForbidden, "Only the person who raised the request can do that.")
			return
		}
		next.Status = stCancelled
	case "issue":
		if kind != kindEquipment || cur.Status != stApproved {
			fail(http.StatusConflict, "Only an approved equipment or vehicle request can be issued.")
			return
		}
		next.Status = stIssued
	case "return":
		if kind != kindEquipment || cur.Status != stIssued {
			fail(http.StatusConflict, "Only an issued request can be marked as returned.")
			return
		}
		next.Status = stBack
	case "provide":
		if kind != kindDocument || cur.Status != stApproved {
			fail(http.StatusConflict, "Only an approved document request can be marked as provided.")
			return
		}
		next.Status = stProvided
	case "fleet-link":
		if kind != kindEquipment || !strings.Contains(strings.ToLower(cur.RequestType), "vehicle") ||
			(cur.Status != stApproved && cur.Status != stIssued) {
			fail(http.StatusConflict, "Only an approved vehicle request can be sent to Fleet.")
			return
		}
		if strings.TrimSpace(body.FleetRequestID) == "" {
			fail(http.StatusBadRequest, "Fleet did not give a request number.")
			return
		}
		if cur.FleetRequestID != "" {
			fail(http.StatusConflict, "This request has already been sent to Fleet.")
			return
		}
		next.FleetRequestID, next.SentToFleetBy = strings.TrimSpace(body.FleetRequestID), who
	}

	raw := cur.walk
	if newState.ChainKey != "" {
		if raw, err = json.Marshal(newState); err != nil {
			fail(http.StatusInternalServerError, "could not save the request")
			return
		}
	}
	var fleetAt *time.Time
	if verb == "fleet-link" {
		fleetAt = &now
	}
	_, err = tx.Exec(ctx, `UPDATE pm_desk_requests SET status=$4, walk=$5,
		amendment_reason=$6, amended_by=$7, amended_at=COALESCE($8, amended_at), amended_return_to=$9,
		rejection_reason=$10, rejected_by=$11, rejected_at=COALESCE($12, rejected_at),
		fleet_request_id=$13, sent_to_fleet_by=$14, sent_to_fleet_at=COALESCE($15, sent_to_fleet_at),
		notes=$16, updated_at=now() WHERE workspace_id=$1 AND kind=$2 AND id=$3`,
		wsID, kind, cur.ID, next.Status, nullJSON(raw),
		next.AmendmentReason, next.AmendedBy, stampIf(verb == "amend", now), next.AmendedReturnTo,
		next.RejectionReason, next.RejectedBy, stampIf(verb == "reject", now),
		next.FleetRequestID, next.SentToFleetBy, fleetAt, next.Notes)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		fail(http.StatusInternalServerError, "could not save the request")
		return
	}
	h.respond(c, wsID, kind, cur.ID, http.StatusOK)
}

func stampIf(ok bool, t time.Time) *time.Time {
	if !ok {
		return nil
	}
	return &t
}

func nullJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}
