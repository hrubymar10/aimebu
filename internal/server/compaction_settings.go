package server

import (
	"net/http"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// compactionSettings manages the global default and its sparse overrides.
func (s *Server) compactionSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		agentKey := r.URL.Query().Get("key")
		if r.URL.Query().Get("scope") == "agent" {
			if err := s.Store.AuthorizeAgentControl(r.Context(), agentKey, userID(r)); err != nil {
				definitionError(w, err)
				return
			}
		} else if !s.requireUpdateAdmin(w, r) {
			return
		}
		items, err := s.Store.ListCompactionSettings(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		if r.URL.Query().Get("scope") == "agent" {
			filtered := make([]store.CompactionSettingRow, 0, 1)
			for _, item := range items {
				if item.Scope == "agent" && item.Key == agentKey {
					filtered = append(filtered, item)
				}
			}
			items = filtered
		}
		writeJSON(w, 200, items)
		return
	}
	var item store.CompactionSettingRow
	if !readJSON(w, r, &item) {
		return
	}
	if item.Scope == "agent" {
		if err := s.Store.AuthorizeAgentControl(r.Context(), item.Key, userID(r)); err != nil {
			definitionError(w, err)
			return
		}
	} else if !s.requireUpdateAdmin(w, r) {
		return
	}
	if err := s.Store.SetCompactionSetting(r.Context(), item, r.Method == http.MethodDelete); err != nil {
		definitionError(w, err)
		return
	}
	writeJSON(w, 200, item)
}
