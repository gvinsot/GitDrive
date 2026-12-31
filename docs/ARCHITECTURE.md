# Architecture du code

Ce document décrit le code existant. Le comportement visé est dans les [spécifications](SPECIFICATIONS.md),
l'avancement dans le [plan](PLAN.md).

## Paquets

Du plus bas au plus haut. Un paquet n'importe que des paquets situés au-dessus de lui dans ce tableau.

| Paquet | Rôle | Points d'entrée |
|---|---|---|
| `internal/manifest` | Analyse stricte de `.gitdrive.yaml`, modes, exclusions | `Parse`, `Root`, `Mount.Excluded` (par nom), `Mount.Skips` (dossier d'un drive, par identifiant) |
| `internal/secret` | Chiffrement avec une clé hors du volume de données | `Load`, `Box.Seal` |
| `internal/extract` | Octets → fragments citables (texte, PDF, DOCX, XLSX) | `Document`, `Isolate`, `ParserVersion` |
| `internal/diff` | Différences entre deux textes, ligne par ligne, en temps et mémoire bornés | `Compare`, `Diff.String` |
| `internal/gitrepo` | Dépôts des espaces et sous-dépôts, par l'exécutable `git` | `Repo.Files`, `Repo.History`, `Repo.Apply`, `Repo.Mirror` |
| `internal/control` | Base privée : politiques, connexions, comptes, clé de console, historique | `Store`, `Store.Record`, `Store.Events` |
| `internal/cloud` | Google Drive et OneDrive derrière une interface, OAuth | `Connector` (lecture, `Versions`), `Volume` (écriture), `Accounts` |
| `internal/index` | Index SQLite FTS5, un fichier par espace | `Index.Sync` (Git), `Remote.Poll` et `Remote.Extract` (drives), `Remote.Record` (écriture faite) |
| `internal/jobs` | Base des lots : sélection figée, progression, résultats, sans nom ni texte de document | `Store`, `Snapshot`, `Item` (élément à modifier) |
| `internal/workspace` | Actions du propriétaire sur un espace, arborescence et édition des fichiers | `Manager.Approve`, `Manager.AddMount`, `Manager.Open`, `Space.List`, `Space.History` |
| `internal/service` | Outils MCP sans transport : droits, curseurs, limites, erreurs, exécution des lots | `Describe`, `List`, `Search`, `Fetch`, `ListVersions`, `ReadVersion`, `Start`, `StepJobs`, `StepWrites`, `Result`, `CreateFile`, `UpdateFile`, `DeleteFolder` |
| `internal/server` | HTTP, authentification, déclaration des outils, tâches de fond | `Server.Handler`, `Server.Run` |
| `internal/console` | Interface web du propriétaire, HTML rendu par le serveur | `New`, `assets/` |
| `cmd/vdrive` | Commandes et configuration par variables d'environnement | `run`, `serve` |

## Flux

**Approbation.** Le manifeste commité est relu par `workspace.Manager.Approve`, qui en copie le contenu dans
`control.db`. Tout le reste lit cette copie.

**Ouverture d'un ancien espace.** Un manifeste sans `share` partageait les dossiers un par un. `Manager.Target` en donne la version qui
ouvre tout l'espace, sans rien écrire : la console la montre, la compare à la politique active et part d'elle pour ses modifications.
`Approve` ne la commite et ne l'active qu'avec l'empreinte relue par le propriétaire. Sans empreinte (ligne de commande), il approuve le
manifeste commité tel quel.

**Racines.** `Manifest.Roots` donne les montages, les sorties et, si `share` existe, la racine `/` (`Root.Space`), qui contient les fichiers du
dépôt qu'aucune autre ne contient. `manifest.Find` donne la racine d'un chemin. `list_files` montre les autres racines visibles comme
des dossiers de `/`, et une recherche ou un lot sur `/` les couvre (`session.covered`), chacune avec ses propres droits.

**Indexation.** `Server.Run` appelle `Sync` à chaque `GITDRIVE_SYNC_INTERVAL` : `Index.Sync` indexe le commit courant.
Pour les drives, des tâches de fond exécutent `cloudStep` : `Remote.Poll` suit les changements et vérifie
l'accès, `Remote.Extract` télécharge et découpe les textes en attente. Le premier parcours (`tree.crawl`) lit les dossiers niveau par
niveau, avec `crawlers` requêtes simultanées.

**Documents piégés.** Quelques kilo-octets de PDF, DOCX ou XLSX peuvent demander des gigaoctets ou des heures. `extract.Document` les confie donc
à un processus sans secret, limité en mémoire et en temps (`bounded`) : `pdftotext`, ou VDrive lui-même par la commande interne
`vdrive extract FORMAT`, que `serve` déclare avec `extract.Isolate`. Sans cet appel, comme dans les tests, DOCX et XLSX sont lus sur place.
Le Markdown de la console a ses propres limites (`maxFormatting`, `maxBlock`).

**Motifs exclus.** `index.Hidden` décide pour un chemin Git, `index.HiddenItem` pour un élément de drive, dont le nom peut contenir `/`.
Changer ces règles, ou les chemins admis par `Repo.Files`, impose d'incrémenter `rulesVersion` (`internal/index`) : sinon les index existants
gardent ce qui devrait être caché. Les textes ne sont pas relus.

**Dossiers exclus d'un drive.** `Mount.Skips` s'applique partout où un élément est atteint : `tree.hidden` (index), `cloud.Trail` (chemin
d'un élément jusqu'au dossier monté, donc explorateur et `cloud.Volume`), listes de la console et aperçu. Tout nouvel accès à un drive
doit passer par `Trail` avec le montage.

**Drive renommé.** Le nom d'un drive est la fin du `path` de son montage, qui sert de clé à l'index et entre dans les identifiants MCP.
Quand une politique donne un autre chemin à un montage par ailleurs identique (`spec`), `Index.pruneSources` déplace son contenu
(`relocate`) au lieu de l'effacer : rien n'est relu, seuls les identifiants changent. La console reconnaît un renommage entre la
politique active et le manifeste à approuver par `renamed` (`Mount.SameFolder`), pour ne pas le montrer comme un retrait et un ajout.

**Sous-dépôts.** Un montage `git_repository` désigne un dépôt rangé hors de l'arbre de l'espace (`Repo.Sub`). `Index.Sync` l'indexe
avec le reste. S'il a une `url`, `Server.runMirrors` en actualise la copie à chaque `GITDRIVE_CLOUD_INTERVAL`, en HTTPS seulement.

**Appel MCP.** `/mcp` → contrôle de l'origine → jeton (`Server.verify`) → `mcpServer`, qui ne déclare que les outils permis
par les portées → `addTool`, qui journalise et met en forme les erreurs → `service`. Chaque méthode commence par
`Service.begin` :

- une transaction de lecture, donc une vue cohérente de l'index ;
- les racines visibles, hors `off` ;
- `INDEX_INCOMPLETE` tant que l'index n'a pas appliqué la politique active ;
- le blocage des drives dont l'accès n'est plus vérifié depuis `GITDRIVE_ACCESS_TTL`.

Les portées d'une connexion peuvent changer (`Store.SetScopes`) : elles sont relues à chaque requête et à chaque pas d'un lot, et tout ce qui en
dépend doit les inclure, comme les curseurs (`fingerprint`) et le contrôle des lots (`checked`). `Service.Describe` avertit une connexion en lecture
seule quand la politique permet d'écrire.

**Écriture par MCP.** Les mêmes outils servent tous les stockages : `service/write.go` vérifie la politique approuvée et la portée, puis
choisit :

- Git : `workspace.Manager.Edit`, qui place les fichiers selon la politique approuvée et non le manifeste commité, fait un commit,
  puis `Server.syncOne` indexe ce commit ;
- drive : `cloud.Volume`, qui remonte les parents chez le fournisseur jusqu'au dossier monté, compare la version, puis écrit.
  `Remote.Record` indexe le résultat sans attendre le flux de changements. Un `Poll` commencé avant relit les éléments
  ainsi modifiés (`catchUp`) au lieu de les effacer.

`delete_folder` refuse un dossier qui contient ce que la connexion ne voit pas : `Space.Below` le vérifie dans Git, `Volume.TrashFolder`
chez le fournisseur. La console montre au propriétaire tout sauf `exclude_folders` : `Volume.TrashTree` ne contrôle que ces dossiers, en
remontant leurs parents.

Une écriture n'est répétée que si le fournisseur dit n'avoir rien fait. Sans réponse, l'erreur est `WRITE_UNCONFIRMED`.

**Déplacements par lot.** `service.MoveItems` résout toutes les cibles dans une seule vue de l'index. Le contrôle préalable
parcourt les arbres commités avec un lecteur de blobs par dépôt et les arbres distants avec `Volume.InspectMove`.
`Volume.Receive` contrôle les collisions du dossier cible en une seule liste sous le verrou du compte. Dans un même montage,
une requête de changement de parent par élément suffit, même pour un dossier. Pour les copies, quatre téléchargements au
plus avancent en parallèle. Les octets restent en mémoire dans la limite du lot. `Space.ApplyMoves` regroupe les changements
par dépôt et contrôle les octets préparés par Git avant le commit. Les sources externes sont revérifiées avant leur retrait.
Les changements confirmés sont indexés ensemble par `Remote.RecordBatch` pour chaque montage et par une synchronisation Git.

**Versions précédentes.** Elles ne sont pas indexées : `service/versions.go` (outils) et `console/history.go` (page « Historique ») les lisent dans
Git ou chez le fournisseur à chaque appel, après les contrôles d'une lecture ordinaire. Dans un drive, `cloud.File` revérifie d'abord la place du
fichier. Une version n'est lue que si elle figure dans l'historique de ce fichier : un identifiant de blob ou de commit ne suffit jamais. Dans Git,
les renommages ne sont pas suivis, car l'ancien chemin peut être hors du périmètre. Les outils ne donnent ni auteur ni message de commit, qui peuvent
nommer d'autres fichiers ; la console les montre au propriétaire. `cloud.Version` contient un `Item` que `Read` et `Stream` acceptent tel quel :
`Item.past` y désigne l'ancien contenu. Pour un document Google natif, le jeton n'est envoyé qu'à `cloud.GoogleExport`.

**Historique de l'espace.** La table `events` de `control.db` garde qui a fait quoi, où et avec quel résultat, pour le propriétaire seulement
(`console/activity.go`). Elle contient des chemins, jamais de requête, de texte ni de jeton, et le journal de la sortie standard reste sans nom.

- Outil MCP : `addTool` place une `service.Trace` dans le contexte. Le service y note chaque chemin dès qu'un identifiant est résolu dans le périmètre
  (`touch`, ou `settle` une fois connu le chemin d'un élément créé), y compris si l'appel est ensuite refusé. `Server.recordCall` écrit un événement par
  chemin. `recordClient` note les connexions, `recordClosed` les jetons révoqués ou expirés.
- Console : chaque action faite appelle `console.done`, ou `console.changed` dans un drive, qui garde aussi une écriture non confirmée. Ligne de
  commande : `done`.
- Un chemin de drive se construit avec `index.Path`, pour être le même des deux côtés et répondre au filtre par dossier.
- Un événement `Repeats` (lecture, connexion) s'ajoute à celui de la même heure. `Server.runHistory` efface toutes les heures ce qui dépasse
  `HistoryDays` ou `HistoryEvents`. Un échec d'enregistrement est journalisé et ne fait pas échouer l'action.

**Lots.** `start_job` valide la demande et l'enregistre. `Server.runJobs` appelle `Service.StepJobs`, qui avance chaque lot d'un pas
court : d'abord figer la sélection, puis traiter des documents. L'état d'un document et sa contribution sont écrits dans la même
transaction, ce qui permet de reprendre après un arrêt sans doublon. Avant chaque pas et chaque lecture, `Service.refresh`
efface les contributions des documents devenus inaccessibles. Les noms affichés sont relus dans l'index courant.

**Lots d'écriture** (`service/batch.go`, `jobs/items.go`). `move`, `copy`, `rename` et `delete` ont leur propre boucle, `StepWrites`, car elle attend les fournisseurs. Un pas
prend un groupe d'éléments du même stockage (`chunk`) :

1. `Store.Attempt` marque le groupe comme tenté **avant** l'écriture, `Store.SaveItems` enregistre ensuite chaque résultat. Entre les deux, un arrêt laisse un
   doute : `chunk.refuse` transforme alors un échec en `WRITE_UNCONFIRMED`.
2. `chunk.move` (déplacer et copier) passe par `Service.moveAll`, commun avec `move_items`, qui refuse un groupe entier avant toute écriture. Il est alors coupé en
   deux, jusqu'à isoler l'élément fautif. Avec `copying`, aucun original n'est retiré, et la source s'ouvre par `Storage.Source`, qui accepte un compte en lecture seule.
   Dans un montage Google, `Volume.Clones` est vrai : `files.copy` remplace le transfert des octets.
3. `chunk.change` (renommer et supprimer) fait un seul commit (`Space.RenameAll`, `Space.DeleteAll`) ou traite les éléments un par un (`Volume.Rename`, `Volume.Trash`,
   `Volume.TrashExact`). Dans Git, un renommage qui reprend un nom touché par un précédent attend le commit de celui-ci. `gitrepo.Edit.Source` évite de garder les
   octets en mémoire. Les exclusions sont vérifiées sous l'ancien et le nouveau nom.
4. Une erreur `Retryable` met le lot en pause par `Store.Delay`. Les éléments restent à faire.

Les nouveaux noms d'un renommage ne sont que dans le corps de la demande, comme les expressions de `find_terms`, et sont effacés avec elle.

La simulation (`Service.plan`, `planner`) ne lit que l'index et tient compte des noms pris ou libérés par les éléments précédents. `treeFiles.version` donne la version d'un dossier. Elle doit être la même depuis l'index, le dépôt et le drive.

**Connexion à la console.** Si `GITDRIVE_PUBLIC_URL` est définie, `/login/google` et `/login/microsoft` envoient vers le
fournisseur, puis `/oauth/callback` vérifie l'adresse (`cloud.SignIn`) et la compare à `GITDRIVE_OWNER_EMAILS`. La même
adresse de retour termine la connexion d'un drive. La clé d'accès reste utilisable.

**Aperçu par le navigateur.** Les formats de `browserFormats` sont montrés par un élément HTML dont l'adresse est `/spaces/{ws}/raw/…`.
`console.raw` envoie le fichier au fil de l'eau, sans le garder en mémoire, et par parties (`Range`) : `Space.Stream` pour Git,
`Connector.Stream` pour un drive, après `cloud.Trail`. L'adresse temporaire et le jeton du fournisseur ne sortent pas du serveur. Le contenu
n'est pas fiable : sa réponse porte `filePolicy`, un bac à sable sans script ni accès au réseau, et un HTML est en plus dans une `iframe`
`sandbox`. Le PDF n'a pas de bac à sable, que les visionneuses refusent. Tout format absent de la table est envoyé en téléchargement. Un
transfert n'a pas de durée maximale, mais s'arrête après une minute sans progrès (`stallTime`) : le lecteur redemande alors la suite.

**Ajout d'un drive.** `internal/console/drives.go` enchaîne accord du fournisseur, choix du dossier et montage dans une fenêtre
(`modal`). Sans script, chaque étape est une page qui redessine le dossier d'origine, rendu inerte (`console.over`). L'accord ne peut
pas être affiché dans un cadre : le navigateur part chez le fournisseur, et `session.target` retient où revenir. Ce départ est un
lien, car `form-action 'self'` bloque un formulaire redirigé vers un autre site. `Accounts.Finish` choisit l'alias du compte.
Les comptes valent pour tous les espaces, mais leur page garde la colonne de gauche du dossier d'où elle est ouverte : `accountsLink` porte
ce dossier dans l'adresse, et `target.Accounts` distingue ce cas d'un ajout. Elle s'affiche même si le drive ne répond pas (`trailTo`).
`except.go` fait cocher les dossiers exclus, avant l'ajout ou après : ouvrir un dossier envoie le formulaire, dont les cases cochées
ailleurs font partie. `console.unavailable` propose de reconnecter, de réessayer ou de retirer un drive monté qui ne s'ouvre plus.

**Identité d'un compte.** `accounts.identity` ne sert qu'à l'affichage : le propriétaire d'un OneDrive y est décrit par un nom que
n'importe qui peut prendre. Deux comptes se comparent par `cloud.uniqueID`, l'adresse pour Google, l'identifiant du drive pour OneDrive,
conservé avec les jetons dans `accounts.sealed`. `Accounts.Finish` le vérifie pour la console comme pour la ligne de commande, et
`Store.SaveAccount` ne remplace un compte que si l'appelant nomme celui qu'il a vérifié : ce sont deux processus.

**Compte personnel dans une organisation.** Si l'application Microsoft est réglée sur une organisation, un compte personnel y est un
invité sans OneDrive. Quand Graph refuse le drive, `Accounts.Finish` lit `idp` dans le jeton d'identité (`cloud.personalGuest`) et renvoie
`PersonalAccountError`, avec une seconde demande adressée à `consumers`. Ce tenant est conservé avec les jetons, pour les actualiser.

**Console.** « Vue des assistants » appelle les mêmes méthodes de `service` : elle montre exactement ce que voit un assistant.
L'explorateur montre au contraire tout ce que voit le propriétaire : les fichiers commités (`workspace.Space`), et les drives montés,
lus en direct chez le fournisseur (`console.drive`). Il suit le manifeste à approuver (`Manager.Target`).

**Édition.** Une création, une modification ou une suppression passe par `workspace.Manager` puis `Repo.Apply`, qui fait un seul
commit, refuse une version périmée ou un fichier modifié sur le serveur, et annule tout en cas d'échec. `.gitdrive.yaml` n'est pas
modifiable par là, sauf par `Manager.Delete` : les montages et droits propres d'un dossier supprimé quittent le manifeste dans le même commit, si
le propriétaire les a vus (`held`). Dans un drive, la console passe par le même `cloud.Volume` que les assistants, sans les motifs `exclude`.

## Données

| Emplacement | Contenu | Reconstructible |
|---|---|---|
| `GITDRIVE_DB_DIR/control.db` | Politiques approuvées, empreintes des jetons, comptes chiffrés, historique de 30 jours avec les chemins | Non |
| `GITDRIVE_DB_DIR/index-ESPACE.db` | Noms, textes, positions de synchronisation | Oui |
| `GITDRIVE_DB_DIR/jobs-ESPACE.db` | Lots et résultats, effacés après sept jours | Non, mais temporaires |
| `GITDRIVE_REPOS_DIR/ESPACE` | Dépôt Git de l'espace, avec `.gitdrive.yaml` | Non |
| `GITDRIVE_REPOS_DIR/.repositories/ESPACE/ID` | Sous-dépôts Git | Seulement les copies d'une `url` |
| `GITDRIVE_KEY_FILE` | Clé de chiffrement des comptes | Non |

## Où modifier quoi

| Besoin | Fichiers |
|---|---|
| Outil MCP | `internal/service/service.go`, `internal/server/server.go` (skill `add-mcp-tool`) |
| Écriture dans un stockage | `internal/service/write.go`, `internal/cloud/write.go` (interface `writer`), `internal/workspace/files.go` |
| Opération par lot, lecture | `internal/service/jobs.go` : `normalize`, `permits`, `examine` ; `results.go` pour les vues ; `schemaVersion` de `internal/jobs`, avec une migration dans `additions` |
| Opération par lot, écriture | `internal/service/batch.go` : `normalizeWrite`, `planner`, `chunk` ; `internal/jobs/items.go` |
| Versions précédentes | `internal/service/versions.go`, `internal/console/history.go`, `internal/cloud/versions.go`, `internal/gitrepo/history.go` |
| Historique de l'espace | `internal/control/events.go`, `internal/service/trace.go`, `internal/server/history.go`, `internal/console/activity.go`. Une nouvelle action de la console appelle `c.done`, et son nom s'ajoute à `actions` |
| Format de document | `internal/extract` : `Document`, `unsupported`, puis `ParserVersion` |
| Fournisseur de drive | `internal/cloud` : `Connector` et `Open` ; `internal/manifest` : constantes et validation ; `cmd/vdrive/account.go` |
| Clé du manifeste | `internal/manifest`, et l'exemple de la spécification §4.2, vérifié par un test |
| Page de console | `internal/console` : route dans `console.go`, gabarit et style dans `assets/`, icônes dans `icons.go` |
| Lecture mise en forme d'un format | `internal/console/preview.go` : `render`, et le gabarit `preview` |
| Format affiché par le navigateur | `internal/console/media.go` : `browserFormats` |
| Commande ou variable | `cmd/vdrive/main.go` : `usage`, `run`, `serve` ; secrets Docker dans `secrets.go` |

## Tests

`internal/server` porte l'essentiel : `setup` crée un espace complet et un serveur HTTP, `connect` un vrai client MCP, `call`
exécute un outil et vérifie la taille de la réponse. `bothProviders` rejoue un test sur Google et OneDrive simulés,
`everyStorage` rejoue les écritures sur chaque stockage, `openConsole` pilote la console. `explorer_test.go` couvre les fichiers et les
sous-dépôts, avec un vrai serveur HTTPS local, `versions_test.go` les versions précédentes, `history_test.go`
l'historique de l'espace, `batch_test.go`, `batch_copy_test.go` et `batch_rename_test.go` les lots d'écriture, avec pannes et arrêts simulés. `index` n'a pas de tests propres, `jobs` n'en a que pour sa
migration et `control` que pour l'historique : le reste est couvert par là.
