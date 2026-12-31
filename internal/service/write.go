package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// MaxWriteBytes bounds the content of a file written by an assistant.
const MaxWriteBytes = 256 << 10

// The HTTP answer must be given within a minute.
const (
	writeTime  = 40 * time.Second
	recordTime = 10 * time.Second
)

// Storage changes the files, and reads their history. The tools are the same for
// all providers: only this file and versions.go know where a folder is stored.
type Storage struct {
	// Spaces commits the changes of repositories.
	Spaces *workspace.Manager
	// Volume opens the mounted folder of a drive.
	Volume func(ctx context.Context, m *manifest.Mount) (*cloud.Volume, error)
	// Source opens the mounted folder of a drive to copy from it only.
	Source func(ctx context.Context, m *manifest.Mount) (*cloud.Volume, error)
	// Drive reads the drive of a mounted folder.
	Drive func(ctx context.Context, m *manifest.Mount) (cloud.Connector, error)
	// Sync indexes the current commits of a workspace.
	Sync func(ctx context.Context, workspace string) error
}

// CreateFileRequest is the input of create_file.
type CreateFileRequest struct {
	FolderID string `json:"folder_id" jsonschema:"dossier de destination, obtenu par describe_workspace, list_files ou create_folder"`
	Name     string `json:"name" jsonschema:"nom avec son extension, par exemple synthese.md"`
	Content  string `json:"content" jsonschema:"texte complet du fichier"`
}

// UpdateFileRequest is the input of update_file.
type UpdateFileRequest struct {
	ID      string `json:"id" jsonschema:"identifiant de document"`
	Version string `json:"version" jsonschema:"version lue, donnée par fetch, list_files ou search"`
	Content string `json:"content" jsonschema:"nouveau texte complet : il remplace tout l'ancien"`
}

// CreateFolderRequest is the input of create_folder.
type CreateFolderRequest struct {
	FolderID string `json:"folder_id" jsonschema:"dossier parent"`
	Name     string `json:"name"`
}

// DeleteFileRequest is the input of delete_file.
type DeleteFileRequest struct {
	ID      string `json:"id" jsonschema:"identifiant de document"`
	Version string `json:"version" jsonschema:"version à supprimer, donnée par fetch, list_files ou search"`
}

// DeleteFolderRequest is the input of delete_folder.
type DeleteFolderRequest struct {
	FolderID  string `json:"folder_id" jsonschema:"dossier à supprimer, sauf une racine"`
	Recursive bool   `json:"recursive,omitempty" jsonschema:"true pour supprimer aussi tout le contenu ; sinon, seul un dossier vide est supprimé"`
}

// WriteResult is the output of the tools that change files.
type WriteResult struct {
	ID       string    `json:"id"`
	Path     string    `json:"path"`
	Version  string    `json:"version,omitempty" jsonschema:"version écrite, à transmettre pour une nouvelle modification"`
	Warnings []Warning `json:"warnings"`
}

// place is what a change applies to: a folder or a document.
type place struct {
	policy *manifest.Manifest
	root   manifest.Root
	id     string
	path   string
	remote index.Remote // For drives only, as item.
	item   string
}

// writable finds a folder or a document that the connection may change.
func (s *Service) writable(ctx context.Context, conn *control.Connection, id string, folder bool) (*place, error) {
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	return s.writeTarget(ctx, ss, id, folder, nil)
}

// writeTarget shares the policy snapshot with the other targets of a batch.
func (s *Service) writeTarget(ctx context.Context, ss *session, id string, folder bool, folders map[string]map[string]string) (*place, error) {
	return s.target(ctx, ss, id, folder, true, folders)
}

