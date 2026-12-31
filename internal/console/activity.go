package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

const (
	activityPage = 100
	// recordTime bounds what the history may delay a page.
	recordTime = 5 * time.Second
)

// record adds an event to the history. The action was done, or refused, whatever
// happens here: a failure is only logged.
func (c *console) record(ctx context.Context, e control.Event) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime) // Even if the browser is gone.
	defer cancel()
	if err := c.Store.Record(ctx, e); err != nil {
		c.Logger.Error("history not recorded", "error", err)
	}
}

// done adds an action of the owner to the history, in the workspace of the
// request if there is one. What is refused changes nothing, and is not kept.
func (c *console) done(r *request, e control.Event) {
	e.Workspace, e.Person = cmp.Or(e.Workspace, r.PathValue("ws")), r.session.person
	c.record(r.Context(), e)
}

// changed adds to the history the outcome of a change in the drive mounted at a
// path. One that the provider did not confirm may have been made.
func (c *console) changed(r *request, action, mount string, ch cloud.Change, err error) {
	switch {
	case err == nil:
		c.done(r, control.Event{Action: action, Path: index.Path(mount, ch.Names...)})
	case errors.Is(err, cloud.ErrUncertain):
		c.done(r, control.Event{Action: action, Path: mount, Result: service.CodeUnconfirmed})
	}
}

// activityLink is the history of the workspace of a target, which keeps the left
// column open on its folder. only leaves out what is elsewhere.
func activityLink(to target, only bool, before string) string {
	filter := ""
	if only {
		filter = "1"
	}
	return link([]string{"spaces", to.Space, "activity"}, "in", to.In, "item", to.Item, "only", filter, "before", before)
}

// actions names what the history holds.
var actions = map[string]string{
	control.ActionConnect:           "Connexion",
	"describe_workspace":            "Description de l'espace",
	"list_files":                    "Liste d'un dossier",
	"search":                        "Recherche",
	"fetch":                         "Lecture d'un fichier",
	"list_versions":                 "Liste des versions",
	"read_version":                  "Lecture d'une version",
	"start_job":                     "Lancement d'un lot",
	"get_job":                       "Suivi d'un lot",
	"read_result":                   "Lecture du résultat d'un lot",
	"cancel_job":                    "Arrêt d'un lot",
	control.ActionMoveItems:         "Déplacement",
	control.ActionCopyItem:          "Copie",
	control.ActionRenameItem:        "Renommage",
	control.ActionCreateFile:        "Création d'un fichier",
	control.ActionUpdateFile:        "Modification d'un fichier",
	control.ActionDeleteFile:        "Suppression d'un fichier",
	control.ActionCreateFolder:      "Création d'un dossier",
	control.ActionDeleteFolder:      "Suppression d'un dossier",
	control.ActionCreateSpace:       "Création de l'espace",
	control.ActionApprove:           "Approbation du partage",
	control.ActionSetRights:         "Réglage des droits, à approuver",
	control.ActionRemoveRights:      "Retrait des droits propres, à approuver",
	control.ActionAddMount:          "Ajout à l'espace",
	control.ActionRemoveMount:       "Retrait de l'espace",
	control.ActionRenameMount:       "Changement de nom",
	control.ActionExcludeFolders:    "Choix des dossiers exclus, à approuver",
	control.ActionRefreshMount:      "Actualisation d'un sous-dépôt",
	control.ActionCreateConnection:  "Création d'une connexion MCP",
	control.ActionRevokeConnection:  "Révocation d'une connexion MCP",
	control.ActionSetScopes:         "Droits d'une connexion MCP",
	control.ActionConnectAccount:    "Connexion d'un compte",
	control.ActionRemoveAccount:     "Retrait d'un compte",
	control.ActionReplaceConsoleKey: "Nouvelle clé d'accès à la console",
}

// failures tell why nothing was done.
var failures = map[string]string{
	control.Refused:                "accès refusé",
	service.CodeNotFound:           "introuvable ou hors du périmètre",
	service.CodePolicyDenied:       "interdit par les droits",
	service.CodeIndexIncomplete:    "index pas encore prêt",
	service.CodeSourceUnavailable:  "source indisponible",
	service.CodeInvalidArgument:    "demande invalide",
	service.CodeCursorExpired:      "suite expirée",
	service.CodeVersionUnavailable: "version indisponible",
	service.CodeLimitExceeded:      "limite dépassée",
	service.CodeIdempotency:        "clé de lot déjà utilisée",
	service.CodeResultExpired:      "résultat expiré",
	service.CodeVersionConflict:    "modifié entre-temps",
	service.CodeAlreadyExists:      "nom déjà pris",
	service.CodeRateLimited:        "limité par le fournisseur",
	service.CodeInternal:           "erreur du serveur",
	service.StatusSkipped:          "lot interrompu avant",
	service.ReasonInPlace:          "déjà dans ce dossier",
	service.ReasonSameName:         "porte déjà ce nom",
}

