package service

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// MoveRequest selects existing items. The caller cannot supply paths or bytes.
type MoveRequest struct {
	FolderID string     `json:"folder_id" jsonschema:"dossier de destination commun, obtenu par list_files ou describe_workspace"`
	Items    []MoveItem `json:"items" jsonschema:"1 à 100 fichiers ou dossiers, sans ancêtre commun sélectionné"`
}

type MoveItem struct {
	ID      string `json:"id" jsonschema:"identifiant du fichier ou du dossier à déplacer avec son contenu"`
	Version string `json:"version,omitempty" jsonschema:"version donnée par list_files, obligatoire pour un fichier et omise pour un dossier"`
}

// MoveResult has one result per input, in the same order. No user-controlled
// strings are echoed, keeping even the largest response within the MCP limit.
type MoveResult struct {
	Items    []MoveStatus `json:"items"`
	Warnings []Warning    `json:"warnings"`
}

type MoveStatus struct {
	Status string `json:"status" jsonschema:"moved, copied (original conservé), partial (copie incomplète), unconfirmed (à vérifier) ou skipped"`
	ID     string `json:"id,omitempty" jsonschema:"identifiant à destination, consulter list_files pour les versions"`
}

// Outcomes of a move.
const (
	StatusMoved       = "moved"
	StatusCopied      = "copied"
	StatusPartial     = "partial"
	StatusUnconfirmed = "unconfirmed"
	StatusSkipped     = "skipped"
)

const (
	maxMoveEntries = 1000
	maxMoveBytes   = 32 << 20
)

type moveSource struct {
	*place
	// version is what the source must still be. That of a folder is only known to
	// jobs, see treeFiles.
	version string
	folder  bool
	cloud.Incoming
	deletions []gitrepo.Edit
}

type moveBatch struct {
	copying    bool // The originals stay where they are.
	dst        *place
	sources    []*moveSource
	mounts     map[string]*place
	volumes    map[string]*cloud.Volume
	changes    map[string][]cloud.Change
	contents   map[string][]byte
	gitChanged bool
	late       bool // Some changes are not indexed yet.
	out        MoveResult
}

// MoveItems preflights the entire selection. Only after every destination
// write succeeds may we retire originals on other storage systems.
func (s *Service) MoveItems(ctx context.Context, conn *control.Connection, req MoveRequest) (*MoveResult, error) {
	if len(req.Items) == 0 || req.FolderID == "" {
		return nil, fail(CodeInvalidArgument, "indiquer le dossier de destination et au moins un élément")
	}
	if len(req.Items) > MaxItems {
		return nil, fail(CodeLimitExceeded, "répartir les déplacements en lots de %d éléments au plus", MaxItems)
	}
	for _, it := range req.Items {
		if it.ID == "" || strings.HasPrefix(it.ID, folderPrefix) != (it.Version == "") {
			return nil, fail(CodeInvalidArgument, "fournir un identifiant par élément et une version uniquement pour les fichiers")
		}
	}
	b, err := s.moveAll(ctx, conn, req, false, writeTime, recordTime)
	if b == nil {
		return nil, err
	}
	trace := traceOf(ctx)
	for i := range trace.Items { // One per source, in the same order.
		trace.Items[i].Status = b.out.Items[i].Status
	}
	if err != nil {
		failure := moveError(err)
		if !b.changed() {
			return nil, failure
		}
		b.out.Warnings = append(b.out.Warnings, Warning{failure.Code, "lot interrompu, vérifier les deux dossiers avec list_files avant de reprendre"})
	}
	if b.late {
		b.out.Warnings = append(b.out.Warnings, notIndexed)
	}
	return &b.out, nil
}

// changed reports whether a change was confirmed.
func (b *moveBatch) changed() bool { return b.gitChanged || len(b.changes) > 0 }

