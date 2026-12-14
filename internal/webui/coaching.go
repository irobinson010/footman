package webui

import (
	"net/http"

	"github.com/irobinson010/footman/internal/api"
)

// The Speech coaching card of the Settings page (ADR-0086): the weekly
// summary and a button that deletes every coaching number. Coaching is
// switched on and off with its settings (coaching.*), like any other.

func (s *Server) coachingGet(w http.ResponseWriter, r *http.Request) {
	var res api.CoachingResult
	if !s.call(w, r, "coaching.summary", api.CoachingParams{Days: api.DefaultCoachingDays}, &res) {
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// coachingForget deletes the numbers: a click on the page, the owner at the
// keyboard.
func (s *Server) coachingForget(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}) {
		return
	}
	var res api.CoachingForgetResult
	if !s.call(w, r, "coaching.forget", nil, &res) {
		return
	}
	writeJSON(w, http.StatusOK, res)
}
