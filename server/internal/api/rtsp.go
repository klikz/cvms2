package api

import (
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"cvms/server/internal/db"
	"cvms/shared/loginlimit"
)

// RTSPOutput is the running RTSP server.
type RTSPOutput interface{ Disconnect(camID int64) }

// SetRTSP tells the API that the RTSP server is running.
func (s *Server) SetRTSP(o RTSPOutput) { s.rtsp = o }

// RTSPLimiter returns a login limiter with the web login settings.
func (s *Server) RTSPLimiter() *loginlimit.Limiter {
	d := time.Duration(s.cfg.LoginBlockMinutes) * time.Minute
	return loginlimit.New(s.cfg.LoginMaxAttempts, d, d)
}

// AuditRTSP records what external services do over RTSP.
func (s *Server) AuditRTSP(username, ip, action, target, details string) {
	if s.cfg.AuditViews == "none" && (action == "view_start" || action == "view_stop") {
		return
	}
	var u *db.User
	if username != "" {
		u = &db.User{Username: username}
	}
	s.audit(u, ip, action, target, details)
}

// both end up in a URL, so only characters that need no escaping
var (
	rtspUserRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	rtspPassRe = regexp.MustCompile(`^[A-Za-z0-9._~!*-]{6,64}$`)
)

func (s *Server) rtspPort() int {
	_, p, err := net.SplitHostPort(s.cfg.RTSP.Listen)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

func (s *Server) rtspView(a *db.CameraRTSP) map[string]any {
	return map[string]any{
		"enabled":  a.Enabled,
		"username": a.Username,
		"password": a.Password,
		"port":     s.rtspPort(),
		"running":  s.rtsp != nil,
	}
}

func (s *Server) handleCameraRTSP(w http.ResponseWriter, r *http.Request) {
	cam := s.camera(w, r)
	if cam == nil {
		return
	}
	a, err := s.db.CameraRTSP(cam.ID)
	if errors.Is(err, db.ErrNotFound) {
		// suggestion for the form; nothing is open until it is saved
		a = &db.CameraRTSP{Username: "cam" + strconv.FormatInt(cam.ID, 10), Password: db.RandomToken(8)}
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.rtspView(a))
}

func (s *Server) handleCameraRTSPSet(w http.ResponseWriter, r *http.Request) {
	cam := s.camera(w, r)
	if cam == nil {
		return
	}
	var a db.CameraRTSP
	if err := readJSON(r, &a); err != nil {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid request")
		return
	}
	if !rtspUserRe.MatchString(a.Username) || !rtspPassRe.MatchString(a.Password) {
		apiError(w, http.StatusBadRequest, "bad_rtsp_login", "login: 1-32 latin letters, digits, . _ - ; password: 6-64, also ~ ! *")
		return
	}
	a.CameraID = cam.ID
	if err := s.db.SaveCameraRTSP(&a); err != nil {
		internalError(w, err)
		return
	}
	if s.rtsp != nil {
		s.rtsp.Disconnect(cam.ID)
	}
	state := "off"
	if a.Enabled {
		state = "on, login=" + a.Username
	}
	s.auditReq(r, "camera_rtsp_update", cam.Name, state)
	writeJSON(w, s.rtspView(&a))
}
