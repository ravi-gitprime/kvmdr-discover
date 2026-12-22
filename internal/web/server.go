// Package web serves the Discover pages: sign in with the console access code,
// add clusters, choose guests, answer questions and download the PDF.
package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ravi-gitprime/kvmdr-discover/internal/assets"
	"github.com/ravi-gitprime/kvmdr-discover/internal/i18n"
)

//go:embed templates static
var files embed.FS

// Config for the web server.
type Config struct {
	Version    string
	AccessCode string   // as shown on the console, any grouping
	OwnMACs    []string // this container's MAC addresses, to leave its own guest unticked
	Port       int      // the HTTPS port the pages are served on, for the firewall rules
	Mode       string   // "" for Discover (DR sizing), ModeMigrator for Discover for Migrator
}

// ModeMigrator makes the server Discover for Migrator: vCenter sources, a Proxmox
// target, and a migration plan in place of the DR questions.
const ModeMigrator = "migrator"

// DefaultPort is Discover's one port: HTTPS for the web pages. It is not 443 or 8443,
// so a firewall rule opened for Discover is never mistaken for another service's.
const DefaultPort = 8442

// Server is the Discover web app.
type Server struct {
	cfg   Config
	st    *State
	sess  *sessions
	lim   *limiter
	pages map[string]*template.Template
	mux   *http.ServeMux
	now   func() time.Time
	code  string // access code without spaces, upper case
}

// New builds the server. The access code must be set.
func New(cfg Config) *Server {
	s := &Server{cfg: cfg, st: newState(), sess: newSessions(), lim: newLimiter(), mux: http.NewServeMux(), now: time.Now,
		code: normCode(cfg.AccessCode)}
	s.parse()
	s.routes()
	return s
}

// normCode removes grouping from an access code.
func normCode(c string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(strings.TrimSpace(c)))
}

// num lets the byte formats take any number type from the model.
func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case uint64:
		return float64(x)
	case int64:
		return float64(x)
	case int:
		return float64(x)
	}
	return 0
}

func (s *Server) parse() {
	funcs := template.FuncMap{
		"bytes": func(v any) string { return fmtBytesWeb(num(v)) }, "gib": func(v any) string { return fmtGiBWeb(num(v)) },
		"mbps": fmtMbpsWeb, "pct": fmtPctWeb,
		"join": strings.Join, "inc": func(i int) int { return i + 1 },
		"list": func(xs ...string) []string { return xs },
		"has": func(xs []string, x string) bool {
			for _, v := range xs {
				if v == x {
					return true
				}
			}
			return false
		},
	}
	s.pages = map[string]*template.Template{}
	names, _ := fs.Glob(files, "templates/*.html")
	for _, n := range names {
		base := strings.TrimSuffix(strings.TrimPrefix(n, "templates/"), ".html")
		if base == "layout" {
			continue
		}
		s.pages[base] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", n))
	}
}

