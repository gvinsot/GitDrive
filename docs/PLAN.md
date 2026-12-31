# Plan de réalisation

Ce plan détaille la section 11 des [spécifications](SPECIFICATIONS.md). Un lot n'est terminé que si ses critères
de sortie sont vérifiés. État au 30 décembre 2026.

## Choix techniques

| Sujet | Choix | Raison |
|---|---|---|
| Langage | Go 1.27 | Proposé par la spécification, binaire unique |
| MCP | SDK Go officiel 1.9, HTTP sans état | Révision 2026-07-28 et antérieures |
| Base | SQLite WAL et FTS5, `modernc.org/sqlite` | Sans CGO. Un fichier d'index par espace |
| Git | Exécutable natif, contenu commité seulement | Ni lien symbolique de l'hôte, ni brouillon exposé |
| Politique | Copie du manifeste approuvée, en base privée | Un commit ne peut pas élargir les droits |
| Console | HTML rendu par le serveur, sans script | Aucune chaîne de compilation, politique de contenu stricte. Remplace le TypeScript proposé à l'origine |
| Markdown | `goldmark`, sans HTML brut | Conforme à CommonMark, sans dépendance, liens dangereux neutralisés |
| Curseurs | Signés (HMAC), clé en mémoire | Liés à la requête, à la connexion et à l'index. Un redémarrage les expire |

## Lots

### Lot 1 — Socle local et MCP (en cours)

**1a. Lecture d'un dépôt local**

