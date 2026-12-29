// Package console is the private web interface of the owner. It is rendered on
// the server, without script. It may only be published over HTTPS.
package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/service"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

const (
	cookieName  = "gitdrive_console"
	sessionTTL  = 12 * time.Hour
	maxSessions = 50
	maxForm     = 64 << 10
	// actionTime stays below the write timeout of the HTTP server.
	actionTime = 45 * time.Second
)

//go:embed assets
var assets embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"date":  func(t time.Time) string { return t.Local().Format("02/01/2006 15:04") },
	"label": label,
	"web":   func(address string) bool { return strings.HasPrefix(address, "https://") },
	// dict gives several values to a nested template.
	"dict": func(pairs ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(pairs); i += 2 {
			m[pairs[i].(string)] = pairs[i+1]
		}
		return m
	},
}).ParseFS(assets, "assets/*.html"))

// Config holds what the console administers.
type Config struct {
	Store    *control.Store
	Spaces   *workspace.Manager
	Service  *service.Service
	Accounts func(ctx context.Context, create bool) (*cloud.Accounts, error)
	// OAuthClient returns the application registered for a provider.
	OAuthClient func(provider string) (cloud.OAuthClient, error)
	// Hosts are accepted in addition to the local machine.
	Hosts []string
	// PublicURL is the address the console is published at, nil if it is not.
	PublicURL *url.URL
	// Owners are the addresses allowed to sign in with Google or Microsoft.
	Owners []string
	Logger *slog.Logger
}

type session struct {
	keyHash string
	expires time.Time
	// Guarded by console.mu.
	notice  string
	pending *cloud.Authorization
}

type console struct {
	Config
	mu       sync.Mutex
	sessions map[string]*session
}

// request is what a page handler receives.
type request struct {
	*http.Request
	session *session
}

// userError is a mistake to show with status 400.
type userError struct{ message string }

func (e userError) Error() string { return e.message }

// result is either a page or a redirection.
type result struct {
	page, title string
	data        any
	redirect    string
	notice      string // Shown by the page after the redirection.
}

// New returns the handler of the console.
func New(cfg Config) http.Handler {
	c := &console{Config: cfg, sessions: map[string]*session{}}
	if c.PublicURL != nil {
		for _, name := range []string{"google", "microsoft"} {
			if m := c.missing(name); len(m) > 0 {
				c.Logger.Warn("console sign-in unavailable", "provider", name, "missing", m)
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "assets/style.css")
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { c.loginPage(w, r, http.StatusOK, "") })
	mux.HandleFunc("POST /login", c.login)
	mux.HandleFunc("GET /login/{provider}", c.startSignIn)
	mux.HandleFunc("GET "+callbackPath, c.oauthCallback)
	mux.HandleFunc("POST /logout", c.logout)
	for pattern, h := range map[string]func(*request) (*result, error){
		"GET /{$}":                           c.home,
		"POST /spaces":                       c.createSpace,
		"GET /spaces/{ws}":                   c.space,
		"POST /spaces/{ws}/approve":          c.approve,
		"POST /spaces/{ws}/mounts":           c.addMount,
		"GET /spaces/{ws}/root":              c.root,
		"POST /spaces/{ws}/root":             c.updateRoot,
		"POST /spaces/{ws}/root/remove":      c.removeRoot,
		"POST /spaces/{ws}/connections":      c.createConnection,
		"POST /spaces/{ws}/connections/{id}": c.revokeConnection,
		"GET /spaces/{ws}/explore":           c.explore,
		"GET /spaces/{ws}/read":              c.read,
		"POST /accounts":                     c.connectAccount,
		"POST /accounts/finish":              c.finishAccount,
		"GET /accounts/{alias}":              c.browse,
		"POST /accounts/{alias}/remove":      c.removeAccount,
		"GET /accounts/{alias}/mount":        c.mountForm,
	} {
		mux.HandleFunc(pattern, c.page(pattern, h))
	}
	return c.protect(http.NewCrossOriginProtection().Handler(mux))
}

// protect rejects foreign host names, which defeats DNS rebinding, and sets
// the security headers of every answer.
func (c *console) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		// Not "no-referrer", with which browsers post forms with a null origin.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if !c.allowedHost(r.Host) && !c.public(r) {
			http.Error(w, "nom d'hôte non admis, voir GITDRIVE_CONSOLE_HOSTS", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		next.ServeHTTP(w, r)
	})
}

func (c *console) allowedHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() || host == "localhost" {
		return true
	}
	return slices.ContainsFunc(c.Hosts, func(h string) bool { return strings.EqualFold(h, host) })
}

func (c *console) loginPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	_, err := c.Store.ConsoleKeyHash(r.Context())
	if err != nil && !errors.Is(err, control.ErrNotFound) {
		c.internal(w, "GET /login", err)
		return
	}
	c.render(w, status, "login", view{Title: "Connexion", Error: message, Data: map[string]any{
		"Key": err == nil, "Public": c.public(r), "Google": c.canSignIn(r, "google"), "Microsoft": c.canSignIn(r, "microsoft"),
		"MissingGoogle": c.missing("google"), "MissingMicrosoft": c.missing("microsoft")}})
}