func (s *Server) routes() {
	static, _ := fs.Sub(files, "static")
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", cacheable(http.FileServer(http.FS(static)))))
	s.mux.Handle("GET /fonts/", http.StripPrefix("/fonts/", cacheable(http.FileServer(http.FS(onlyFonts{assets.Files})))))
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("GET /terms", s.termsPage)
	s.mux.HandleFunc("POST /login", s.loginPost)
	s.mux.HandleFunc("POST /logout", s.auth(s.logout))
	s.mux.HandleFunc("POST /lang", s.auth(s.setLang))
	if s.mig() {
		s.mux.HandleFunc("GET /{$}", s.auth(s.migOverview))
		s.mux.HandleFunc("GET /vcenters/new", s.auth(s.vcAddPage))
		s.mux.HandleFunc("POST /vcenters/new", s.auth(s.vcAddPost))
		s.mux.HandleFunc("GET /vcenters/{id}", s.auth(s.vcPage))
		s.mux.HandleFunc("GET /vcenters/{id}/progress", s.auth(s.vcProgress))
		s.mux.HandleFunc("POST /vcenters/{id}/again", s.auth(s.vcAgainPost))
		s.mux.HandleFunc("POST /vcenters/{id}/remove", s.auth(s.vcRemovePost))
		s.mux.HandleFunc("GET /vms", s.auth(s.vmsPage))
		s.mux.HandleFunc("POST /vms", s.auth(s.vmsPost))
		s.mux.HandleFunc("GET /report", s.auth(s.migReportPage))
		s.mux.HandleFunc("POST /report", s.auth(s.migReportPost))
	} else {
		s.mux.HandleFunc("GET /{$}", s.auth(s.overview))
		s.mux.HandleFunc("GET /guests", s.auth(s.guestsPage))
		s.mux.HandleFunc("POST /guests", s.auth(s.guestsPost))
		s.mux.HandleFunc("GET /questions", s.auth(s.questionsPage))
		s.mux.HandleFunc("POST /questions", s.auth(s.questionsPost))
		s.mux.HandleFunc("GET /report", s.auth(s.reportPage))
		s.mux.HandleFunc("POST /report", s.auth(s.reportPost))
	}
	s.mux.HandleFunc("GET /clusters/new", s.auth(s.addPage))
	s.mux.HandleFunc("POST /clusters/new", s.auth(s.addPost))
	s.mux.HandleFunc("GET /trust/{pid}", s.auth(s.trustPage))
	s.mux.HandleFunc("POST /trust/{pid}", s.auth(s.trustPost))
	s.mux.HandleFunc("GET /clusters/{id}", s.auth(s.clusterPage))
	s.mux.HandleFunc("GET /clusters/{id}/progress", s.auth(s.progress))
	s.mux.HandleFunc("POST /clusters/{id}/again", s.auth(s.againPost))
	s.mux.HandleFunc("POST /clusters/{id}/remove", s.auth(s.removePost))
	s.mux.HandleFunc("GET /wipe", s.auth(s.wipePage))
	s.mux.HandleFunc("POST /wipe", s.auth(s.wipePost))
}

// onlyFonts serves the brand fonts and nothing else from the asset tree.
type onlyFonts struct{ fs.FS }

func (o onlyFonts) Open(name string) (fs.File, error) {
	if !strings.HasSuffix(name, ".ttf") || !strings.HasPrefix(name, "HankenGrotesk") && !strings.HasPrefix(name, "Bricolage") {
		return nil, fs.ErrNotExist
	}
	return o.FS.Open(name)
}

func cacheable(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		h.ServeHTTP(w, r)
	})
}

// Handler is the whole app with security headers and a body size limit.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin") // "no-referrer" makes browsers send Origin: null on our own forms
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), usb=(), payment=()")
		h.Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if r.Method == http.MethodPost && !sameOrigin(r) {
			http.Error(w, "cross site request refused", http.StatusForbidden)
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

// sameOrigin rejects requests a browser says came from another site.
func sameOrigin(r *http.Request) bool {
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

// ---------- sessions ----------

const cookieName = "__Host-kd"

type session struct {
	csrf     string
	lang     string
	flash    string
	flashErr string
	created  time.Time
	seen     time.Time
}

type sessions struct {
	mu sync.Mutex
	m  map[string]*session // keyed by a hash of the cookie value
}

func newSessions() *sessions { return &sessions{m: map[string]*session{}} }

func hashID(id string) string {
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:])
}

func (ss *sessions) create(lang string) (string, *session) {
	id := randHex(32)
	se := &session{csrf: randHex(32), lang: lang, created: time.Now(), seen: time.Now()}
	ss.mu.Lock()
	ss.m[hashID(id)] = se
	ss.mu.Unlock()
	return id, se
}

func (ss *sessions) get(id string) *session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	k := hashID(id)
	se := ss.m[k]
	if se == nil {
		return nil
	}
	if time.Since(se.seen) > 8*time.Hour || time.Since(se.created) > 24*time.Hour {
		delete(ss.m, k)
		return nil
	}
	se.seen = time.Now()
	return se
}

func (ss *sessions) drop(id string) {
	ss.mu.Lock()
	delete(ss.m, hashID(id))
	ss.mu.Unlock()
}

func (ss *sessions) dropAll() {
	ss.mu.Lock()
	ss.m = map[string]*session{}
	ss.mu.Unlock()
}

// ---------- sign in limits ----------

