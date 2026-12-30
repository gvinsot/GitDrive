package console

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

const (
	signInCookie = "vdrive_signin"
	signInTTL    = 10 * time.Minute
	callbackPath = "/oauth/callback"
)

// signInProviders maps the last segment of /login/{provider} to a provider.
var signInProviders = map[string]string{"google": manifest.ProviderGoogleDrive, "microsoft": manifest.ProviderOneDrive}

// public reports whether a request came through the public address.
func (c *console) public(r *http.Request) bool {
	return c.PublicURL != nil && strings.EqualFold(r.Host, c.PublicURL.Host)
}

// callback is the address providers send the browser back to.
func (c *console) callback() string {
	return c.PublicURL.Scheme + "://" + c.PublicURL.Host + callbackPath
}

// setCookie sets a cookie, or removes it if value is empty. It is Lax, not
// Strict: the owner comes back from the provider by a cross-site navigation.
// Actions are POST requests, which Lax excludes too.
func (c *console) setCookie(w http.ResponseWriter, r *http.Request, name, value string, ttl time.Duration) {
	ck := &http.Cookie{Name: c.cookie(r, name), Value: value, Path: "/", HttpOnly: true, Secure: c.secure(r),
		SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds())}
	if value == "" {
		ck.MaxAge = -1
	}
	http.SetCookie(w, ck)
}

func (c *console) secure(r *http.Request) bool { return c.public(r) && c.PublicURL.Scheme == "https" }

// cookie returns the name of a cookie. The prefix prevents neighbouring
// subdomains from setting it.
func (c *console) cookie(r *http.Request, name string) string {
	if c.secure(r) {
		return "__Host-" + name
	}
	return name
}

// signInClient returns the application to sign in with. A provider that is not
// fully configured is reported as an error.
func (c *console) signInClient(r *http.Request, provider string) (cloud.OAuthClient, error) {
	if !c.public(r) || len(c.Owners) == 0 {
		return cloud.OAuthClient{}, errors.New("sign-in is not configured")
	}
	app, err := c.OAuthClient(provider)
	if err == nil && app.Secret == "" {
		err = errors.New("no client secret")
	}
	return app, err
}

// missing names the settings that prevent signing in with a provider. It never
// returns their values: the login page is public.
func (c *console) missing(name string) []string {
	app, _ := c.OAuthClient(signInProviders[name])
	prefix := "GITDRIVE_" + strings.ToUpper(name) + "_CLIENT_"
	var out []string
	if len(c.Owners) == 0 {
		out = append(out, "GITDRIVE_OWNER_EMAILS")
	}
	if app.ID == "" {
		out = append(out, prefix+"ID")
	}
	if app.Secret == "" {
		out = append(out, prefix+"SECRET")
	}
	return out
}

func (c *console) canSignIn(r *http.Request, name string) bool {
	_, err := c.signInClient(r, signInProviders[name])
	return err == nil
}

func (c *console) startSignIn(w http.ResponseWriter, r *http.Request) {
	provider := signInProviders[r.PathValue("provider")]
	app, err := c.signInClient(r, provider)
	if provider == "" || err != nil {
		c.loginPage(w, r, http.StatusNotFound, "Ce mode de connexion n'est pas configuré.")
		return
	}
	s := cloud.NewSignIn(provider)
	raw, _ := json.Marshal(s)
	// Kept by the browser: strangers cannot fill the memory of the server.
	c.setCookie(w, r, signInCookie, base64.RawURLEncoding.EncodeToString(raw), signInTTL)
	http.Redirect(w, r, s.URL(app, c.callback()), http.StatusSeeOther)
}

// pendingSignIn returns the sign-in this browser started with this state.
func (c *console) pendingSignIn(r *http.Request) *cloud.SignIn {
	ck, err := r.Cookie(c.cookie(r, signInCookie))
	if err != nil {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(ck.Value)
	var s cloud.SignIn
	if err != nil || json.Unmarshal(raw, &s) != nil || s.State == "" ||
		subtle.ConstantTimeCompare([]byte(s.State), []byte(r.FormValue("state"))) != 1 {
		return nil
	}
	return &s
}

// oauthCallback ends a sign-in, or the connection of an account by the owner.
func (c *console) oauthCallback(w http.ResponseWriter, r *http.Request) {
	s := c.pendingSignIn(r)
	if s == nil {
		c.page("GET "+callbackPath, c.accountCallback)(w, r)
		return
	}
	c.setCookie(w, r, signInCookie, "", 0)
	app, err := c.signInClient(r, s.Provider)
	if err != nil || r.FormValue("code") == "" {
		c.loginPage(w, r, http.StatusForbidden, "Connexion annulée ou refusée.")
		return
	}
	email, err := s.Finish(r.Context(), app, c.callback(), r.FormValue("code"))
	if err != nil && !errors.Is(err, cloud.ErrUnverified) {
		c.Logger.Error("console sign-in failed", "error", err)
		c.loginPage(w, r, http.StatusBadGateway, "La connexion a échoué, réessayer. Le détail est dans le journal du serveur.")
		return
	}
	if err != nil || !slices.ContainsFunc(c.Owners, func(o string) bool { return sameAddress(o, email) }) {
		c.refuse(r, email)
		c.loginPage(w, r, http.StatusForbidden, "Ce compte n'est pas autorisé à administrer ce serveur.")
		return
	}
	hash, err := c.Store.ConsoleKeyHash(r.Context())
	if err != nil && !errors.Is(err, control.ErrNotFound) {
		c.internal(w, "GET "+callbackPath, err)
		return
	}
	c.open(w, r, hash, email)
}

// sameAddress ignores the case of ASCII letters only: strings.EqualFold also
// takes "\u017f" for an "s", hence the address of somebody else for the owner's.
func sameAddress(a, b string) bool {
	lower := func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}
	return strings.Map(lower, a) == strings.Map(lower, b)
}

// accountCallback receives the authorization of a drive.
func (c *console) accountCallback(r *request) (*result, error) {
	return c.finish(r, (&url.URL{RawQuery: r.URL.RawQuery}).String())
}