// doubts are outcomes that the owner may have to check.
var doubts = map[string]string{
	service.CodeUnconfirmed:   "Non confirmé, à vérifier",
	service.StatusUnconfirmed: "Non confirmé, à vérifier",
	service.StatusCopied:      "Copié, original conservé",
	service.StatusPartial:     "Copie incomplète",

	service.ReasonOriginalKept: "Copié, original conservé",
	service.ReasonPartialCopy:  "Copie incomplète",
}

// place is a path, with its address if the explorer still shows it.
type place struct{ Path, URL string }

// deed is an event as the page shows it.
type deed struct {
	Time, Who, Role, Action, Detail string
	Assistant                       bool
	Count                           int
	Path, Target                    place
	Failure, Doubt                  string
}

func describe(sp *workspace.Space, e *control.Event) deed {
	at := func(p string) place {
		if p == "" || !sp.Shows(p) {
			return place{Path: p}
		}
		return place{p, filesLink(sp.Name, p)}
	}
	d := deed{Time: e.At.Local().Format("15:04"), Action: cmp.Or(actions[e.Action], e.Action), Detail: e.Detail,
		Count: e.Count, Path: at(e.Path), Target: at(e.Target)}
	switch {
	case e.Connection != "":
		d.Who, d.Role, d.Assistant = cmp.Or(e.Client, e.Connection), "assistant", true
	case e.Result == control.Refused:
		d.Who, d.Role = cmp.Or(e.Person, "Inconnu"), "console"
	case e.Person == control.ByKey:
		d.Who, d.Role = "Propriétaire", "clé d'accès"
	case e.Person == control.ByCommand:
		d.Who, d.Role = "Administrateur", "ligne de commande"
	default:
		d.Who, d.Role = e.Person, "propriétaire"
	}
	if provider, identity := control.SplitTitle(e.Detail); isDrive(provider) {
		d.Detail = label(provider) + " · " + identity
	}
	if d.Doubt = doubts[e.Result]; d.Doubt == "" && e.Result != "" {
		d.Failure = cmp.Or(failures[e.Result], e.Result)
	}
	return d
}

// day groups the events of a date.
type day struct {
	Date  string
	Deeds []deed
}

// activity shows who connected to the workspace and what was done in it, or only
// in the folder that the page was opened from.
func (c *console) activity(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	var from control.EventPosition
	if v := r.FormValue("before"); v != "" {
		if _, err := fmt.Sscanf(v, "%d.%d", &from.At, &from.ID); err != nil {
			return nil, userError{"Adresse incomplète, rouvrir l'historique."}
		}
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	to := target{Space: ws, In: "/" + strings.Trim(r.FormValue("in"), "/"), Item: r.FormValue("item")}
	if _, err := sp.File(ctx, to.In); err == nil {
		to.In = parent(to.In)
	} else if !errors.Is(err, workspace.ErrNotFound) {
		return nil, err
	}
	// A deleted folder still has a history.
	if manifest.ValidatePath(to.In) != nil {
		to.In = ""
	}
	res := &result{page: "activity", title: "Historique", space: ws, section: "activity", path: to.In, item: to.Item, trail: c.trailTo(ctx, to)}
	folder := to.In
	for _, f := range res.trail {
		folder = index.Path(folder, f.Name)
	}
	data := struct {
		Folder, Name, Toggle, Next string // Folder is empty at the root of the workspace.
		Only                       bool
		Days                       []day
		Kept                       int
	}{Folder: folder, Name: path.Base(folder), Only: folder != "" && r.FormValue("only") != "", Kept: control.HistoryDays}
	data.Toggle = activityLink(to, !data.Only, "")
	filter := ""
	if data.Only {
		filter = folder
	}
	events, more, err := c.Store.Events(ctx, ws, filter, from, activityPage)
	if err != nil {
		return nil, err
	}
	for i := range events {
		e := &events[i]
		date := e.At.Local().Format("02/01/2006")
		if n := len(data.Days); n == 0 || data.Days[n-1].Date != date {
			data.Days = append(data.Days, day{Date: date})
		}
		last := &data.Days[len(data.Days)-1]
		last.Deeds = append(last.Deeds, describe(sp, e))
	}
	if more {
		at := events[len(events)-1].Position()
		data.Next = activityLink(to, data.Only, fmt.Sprintf("%d.%d", at.At, at.ID))
	}
	res.data = data
	return res, nil
}
