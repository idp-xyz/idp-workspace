// Package authorization holds the authenticated caller and the workspace's role model. Decisions
// are made on tenant, subject and roles (and workspace membership, kept in the store); everything
// else on the principal is audit information.
package authorization

import "time"

// Roles (ADR-0001 D6). An administrator creates workspaces, publishes and installs apps and
// manages members; a member works in the workspaces it belongs to; a producer is a service (EER,
// HOST, an app's backend) that puts items into inboxes and resolves them.
const (
	RoleAdmin    = "ws-admin"
	RoleMember   = "ws-member"
	RoleProducer = "ws-producer"
	// RoleEraser (H6) requests and approves the erasure of a subject: only that, and no read of content. An administrator does not hold it
	// by being one: the two-person rule needs erasers who are not the people who run the workspace.
	RoleEraser = "ws-eraser"
)

// Principal is an authenticated caller.
type Principal struct {
	Subject string
	// TokenSubject is the token's own sub claim: how the rest of the platform (idp-mcp, idp-sandbox) names the caller,
	// which differs from Subject when IDP_WORKSPACE_SUBJECT_CLAIM names another claim (file tickets, D23).
	TokenSubject string
	Tenant       string
	Roles        []string
	Method       string    // "jwt" or "dev"
	Expires      time.Time // credential expiry
	// Client is the OAuth client the token was issued to (azp); Actor the party acting for the
	// subject in a delegated token (RFC 8693 act claim). Audit only.
	Client string
	Actor  string
	// Token is the caller's bearer credential; forwarded only to targets configured to receive the
	// caller's identity (ADR-0001 D4), never to apps.
	Token string `json:"-"`
	// Offline: the member is not here; the token came from the offline grant of their schedules (D129). It has no session a session-bound exchange could
	// use, so it is exchanged plainly (D131). Nothing a request brings sets it.
	Offline bool `json:"-"`
}

// Has reports whether the principal holds role.
func (p Principal) Has(role string) bool {
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}