// moveAll moves items together within a time, then indexes what was changed.
// If it fails, the batch tells what was done for each item, and is nil if
// nothing was tried. If copying is set, the items are copied instead.
func (s *Service) moveAll(ctx context.Context, conn *control.Connection, req MoveRequest, copying bool, limit, indexing time.Duration) (*moveBatch, error) {
	step, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	b, err := s.moveTargets(step, conn, req, copying)
	traceOf(ctx).moving()
	if err != nil {
		return nil, err
	}
	if err = b.prepare(step, s); err != nil {
		return b, err
	}
	err = b.execute(step, s, conn)
	if !b.changed() {
		return b, err
	}
	record, stop := context.WithTimeout(context.WithoutCancel(ctx), indexing)
	defer stop()
	b.late = b.gitChanged && s.storage.Sync(record, conn.Workspace) != nil
	for root, changes := range b.changes {
		var contents map[string][]byte
		if root == b.dst.root.Path {
			contents = b.contents
		}
		if _, err := b.mounts[root].remote.RecordBatch(record, changes, contents); err != nil {
			b.late = true
		}
	}
	return b, err
}

func moveError(err error) *Error {
	var known *Error
	switch {
	case errors.As(err, &known):
		return known
	case errors.Is(err, cloud.ErrHolds), errors.Is(err, workspace.ErrMounted), errors.Is(err, cloud.ErrForbidden), errors.Is(err, gitrepo.ErrUnsupportedMove):
		return fail(CodePolicyDenied, "cette connexion ne peut pas déplacer cet élément")
	case errors.Is(err, cloud.ErrTooLarge):
		return fail(CodeLimitExceeded, "réduire le lot à 1 000 entrées, 100 dossiers par arborescence distante et 32 Mio à copier")
	case errors.As(refusal(err), &known):
		return known
	default:
		return fail(CodeInternal, "échec du déplacement")
	}
}

func (s *Service) moveTargets(ctx context.Context, conn *control.Connection, req MoveRequest, copying bool) (*moveBatch, error) {
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	folders := map[string]map[string]string{}
	dst, err := s.writeTarget(ctx, ss, req.FolderID, true, folders)
	if err != nil {
		return nil, err
	}
	b := &moveBatch{copying: copying, dst: dst,
		mounts: map[string]*place{}, volumes: map[string]*cloud.Volume{},
		changes: map[string][]cloud.Change{}, contents: map[string][]byte{},
		out: MoveResult{Warnings: []Warning{}}}
	targets := []*place{dst}
	for _, it := range req.Items {
		folder := strings.HasPrefix(it.ID, folderPrefix)
		pl, err := s.target(ctx, ss, it.ID, folder, !copying, folders)
		if err != nil {
			return nil, err
		}
		if pl.path == pl.root.Path {
			return nil, fail(CodePolicyDenied, "une racine ne peut être ni déplacée ni copiée")
		}
		if pl.root.Path != dst.root.Path && !ss.textAllowed(pl.root) {
			return nil, fail(CodePolicyDenied, "le transfert entre racines exige content.read et le mode excerpts à la source")
		}
		if manifest.Within(pl.path, dst.path) {
			return nil, fail(CodeInvalidArgument, "un dossier ne peut être ni déplacé ni copié dans sa propre arborescence")
		}
		for _, prev := range b.sources {
			if manifest.Within(prev.path, pl.path) || manifest.Within(pl.path, prev.path) {
				return nil, fail(CodeInvalidArgument, "retirer les doublons et les éléments déjà inclus dans un dossier du lot")
			}
		}
		src := &moveSource{place: pl, folder: folder, version: it.Version}
		src.Native = !copying && pl.root.Remote() && pl.root.Path == dst.root.Path
		b.sources = append(b.sources, src)
		b.out.Items = append(b.out.Items, MoveStatus{Status: StatusSkipped})
		targets = append(targets, pl)
	}
	for _, pl := range targets {
		if !pl.root.Remote() {
			continue
		}
		b.mounts[pl.root.Path] = pl
		if pl.item != "" {
			continue
		}
		ids := folders[pl.root.Path]
		if ids[pl.id] == "" {
			if err := pl.remote.FolderIDs(ctx, ss.tx, ids); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, errNotFound
				}
				return nil, err
			}
		}
		pl.item = ids[pl.id]
	}
	return b, nil
}