- [x] Manifeste strict : clés inconnues, chevauchements et combinaisons impossibles refusés
- [x] Index incrémental du commit courant, fragments avec section et lignes
- [x] `describe_workspace`, `list_files`, `search`, `fetch`, limites et erreurs métier
- [x] Modes `off`, `metadata`, `aggregates`, `excerpts` et exclusions appliqués côté serveur
- [x] `list_versions` et `read_version` : versions précédentes et différences, communs à tous les stockages
- [x] Connexions révocables par jeton, liées à un espace et à des portées
- [x] Validation de l'origine, sondes, journal d'appels sans contenu
- [x] Dockerfile et Compose écrits
- [ ] Image construite et essayée (pas de démon Docker dans l'environnement de développement initial)
- [ ] Intégration continue : copier [ci/github-actions.yml](ci/github-actions.yml) dans `.github/workflows/`, ce qui exige la portée `workflow`

**1b. Accès distant depuis Claude**

- [x] Configuration HTTPS (Caddy) ne publiant que `/mcp`, `compose.remote.yaml`
- [x] Relais vérifié en local avec un certificat interne
- [x] Stack Docker Swarm pour PulsarCD écrite, voir [PULSARCD.md](PULSARCD.md)
- [x] Déploiement sur le domaine public `drive.vinsot.fr`, DNS et certificat réel
- [ ] Essai documenté depuis un connecteur distant Claude et depuis Claude Code

*Sortie : A02 sur le dépôt local.*

### Lot 2 — Google Drive et OneDrive

**2a. Connecteurs (code terminé, vérifié contre des serveurs simulés)**

- [x] Interface de connecteur commune : inventaire, changements, lecture, contrôle d'accès
- [x] Secrets chiffrés avec une clé hors volume de données
- [x] Google : OAuth, `changes.list`, exports bornés à 10 Mo
- [x] Microsoft Graph : OAuth, `delta` sur la racine, arbre reconstruit par identifiants, `410 Gone`
- [x] Extraction PDF, DOCX, XLSX (processus limités) et formats Google
- [x] Identifiant distant, version et curseur conservés, en vue de la V2
- [x] Expiration de la vérification d'accès à 5 minutes, purge des dérivés
- [x] Commandes `account add`, `list`, `folders`, `remove` et [procédure](CONNECTEURS.md)
- [ ] Essai avec de vrais comptes Google et Microsoft

**2b. Console**

- [x] Port séparé de `/mcp`, clé d'accès, protections contre les requêtes intersites et le DNS rebinding
- [x] Comptes : connexion, parcours des dossiers, retrait
- [x] Montage avec aperçu des fichiers inclus et exclus, modification des droits, commit du manifeste
- [x] Revue des droits, puis approbation liée à l'empreinte affichée
- [x] Connexions : création, révocation, simulation par les mêmes fonctions que les outils MCP
- [x] Droits d'une connexion modifiables sans changer son jeton, et signalement d'une connexion restée en lecture seule
- [x] Explorateur, recherche et lecture, [mode d'emploi](CONSOLE.md)
- [x] Publication en HTTPS avec connexion Google ou Microsoft, limitée aux adresses du propriétaire
- [x] Interface d'explorateur : choix de l'espace, arborescence, création, édition et suppression de fichiers et dossiers
- [x] Navigation dans les sous-dossiers à gauche et liste des fichiers à droite pour Git, les sous-dépôts, Google Drive et OneDrive
- [x] Page des comptes à côté de l'arborescence, qui reste ouverte sur le dossier consulté
- [x] Lecture mise en forme : Markdown, JSON, YAML, CSV, texte des PDF, DOCX et XLSX
- [x] Aperçu des formats que le navigateur affiche (images, son, vidéo, PDF, pages web), dans Git et dans les drives
- [x] Historique d'un fichier : versions précédentes et différences entre textes, dans Git et dans les drives
- [x] Historique de l'espace : connexions et actions des assistants et du propriétaire, sur tout l'espace ou sur le dossier ouvert
- [x] Création d'un dossier local, d'un montage Google Drive ou OneDrive, ou d'un sous-dépôt Git
- [x] Connexion d'un compte et ajout d'un dossier de drive dans une seule fenêtre, sans quitter le dossier ouvert
- [x] Drive monté en entier, ou en entier sauf des dossiers choisis (`exclude_folders`), et retrait d'un drive, même inaccessible
- [x] Nom choisi à l'ajout d'un drive entier, distinct des autres par défaut, et renommage sans relecture des textes
- [ ] Essai par le propriétaire avec de vrais comptes

*Sortie : A01, A03, A04, A05, A08 (lecture), A10. Nécessite des identifiants OAuth et quatre comptes de test.*

### Lot 3 — Traitements volumineux

**3a. Lots sur l'index (code terminé)**

- [x] Portée `jobs.run`, outils `start_job`, `get_job`, `read_result` et `cancel_job`
- [x] File persistante, sélection figée, reprise sans doublon, idempotence, `dry_run`, expiration à sept jours
- [x] `inventory` et `find_terms`, vues `errors` et `sources`
- [x] Accès retiré ou source en panne : lot suspendu, contributions effacées, résultat bloqué

**3b. Agrégation CSV**

- [ ] Profils de données versionnés et approuvés par le propriétaire
- [ ] `aggregate_csv` en flux, décimaux exacts, sur les racines `aggregates` et `excerpts`
- [ ] Seuil de groupe, plafond de requêtes
- [ ] Lots récents dans la console, avec pause et arrêt
- [ ] Jeu de charge et mesures de la section 10

**3c. Lots d'écriture (code terminé, vérifié contre des serveurs simulés)**

- [x] `move` et `delete` par `start_job`, dans et entre Git, Google Drive et OneDrive : simulation, version par élément, confirmation, clé d'idempotence
- [x] `copy` et `rename` par `start_job` : source en lecture seule, copie par Google dans un même montage, conflits de noms, exclusions vérifiées sous le nouveau nom
- [x] Résultat par élément, état `partial`, `retry_of` sans rejouer ce qui est fait, reprise après un arrêt du serveur
- [x] Attente quand le fournisseur limite ou ne répond pas, droits revérifiés à l'exécution, index à jour après chaque groupe
- [ ] Essai avec de vrais comptes Google et Microsoft

*Sortie : A06, A07, A08 (lots), A09.*

### Lot 4 — Production et exploitation

- [ ] `propose_change`, `get_change`, revue du diff, approbation liée à l'empreinte
- [x] Audit en base avec conservation de 30 jours et purge automatique, consultable dans la console
- [ ] Sauvegarde, restauration, seuil d'espace disque
- [ ] Recette complète et publication d'une image versionnée

*Sortie : A11, A12, puis toute la recette.*

### Lot 5 — Analyse sémantique

- [ ] Corpus annoté, mesure des erreurs, puis choix du modèle pour `extract_fields`

### Après la V1 — ChatGPT et OAuth

- [ ] Serveur d'autorisation embarqué : compte propriétaire, PKCE, CIMD, métadonnées RFC 9728 et RFC 8414, jetons d'actualisation
- [ ] Réponse `403 insufficient_scope` avec la portée requise
- [ ] Essai depuis un espace ChatGPT éligible

### Écriture directe (code terminé, vérifié contre des serveurs simulés)

- [x] Outils `create_file`, `update_file`, `create_folder`, `delete_file` et `delete_folder`, communs à Git, Google Drive et OneDrive
- [x] Écriture demandée dès la connexion d'un compte, activation par dossier (`write`), portée `content.write`
- [x] Conflit : version vérifiée avant chaque écriture. Suppression : corbeille du drive ou historique Git
- [x] Création, édition et suppression dans les drives depuis la console
- [x] Suppression d'un dossier et de son contenu, par MCP et depuis la console, sur tous les stockages
- [x] `move_items` par MCP, fichiers et dossiers en lot dans et entre Git, Google Drive et OneDrive. Un commit pour 30 fichiers vérifié sur Git et déplacements natifs vérifiés sur les deux drives simulés
- [x] Connexion valable pour tout un espace (`share`), droits propres possibles par dossier
- [x] Fin du partage dossier par dossier : l'ouverture d'un ancien espace est préparée, il reste à l'approuver
- [ ] Essai avec de vrais comptes Google et Microsoft

### V2 — Synchronisation bidirectionnelle

- [ ] Copie automatique entre Git et les drives : règles, simulation et journal, à décider avec le propriétaire

## Limites connues de l'écriture

- Création et modification de texte UTF-8 de 256 Kio au plus par MCP, 1 Mio dans la console. Copie et renommage
  par [lot](SPECIFICATIONS.md#64-déplacer-copier-renommer-ou-supprimer-par-lot) seulement, pas dans la console.
- Déplacement MCP synchrone vers un dossier par lot, avec les [limites de parcours et de copie](SPECIFICATIONS.md#déplacements-par-lot).
  Les liens, sous-modules et exécutables Git sont refusés. Les transferts entre stockages conservent les octets et les noms,
  sans transférer l'historique ni les autorisations du fournisseur. Une interruption peut laisser des copies partielles.
- Un assistant ne peut pas supprimer un dossier qui contient un élément exclu ou une autre racine. Le refus ne dit pas pourquoi, mais peut
  laisser deviner qu'un élément est caché. Dans un drive, ce contrôle lit chaque sous-dossier : 100 au plus par suppression. La console
  n'a pas ces limites, mais refuse aussi un dossier de drive qui contient un dossier de `exclude_folders`, qu'elle ne montre pas.
- `update_file` remplace tout le fichier : il n'y a pas de modification partielle.
- Google Drive n'a pas d'écriture conditionnelle : une modification faite par ailleurs dans l'instant qui sépare le contrôle de
  l'écriture est recouverte. Elle reste dans l'historique des versions du fichier. `If-Match` est envoyé à OneDrive ; Microsoft
  ne le documente que pour la suppression et les sessions d'envoi, pas pour ce mode d'écriture.
- Les noms suivent partout les règles de OneDrive, les plus strictes.
- Aucune relecture par le propriétaire avant l'écriture : elle viendra avec `propose_change` (lot 4).

## Limites connues du lot 3c

- Pas d'atomicité entre stockages, ni d'annulation : voir le [contrat](SPECIFICATIONS.md#64-déplacer-copier-renommer-ou-supprimer-par-lot).
- 100 éléments par lot, un groupe à la fois pour tout le serveur. Un drive lent retarde donc les lots d'écriture des autres espaces.
- La simulation ne consulte que l'index : une modification récente sur un drive n'apparaît qu'à l'exécution, où elle est refusée.
- `confirm` vient de l'assistant. VDrive ne demande rien au propriétaire dans la console.
- La version d'un dossier ne tient compte que de ses fichiers, 1 000 au plus. Dans un drive, un sous-dossier vide ajouté entre-temps ne la change pas.
- Une copie dans OneDrive, ou entre stockages, passe par VDrive : 32 Mio par élément. La copie faite par Microsoft est asynchrone et ne tient pas compte de la version attendue.
- Une copie de dossier interrompue laisse une copie partielle, à supprimer avant de reprendre : VDrive ne la complète pas et ne l'efface pas.
- Une copie faite par Google ne dépend pas de la version : VDrive la vérifie avant et après, et signale un doute par `WRITE_UNCONFIRMED`.
- Deux noms ne s'échangent pas dans un lot : passer par un nom provisoire, dans un autre lot.
- Dans Git, renommer un dossier change les identifiants de tout son contenu, et `list_versions` ne remonte pas avant le renommage.
- Après une interruption, un élément peut rester `WRITE_UNCONFIRMED` alors qu'il a été traité : VDrive ne tranche pas à la place du propriétaire.

## Limites connues du lot 3a

- `find_terms` porte sur le texte extrait. Un document dont le texte n'est pas encore lu est compté en échec
  (`TEXT_NOT_READ_YET`) : relancer un lot plus tard.
- Une expression est cherchée telle quelle, aussi à l'intérieur des mots. Les accents comptent, contrairement à `search`.
  Les espaces, retours à la ligne, ligatures et apostrophes typographiques sont unifiés. Une césure avec tiret n'est pas recollée.
- Seules les cinq premières positions de chaque expression sont gardées par document, avec un indicateur. Le nombre total est exact.
- Dix lots en cours par espace, 200 000 documents par lot. Les lots avancent dans un seul fil d'exécution.
- Un document supprimé de la source est retiré des résultats déjà calculés, qui deviennent partiels.
- Un lot n'est ni visible ni arrêtable depuis la console.
- Essai ponctuel sur 100 000 fichiers Git, dont 20 000 textes de 20 Ko (16 cœurs, hors conteneur) : accusé de réception en 3 ms,
  `inventory` en 4 s, `find_terms` en 42 s. Ce n'est pas la recette de la section 10.

## Limites connues du lot 2b

- La vue des assistants ne montre que ce qui est indexé. Les fichiers d'un dossier `off` ou `aggregates` n'y figurent pas.
- Sous-dépôt copié : dépôts publics seulement, branche par défaut, première copie en 45 secondes au plus. Si le dépôt distant
  disparaît, la dernière copie reste servie jusqu'à son retrait.
- Un sous-dépôt retiré reste sur le disque, dans `.repositories`, mais la console ne permet pas de le remonter.
- L'explorateur ne sait ni téléverser, ni renommer, ni déplacer, ni rétablir une ancienne version. Un drive monté y est lu en direct : sa
  navigation dépend de la réponse du fournisseur, et sa recherche se limite aux textes partagés.
- L'aperçu d'un son, d'une vidéo ou d'une image dépend du navigateur : rien n'est converti. Chaque passage demandé par un lecteur dans un
  drive revérifie la place du fichier chez le fournisseur, donc avancer dans une vidéo y est plus lent.
- La fenêtre d'ajout d'un drive se ferme par sa croix, pas par Échap : la console n'a pas de script.
- Un compte OneDrive connecté avant que l'identifiant de son drive soit enregistré ne peut plus être vérifié une fois son autorisation
  expirée : il faut le retirer avant de le reconnecter.
- Un compte invité d'une autre organisation n'est pas redirigé vers la sienne, seuls les comptes personnels le sont : il faut
  `GITDRIVE_MICROSOFT_TENANT=common`.
- Un alias retiré n'a plus de compte d'origine : « Reconnecter » accepte alors n'importe quel compte. Les dossiers montés restent liés à
  leur `drive_id` ou à leur `folder_id`.
- L'aperçu avant montage s'arrête à 500 éléments et le signale.
- La console ne chiffre pas ses échanges : y accéder depuis la machine, ou par un tunnel SSH ou un proxy HTTPS privé.
- Les sessions sont en mémoire : un redémarrage déconnecte. Il n'y a qu'un propriétaire.
- Les formats d'une sortie et le compte d'un montage se modifient dans le manifeste, pas dans la console.
- L'historique de l'espace ne contient pas ce qui est fait directement dans Git ou dans les drives. Il suit les chemins : un élément renommé
  recommence le sien, et deux homonymes de Google Drive partagent le même. Il ne s'efface pas à la demande et ne s'exporte pas.

## Limites connues du lot 2a

- Aucun appel aux vraies API n'a été fait. Les écarts entre elles et leur documentation restent à découvrir.
- Un accès perdu sur un seul fichier partagé est détecté par le flux de changements ou, au plus tard, à la relecture complète, toutes les six heures. La vérification toutes les deux minutes porte sur le compte et sur le dossier monté.
- La première lecture d'un dossier n'est visible qu'une fois tous ses sous-dossiers parcourus. Une interruption pendant ce parcours le recommence. La lecture des textes, elle, reprend où elle en était.
- PDF, DOCX et XLSX sont lus chacun dans un processus séparé, limité à 1 Gio et une minute, deux à la fois. Un fichier normal qui dépasserait
  ces limites reste sans texte (`UNREADABLE_FILE`). Au-delà de 50 000 passages, un document est refusé (`TOO_LARGE`).
- En-têtes, notes et commentaires des DOCX et XLSX sont ignorés.
- Les motifs `exclude` distinguent majuscules et minuscules, y compris sur OneDrive. Les accents sont reconnus quel que soit leur codage.
- Un drive entier est relu toutes les six heures. Si cette relecture dure plus de cinq minutes (`GITDRIVE_ACCESS_TTL`), ce qui suppose des milliers
  de dossiers, le drive est indisponible pour les assistants jusqu'à la fin. Non mesuré sur un vrai drive.
- Renommer un drive change les identifiants de ses fichiers et dossiers pour les assistants, comme un renommage dans Git. Ses documents sont
  retirés des lots déjà lancés.
- Drives partagés Google, raccourcis, dossiers partagés ajoutés à OneDrive et OCR ne sont pas pris en charge.

## Limites connues du lot 1a

- La recherche exige tous les termes dans un même passage d'environ 1 500 caractères, sans racinisation.
- L'identité d'un document Git est son chemin : un renommage crée un nouvel identifiant.
- Seule la version courante est indexée : `search`, les lots et `fetch` ignorent les autres. Une version citée devenue ancienne renvoie
  `VERSION_UNAVAILABLE` dans `fetch`, et se lit avec `read_version`. Exception : OneDrive ne donne pas à une ancienne version l'identifiant qu'elle
  avait quand elle était courante, il faut la retrouver par sa date dans `list_versions`.
- Historique limité aux 1 000 versions les plus récentes d'un fichier, ce qui est signalé. Comparaison ligne par ligne, 2 Mio par version.
- Lire les anciennes versions d'un fichier ordinaire de Google Drive dépend de Google, voir
  [CONNECTEURS.md](CONNECTEURS.md#versions-précédentes). Les API de versions n'ont été essayées que contre des serveurs simulés.
- `describe_workspace` ne renvoie ni profils ni quotas. Les filtres portent sur l'extension et la date, pas encore sur le type.
- Le journal d'appels sort sur la sortie standard, sans nom de fichier. Sa conservation dépend de l'hôte. L'historique de la console est distinct.
- Aucune mesure de performance n'a été réalisée.

## Décisions prises

Les réponses du propriétaire sont en [annexe B](SPECIFICATIONS.md#annexe-b--décisions-du-propriétaire-v03) des spécifications.

## Éléments nécessaires au lot 2

- Un client OAuth Google et une application Microsoft Entra, créés par le propriétaire selon [CONNECTEURS.md](CONNECTEURS.md).
- Des comptes de test personnels et professionnels, contenant des documents fictifs.
