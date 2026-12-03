package server

import (
	"net/http"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// bugChatSearchAccess admits the instance owner to the bug-chat archive search: a bug chat's footing (agentChatPeopleSQL, chatRead) is the
// owner's alone, so the search must not answer anyone else, and a refusal must not name another project's rooms.
func (s *Server) bugChatSearchAccess(w http.ResponseWriter, r *http.Request) bool {
	user := userID(r)
	owner, err := s.Store.IsInstanceOwner(r.Context(), user)
	if err != nil {
		fail(w, err)
		return false
	}
	if !owner {
		apiError(w, 403, "forbidden", "the bug-chat archive search is the instance owner's")
		return false
	}
	return true
}

// archiveSearch finds text in this project's closed rooms for one member,
// keeping other members' private chats out like the room lists do. The
// query's bug_chats=1 form searches closed bug-report chats instead, whose
// only searcher is the instance owner (a bug chat belongs to no project, so
// the project-scoped form never sees one).
func (s *Server) archiveSearch(w http.ResponseWriter, r *http.Request) {
	// Access before validation: a caller without a footing in the project, or without the owner's bug-chat footing, must get the refusal
	// whatever the query carries -- even no query -- so the route's early error never distinguishes "not yours" from "bad request".
	var hits []store.ArchiveHit
	var err error
	if r.URL.Query().Get("bug_chats") == "1" {
		if !s.bugChatSearchAccess(w, r) {
			return
		}
	} else {
		project := r.PathValue("project")
		if !s.projectAccess(w, r, project) {
			return
		}
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		apiError(w, 400, "invalid_request", "q required")
		return
	}
	if r.URL.Query().Get("bug_chats") == "1" {
		hits, err = s.Store.ArchiveSearchBugChats(r.Context(), userID(r), query, 50)
	} else {
		hits, err = s.Store.ArchiveSearch(r.Context(), r.PathValue("project"), userID(r), query, 50)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, hits)
}
