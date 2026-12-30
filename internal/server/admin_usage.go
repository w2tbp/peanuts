package server

import (
	"net/http"
	"strconv"
	"strings"
)

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	if s.opts.UsageAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	days := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || (n != 7 && n != 30 && n != 90) {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "days must be 7, 30 or 90"})
			return
		}
		days = n
	}
	view, err := s.opts.UsageAdmin.UsageTrend(r.Context(), days)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if view.Series == nil {
		view.Series = []UsageDayView{}
	}
	writeJSON(w, http.StatusOK, view)
}
