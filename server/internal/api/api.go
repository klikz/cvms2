// Package api is the HTTP layer of the server: auth, REST endpoints,
// WebRTC/MSE signaling, live events and the embedded web UI.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/websocket"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/server/internal/hub"
	"cvms/server/internal/stream"
	"cvms/shared/loginlimit"
	"cvms/shared/protocol"
	"cvms/shared/svc"
)

// Server holds API dependencies.
type Server struct {
	cfg      *config.Config
	db       *db.DB
	hub      *hub.Hub
	rtc      *stream.WebRTC
	limiter  *loginlimit.Limiter
	web      fs.FS
	etags    map[string]string // path -> ETag of the embedded file
	accCache *accessCache
	version  string
	auditCh  chan *db.AuditEntry
	auditWG  sync.WaitGroup
	spec     svc.Spec
	rtsp     RTSPOutput // nil when RTSP output is not running

	eventsMu  sync.Mutex
	events    map[*websocket.Conn]struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// New creates the API server.
func New(cfg *config.Config, d *db.DB, h *hub.Hub, rtc *stream.WebRTC, web fs.FS, version string) *Server {
	s := &Server{
		cfg:      cfg,
		db:       d,
		hub:      h,
		rtc:      rtc,
		web:      web,
		etags:    etagMap(web),
		accCache: newAccessCache(accessCacheTTL),
		version:  version,
		limiter:  loginlimit.New(cfg.LoginMaxAttempts, time.Duration(cfg.LoginBlockMinutes)*time.Minute, time.Duration(cfg.LoginBlockMinutes)*time.Minute),
		auditCh:  make(chan *db.AuditEntry, 4096),
		events:   make(map[*websocket.Conn]struct{}),
		done:     make(chan struct{}),
	}
	s.auditWG.Add(1)
	go func() {
		defer s.auditWG.Done()
		s.auditWriter()
	}()
	return s
}

// Close stops event sockets and waits for the audit writer to flush and exit.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		if s.done != nil {
			close(s.done)
		}
		s.eventsMu.Lock()
		for ws := range s.events {
			_ = ws.Close()
		}
		s.events = make(map[*websocket.Conn]struct{})
		s.eventsMu.Unlock()
		s.auditWG.Wait()
	})
}

// etagMap computes a content ETag for every embedded file once, at startup:
// the files are immutable inside the binary, so the ETags only change when
// the server is updated. A nil FS (tests) simply yields no ETags.
func etagMap(fsys fs.FS) map[string]string {
	out := map[string]string{}
	if fsys == nil {
		return out
	}
	fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(b)
		out[p] = `"` + hex.EncodeToString(sum[:8]) + `"`
		return nil
	})
	return out
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)

	r.Get(protocol.ClientWSPath, func(w http.ResponseWriter, r *http.Request) {
		ip := s.clientIP(r)
		s.hub.HandleClientWS(w, r, ip, func(action, target, details string) {
			s.audit(nil, ip, action, target, details)
		})
	})

	r.Route("/api", func(r chi.Router) {
		r.Post("/login", s.handleLogin)
		r.Get("/ping", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]string{"version": s.version}) })
		r.Group(func(r chi.Router) {
			r.Use(s.authMiddleware(true))
			r.Post("/logout", s.handleLogout)
			r.Get("/me", s.handleMe)
			r.Post("/me/password", s.handleMyPassword)
			r.Put("/me/lang", s.handleMyLang)
		})
		r.Group(func(r chi.Router) {
			r.Use(s.authMiddleware(false))
			r.Get("/info", s.handleInfo)
			r.Get("/clients", s.handleClients)
			r.Get("/cameras/{id}/snapshot", s.handleSnapshot)
			r.Post("/cameras/{id}/webrtc", s.handleWebRTC)
			r.Get("/cameras/{id}/mse", s.handleMSE)
			r.Get("/events", s.handleEvents)
			r.Post("/activity", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, okResp) })

			r.Get("/favorites", s.handleFavorites)
			r.Put("/favorites/{id}", s.handleFavoriteSet)
			r.Delete("/favorites/{id}", s.handleFavoriteSet)

			r.Get("/layouts", s.handleLayouts)
			r.Post("/layouts", s.handleLayoutSave)
			r.Put("/layouts/{id}", s.handleLayoutSave)
			r.Delete("/layouts/{id}", s.handleLayoutDelete)

			r.Group(func(r chi.Router) {
				r.Use(adminOnly)
				r.Put("/clients/{id}", s.handleClientRename)
				r.Post("/clients/{id}/approve", s.handleClientApprove)
				r.Post("/clients/{id}/block", s.handleClientBlock)
				r.Delete("/clients/{id}", s.handleClientDelete)
				r.Put("/cameras/{id}", s.handleCameraMeta)
				r.Get("/cameras/{id}/rtsp", s.handleCameraRTSP)
				r.Put("/cameras/{id}/rtsp", s.handleCameraRTSPSet)

				r.Get("/users", s.handleUsers)
				r.Post("/users", s.handleUserCreate)
				r.Get("/users/{id}", s.handleUser)
				r.Put("/users/{id}", s.handleUserUpdate)
				r.Put("/users/{id}/access", s.handleUserAccess)
				r.Delete("/users/{id}", s.handleUserDelete)

				r.Get("/streams", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.hub.StreamsDebug()) })
				r.Get("/audit", s.handleAudit)
				r.Get("/autostart", s.handleAutostart)
				r.Put("/autostart", s.handleAutostartSet)
			})
		})
	})

	static := http.FileServer(http.FS(s.web))
	r.Get("/*", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		// the embedded files never change inside a running binary: with the
		// ETag every reload after the first becomes a cheap 304 instead of
		// re-downloading the whole UI
		if tag, ok := s.etags[p]; ok {
			w.Header().Set("ETag", tag)
			if inm := r.Header.Get("If-None-Match"); inm == tag || inm == "*" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		static.ServeHTTP(w, r)
	})
	return r
}