func (c *console) login(w http.ResponseWriter, r *http.Request) {
	hash, err := c.Store.ConsoleKeyHash(r.Context())
	if err != nil && !errors.Is(err, control.ErrNotFound) {
		c.internal(w, "POST /login", err)
		return
	}
	if err != nil || !control.CheckConsoleKey(strings.TrimSpace(r.PostFormValue("key")), hash) {
		c.Logger.Warn("console login refused")
		c.loginPage(w, r, http.StatusForbidden, "Clé refusée.")
		return
	}
	c.open(w, r, hash)
}

// open starts a session, closed when the console key changes.
func (c *console) open(w http.ResponseWriter, r *http.Request, hash string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	now := time.Now()
	c.mu.Lock()
	for k, s := range c.sessions {
		if now.After(s.expires) || s.keyHash != hash || len(c.sessions) >= maxSessions {
			delete(c.sessions, k)
		}
	}
	c.sessions[id] = &session{keyHash: hash, expires: now.Add(sessionTTL)}
	c.mu.Unlock()
	c.Logger.Info("console login")
	c.setCookie(w, r, cookieName, id, sessionTTL)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (c *console) logout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(c.cookie(r, cookieName)); err == nil {
		c.mu.Lock()
		delete(c.sessions, ck.Value)
		c.mu.Unlock()
	}
	c.setCookie(w, r, cookieName, "", 0)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// authenticate returns the session of a request, nil if there is none. A new
// console key closes the sessions opened with the previous one.
func (c *console) authenticate(r *http.Request) (*session, error) {
	ck, err := r.Cookie(c.cookie(r, cookieName))
	if err != nil {
		return nil, nil
	}
	c.mu.Lock()
	s := c.sessions[ck.Value]
	c.mu.Unlock()
	if s == nil || time.Now().After(s.expires) {
		return nil, nil
	}
	hash, err := c.Store.ConsoleKeyHash(r.Context())
	if err != nil && !errors.Is(err, control.ErrNotFound) {
		return nil, err
	}
	if hash != s.keyHash { // Both are empty if no key was ever created.
		return nil, nil
	}
	return s, nil
}

// page wraps a handler with authentication, errors and rendering.
func (c *console) page(pattern string, h func(*request) (*result, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := c.authenticate(r)
		if err != nil {
			c.internal(w, pattern, err)
			return
		}
		if s == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if err := r.ParseForm(); err != nil {
			c.render(w, http.StatusBadRequest, "error", view{Title: "Erreur", Private: true, Error: "Formulaire invalide ou trop volumineux."})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), actionTime)
		defer cancel()
		res, err := h(&request{r.WithContext(ctx), s})
		if r.Method == http.MethodPost {
			// Audit without names, which may be sensitive.
			c.Logger.Info("console action", "action", pattern, "ok", err == nil)
		}
		if err != nil {
			status, message := c.explain(pattern, err)
			c.render(w, status, "error", view{Title: "Erreur", Private: true, Error: message})
			return
		}
		if res.redirect != "" {
			c.mu.Lock()
			s.notice = res.notice
			c.mu.Unlock()
			http.Redirect(w, r, res.redirect, http.StatusSeeOther)
			return
		}
		c.mu.Lock()
		notice := s.notice
		s.notice = ""
		c.mu.Unlock()
		c.render(w, http.StatusOK, res.page, view{Title: res.title, Private: true, Notice: notice, Data: res.data})
	}
}

// explain turns an error into a message for the owner.
func (c *console) explain(pattern string, err error) (int, string) {
	var user userError
	var limited *cloud.RateLimitError
	switch {
	case errors.As(err, &user):
		return http.StatusBadRequest, user.message
	case errors.Is(err, control.ErrNotFound):
		return http.StatusNotFound, "Élément introuvable, retiré ou expiré."
	case errors.Is(err, cloud.ErrRevoked):
		return http.StatusBadGateway, "L'autorisation de ce compte a expiré ou a été retirée : le reconnecter avec le même alias."
	case errors.Is(err, cloud.ErrNotFound):
		return http.StatusNotFound, "Ce dossier n'existe plus ou n'est plus accessible."
	case errors.As(err, &limited):
		return http.StatusBadGateway, "Le fournisseur limite les requêtes, réessayer dans une minute."
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "L'opération a pris trop de temps, réessayer."
	}
	c.Logger.Error("console failure", "action", pattern, "error", err)
	return http.StatusInternalServerError, "L'opération a échoué. Le détail est dans le journal du serveur."
}

func (c *console) internal(w http.ResponseWriter, pattern string, err error) {
	status, message := c.explain(pattern, err)
	http.Error(w, message, status)
}

type view struct {
	Title, Notice, Error string
	Private              bool
	Data                 any
}

func (c *console) render(w http.ResponseWriter, status int, name string, v view) {
	var b bytes.Buffer
	if err := pages.ExecuteTemplate(&b, name, v); err != nil {
		c.internal(w, name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = b.WriteTo(w)
}

// link builds a local address. Pairs of query keys and values follow the path.
func link(segments []string, query ...string) string {
	var b strings.Builder
	for _, s := range segments {
		b.WriteString("/" + url.PathEscape(s))
	}
	q := url.Values{}
	for i := 0; i+1 < len(query); i += 2 {
		if query[i+1] != "" {
			q.Set(query[i], query[i+1])
		}
	}
	if len(q) > 0 {
		b.WriteString("?" + q.Encode())
	}
	return b.String()
}
