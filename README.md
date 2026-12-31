# VDrive

Serveur [MCP](https://modelcontextprotocol.io) auto-hébergé, livré en conteneur Docker, qui fait le pont entre
Google Drive, OneDrive et Git : les assistants lisent les dossiers que vous choisissez, et
modifient ceux où vous le permettez.

- [Spécifications](docs/SPECIFICATIONS.md)
- [Connecter Google Drive et OneDrive](docs/CONNECTEURS.md)
- [Utiliser la console](docs/CONSOLE.md)
- [Déployer avec PulsarCD](docs/PULSARCD.md) (Docker Swarm)
- [Plan et avancement](docs/PLAN.md)

> **État : prototype (lot 3 en cours).** Les dossiers Google Drive et OneDrive choisis et les dépôts Git locaux sont
> servis en lecture et, si vous le permettez, en écriture. Les connecteurs n'ont encore été essayés que contre des serveurs simulés.
> L'agrégation de fichiers CSV et les brouillons ne sont pas encore développés.

## Démarrer

```sh
mkdir -p data/db data/repos secrets    # à créer avant Docker, sinon ils appartiennent à root
export GITDRIVE_UID=$(id -u) GITDRIVE_GID=$(id -g)
docker compose up -d --build
docker compose exec vdrive vdrive workspace init atlas
docker compose exec vdrive vdrive console key
```

La dernière commande donne la clé de la [console](docs/CONSOLE.md), ouverte sur <http://127.0.0.1:8081>. Les étapes
1 à 4 ci-dessous peuvent aussi s'y faire, dans un explorateur de fichiers.

1. Ajouter des fichiers texte dans `data/repos/atlas/`, puis les commiter : seul le contenu commité est lu.
2. Un nouvel espace est ouvert **en entier** à ses connexions. Pour restreindre leurs droits, modifier `.gitdrive.yaml` et le commiter.
3. Activer la politique si elle a changé.
4. Créer un jeton :

```sh
docker compose exec vdrive vdrive workspace approve atlas
docker compose exec vdrive vdrive token create -workspace atlas -name claude-code
```

Pour ajouter un dossier Google Drive ou OneDrive, suivre [CONNECTEURS.md](docs/CONNECTEURS.md).

### Depuis une version nommée GitDrive

VDrive est le nouveau nom de GitDrive. Vos données, vos jetons et vos réglages restent valables. Avec Compose, le service s'appelle maintenant
`vdrive` : retirer d'abord les anciens conteneurs, qui gardent sinon les ports. Ils ne contiennent aucune donnée.

```sh
docker compose down --remove-orphans     # puis la commande de démarrage habituelle
```

La commande `gitdrive` devient `vdrive`, et l'ancien nom fonctionne encore dans l'image. Gardent leur nom, car des installations existantes en
dépendent : les variables `GITDRIVE_*`, le manifeste `.gitdrive.yaml`, la clé `secrets/gitdrive.key`, le dépôt et la
[stack Swarm](docs/PULSARCD.md).

### Une connexion pour tout un espace

`share` ouvre l'espace entier aux connexions : les fichiers du dépôt, les sous-dépôts et les drives montés, dans une seule arborescence.
Un montage suit ces droits, sauf s'il fixe les siens :

```yaml
share: { mcp: excerpts, write: true }     # tout l'espace
mounts:
  - { path: /Prive, provider: git, mcp: "off" }     # sauf ce dossier, invisible
```

Un **espace créé avant cette option** n'a pas de `share` : ses connexions ne voient que les dossiers déclarés, jusqu'à votre accord. La
console prépare l'ouverture de tout l'espace, il reste à la relire et à l'approuver dans « Partage et droits ». Sans la console : ajouter
`share` au manifeste, y retirer les `index` et `mcp` des dossiers à ouvrir, le commiter, puis `vdrive workspace approve`.

Un manifeste commité n'accorde aucun droit tant qu'il n'est pas approuvé. `vdrive workspace show atlas`
affiche l'écart. `vdrive token revoke ID` prend effet à la requête suivante.

## Connecter un client

```sh
claude mcp add --transport http vdrive http://127.0.0.1:8080/mcp --header "Authorization: Bearer gd_…"
```

### Depuis Claude, à distance

Le domaine, `drive.vinsot.fr` par défaut (variable `GITDRIVE_DOMAIN`), doit pointer vers la machine, avec les ports 80 et 443 ouverts.

```sh
cp .env.example .env     # vérifier GITDRIVE_DOMAIN, GITDRIVE_UID et GITDRIVE_GID
docker compose -f compose.yaml -f compose.remote.yaml up -d --build
```

Caddy obtient le certificat et ne publie que `/mcp`. Si un proxy HTTPS existe déjà, garder `compose.yaml` seul
et lui faire relayer `/mcp` vers `127.0.0.1:8080`.
Si VDrive tourne hors conteneur derrière un proxy de la même machine, le proxy doit envoyer `Host: 127.0.0.1` :
sinon la protection contre le DNS rebinding répond `403`.

Dans Claude : **Connectors → + Add → Add custom connector**, URL `https://drive.vinsot.fr/mcp`, puis
**Sign-in method : API key**, **Send as : Authorization: Bearer**, et coller le jeton `gd_…`. Sur une offre Team ou
Enterprise, tous les membres partagent ce jeton : lui donner des droits en conséquence.

ChatGPT n'est pas pris en charge pour le moment.

| Outil | Portée | Rôle |
|---|---|---|
| `describe_workspace` | `catalog.read` | Racines, droits, fraîcheur, lacunes |
| `list_files` | `catalog.read` | Contenu d'un dossier |
| `search` | `catalog.read` (noms), `content.read` (texte) | Recherche classée avec extraits |
| `fetch` | `content.read` | Lecture bornée avec version et repère |
| `list_versions` | `content.read` | Versions actuelle et précédentes d'un fichier |
| `read_version` | `content.read` | Texte d'une version précédente, ou différences entre deux versions d'un fichier texte |
| `start_job` | `jobs.run`, plus `catalog.read` (`inventory`), `content.read` (`find_terms`) ou `content.write` (`move`, `copy`, `rename`, `delete`) | Compter des fichiers, chercher des expressions dans chaque texte d'une sélection, déplacer, copier, renommer ou supprimer un lot en arrière-plan |
| `get_job`, `read_result`, `cancel_job` | `jobs.run` | Suivre un lot, lire son résultat, l'arrêter |
| `create_file`, `create_folder` | `content.write` | Créer un fichier texte ou un dossier |
| `update_file` | `content.write` | Remplacer un fichier texte, si sa version est celle qui a été lue |
| `move_items` | `content.write`, plus `content.read` entre racines | Déplacer un lot de fichiers et dossiers vers un dossier commun, y compris entre stockages |
| `delete_file` | `content.write` | Supprimer un fichier, récupérable dans l'historique Git ou la corbeille du drive |
| `delete_folder` | `content.write` | Supprimer un dossier vide ou, avec `recursive`, tout son contenu, récupérable de la même façon |

Les outils sont les mêmes pour Git, Google Drive et OneDrive.

### Consulter les versions précédentes

Une connexion qui peut lire un fichier (`mcp: excerpts` et portée `content.read`) peut aussi lire ses versions précédentes. **Un texte retiré
d'un fichier reste donc lisible dans son historique.** `list_versions` donne les versions, puis `read_version` en lit une ou, avec
`view: "diff"`, montre ce qu'elle a changé :

```json
{"id": "doc_contrat", "version": "version_choisie", "view": "diff", "compare_to": "version_de_départ"}
```

Sans `compare_to`, la comparaison se fait avec la version d'avant. Les différences ne concernent que les fichiers texte, jusqu'à 2 Mio. Les versions
de Google Drive et OneDrive sont celles que le fournisseur conserve, voir [CONNECTEURS.md](docs/CONNECTEURS.md#versions-précédentes).
Dans la console, le bouton « Historique » d'un fichier montre la même chose. Le lien « Historique » de la colonne de gauche montre, lui, les
connexions et les actions des 30 derniers jours, sur tout l'espace ou sur le dossier ouvert, voir [la console](docs/CONSOLE.md#historique-de-lespace).

### Laisser un assistant écrire

Une connexion est en lecture seule par défaut. Pour qu'elle modifie des fichiers, il faut réunir :

1. `write: true` dans `share` ou sur un montage, dans le manifeste ou depuis « Partage » dans la console, puis l'approbation. C'est le
   cas d'un nouvel espace ;
2. une connexion qui a le droit « modifier les fichiers » (portée `content.write`), à cocher à sa création. Pour une connexion existante, dont le
   jeton ne change pas : console, « Connexions MCP », « Modifier », ou
   `vdrive token scopes ID catalog.read,content.read,jobs.run,content.write` ;
3. pour un drive, un compte connecté en écriture. C'est le cas de tout nouveau compte, voir [CONNECTEURS.md](docs/CONNECTEURS.md#écriture).

Sans le point 2, l'assistant ne reçoit aucun outil d'écriture : 10 outils au lieu de 16. `describe_workspace` lui en donne alors la raison, et la
console signale les connexions restées en lecture seule. Après un changement de droits, ouvrir une nouvelle conversation, car un assistant ne relit
pas toujours la liste des outils en cours de route.

Les changements d'un assistant s'appliquent aussitôt, sans relecture de votre part. Dans Git, chacun est un commit qui porte
l'identifiant de la connexion. Les sorties (`outputs`), qui exigent une approbation, ne sont pas modifiables par ces outils.

Un lot lancé par `start_job` n'est visible que de la connexion qui l'a créé, et ses résultats sont effacés après sept jours. Un jeton créé avant
l'arrivée des lots n'a pas `jobs.run` : l'ajouter aux droits de sa connexion pour les utiliser.

### Déplacer, copier, renommer ou supprimer en arrière-plan

`start_job` déplace, copie, renomme ou supprime de 1 à 100 fichiers et dossiers, sur tous les stockages, sans bloquer l'assistant. Chaque élément a son propre
résultat. **Un lot n'est pas annulé en bloc** : ce qui est fait reste fait, et le reste peut être repris.

1. **Simuler.** `dry_run: true` ne modifie rien. `plan` donne, pour chaque élément, sa version et ce qui l'empêcherait d'après l'index.

   ```json
   {
     "selection": {"document_ids": ["doc_contrat", "doc_facture"]},
     "operation": {"type": "copy", "destination_folder_id": "fld_archives", "conflict": "error"},
     "dry_run": true
   }
   ```

   `move` prend les mêmes paramètres. `conflict: "skip"` ignore un élément dont le nom est pris, au lieu de le mettre en échec.

2. **Lancer**, avec une `idempotency_key` nouvelle et la version de chaque élément de `items`. Répéter la même demande avec la même clé renvoie le même lot, sans
   rien refaire. Pour un dossier, la version est celle que donne la simulation.

   ```json
   {
     "items": [
       {"id": "doc_contrat", "version": "version_lue", "kind": "file", "new_name": "contrat-2026.txt"},
       {"id": "fld_factures", "version": "tree_version_simulée", "kind": "folder", "new_name": "Factures 2026"}
     ],
     "operation": {"type": "rename"},
     "idempotency_key": "renommage-2026-12-31-001"
   }
   ```

   Une suppression exige en plus `confirm: true` :

   ```json
   {
     "items": [
       {"id": "doc_contrat", "version": "version_lue", "kind": "file"},
       {"id": "fld_factures", "version": "tree_version_simulée", "kind": "folder"}
     ],
     "operation": {"type": "delete"},
     "confirm": true,
     "idempotency_key": "suppression-2026-12-31-001"
   }
   ```

3. **Suivre** avec `get_job`, puis lire chaque résultat avec `read_result` : `done`, `failed` ou `skipped`, avec le motif. Le lot est `partial` si un
   élément a échoué.
4. **Reprendre** : `{"retry_of": "job_…", "idempotency_key": "nouvelle_clé"}` ne retente que les éléments non traités, dans la même version. Ajouter
   `confirm: true` pour une suppression.

- **Copier** laisse les originaux et peut partir d'un dossier en lecture seule. Si une copie s'interrompt au milieu d'un dossier (`PARTIAL_COPY`), supprimer ce qui a
  été copié avant de reprendre.
- **Renommer** laisse chaque élément dans son dossier. Dans Git, les identifiants changent avec le nom : `read_result` donne les nouveaux.
- Un dossier est traité avec tout son contenu. Un lot ne peut contenir à la fois un dossier et un élément qu'il contient.

`confirm` est rempli par l'assistant : VDrive ne peut pas vérifier que vous avez donné votre accord. Une suppression reste récupérable dans l'historique
Git ou la corbeille du drive. Détail des motifs, des limites et des interruptions : [spécification](docs/SPECIFICATIONS.md#64-déplacer-copier-renommer-ou-supprimer-par-lot).

### Déplacer des fichiers et des dossiers en un appel

Avec `list_files`, relever les identifiants et la version de chaque fichier. Pour déplacer un dossier avec tout son contenu,
indiquer uniquement son identifiant. Cet exemple de paramètres de `move_items` déplace un fichier et un dossier vers les archives.

```json
{
  "folder_id": "fld_archives",
  "items": [
    {"id": "doc_contrat", "version": "version_lue"},
    {"id": "fld_factures"}
  ]
}
```

Il faut pouvoir écrire aux deux endroits. Entre deux racines, la source doit aussi permettre la lecture du contenu
(`mcp: excerpts` et portée `content.read`). Les noms sont conservés. Une collision, un dossier qui contient une exclusion
ou une autre racine, ou une version périmée bloque le lot lors du contrôle initial.

Un appel traite de 1 à 100 éléments, jusqu'à 1 000 entrées avec les descendants, 100 dossiers par arborescence distante
et 32 Mio à copier au total. Dans un même montage de drive, les fichiers restent sur place et leur taille ne compte pas.
Les documents Google natifs ne peuvent être déplacés que dans leur montage.

Le résultat est immédiat, dans l'ordre de la demande. Entre stockages, une interruption peut laisser une copie aux deux endroits.
Vérifier `warnings` et chaque `status` avant de continuer. Si le statut diffère de `moved`, relire les deux dossiers avec
`list_files` avant de reprendre. Voir le [détail des statuts](docs/SPECIFICATIONS.md#déplacements-par-lot).

## Configuration

| Variable | Défaut (hors conteneur) | Rôle |
|---|---|---|
| `GITDRIVE_ADDR` | `127.0.0.1:8080` | Adresse d'écoute |
| `GITDRIVE_CONSOLE_ADDR` | `127.0.0.1:8081` | Adresse de la console, ou `off` |
| `GITDRIVE_CONSOLE_HOSTS` | vide | Noms d'hôte admis par la console en plus de la machine locale |
| `GITDRIVE_PUBLIC_URL` | vide | Adresse `https://` de la console si elle est publiée, sans chemin |
| `GITDRIVE_OWNER_EMAILS` | vide | Adresses admises par la connexion Google ou Microsoft |
| `GITDRIVE_DB_DIR` | `data/db` | Jetons (empreintes), politiques et index : **données sensibles** |
| `GITDRIVE_REPOS_DIR` | `data/repos` | Un dépôt Git par espace, et leurs sous-dépôts dans `.repositories` |
| `GITDRIVE_SYNC_INTERVAL` | `5s` | Fréquence de détection des commits |
| `GITDRIVE_KEY_FILE` | `secrets/gitdrive.key` | Clé de chiffrement des comptes, à sauvegarder hors de `data` |
| `GITDRIVE_CLOUD_INTERVAL` | `2m` | Fréquence de détection des changements sur les drives et les dépôts copiés |
| `GITDRIVE_ACCESS_TTL` | `5m` | Durée pendant laquelle un accès vérifié reste valable |
| `GITDRIVE_GOOGLE_CLIENT_ID`, `_SECRET` | vide | Client OAuth Google |
| `GITDRIVE_MICROSOFT_CLIENT_ID`, `_CLIENT_SECRET`, `_TENANT` | vide, vide, `common` | Application Microsoft Entra |
| `GITDRIVE_ALLOWED_ORIGINS` | vide | Origines de navigateur admises sur `/mcp` |

Une variable `GITDRIVE_*` vide est lue dans `/run/secrets/NOM` si ce fichier existe (secrets Docker).

## Développer

Go 1.27 et Git suffisent, sans CGO. `pdftotext` (Poppler) est nécessaire pour lire les PDF.

```sh
scripts/check.sh        # format, modules, vet et tests
scripts/dev.sh start    # instance locale jetable avec un espace de démonstration
```

[Architecture](docs/ARCHITECTURE.md) · [Consignes pour les agents IA](AGENTS.md)

## Licence

[MIT](LICENSE)
