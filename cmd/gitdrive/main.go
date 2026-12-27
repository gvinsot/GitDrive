// Command gitdrive runs the GitDrive server and its administration commands.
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
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/server"
)

const usage = `Usage :
  gitdrive serve                      démarre le serveur
  gitdrive healthcheck                interroge le serveur local
  gitdrive workspace init NOM         crée un espace et approuve son manifeste initial
  gitdrive workspace show NOM         compare le manifeste commité à la politique active
  gitdrive workspace approve NOM      active le manifeste du commit courant
  gitdrive account add google|onedrive ALIAS   connecte un compte (interactif)
  gitdrive account list
  gitdrive account folders ALIAS [ID]          liste les sous-dossiers et leurs identifiants
  gitdrive account remove ALIAS
  gitdrive token create -workspace NOM -name CLIENT [-scopes catalog.read,content.read] [-ttl 2160h]
  gitdrive token list
  gitdrive token revoke ID
  gitdrive version

Variables : GITDRIVE_ADDR (127.0.0.1:8080), GITDRIVE_DB_DIR (data/db),
GITDRIVE_REPOS_DIR (data/repos), GITDRIVE_SYNC_INTERVAL (5s),
GITDRIVE_ALLOWED_ORIGINS (origines de navigateur, séparées par des virgules),
GITDRIVE_KEY_FILE (secrets/gitdrive.key), GITDRIVE_CLOUD_INTERVAL (2m), GITDRIVE_ACCESS_TTL (5m),
GITDRIVE_GOOGLE_CLIENT_ID, GITDRIVE_GOOGLE_CLIENT_SECRET,
GITDRIVE_MICROSOFT_CLIENT_ID, GITDRIVE_MICROSOFT_TENANT (common)
`

const maxManifest = 1 << 20

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "gitdrive:", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

type app struct {
	store           *control.Store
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
		return a.store.RemoveAccount(ctx, args[2])
	case command == "token create":
		return a.tokenCreate(ctx, args[2:])
	case command == "token list" && len(args) == 2:
		return a.tokenList(ctx)
	case command == "token revoke" && len(args) == 3:
		return a.store.Revoke(ctx, args[2])
	case args[0] == "workspace" && len(args) == 3:
		if !manifest.ValidName(args[2]) {
			return fmt.Errorf("nom d'espace invalide %q (minuscules, chiffres et tirets)", args[2])
		}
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
	if !extract.HasPDF() {
		log.Warn("pdftotext is not installed: PDF files will have no text")
	}
	var origins []string
	for o := range strings.SplitSeq(os.Getenv("GITDRIVE_ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	srv := server.New(server.Config{DBDir: a.dbDir, ReposDir: a.reposDir, AllowedOrigins: origins,
		SyncInterval: interval, CloudInterval: poll, AccessTTL: ttl, KeyFile: a.keyFile, Logger: log}, a.store)
	defer srv.Close()

	ln, err := net.Listen("tcp", env("GITDRIVE_ADDR", "127.0.0.1:8080"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); srv.Run(ctx) }()
	h := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- h.Serve(ln) }()
	log.Info("listening", "address", ln.Addr().String(), "version", server.Version)

	select {
	case err = <-failed:
	case <-ctx.Done():
		grace, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		err = h.Shutdown(grace)
	}
	cancel()
	<-done
	return err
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

func (a *app) repo(name string) gitrepo.Repo {
	return gitrepo.Repo{Dir: filepath.Join(a.reposDir, name)}
}

func (a *app) workspaceInit(ctx context.Context, name string) error {
	raw := fmt.Sprintf(`version: 1
workspace: %s
mounts:
  - path: /Documents
    provider: git
    index: fulltext
    mcp: "off" # off, metadata ou excerpts
outputs:
  - path: /Rapports
    formats: [md, csv, json]
    approval: required
    index: fulltext
    mcp: "off"
`, name)
	_, err := gitrepo.Init(ctx, a.repo(name).Dir, map[string]string{
		manifest.FileName:     raw,
		"Documents/README.md": "# Documents\n\nDéposer ici les fichiers de l'espace, puis les commiter.\n",
	})
	if err != nil {
		return err
	}
	if _, err := a.store.Approve(ctx, []byte(raw)); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Espace %s créé dans %s. Rien n'est encore visible par MCP :\n"+
		"modifier %s, commiter, puis lancer « gitdrive workspace approve %s ».\n", name, a.repo(name).Dir, manifest.FileName, name)
	return nil
}

func (a *app) committed(ctx context.Context, name string) (raw []byte, m *manifest.Manifest, err error) {
	repo := a.repo(name)
	head, err := repo.Head(ctx)
	if err != nil {
		return nil, nil, err
	}
	if raw, err = repo.ReadFile(ctx, head, manifest.FileName, maxManifest); err != nil {
		return nil, nil, err
	}
	if m, err = manifest.Parse(raw); err != nil {
		return nil, nil, err
	}
	if m.Workspace != name {
		return nil, nil, fmt.Errorf("le manifeste désigne l'espace %q", m.Workspace)
	}
	return raw, m, nil
}

func (a *app) printPolicy(m *manifest.Manifest) {
	for _, r := range m.Roots() {
		note := ""
		if r.Remote() {
			note = fmt.Sprintf("  (compte %s, dossier %s)", r.Mount().Account, r.Mount().FolderID)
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
	_, head, err := a.committed(ctx, name)
	if err != nil {
		return err
	}
	if active != nil && active.Hash() == head.Hash() {
		fmt.Fprintln(a.out, "Le manifeste commité est identique.")
		return nil
	}
	fmt.Fprintln(a.out, "Manifeste commité, en attente d'approbation :")
	a.printPolicy(head)
	return nil
}

func (a *app) workspaceApprove(ctx context.Context, name string) error {
	raw, _, err := a.committed(ctx, name)
	if err != nil {
		return err
	}
	m, err := a.store.Approve(ctx, raw)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Politique activée :")
	a.printPolicy(m)
	return nil
}

func (a *app) tokenCreate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	ws := fs.String("workspace", "", "espace")
	name := fs.String("name", "", "nom du client")
	scopes := fs.String("scopes", strings.Join(control.Scopes, ","), "portées")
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
	fmt.Fprintf(a.out, "Connexion %s, valable jusqu'au %s.\nJeton, affiché une seule fois :\n%s\n",
		c.ID, c.Expires.Format(time.RFC3339), token)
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