// target finds a folder or a document, to change it or, if change is not set, to
// copy it only: it may then be in a root that is not writable.
func (s *Service) target(ctx context.Context, ss *session, id string, folder, change bool, folders map[string]map[string]string) (*place, error) {
	conn := ss.conn
	var err error
	pl := &place{policy: ss.policy, id: id}
	if folder {
		pl.path, pl.root, err = ss.folder(ctx, id)
	} else {
		var root string
		if err = ss.tx.QueryRowContext(ctx, `SELECT path, root FROM documents WHERE id = ?`, id).Scan(&pl.path, &root); err == nil {
			touch(ctx, pl.path)
		}
		ok := false
		if pl.root, ok = ss.roots[root]; errors.Is(err, sql.ErrNoRows) || err == nil && (!ok || !pl.root.NamesVisible()) {
			err = errNotFound
		}
	}
	if err != nil {
		return nil, err
	}
	if !change && !pl.root.NamesVisible() {
		return nil, fail(CodePolicyDenied, "seuls des agrégats sont autorisés sur cette racine")
	}
	if change && !pl.root.Writable() || !conn.Has(control.ScopeWrite) {
		return nil, fail(CodePolicyDenied, "ce dossier est en lecture seule ; describe_workspace indique les racines modifiables (writable)")
	}
	if err := ss.available(pl.root); err != nil {
		return nil, err
	}
	if pl.root.Remote() {
		pl.remote = index.Remote{Index: s.indexes(conn.Workspace), Root: pl.root, PolicyHash: ss.policy.Hash(), Now: s.now}
		if folders != nil && folder && pl.path != pl.root.Path {
			if folders[pl.root.Path] == nil {
				folders[pl.root.Path] = map[string]string{}
			}
			folders[pl.root.Path][id] = ""
			return pl, nil
		}
		pl.item, err = pl.remote.ItemID(ctx, ss.tx, id)
		if errors.Is(err, sql.ErrNoRows) {
			err = errNotFound
		}
	}
	return pl, err
}

// shown reports whether assistants may see an item of a drive.
func (pl *place) shown(names []string, folder bool) bool {
	return !index.HiddenItem(pl.root, names, folder)
}

// allow hides from a drive what assistants cannot see, or name.
func (pl *place) allow(names []string, folder bool) bool {
	return names[len(names)-1] != workspace.Keep && pl.shown(names, folder)
}

// reachable is shown for an item and for each folder that leads to it: an
// exclusion may only match the name of a folder.
func (pl *place) reachable(names []string, folder bool) bool {
	for i := range names {
		if !pl.shown(names[:i+1], i < len(names)-1 || folder) {
			return false
		}
	}
	return true
}

func checkContent(content string) error {
	if len(content) > MaxWriteBytes {
		return fail(CodeLimitExceeded, "contenu limité à %d octets ; répartir le texte en plusieurs fichiers", MaxWriteBytes)
	}
	if !extract.IsText([]byte(content)) {
		return fail(CodeInvalidArgument, "le contenu doit être un texte")
	}
	return nil
}

// CreateFile implements create_file.
func (s *Service) CreateFile(ctx context.Context, conn *control.Connection, req CreateFileRequest) (*WriteResult, error) {
	if err := checkContent(req.Content); err != nil {
		return nil, err
	}
	if !extract.Textual(extract.Ext(req.Name)) {
		return nil, fail(CodeInvalidArgument, "seuls des fichiers texte peuvent être créés, par exemple md, csv, json ou txt")
	}
	return s.create(ctx, conn, req.FolderID, req.Name, false, []byte(req.Content))
}

// CreateFolder implements create_folder.
func (s *Service) CreateFolder(ctx context.Context, conn *control.Connection, req CreateFolderRequest) (*WriteResult, error) {
	return s.create(ctx, conn, req.FolderID, req.Name, true, nil)
}

var errName = fail(CodeInvalidArgument, "nom invalide : 200 octets au plus, sans espace ni point final, et sans \" * : < > ? / \\ |")

