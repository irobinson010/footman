package webui

import (
	"context"
	"net/http"
	"time"

	"github.com/irobinson010/footman/internal/api"
)

// voiceMethods maps the Your voice card's actions to the daemon's methods
// (ADR-0077). Each is a click on the page: the owner at the keyboard.
var voiceMethods = map[string]string{
	"enroll-start":  "voice.enroll.start",
	"enroll-next":   "voice.enroll.next",
	"enroll-finish": "voice.enroll.finish",
	"enroll-cancel": "voice.enroll.cancel",
	"forget":        "voice.forget",
	"guests-end":    "voice.guests.end",
}

// enrollPageWait is how long one enroll-next waits for speech; the page
// asks again when nothing came.
const enrollPageWait = 12 * time.Second

func (s *Server) voiceAction(w http.ResponseWriter, r *http.Request) {
	method, ok := voiceMethods[r.PathValue("action")]
	if !ok {
		writeError(w, http.StatusNotFound, "no such voice action")
		return
	}
	var req struct {
		Session string `json:"session"`
	}
	if !decode(w, r, &req) {
		return
	}
	var params any
	if req.Session != "" {
		params = api.EnrollParams{Session: req.Session, WaitMS: int(enrollPageWait / time.Millisecond)}
	}
	ctx, cancel := context.WithTimeout(r.Context(), enrollPageWait+15*time.Second)
	defer cancel()
	var res any
	if err := s.o.RPC.Call(ctx, method, params, &res); err != nil {
		writeRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
