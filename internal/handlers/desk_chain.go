package handlers

import (
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainhttp"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
	"github.com/iag/project-management/backend/internal/auth"
	"github.com/iag/project-management/backend/internal/middleware"
)

// Equipment/vehicle and document requests walk stored approval chains, the
// same machinery the other services use. Each is a chain of its own so the
// people who approve one can differ from the other; the iag-admin "Approval
// chains" screen changes who and in what order.
const (
	DeskChainService = "project-management"
	chainEquipment   = "equipment.request"
	chainDocument    = "document.request"
	deskApprove      = approvalchain.DeskKey("approve")
	// permApprove is the one permission the seeded desk asks for. The seeded
	// desk is held by whoever holds it (except the requester); naming groups on
	// the admin screen narrows that.
	permApprove = "pm.mutate_workspace"
)

// permRole is the role name carried by everyone who holds permApprove, so the
// seeded desk can be held by a permission rather than by a role name.
var permRole = "permission:" + permApprove

// DeskChainDefaults are the two chains as first stored: one desk, the
// requester may not act on it, no amount band.
func DeskChainDefaults() []chainstore.Default {
	mk := func(key, label string) chainstore.Default {
		return chainstore.Default{Chain: approvalchain.Chain{
			Key:           key,
			Label:         label,
			TerminalLabel: "Approved",
			Desks: []approvalchain.Desk{{
				Key:          deskApprove,
				Label:        "Approver",
				RolePatterns: []string{"^" + regexp.QuoteMeta(permRole) + "$"},
				RequiredPerm: permApprove,
				ActionLabel:  "Approve",
			}},
		}}
	}
	return []chainstore.Default{
		mk(chainEquipment, "Equipment and vehicle request approval"),
		mk(chainDocument, "Document request approval"),
	}
}

// MountDeskChains serves the shared read API (drawing trackers) to signed-in
// users and the admin API to pm.admin. A no-op when chains are not stored.
func MountDeskChains(api *gin.RouterGroup, st *chainstore.Store) {
	if st == nil {
		return
	}
	h := &chainhttp.Handlers{Store: st, ActorID: actorName}
	h.MountRead(api)
	h.MountAdmin(api.Group("", auth.RequirePerm("pm.admin")))
}

// actorName is who the signed-in person is on a record: their email, else
// their user id.
func actorName(c *gin.Context) string {
	if claims, ok := middleware.PlatformClaims(c); ok && claims != nil && strings.TrimSpace(claims.Email) != "" {
		return strings.TrimSpace(claims.Email)
	}
	if id, ok := middleware.UserID(c); ok {
		return id.String()
	}
	return ""
}

// chainActor is the signed-in caller as the approval engine sees them.
func chainActor(c *gin.Context) approvalchain.Actor {
	a := approvalchain.Actor{ID: actorName(c)}
	if claims, ok := middleware.PlatformClaims(c); ok && claims != nil {
		a.Groups = append(a.Groups, claims.Groups...)
		a.Admin = claims.IsSuperuser
	}
	if auth.HasPerm(c, permApprove) {
		a.Roles = append(a.Roles, permRole)
	}
	a.HasPerm = func(code string) bool { return auth.HasPerm(c, code) }
	return a
}