// repoKey groups Git mounts backed by the same repository.
func repoKey(r manifest.Root) string {
	if r.Provider == manifest.ProviderRepository {
		return r.Path
	}
	return "/"
}

// A live path can differ from its indexed path. Recheck each ancestor,
// including exclusions that match a directory name only.
func (pl *place) moveAllowed(names []string, folder bool) bool {
	for i := range names {
		if !pl.allow(names[:i+1], i < len(names)-1 || folder) {
			return false
		}
	}
	return true
}

type moveBudget struct {
	entries int
	bytes   int64
}

func (src *moveSource) readGit(reader *workspace.MoveSource, budget *moveBudget) error {
	return reader.Walk(src.path, src.folder, func(e workspace.Entry) error {
		budget.entries--
		budget.bytes -= e.Size
		if budget.entries < 0 || budget.bytes < 0 {
			return cloud.ErrTooLarge
		}
		if index.Hidden(src.root, e.Path, e.Folder) || !cloud.ValidName(e.Name) || e.Folder && e.Name == workspace.Keep {
			return cloud.ErrHolds
		}
		t := cloud.Transfer{Item: cloud.Item{Name: e.Name, Folder: e.Folder, Size: e.Size}, Path: path.Base(src.path) + strings.TrimPrefix(e.Path, src.path)}
		if !e.Folder {
			if e.Path == src.path && e.Blob != src.version {
				return gitrepo.ErrConflict
			}
			src.deletions = append(src.deletions, gitrepo.Edit{Path: e.Path, Blob: e.Blob, Delete: true})
			if e.Name == workspace.Keep {
				if e.Size != 0 || e.Path == src.path {
					return cloud.ErrHolds
				}
				return nil
			}
			data, err := reader.Read(e.Blob)
			if err != nil {
				return err
			}
			t.Data = data
		}
		src.Tree = append(src.Tree, t)
		return nil
	})
}

