package workspace

import (
	"regexp"
	"strings"
	"unicode"
)

// The knowledge pages (ADR-0001 D35; contract idp.telos.workspace 1.6.0). The documents, reports and imports are idp-cmi's and pass
// through the Workspace's routes unchanged (the agreement docs/adr/kb5-api.md); the one object the Workspace shapes itself is the
// list of knowledge bases the caller manages, which it filters from what idp-cmi lets the caller see.

// KnowledgeBaseNamePattern is what a knowledge base's name looks like in idp-cmi.
var KnowledgeBaseNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

// KnowledgeBase is a knowledge base the caller can see, with what idp-cmi says they may do in it (its member route, contract 1.8.0; the
// flags are idp-cmi's, computed there). The display name is cleaned to plain text (it comes from idp-cmi's configuration).
type KnowledgeBase struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	// Scope is the kind of the base's scope: tenant, organization, team, project or subject (a member's own base).
	Scope string `json:"scope"`
	// Source is the registered source documents of this base carry (idp-cmi: a document's source must be the base's): the page
	// puts it on the document it creates. Absent when idp-cmi did not say.
	Source string `json:"source,omitempty"`
	// Status is active or archived (an archived base is seen by administrators only).
	Status string `json:"status"`
	// CanWrite: the base is active and the caller manages it, or it is the caller's own personal base: the page offers an upload here.
	CanWrite bool `json:"canWrite"`
	// CanManage: the caller manages the base (an administrator, a manager of a unit base); never true for a personal base.
	CanManage bool `json:"canManage"`
}

// KnowledgeBaseList is the answer of GET /v1/knowledge/bases.
type KnowledgeBaseList struct {
	KnowledgeBases []KnowledgeBase `json:"knowledgeBases"`
}

// PlainText is s as one line of plain text: control, format (bidirectional) and line-separator characters removed, white
// space collapsed, at most max characters.
func PlainText(s string, max int) string { return Shorten(oneLine(s), max) }

// oneLine is PlainText without its limit.
func oneLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) && !unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