// RunMaintenance purges old sessions and audit logs periodically.
func (s *Server) RunMaintenance(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		idle := time.Duration(s.cfg.SessionIdleMinutes) * time.Minute
		_ = s.db.PurgeSessions(time.Now().Add(-idle).UnixMilli())
		if s.cfg.AuditRetentionDays > 0 {
			_ = s.db.PurgeAudit(time.Now().AddDate(0, 0, -s.cfg.AuditRetentionDays).UnixMilli())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---------------------------------------------------------------- helpers

var okResp = map[string]bool{"ok": true}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// apiError writes {"error": msg, "code": code}.
func apiError(w http.ResponseWriter, status int, code, msg string, vars ...map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	body := map[string]any{"error": msg, "code": code}
	if len(vars) > 0 {
		body["vars"] = vars[0]
	}
	_ = json.NewEncoder(w).Encode(body)
}

func internalError(w http.ResponseWriter, err error) {
	log.Printf("api error: %v", err)
	apiError(w, http.StatusInternalServerError, "internal", "internal error")
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(v)
}

func idParam(r *http.Request) int64 {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	return id
}

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
			return strings.TrimSpace(strings.Split(xf, ",")[0])
		}
		if xr := r.Header.Get("X-Real-IP"); xr != "" {
			return xr
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// audit queues an audit entry; a background goroutine writes it so the
// request path never waits on the database.
func (s *Server) audit(u *db.User, ip, action, target, details string) {
	e := &db.AuditEntry{TS: db.Now(), IP: ip, Action: action, Target: target, Details: details}
	if u != nil {
		e.UserID, e.Username = u.ID, u.Username
	}
	select {
	case <-s.done:
		return
	default:
	}
	select {
	case s.auditCh <- e:
	case <-s.done:
	default:
		log.Printf("audit queue full, dropping %s %s", action, target)
	}
}

// audit batch settings: opening or closing a grid queues a burst of
// view_start/view_stop entries; one INSERT each would serialize on the
// single database connection, so the writer flushes in batches.
const (
	auditBatchMax   = 256
	auditBatchDelay = 200 * time.Millisecond
)

func (s *Server) auditWriter() {
	batch := make([]*db.AuditEntry, 0, 64)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := s.db.AddAudits(batch); err != nil {
			log.Printf("audit: %v", err)
		}
		batch = batch[:0]
	}
	tick := time.NewTicker(auditBatchDelay)
	defer tick.Stop()
	for {
		select {
		case e := <-s.auditCh:
			batch = append(batch, e)
			if len(batch) >= auditBatchMax {
				flush()
			}
		case <-s.done:
			for {
				select {
				case e := <-s.auditCh:
					batch = append(batch, e)
					if len(batch) >= auditBatchMax {
						flush()
					}
				default:
					flush()
					return
				}
			}
		case <-tick.C:
			flush()
		}
	}
}

func (s *Server) auditReq(r *http.Request, action, target, details string) {
	s.audit(userFrom(r), s.clientIP(r), action, target, details)
}

func isNotFound(err error) bool { return errors.Is(err, db.ErrNotFound) }

// ---------------------------------------------------------------- access cache

// accessCacheTTL is how long a user's permission set is memoized. Snapshot
// thumbnails, /api/info and /api/clients ask for it on every request and the
// database is a single connection, so the lookups are batched into one
// short-lived cache instead. Permissions change rarely; a revocation takes
// effect at the latest after the TTL.
const accessCacheTTL = 5 * time.Second

type accessEntry struct {
	at  time.Time
	acc db.Access
}

type accessCache struct {
	mu    sync.Mutex
	ttl   time.Duration
	byUID map[int64]accessEntry
}

func newAccessCache(ttl time.Duration) *accessCache {
	return &accessCache{ttl: ttl, byUID: map[int64]accessEntry{}}
}

func (c *accessCache) get(userID int64) (db.Access, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byUID[userID]
	if !ok || time.Since(e.at) > c.ttl {
		return nil, false
	}
	return e.acc, true
}

func (c *accessCache) put(userID int64, acc db.Access) {
	c.mu.Lock()
	c.byUID[userID] = accessEntry{at: time.Now(), acc: acc}
	c.mu.Unlock()
}

func (c *accessCache) invalidate(userID int64) {
	c.mu.Lock()
	delete(c.byUID, userID)
	c.mu.Unlock()
}

// invalidateAll drops every entry: a client or user deletion cascades to
// permission rows of other users.
func (c *accessCache) invalidateAll() {
	c.mu.Lock()
	c.byUID = map[int64]accessEntry{}
	c.mu.Unlock()
}

// userAccess returns what the user may see, from the short-lived cache.
// Admins do not need it and callers skip them.
func (s *Server) userAccess(u *db.User) (db.Access, error) {
	if acc, ok := s.accCache.get(u.ID); ok {
		return acc, nil
	}
	allowed, err := s.db.UserAccess(u.ID)
	if err != nil {
		return nil, err
	}
	if allowed == nil {
		allowed = db.Access{}
	}
	s.accCache.put(u.ID, allowed)
	return allowed, nil
}
