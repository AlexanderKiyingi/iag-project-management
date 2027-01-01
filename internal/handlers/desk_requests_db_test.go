package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-authclient"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"

	pmdb "github.com/iag/project-management/backend/db"
	"github.com/iag/project-management/backend/internal/ctxkeys"
	"github.com/iag/project-management/backend/internal/db"
	"github.com/iag/project-management/backend/internal/migrate"
	"github.com/iag/project-management/backend/internal/models"
	"github.com/iag/project-management/backend/internal/store"
	"github.com/iag/project-management/backend/internal/workspace"
)

// testServer migrates a database of its own (PM_TEST_DSN must be allowed to
// CREATE DATABASE), and serves the new routes with a principal taken from the
// X-Test-* headers.
func testServer(t *testing.T) (*gin.Engine, *workspace.Service) {
	t.Helper()
	dsn := os.Getenv("PM_TEST_DSN")
	if dsn == "" {
		t.Skip("PM_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	name := fmt.Sprintf("pm_requests_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	u, _ := url.Parse(dsn)
	u.Path = "/" + name
	pool, err := db.Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := migrate.Up(ctx, pool, pmdb.Migrations()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	chains, err := chainstore.New(pool, DeskChainService, DeskChainDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if err := chains.Seed(ctx); err != nil {
		t.Fatalf("seed chains: %v", err)
	}
	svc := &workspace.Service{Repo: store.NewRepository(pool)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if id := c.GetHeader("X-Test-User"); id != "" {
			c.Set(ctxkeys.UserID, uuid.MustParse(id))
			c.Set(ctxkeys.Claims, &authclient.Claims{Email: c.GetHeader("X-Test-Email")})
			c.Set(ctxkeys.Permissions, strings.Split(c.GetHeader("X-Test-Perms"), ","))
		}
	})
	api := r.Group("/api/v1")
	(&DeskRequests{Svc: svc, Chains: chains}).Register(api)
	(&ProjectUpdates{Svc: svc}).Register(api)
	MountDeskChains(api, chains)
	return r, svc
}

type person struct{ id, email, perms string }

// Everyone shares one workspace: the first user owns it and the rest are members.
func call(t *testing.T, r *gin.Engine, p person, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", p.id)
	req.Header.Set("X-Test-Email", p.email)
	req.Header.Set("X-Test-Perms", p.perms)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func field(m map[string]any, path ...string) any {
	var cur any = m
	for _, k := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func TestDeskRequestsEndToEnd(t *testing.T) {
	r, svc := testServer(t)
	owner := person{uuid.NewString(), "site@example.test", "pm.mutate_workspace,pm.view_workspace"}
	boss := person{uuid.NewString(), "boss@example.test", "pm.mutate_workspace,pm.view_workspace"}
	viewer := person{uuid.NewString(), "view@example.test", "pm.view_workspace"}
	ctx := context.Background()
	ws, err := svc.Repo.ResolveForUser(ctx, owner.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []person{boss, viewer} {
		if _, err := svc.Repo.Pool().Exec(ctx, `INSERT INTO pm_workspace_members (workspace_id, user_id) VALUES ($1, $2)`, ws.ID, p.id); err != nil {
			t.Fatalf("member: %v", err)
		}
	}
	base := "/api/v1/equipment-requests"

	// Incomplete and read-only callers are refused.
	if code, _ := call(t, r, owner, "POST", base, map[string]any{"project": "Bridge"}); code != 400 {
		t.Fatalf("incomplete create = %d", code)
	}
	if code, _ := call(t, r, viewer, "POST", base, map[string]any{"project": "Bridge", "description": "x", "requestType": "Vehicle"}); code != 403 {
		t.Fatalf("viewer create = %d", code)
	}

	// The service makes the reference; one sent by the caller is ignored.
	code, a := call(t, r, owner, "POST", base, map[string]any{"reference": "MINE-1", "project": "Bridge", "description": "Tipper truck", "requestType": "Vehicle", "neededBy": "2027-02-01"})
	year := time.Now().UTC().Format("2006")
	if code != 201 || field(a, "request", "reference") != "EQ-"+year+"-0001" || field(a, "request", "status") != "Draft" {
		t.Fatalf("create = %d %v", code, a)
	}
	_, b := call(t, r, owner, "POST", base, map[string]any{"project": "Bridge", "description": "Drill", "requestType": "Equipment"})
	if field(b, "request", "reference") != "EQ-"+year+"-0002" {
		t.Fatalf("second reference = %v", field(b, "request", "reference"))
	}
	id := "EQ-" + year + "-0001"

	// Not approvable before it is sent; the requester cannot approve their own.
	if code, _ := call(t, r, boss, "POST", base+"/"+id+"/approve", nil); code != 409 {
		t.Fatalf("approve draft = %d", code)
	}
	if code, _ := call(t, r, owner, "POST", base+"/"+id+"/submit", nil); code != 200 {
		t.Fatalf("submit = %d", code)
	}
	if code, m := call(t, r, owner, "POST", base+"/"+id+"/approve", nil); code != 403 {
		t.Fatalf("self approve = %d %v", code, m)
	}
	if code, _ := call(t, r, viewer, "POST", base+"/"+id+"/approve", nil); code != 403 {
		t.Fatalf("viewer approve = %d", code)
	}
	// Details are locked once sent; notes are not.
	if code, _ := call(t, r, owner, "PATCH", base+"/"+id, map[string]any{"description": "Other"}); code != 409 {
		t.Fatalf("edit sent = %d", code)
	}
	if code, m := call(t, r, owner, "PATCH", base+"/"+id, map[string]any{"description": "Tipper truck", "notes": "urgent"}); code != 200 || field(m, "request", "notes") != "urgent" {
		t.Fatalf("notes on sent = %d %v", code, m)
	}
	_, got := call(t, r, boss, "GET", base+"/"+id, nil)
	if field(got, "request", "canApprove") != true || field(got, "request", "waitingOn") == "" {
		t.Fatalf("boss should be able to approve: %v", got)
	}

	// Amend needs a reason, returns it to the requester, who resubmits.
	if code, _ := call(t, r, boss, "POST", base+"/"+id+"/amend", nil); code != 400 {
		t.Fatalf("amend without reason = %d", code)
	}
	code, m := call(t, r, boss, "POST", base+"/"+id+"/amend", map[string]any{"reason": "Which site?"})
	if code != 200 || field(m, "request", "status") != "Returned for Amendment" || field(m, "request", "amendmentReason") != "Which site?" ||
		field(m, "request", "amendedBy") != "boss@example.test" {
		t.Fatalf("amend = %d %v", code, m)
	}
	if code, _ := call(t, r, owner, "PATCH", base+"/"+id, map[string]any{"phase": "Piling"}); code != 200 {
		t.Fatalf("edit returned = %d", code)
	}
	if code, _ := call(t, r, owner, "POST", base+"/"+id+"/submit", nil); code != 200 {
		t.Fatalf("resubmit = %d", code)
	}
	if code, m := call(t, r, boss, "POST", base+"/"+id+"/approve", nil); code != 200 || field(m, "request", "status") != "Approved" {
		t.Fatalf("approve = %d %v", code, m)
	}

	// Fleet link only once, only for a vehicle, and only with a number.
	if code, _ := call(t, r, owner, "POST", base+"/"+id+"/fleet-link", map[string]any{}); code != 400 {
		t.Fatalf("fleet link without number = %d", code)
	}
	if code, m := call(t, r, owner, "POST", base+"/"+id+"/fleet-link", map[string]any{"fleetRequestId": "f-1"}); code != 200 || field(m, "request", "sentToFleetAt") == "" {
		t.Fatalf("fleet link = %d %v", code, m)
	}
	if code, _ := call(t, r, owner, "POST", base+"/"+id+"/fleet-link", map[string]any{"fleetRequestId": "f-2"}); code != 409 {
		t.Fatalf("fleet link twice = %d", code)
	}
	if code, m := call(t, r, boss, "POST", base+"/"+id+"/issue", nil); code != 200 || field(m, "request", "status") != "Issued" {
		t.Fatalf("issue = %d %v", code, m)
	}
	if code, m := call(t, r, boss, "POST", base+"/"+id+"/return", nil); code != 200 || field(m, "request", "status") != "Returned" {
		t.Fatalf("return = %d %v", code, m)
	}

	// Reject keeps who, when and why. A rejected request is closed.
	id2 := "EQ-" + year + "-0002"
	call(t, r, owner, "POST", base+"/"+id2+"/submit", nil)
	if code, _ := call(t, r, boss, "POST", base+"/"+id2+"/reject", nil); code != 400 {
		t.Fatalf("reject without reason = %d", code)
	}
	code, m = call(t, r, boss, "POST", base+"/"+id2+"/reject", map[string]any{"reason": "No budget"})
	if code != 200 || field(m, "request", "status") != "Rejected" || field(m, "request", "rejectionReason") != "No budget" || field(m, "request", "rejectedBy") != "boss@example.test" {
		t.Fatalf("reject = %d %v", code, m)
	}
	if code, _ := call(t, r, boss, "POST", base+"/"+id2+"/approve", nil); code != 409 {
		t.Fatalf("approve rejected = %d", code)
	}
	if code, _ := call(t, r, owner, "DELETE", base+"/"+id2, nil); code != 409 {
		t.Fatalf("delete sent = %d", code)
	}

	// The tracker shows who signed.
	code, pr := call(t, r, owner, "GET", base+"/"+id+"/progress", nil)
	if code != 200 || field(pr, "progress", "statusLabel") == nil {
		t.Fatalf("progress = %d %v", code, pr)
	}

	// Document requests are their own series, and only documents are provided.
	docs := "/api/v1/document-requests"
	code, d := call(t, r, owner, "POST", docs, map[string]any{"project": "Bridge", "description": "Drawings", "documentType": "Drawing"})
	if code != 201 || field(d, "request", "reference") != "DOC-"+year+"-0001" {
		t.Fatalf("doc create = %d %v", code, d)
	}
	did := "DOC-" + year + "-0001"
	if code, _ := call(t, r, owner, "POST", docs+"/"+did+"/cancel", nil); code != 400 {
		t.Fatalf("cancel without a reason = %d", code)
	}
	if code, m := call(t, r, owner, "POST", docs+"/"+did+"/cancel", map[string]any{"reason": "Raised twice"}); code != 200 || field(m, "request", "status") != "Cancelled" || !strings.Contains(field(m, "request", "notes").(string), "Raised twice") {
		t.Fatalf("cancel draft = %d %v", code, m)
	}
	_, d = call(t, r, owner, "POST", docs, map[string]any{"project": "Bridge", "description": "Permit", "documentType": "Certificate"})
	did = "DOC-" + year + "-0002"
	call(t, r, owner, "POST", docs+"/"+did+"/submit", nil)
	call(t, r, boss, "POST", docs+"/"+did+"/approve", nil)
	if code, _ := call(t, r, boss, "POST", docs+"/"+did+"/issue", nil); code != 409 {
		t.Fatalf("issue a document = %d", code)
	}
	if code, m := call(t, r, boss, "POST", docs+"/"+did+"/provide", nil); code != 200 || field(m, "request", "status") != "Provided" {
		t.Fatalf("provide = %d %v", code, m)
	}
	// Cancelling an approved request: only the person who raised it, and not once provided.
	call(t, r, owner, "POST", docs, map[string]any{"project": "Bridge", "description": "Survey", "documentType": "Survey"})
	cid := "DOC-" + year + "-0003"
	call(t, r, owner, "POST", docs+"/"+cid+"/submit", nil)
	call(t, r, boss, "POST", docs+"/"+cid+"/approve", nil)
	if code, _ := call(t, r, boss, "POST", docs+"/"+cid+"/cancel", map[string]any{"reason": "Not mine"}); code != 403 {
		t.Fatalf("someone else cancelling an approved request = %d", code)
	}
	if code, m := call(t, r, owner, "POST", docs+"/"+cid+"/cancel", map[string]any{"reason": "No longer needed"}); code != 200 || field(m, "request", "status") != "Cancelled" {
		t.Fatalf("owner cancelling an approved request = %d %v", code, m)
	}
	if code, _ := call(t, r, owner, "POST", docs+"/"+did+"/cancel", map[string]any{"reason": "Too late"}); code != 409 {
		t.Fatalf("cancelling a provided request = %d", code)
	}
	// A request is not visible under the other kind.
	if code, _ := call(t, r, owner, "GET", base+"/"+did, nil); code != 404 {
		t.Fatalf("cross-kind get = %d", code)
	}

	// The chains are readable by signed-in users and editable by pm.admin only.
	if code, m := call(t, r, viewer, "GET", "/api/v1/approval-chains", nil); code != 200 || field(m, "service") != "project-management" {
		t.Fatalf("chains = %d %v", code, m)
	}
	if code, _ := call(t, r, owner, "GET", "/api/v1/admin/approval-chains", nil); code != 403 {
		t.Fatalf("admin chains without pm.admin = %d", code)
	}
}

func TestProjectUpdatesPostAndSupersede(t *testing.T) {
	r, svc := testServer(t)
	p := person{uuid.NewString(), "pm@example.test", "pm.mutate_workspace,pm.view_workspace"}
	ctx := context.Background()
	if _, err := svc.Mutate(ctx, p.id, func(d *models.Document) error {
		d.Activities = append(d.Activities, models.Activity{ID: "ACT-1", ProjectID: "p1", PhaseID: "PH-1", Name: "Piling", Progress: 10, Status: "In progress"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	progress := func() int {
		doc, _, err := svc.LoadDocument(ctx, p.id)
		if err != nil {
			t.Fatal(err)
		}
		return doc.Activities[0].Progress
	}
	base := "/api/v1/project-updates"

	if code, _ := call(t, r, p, "POST", base, map[string]any{"activityId": "NOPE", "progressPercent": 50, "description": "x"}); code != 400 {
		t.Fatalf("unknown activity = %d", code)
	}
	code, a := call(t, r, p, "POST", base, map[string]any{"activityId": "ACT-1", "progressPercent": 40, "description": "Half the piles done"})
	year := time.Now().UTC().Format("2006")
	if code != 201 || field(a, "update", "reference") != "UPD-"+year+"-0001" || field(a, "update", "phaseId") != "PH-1" || field(a, "update", "projectId") != "p1" {
		t.Fatalf("create = %d %v", code, a)
	}
	if progress() != 10 {
		t.Fatal("a draft changed the activity")
	}
	first := "UPD-" + year + "-0001"
	if code, m := call(t, r, p, "POST", base+"/"+first+"/post", nil); code != 200 || field(m, "update", "status") != "Posted" || field(m, "update", "postedBy") != "pm@example.test" {
		t.Fatalf("post = %d %v", code, m)
	}
	if progress() != 40 {
		t.Fatalf("progress after post = %d", progress())
	}
	if code, _ := call(t, r, p, "PATCH", base+"/"+first, map[string]any{"progressPercent": 90}); code != 409 {
		t.Fatalf("edit posted = %d", code)
	}
	if code, _ := call(t, r, p, "DELETE", base+"/"+first, nil); code != 409 {
		t.Fatalf("delete posted = %d", code)
	}

	call(t, r, p, "POST", base, map[string]any{"activityId": "ACT-1", "progressPercent": 75, "description": "Three quarters"})
	second := "UPD-" + year + "-0002"
	call(t, r, p, "POST", base+"/"+second+"/post", nil)
	if progress() != 75 {
		t.Fatalf("progress after second post = %d", progress())
	}
	_, got := call(t, r, p, "GET", base+"/"+first, nil)
	if field(got, "update", "status") != "Superseded" || field(got, "update", "supersededBy") != second {
		t.Fatalf("first should be superseded by second: %v", got)
	}

	// An older update cannot be withdrawn over the newer figure.
	if code, _ := call(t, r, p, "POST", base+"/"+first+"/supersede", map[string]any{"reason": "Late correction"}); code != 409 {
		t.Fatalf("supersede older = %d", code)
	}
	if progress() != 75 {
		t.Fatalf("older supersede moved progress to %d", progress())
	}
	// Even with two posted rows (older one forced back to Posted), the newer decides.
	if _, err := svc.Repo.Pool().Exec(ctx, `UPDATE pm_project_updates SET status='Posted' WHERE id=$1`, first); err != nil {
		t.Fatal(err)
	}
	if code, _ := call(t, r, p, "POST", base+"/"+first+"/supersede", map[string]any{"reason": "Late correction"}); code != 200 {
		t.Fatalf("supersede older while newer stands = %d", code)
	}
	if progress() != 75 {
		t.Fatalf("progress put back over the newer figure: %d", progress())
	}
	if _, err := svc.Repo.Pool().Exec(ctx, `UPDATE pm_project_updates SET status='Superseded' WHERE id=$1`, first); err != nil {
		t.Fatal(err)
	}

	// Superseding the current one puts the activity back and keeps the row.
	if code, _ := call(t, r, p, "POST", base+"/"+second+"/supersede", nil); code != 400 {
		t.Fatalf("supersede without reason = %d", code)
	}
	if code, m := call(t, r, p, "POST", base+"/"+second+"/supersede", map[string]any{"reason": "Wrong measurement"}); code != 200 || field(m, "update", "status") != "Superseded" {
		t.Fatalf("supersede = %d %v", code, m)
	}
	if progress() != 40 {
		t.Fatalf("progress after supersede = %d", progress())
	}
	_, list := call(t, r, p, "GET", base, nil)
	if n := len(list["updates"].([]any)); n != 2 {
		t.Fatalf("history kept %d rows, want 2", n)
	}
	if code, _ := call(t, r, p, "POST", base+"/"+second+"/post", nil); code != 409 {
		t.Fatalf("re-post = %d", code)
	}
}

var _ = http.StatusOK