func (s *Service) create(ctx context.Context, conn *control.Connection, parent, name string, folder bool, content []byte) (*WriteResult, error) {
	pl, err := s.writable(ctx, conn, parent, true)
	if err != nil {
		return nil, err
	}
	if !cloud.ValidName(name) {
		return nil, errName
	}
	settle(ctx, manifest.Join(pl.path, name))
	if pl.root.Remote() {
		return s.onDrive(ctx, pl, content, func(ctx context.Context, v *cloud.Volume) (cloud.Change, error) {
			if folder {
				return v.CreateFolder(ctx, pl.item, name, pl.allow)
			}
			return v.CreateFile(ctx, pl.item, name, content, pl.allow)
		})
	}
	p := manifest.Join(pl.path, name)
	return s.inRepository(ctx, conn, pl, p, folder, func(ctx context.Context, sp *workspace.Space) error {
		if name == workspace.Keep || index.Hidden(pl.root, p, folder) {
			return cloud.ErrName
		}
		if err := vacant(ctx, sp, pl.path, name, ""); err != nil {
			return err
		}
		if folder {
			return sp.CreateFolder(ctx, p)
		}
		return sp.CreateFile(ctx, p, content)
	})
}

// vacant checks that no other item of a folder than the one at except has a name.
func vacant(ctx context.Context, sp *workspace.Space, dir, name, except string) error {
	siblings, err := sp.List(ctx, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return err
	}
	for _, e := range siblings {
		if e.Path == except || !strings.EqualFold(e.Name, name) {
			continue
		}
		if hidden, err := unseen(ctx, sp, e); err != nil {
			return err
		} else if hidden {
			return cloud.ErrName // Without revealing that it exists.
		}
		return gitrepo.ErrExists
	}
	return nil
}

// unseen reports whether assistants see nothing of an item: it is excluded, in
// an invisible root, or a folder holding only such items.
func unseen(ctx context.Context, sp *workspace.Space, e workspace.Entry) (bool, error) {
	r, ok := sp.Root(e.Path)
	if !ok || !r.NamesVisible() && r.MCP != manifest.MCPAggregates || index.Hidden(r, e.Path, e.Folder) {
		return true, nil
	}
	if !e.Folder || e.Mount != nil {
		return false, nil
	}
	entries, err := sp.List(ctx, e.Path)
	if err != nil || len(entries) == 0 {
		return false, err
	}
	for _, in := range entries {
		if hidden, err := unseen(ctx, sp, in); err != nil || !hidden {
			return false, err
		}
	}
	return true, nil
}

// UpdateFile implements update_file.
func (s *Service) UpdateFile(ctx context.Context, conn *control.Connection, req UpdateFileRequest) (*WriteResult, error) {
	if err := checkContent(req.Content); err != nil {
		return nil, err
	}
	pl, err := s.writable(ctx, conn, req.ID, false)
	if err != nil {
		return nil, err
	}
	content := []byte(req.Content)
	if pl.root.Remote() {
		return s.onDrive(ctx, pl, content, func(ctx context.Context, v *cloud.Volume) (cloud.Change, error) {
			return v.Replace(ctx, pl.item, req.Version, func([]byte) []byte { return content }, pl.allow)
		})
	}
	return s.inRepository(ctx, conn, pl, pl.path, false, func(ctx context.Context, sp *workspace.Space) error {
		e, err := current(ctx, sp, pl.path, req.Version)
		if err != nil {
			return err
		}
		if format := extract.Ext(e.Name); !extract.Textual(format) || extract.Precheck(format, e.Size) != "" {
			return cloud.ErrNotText
		}
		old, err := sp.Read(ctx, e)
		if err != nil {
			return err
		}
		if !extract.IsText(old) {
			return cloud.ErrNotText
		}
		return sp.SaveFile(ctx, pl.path, e.Blob, content, "")
	})
}

// DeleteFile implements delete_file.
func (s *Service) DeleteFile(ctx context.Context, conn *control.Connection, req DeleteFileRequest) (*WriteResult, error) {
	pl, err := s.writable(ctx, conn, req.ID, false)
	if err != nil {
		return nil, err
	}
	if pl.root.Remote() {
		return s.onDrive(ctx, pl, nil, func(ctx context.Context, v *cloud.Volume) (cloud.Change, error) {
			return v.Trash(ctx, pl.item, req.Version, pl.allow)
		})
	}
	return s.inRepository(ctx, conn, pl, pl.path, false, func(ctx context.Context, sp *workspace.Space) error {
		if strings.HasSuffix(pl.path, "/"+workspace.Keep) {
			return cloud.ErrName // It only keeps its folder.
		}
		if _, err := current(ctx, sp, pl.path, req.Version); err != nil {
			return err
		}
		return sp.Delete(ctx, pl.path)
	})
}