// limiter allows 5 failed sign ins a minute from one address and 20 in total.
type limiter struct {
	mu     sync.Mutex
	byIP   map[string][]time.Time
	global []time.Time
}

func newLimiter() *limiter { return &limiter{byIP: map[string][]time.Time{}} }

func recent(ts []time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if time.Since(t) < time.Minute {
			out = append(out, t)
		}
	}
	return out
}

func (l *limiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.global = recent(l.global)
	l.byIP[ip] = recent(l.byIP[ip])
	if len(l.byIP[ip]) == 0 {
		delete(l.byIP, ip)
	}
	return len(l.byIP[ip]) < 5 && len(l.global) < 20
}

func (l *limiter) fail(ip string) {
	l.mu.Lock()
	l.byIP[ip] = append(l.byIP[ip], time.Now())
	l.global = append(l.global, time.Now())
	l.mu.Unlock()
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// ---------- auth ----------

type ctxSession struct {
	id string
	se *session
}

type authed func(w http.ResponseWriter, r *http.Request, cs ctxSession)

// auth requires a session, and a matching CSRF token on every POST.
func (s *Server) auth(next authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		var se *session
		if err == nil {
			se = s.sess.get(c.Value)
		}
		if se == nil {
			if r.Method == http.MethodGet && !strings.HasSuffix(r.URL.Path, "/progress") {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(se.csrf)) != 1 {
				s.sess.mu.Lock()
				se.flash = i18n.T(se.lang, "e.csrf")
				s.sess.mu.Unlock()
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		next(w, r, ctxSession{id: c.Value, se: se})
	}
}

func setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func langFrom(r *http.Request) string {
	for _, part := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		if l := i18n.Norm(tag); l != "en" || strings.HasPrefix(strings.ToLower(tag), "en") {
			return l
		}
	}
	return "en"
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	lang := langFrom(r)
	if l := r.URL.Query().Get("lang"); l != "" {
		lang = i18n.Norm(l)
	}
	p := s.newPage(lang, "", "login.title")
	if r.URL.Query().Get("wiped") == "1" {
		p.Flash = i18n.T(lang, "w.done")
	}
	s.render(w, "login", p)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	lang := i18n.Norm(r.PostForm.Get("lang"))
	ip := clientIP(r)
	p := s.newPage(lang, "", "login.title")
	if !s.lim.allow(ip) {
		p.Error = i18n.T(lang, "login.wait")
		w.WriteHeader(http.StatusTooManyRequests)
		s.render(w, "login", p)
		return
	}
	if r.PostForm.Get("agree") != "1" {
		p.Error = i18n.T(lang, "login.agree_needed")
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "login", p)
		return
	}
	got := normCode(r.PostForm.Get("code"))
	if s.code == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.code)) != 1 {
		s.lim.fail(ip)
		time.Sleep(400 * time.Millisecond)
		p.Error = i18n.T(lang, "login.bad")
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, "login", p)
		return
	}
	id, _ := s.sess.create(lang)
	setCookie(w, id, 0)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// termsPage shows the terms of use. It is open before sign in, so people can read
// what they agree to; signed in, it keeps the session's pages and language.
func (s *Server) termsPage(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		if se := s.sess.get(c.Value); se != nil {
			p := s.authPage(r, ctxSession{id: c.Value, se: se}, "", "terms.title")
			s.render(w, "terms", p)
			return
		}
	}
	lang := langFrom(r)
	if l := r.URL.Query().Get("lang"); l != "" {
		lang = i18n.Norm(l)
	}
	p := s.newPage(lang, "", "terms.title")
	p.Path = "/terms"
	s.render(w, "terms", p)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	lang := s.lang(cs)
	s.sess.drop(cs.id)
	setCookie(w, "", -1)
	http.Redirect(w, r, "/login?lang="+lang, http.StatusSeeOther)
}

// lang reads the session language under the lock.
func (s *Server) lang(cs ctxSession) string {
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	return cs.se.lang
}

func (s *Server) setLang(w http.ResponseWriter, r *http.Request, cs ctxSession) {
	s.sess.mu.Lock()
	cs.se.lang = i18n.Norm(r.PostForm.Get("lang"))
	s.sess.mu.Unlock()
	back := r.PostForm.Get("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\\\r\n") {
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
