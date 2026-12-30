// Command vdrive runs the VDrive server and its administration commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gvinsot/GitDrive/internal/console"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/server"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

const usage = `Usage :
  vdrive serve                      démarre le serveur
  vdrive healthcheck                interroge le serveur local
  vdrive workspace init NOM         crée un espace et approuve son manifeste initial
  vdrive workspace show NOM         compare le manifeste commité à la politique active
  vdrive workspace approve NOM      active le manifeste du commit courant
  vdrive account add google|onedrive ALIAS   connecte un compte (interactif), en lecture et en écriture
  vdrive account list
  vdrive account folders ALIAS [ID]          liste les sous-dossiers et leurs identifiants
  vdrive account remove ALIAS
  vdrive token create -workspace NOM -name CLIENT [-scopes catalog.read,content.read,jobs.run] [-ttl 2160h]
                                    ajouter content.write aux portées pour laisser modifier les fichiers
  vdrive token list
  vdrive token scopes ID PORTÉES    remplace les portées d'une connexion, sans changer son jeton
  vdrive token revoke ID
  vdrive console key                crée ou remplace la clé d'accès à la console
  vdrive version

Variables : GITDRIVE_ADDR (127.0.0.1:8080), GITDRIVE_DB_DIR (data/db),
GITDRIVE_REPOS_DIR (data/repos), GITDRIVE_SYNC_INTERVAL (5s),
GITDRIVE_ALLOWED_ORIGINS (origines de navigateur, séparées par des virgules),
GITDRIVE_CONSOLE_ADDR (127.0.0.1:8081, ou off), GITDRIVE_CONSOLE_HOSTS (noms admis, hors machine locale),
GITDRIVE_PUBLIC_URL (adresse https publique de la console, vide si elle est privée),
GITDRIVE_OWNER_EMAILS (adresses admises par la connexion Google ou Microsoft, séparées par des virgules),
GITDRIVE_KEY_FILE (secrets/gitdrive.key), GITDRIVE_CLOUD_INTERVAL (2m), GITDRIVE_ACCESS_TTL (5m),
GITDRIVE_GOOGLE_CLIENT_ID, GITDRIVE_GOOGLE_CLIENT_SECRET,
GITDRIVE_MICROSOFT_CLIENT_ID, GITDRIVE_MICROSOFT_CLIENT_SECRET (console publique), GITDRIVE_MICROSOFT_TENANT (common).
Une variable GITDRIVE_* vide est lue dans /run/secrets/NOM si ce fichier existe (secrets Docker).
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := loadSecrets(secretsDir)
	if err == nil {
		err = run(ctx, os.Args[1:], os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "vdrive:", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// extractCommand reads one document for the server, which starts it itself.
const extractCommand = "extract"

type app struct {
	store           *control.Store
	spaces          *workspace.Manager
	dbDir, reposDir string
	keyFile         string
	out             io.Writer
}

func run(ctx context.Context, args []string, out io.Writer) error {
	command := strings.Join(args[:min(2, len(args))], " ")
	switch {
	case len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help":
		_, err := io.WriteString(out, usage)
		return err
	case args[0] == "version":
		_, err := fmt.Fprintln(out, server.Version)
		return err
	case args[0] == "healthcheck":
		return healthcheck(ctx)
	case args[0] == extractCommand && len(args) == 2:
		return extract.Serve(ctx, args[1], os.Stdin, out)
	}
	a := &app{dbDir: env("GITDRIVE_DB_DIR", "data/db"), reposDir: env("GITDRIVE_REPOS_DIR", "data/repos"),
		keyFile: env("GITDRIVE_KEY_FILE", "secrets/gitdrive.key"), out: out}
	for _, d := range []string{a.dbDir, a.reposDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	var err error
	if a.store, err = control.Open(filepath.Join(a.dbDir, "control.db")); err != nil {
		return err
	}
	defer a.store.Close()
	a.spaces = workspace.New(a.reposDir, a.store)

	switch {
	case command == "serve":
		return a.serve(ctx)
	case command == "account add" && len(args) == 4:
		return a.accountAdd(ctx, args[2], args[3], os.Stdin)
	case command == "account list" && len(args) == 2:
		return a.accountList(ctx)
	case command == "account folders" && (len(args) == 3 || len(args) == 4):
		return a.accountFolders(ctx, args[2], append(args, "root")[3])
	case command == "account remove" && len(args) == 3:
		return a.accountRemove(ctx, args[2])
	case command == "console key" && len(args) == 2:
		return a.consoleKey(ctx)
	case command == "token create":
		return a.tokenCreate(ctx, args[2:])
	case command == "token list" && len(args) == 2:
		return a.tokenList(ctx)
	case command == "token scopes" && len(args) == 4:
		return a.tokenScopes(ctx, args[2], args[3])
	case command == "token revoke" && len(args) == 3:
		return a.tokenRevoke(ctx, args[2])
	case args[0] == "workspace" && len(args) == 3:
		switch args[1] {
		case "init":
			return a.workspaceInit(ctx, args[2])
		case "show":
			return a.workspaceShow(ctx, args[2])
		case "approve":
			return a.workspaceApprove(ctx, args[2])
		}
	}
	return fmt.Errorf("commande inconnue\n\n%s", usage)
}

func (a *app) serve(ctx context.Context) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	interval, err := time.ParseDuration(env("GITDRIVE_SYNC_INTERVAL", "5s"))
	if err != nil || interval < time.Second {
		return errors.New("GITDRIVE_SYNC_INTERVAL doit être une durée d'au moins 1s")
	}
	poll, err := time.ParseDuration(env("GITDRIVE_CLOUD_INTERVAL", "2m"))
	if err != nil || poll < 10*time.Second {
		return errors.New("GITDRIVE_CLOUD_INTERVAL doit être une durée d'au moins 10s")
	}
	ttl, err := time.ParseDuration(env("GITDRIVE_ACCESS_TTL", "5m"))
	if err != nil || ttl <= poll {
		return errors.New("GITDRIVE_ACCESS_TTL doit être une durée supérieure à GITDRIVE_CLOUD_INTERVAL")
	}
	public, err := publicURL(os.Getenv("GITDRIVE_PUBLIC_URL"))
	if err != nil {
		return err
	}
	if !extract.HasPDF() {
		log.Warn("pdftotext is not installed: PDF files will have no text")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	extract.Isolate(self, extractCommand)
	srv := server.New(server.Config{DBDir: a.dbDir, ReposDir: a.reposDir, Spaces: a.spaces, AllowedOrigins: list("GITDRIVE_ALLOWED_ORIGINS"),
		SyncInterval: interval, CloudInterval: poll, AccessTTL: ttl, KeyFile: a.keyFile, Logger: log}, a.store)
	defer srv.Close()

	ln, err := net.Listen("tcp", env("GITDRIVE_ADDR", "127.0.0.1:8080"))
	if err != nil {
		return err
	}
	defer ln.Close()
	newHTTP := func(h http.Handler) *http.Server {
		return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}
	}
	servers := map[*http.Server]net.Listener{newHTTP(srv.Handler()): ln}
	// The console has its own port, so that publishing /mcp never publishes it.
	if addr := env("GITDRIVE_CONSOLE_ADDR", "127.0.0.1:8081"); addr != "off" {
		cln, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		defer cln.Close()
		h := console.New(console.Config{Store: a.store, Spaces: a.spaces, Service: srv.Service(), Accounts: srv.Accounts,
			OAuthClient: oauthClient, Hosts: list("GITDRIVE_CONSOLE_HOSTS"),
			PublicURL: public, Owners: list("GITDRIVE_OWNER_EMAILS"), Logger: log})
		servers[newHTTP(h)] = cln
		log.Info("console listening", "address", cln.Addr().String())
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); srv.Run(ctx) }()
	failed := make(chan error, len(servers))
	for h, l := range servers {
		go func() { failed <- h.Serve(l) }()
	}
	log.Info("listening", "address", ln.Addr().String(), "version", server.Version)

	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	grace, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	for h := range servers {
		err = errors.Join(err, h.Shutdown(grace))
	}
	cancel()
	<-done
	return err
}

// publicURL reads the address of the published console, nil if it is empty.
func publicURL(address string) (*url.URL, error) {
	if address == "" {
		return nil, nil
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("GITDRIVE_PUBLIC_URL doit être de la forme https://nom, sans chemin")
	}
	return u, nil
}

// done adds an administration command to the history shown by the console. The
// command was run, even if this fails.
func (a *app) done(ctx context.Context, e control.Event) {
	e.Person = control.ByCommand
	if err := a.store.Record(ctx, e); err != nil {
		fmt.Fprintf(a.out, "Attention : action faite, mais absente de l'historique : %v\n", err)
	}
}

func (a *app) consoleKey(ctx context.Context) error {
	key, err := a.store.NewConsoleKey(ctx)
	if err != nil {
		return err
	}
	a.done(ctx, control.Event{Action: control.ActionReplaceConsoleKey})
	fmt.Fprintf(a.out, "Clé d'accès à la console, affichée une seule fois. Les sessions ouvertes sont fermées :\n%s\n", key)
	return nil
}

func list(key string) []string {
	var out []string
	for v := range strings.SplitSeq(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func healthcheck(ctx context.Context) error {
	_, port, err := net.SplitHostPort(env("GITDRIVE_ADDR", "127.0.0.1:8080"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}

func (a *app) workspaceInit(ctx context.Context, name string) error {
	if err := a.spaces.Init(ctx, name); err != nil {
		return err
	}
	a.done(ctx, control.Event{Workspace: name, Action: control.ActionCreateSpace})
	fmt.Fprintf(a.out, "Espace %s créé dans %s. Il est ouvert en entier aux connexions créées\n"+
		"avec « vdrive token create -workspace %s -name CLIENT ». Pour restreindre ces droits : modifier\n%s, commiter, puis lancer « vdrive workspace approve %s ».\n",
		name, filepath.Join(a.reposDir, name), name, manifest.FileName, name)
	return nil
}

func (a *app) printPolicy(m *manifest.Manifest) {
	for _, r := range m.Roots() {
		note := ""
		if r.Remote() {
			note = fmt.Sprintf("  (compte %s, dossier %s)", r.Mount().Account, r.Mount().FolderID)
		} else if r.Provider == manifest.ProviderRepository {
			note = fmt.Sprintf("  (dépôt %s %s)", r.Mount().Repository, r.Mount().URL)
		}
		if r.Writable() {
			note = " write=true" + note
		}
		fmt.Fprintf(a.out, "  %-30s %-13s index=%-9s mcp=%s%s\n", r.Path, r.Provider, r.Index, r.MCP, note)
	}
}

func (a *app) workspaceShow(ctx context.Context, name string) error {
	active, err := a.store.Policy(ctx, name)
	if err != nil && !errors.Is(err, control.ErrNotFound) {
		return err
	}
	if active != nil {
		fmt.Fprintln(a.out, "Politique active :")
		a.printPolicy(active)
	} else {
		fmt.Fprintln(a.out, "Aucune politique active.")
	}
	_, head, err := a.spaces.Committed(ctx, name)
	if err != nil {
		return err
	}
	if active != nil && active.Hash() == head.Hash() {
		fmt.Fprintln(a.out, "Le manifeste commité est identique.")
	} else {
		fmt.Fprintln(a.out, "Manifeste commité, en attente d'approbation :")
		a.printPolicy(head)
	}
	if head.Share == nil {
		fmt.Fprintln(a.out, "Les assistants ne voient pas tout l'espace : l'ouvrir dans la console (« Partage et droits »),\nou ajouter « share: { mcp: excerpts } » au manifeste, y retirer les « index » et « mcp » des dossiers,\npuis le commiter et l'approuver.")
	}
	return nil
}

func (a *app) workspaceApprove(ctx context.Context, name string) error {
	m, err := a.spaces.Approve(ctx, name, "")
	if err != nil {
		return err
	}
	a.done(ctx, control.Event{Workspace: name, Action: control.ActionApprove, Path: manifest.SpacePath})
	fmt.Fprintln(a.out, "Politique activée :")
	a.printPolicy(m)
	return nil
}

func (a *app) tokenCreate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	ws := fs.String("workspace", "", "espace")
	name := fs.String("name", "", "nom du client")
	scopes := fs.String("scopes", strings.Join(control.DefaultScopes, ","), "portées")
	ttl := fs.Duration("ttl", 90*24*time.Hour, "durée de validité")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("argument inattendu %q", fs.Arg(0))
	}
	c, token, err := a.store.CreateConnection(ctx, *ws, *name, strings.Split(*scopes, ","), *ttl)
	if err != nil {
		return err
	}
	a.done(ctx, control.Event{Workspace: c.Workspace, Action: control.ActionCreateConnection, Detail: c.Name})
	fmt.Fprintf(a.out, "Connexion %s, valable jusqu'au %s.\nJeton, affiché une seule fois :\n%s\n",
		c.ID, c.Expires.Format(time.RFC3339), token)
	return nil
}

// tokenScopes replaces the scopes of a connection, separated by commas.
func (a *app) tokenScopes(ctx context.Context, id, scopes string) error {
	c, err := a.store.SetScopes(ctx, id, strings.Split(scopes, ","))
	if err != nil {
		return err
	}
	a.done(ctx, control.Event{Workspace: c.Workspace, Action: control.ActionSetScopes, Detail: c.Name + " : " + strings.Join(c.Scopes, ", ")})
	fmt.Fprintf(a.out, "Portées de %s : %s\n", c.Name, strings.Join(c.Scopes, ", "))
	return nil
}

func (a *app) tokenRevoke(ctx context.Context, id string) error {
	conns, err := a.store.Connections(ctx)
	if err == nil {
		err = a.store.Revoke(ctx, id)
	}
	if err != nil {
		return err
	}
	for _, c := range conns {
		if c.ID == id && !c.Revoked {
			a.done(ctx, control.Event{Workspace: c.Workspace, Action: control.ActionRevokeConnection, Detail: c.Name})
		}
	}
	return nil
}

func (a *app) tokenList(ctx context.Context) error {
	conns, err := a.store.Connections(ctx)
	if err != nil {
		return err
	}
	for _, c := range conns {
		state := "active"
		if c.Revoked {
			state = "révoquée"
		} else if time.Now().After(c.Expires) {
			state = "expirée"
		}
		fmt.Fprintf(a.out, "%s  %-10s %-20s %-20s %s  %s\n", c.ID, state, c.Workspace, c.Name,
			c.Expires.Format(time.RFC3339), strings.Join(c.Scopes, ","))
	}
	return nil
}