// DeleteFolder implements delete_folder. A folder holding something that the
// connection cannot see is refused: nobody would know that it is lost.
func (s *Service) DeleteFolder(ctx context.Context, conn *control.Connection, req DeleteFolderRequest) (*WriteResult, error) {
	pl, err := s.writable(ctx, conn, req.FolderID, true)
	if err != nil {
		return nil, err
	}
	if pl.path == pl.root.Path {
		return nil, fail(CodePolicyDenied, "une racine ne peut pas être supprimée ; seul le propriétaire peut la retirer du partage")
	}
	if pl.root.Remote() {
		return s.onDrive(ctx, pl, nil, func(ctx context.Context, v *cloud.Volume) (cloud.Change, error) {
			return v.TrashFolder(ctx, pl.item, req.Recursive, pl.shown)
		})
	}
	return s.inRepository(ctx, conn, pl, pl.path, true, func(ctx context.Context, sp *workspace.Space) error {
		files, err := pl.below(ctx, sp)
		if err != nil {
			return err
		}
		empty := !slices.ContainsFunc(files, func(p string) bool { return p != pl.path+"/"+workspace.Keep })
		if !empty && !req.Recursive {
			return cloud.ErrNotEmpty
		}
		return sp.Delete(ctx, pl.path)
	})
}

// below lists the files of a folder of a repository, or returns ErrHolds if the
// connection does not see all that it holds.
func (pl *place) below(ctx context.Context, sp *workspace.Space) ([]string, error) {
	for _, r := range sp.Roots() {
		if manifest.Within(pl.path, r.Path) {
			return nil, cloud.ErrHolds
		}
	}
	files, err := sp.Below(ctx, pl.path)
	if err != nil {
		return nil, err
	}
	for _, p := range files {
		// Names that no path may have are not indexed either.
		if index.Hidden(pl.root, p, false) || manifest.ValidatePath(p) != nil {
			return nil, cloud.ErrHolds
		}
	}
	return files, nil
}

// current returns a file of a repository in its expected version.
func current(ctx context.Context, sp *workspace.Space, p, version string) (*workspace.Entry, error) {
	e, err := sp.File(ctx, p)
	if err == nil && e.Blob != version {
		err = gitrepo.ErrConflict
	}
	return e, err
}

var notIndexed = Warning{CodeIndexIncomplete, "modification faite, mais pas encore visible par les outils de lecture ; elle le sera après la prochaine synchronisation"}

// onDrive makes a change in a drive, then indexes it.
func (s *Service) onDrive(ctx context.Context, pl *place, content []byte, do func(context.Context, *cloud.Volume) (cloud.Change, error)) (*WriteResult, error) {
	step, cancel := context.WithTimeout(ctx, writeTime)
	defer cancel()
	v, err := s.storage.Volume(step, pl.root.Mount())
	if err != nil {
		return nil, refusal(err)
	}
	change, err := do(step, v)
	if err != nil {
		return nil, driveRefusal(err)
	}
	out := &WriteResult{ID: pl.remote.RemoteID(change.Item), Path: pl.path, Warnings: []Warning{}}
	if !change.Item.Folder && !change.Item.Removed {
		out.Version = change.Item.Revision()
	}
	// The change is made: it must be reported, even if the client is gone.
	step, cancel = context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	p, err := pl.remote.Record(step, change, content)
	if err != nil {
		out.Warnings = append(out.Warnings, notIndexed)
	}
	if out.ID != pl.id { // Created.
		out.Path = manifest.Join(pl.path, change.Item.Name)
	}
	if p != "" {
		out.Path = p
	}
	settle(ctx, out.Path)
	return out, nil
}

// driveRefusal is refusal for a drive, where any other error is a failure of the
// checks that precede the change.
func driveRefusal(err error) *Error {
	var known *Error
	if !errors.As(refusal(err), &known) {
		errors.As(refusal(cloud.ErrToken), &known)
	}
	return known
}