func (b *moveBatch) readGit(ctx context.Context, sp *workspace.Space, budget *moveBudget) error {
	readers := map[string]*workspace.MoveSource{}
	for _, src := range b.sources {
		if src.root.Remote() {
			continue
		}
		if len(sp.Held(src.path)) > 0 {
			return workspace.ErrMounted
		}
		key := repoKey(src.root)
		reader := readers[key]
		if reader == nil {
			var err error
			reader, err = sp.MoveSource(ctx, src.path, b.copying)
			if err != nil {
				return err
			}
			defer reader.Close()
			readers[key] = reader
		}
		if err := src.readGit(reader, budget); err != nil {
			return err
		}
	}
	for _, reader := range readers {
		if err := reader.Check(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (b *moveBatch) prepare(ctx context.Context, s *Service) error {
	budget := moveBudget{entries: maxMoveEntries, bytes: maxMoveBytes}
	for root, pl := range b.mounts {
		open := s.storage.Volume
		if b.copying && root != b.dst.root.Path {
			open = s.storage.Source
		}
		v, err := open(ctx, pl.root.Mount())
		if err != nil {
			return err
		}
		b.volumes[root] = v
	}
	for _, src := range b.sources {
		if !src.root.Remote() {
			err := s.storage.Spaces.Edit(ctx, b.dst.policy, "", func(sp *workspace.Space) error {
				return b.readGit(ctx, sp, &budget)
			})
			if err != nil {
				return err
			}
			break
		}
	}
	seen := map[string]bool{}
	roots := b.dst.policy.Roots()
	var downloads []func() error
	for _, src := range b.sources {
		if src.root.Remote() {
			v := b.volumes[src.root.Path]
			src.Clone = b.copying && src.root.Path == b.dst.root.Path && v.Clones()
			tree, err := v.InspectMove(ctx, src.item, src.folder, src.version, src.moveAllowed, budget.entries)
			if err != nil {
				return err
			}
			src.Tree = tree
			budget.entries -= len(tree)
		}
		if src.folder && src.version != "" && src.files(s.indexes(b.dst.policy.Workspace)).version() != src.version {
			return cloud.ErrConflict
		}
		for i := range src.Tree {
			t := &src.Tree[i]
			p := manifest.Join(b.dst.path, t.Path)
			if b.dst.root.Remote() && src.root.Remote() {
				from, to := src.root.Mount(), b.dst.root.Mount()
				if from.Account == to.Account && from.DriveID == to.DriveID && t.ID == b.dst.item {
					return fail(CodeInvalidArgument, "le dossier de destination appartient à la sélection")
				}
			}
			if !b.dst.root.Remote() {
				r, ok := manifest.Find(roots, p)
				if !ok || r.Path != b.dst.root.Path || index.Hidden(r, p, t.Folder) || manifest.ValidatePath(p) != nil {
					return cloud.ErrName
				}
			}
			key := strings.ToUpper(t.Path)
			if seen[key] {
				return cloud.ErrExists
			}
			seen[key] = true
			if !src.root.Remote() || src.Native || src.Clone || t.Folder {
				continue
			}
			if t.Size < 0 || t.Format == "" {
				return fail(CodePolicyDenied, "ce document ne peut pas être transféré dans son format d’origine")
			}
			budget.bytes -= t.Size
			if budget.bytes < 0 {
				return cloud.ErrTooLarge
			}
			downloads = append(downloads, func() error {
				data, err := b.volumes[src.root.Path].ReadMove(ctx, *t, src.moveAllowed)
				t.Data = data
				return err
			})
		}
	}
	return downloadBatch(ctx, downloads)
}

// Bound network concurrency independently of the size of the selection.
func downloadBatch(ctx context.Context, downloads []func() error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var workers sync.WaitGroup
	work := make(chan func() error)
	for range min(4, len(downloads)) {
		workers.Go(func() {
			for read := range work {
				if ctx.Err() != nil {
					continue
				}
				if err := read(); err != nil {
					cancel(err)
				}
			}
		})
	}
	for _, read := range downloads {
		work <- read
	}
	close(work)
	workers.Wait()
	return context.Cause(ctx)
}

// files lists the files of a folder once its tree is read.
func (src *moveSource) files(x *index.Index) treeFiles {
	files := treeFiles{}
	for _, e := range src.deletions {
		files[x.PathID(e.Path, false)] = e.Blob
	}
	if src.root.Remote() {
		for _, t := range src.Tree {
			if !t.Folder {
				files[src.remote.RemoteID(t.Item)] = t.Revision()
			}
		}
	}
	return files
}

// execute combines same-repository deletions with the destination commit.
// External originals are retired in a separate phase, one commit per repo
// or one conditional trash operation per selected drive item. One that cannot
// be retired does not leave copies of the others. A copy ends once received.
func (b *moveBatch) execute(ctx context.Context, s *Service, conn *control.Connection) error {
	gitGroups := map[string][]int{}
	for i, src := range b.sources {
		if !src.root.Remote() && !b.copying {
			key := repoKey(src.root)
			gitGroups[key] = append(gitGroups[key], i)
		}
	}
	if b.dst.root.Remote() {
		if err := b.receive(ctx); err != nil {
			return err
		}
	} else {
		key := repoKey(b.dst.root)
		if err := b.commit(ctx, s, conn, true, gitGroups[key]); err != nil {
			return err
		}
		delete(gitGroups, key)
	}
	if b.copying {
		return nil
	}
	var first error
	for _, group := range gitGroups {
		if err := b.commit(ctx, s, conn, false, group); err != nil && first == nil {
			first = err
		}
	}
	for i, src := range b.sources {
		if !src.root.Remote() || src.Native {
			continue
		}
		change, err := b.volumes[src.root.Path].TrashMove(ctx, src.Tree, src.moveAllowed)
		if err != nil {
			if errors.Is(err, cloud.ErrUncertain) {
				b.out.Items[i].Status = StatusUnconfirmed
			}
			if first == nil {
				first = err
			}
			continue
		}
		b.changes[src.root.Path] = append(b.changes[src.root.Path], change)
		b.out.Items[i].Status = StatusMoved
	}
	return first
}

func (b *moveBatch) receive(ctx context.Context) error {
	batch := make([]cloud.Incoming, len(b.sources))
	for i, src := range b.sources {
		batch[i] = src.Incoming
	}
	root := b.dst.root.Path
	results, err := b.volumes[root].Receive(ctx, b.dst.item, b.dst.moveAllowed, batch)
	for i, changes := range results {
		src := b.sources[i]
		result := &b.out.Items[i]
		if len(changes) > 0 {
			result.ID = b.dst.remote.RemoteID(changes[0].Item)
			b.changes[root] = append(b.changes[root], changes...)
			if src.Native {
				result.Status = StatusMoved
				continue
			}
			for j, c := range changes {
				if !c.Item.Folder && !src.Clone { // The text of a clone is read later.
					b.contents[c.Item.ID] = src.Tree[j].Data
				}
			}
			if len(changes) == len(src.Tree) {
				result.Status = StatusCopied
				continue
			}
			result.Status = StatusPartial
		}
		if errors.Is(err, cloud.ErrUncertain) {
			result.Status = StatusUnconfirmed
		}
		break
	}
	return err
}

func (b *moveBatch) commit(ctx context.Context, s *Service, conn *control.Connection, destination bool, remove []int) error {
	var edits []gitrepo.Edit
	var removed []string
	for _, i := range remove {
		src := b.sources[i]
		edits = append(edits, src.deletions...)
		removed = append(removed, src.path)
	}
	err := s.storage.Spaces.Edit(ctx, b.dst.policy, "Connexion : "+conn.ID, func(sp *workspace.Space) error {
		if destination {
			siblings, err := sp.List(ctx, strings.TrimSuffix(b.dst.path, "/"))
			if err != nil {
				return err
			}
			wanted := map[string]bool{}
			for _, src := range b.sources {
				wanted[strings.ToUpper(src.Tree[0].Name)] = true
			}
			for _, e := range siblings {
				if !wanted[strings.ToUpper(e.Name)] {
					continue
				}
				hidden, err := unseen(ctx, sp, e)
				if err != nil {
					return err
				}
				if hidden {
					return cloud.ErrName
				}
				return gitrepo.ErrExists
			}
			for _, src := range b.sources {
				// Only empty directories require a Git placeholder.
				parents := map[string]bool{}
				for _, t := range src.Tree {
					parents[path.Dir(t.Path)] = true
				}
				for _, t := range src.Tree {
					p := manifest.Join(b.dst.path, t.Path)
					if t.Folder {
						if parents[t.Path] {
							continue
						}
						p += "/" + workspace.Keep
						if index.Hidden(b.dst.root, p, false) {
							return cloud.ErrName
						}
					}
					edits = append(edits, gitrepo.Edit{Path: p, Content: t.Data, Exact: true})
				}
			}
		}
		message := "Déplace des éléments par lot"
		if b.copying {
			message = "Copie des éléments par lot"
		}
		return sp.ApplyMoves(ctx, message, edits, removed)
	})
	if err != nil {
		return err
	}
	b.gitChanged = true
	if destination {
		x := s.indexes(conn.Workspace)
		for i, src := range b.sources {
			p := manifest.Join(b.dst.path, src.Tree[0].Name)
			b.out.Items[i] = MoveStatus{Status: StatusCopied, ID: x.PathID(p, src.folder)}
		}
	}
	for _, i := range remove {
		b.out.Items[i].Status = StatusMoved
	}
	return nil
}