// inRepository makes a change in the repository holding a path, as one commit,
// then indexes it.
func (s *Service) inRepository(ctx context.Context, conn *control.Connection, pl *place, p string, folder bool,
	do func(context.Context, *workspace.Space) error,
) (*WriteResult, error) {
	out := &WriteResult{ID: s.indexes(conn.Workspace).PathID(p, folder), Path: p, Warnings: []Warning{}}
	step, cancel := context.WithTimeout(ctx, writeTime)
	defer cancel()
	err := s.storage.Spaces.Edit(step, pl.policy, "Connexion : "+conn.ID, func(sp *workspace.Space) error {
		if err := do(step, sp); err != nil {
			return err
		}
		if e, err := sp.File(step, p); err == nil {
			out.Version = e.Blob
		}
		return nil
	})
	if err != nil {
		return nil, refusal(err)
	}
	step, cancel = context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	if err := s.storage.Sync(step, conn.Workspace); err != nil {
		out.Warnings = append(out.Warnings, notIndexed)
	}
	return out, nil
}

// refusal gives its code to the failure of a change. Other errors lose their
// detail, which may hold file names.
func refusal(err error) error {
	for code, known := range map[string][]error{
		CodeVersionConflict:   {cloud.ErrConflict, gitrepo.ErrConflict},
		CodeAlreadyExists:     {cloud.ErrExists, gitrepo.ErrExists},
		CodePolicyDenied:      {cloud.ErrReadOnly, cloud.ErrDenied, workspace.ErrReadOnly, gitrepo.ErrUnsupportedMove},
		CodeInvalidArgument:   {cloud.ErrName, cloud.ErrNotText, cloud.ErrRejected},
		CodeLimitExceeded:     {cloud.ErrQuota, cloud.ErrTooMany},
		CodeSourceUnavailable: {cloud.ErrLocked, gitrepo.ErrUncommitted},
		CodeUnconfirmed:       {cloud.ErrUncertain},
		ReasonSameName:        {cloud.ErrSameName}, // Only renamings have it.
	} {
		for _, k := range known {
			if errors.Is(err, k) {
				return fail(code, "%s", k.Error())
			}
		}
	}
	var limited *cloud.RateLimitError
	switch {
	case errors.Is(err, cloud.ErrNotFound), errors.Is(err, workspace.ErrNotFound):
		return errNotFound
	case errors.Is(err, cloud.ErrHolds): // Without telling what it holds.
		return fail(CodePolicyDenied, "cette connexion ne peut pas supprimer ce dossier ; le propriétaire peut le faire")
	case errors.Is(err, cloud.ErrNotEmpty):
		return fail(CodeInvalidArgument, "ce dossier n’est pas vide ; relire son contenu avec list_files, puis passer recursive à true pour tout supprimer")
	case errors.Is(err, cloud.ErrRevoked), errors.Is(err, control.ErrNotFound):
		return fail(CodeSourceUnavailable, "le compte de ce dossier n’est plus connecté")
	case errors.As(err, &limited):
		return &Error{Code: CodeRateLimited, Message: "le fournisseur limite les requêtes, rien n’a été modifié", Retryable: true,
			RetryAfter: max(1, int(limited.After/time.Second))}
	case errors.Is(err, cloud.ErrToken), errors.Is(err, context.DeadlineExceeded):
		return &Error{Code: CodeSourceUnavailable, Message: "la source ne répond pas, rien n’a été modifié", Retryable: true, RetryAfter: 60}
	}
	return discreet("write", err)
}

// discreet keeps the nature of an unexpected error, not its detail.
func discreet(action string, err error) error {
	var file *fs.PathError
	var process *exec.ExitError
	switch {
	case errors.As(err, &file):
		return fmt.Errorf("%s: %w", action, file.Err)
	case errors.As(err, &process):
		return fmt.Errorf("%s: git exit status %d", action, process.ExitCode())
	}
	return fmt.Errorf("%s: unexpected %T", action, err)
}
