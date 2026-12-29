# GitDrive

Serveur [MCP](https://modelcontextprotocol.io) auto-hébergé, livré en conteneur Docker, qui fait le pont entre
Google Drive, OneDrive et Git : les assistants lisent les dossiers que vous choisissez, et les livrables
approuvés sont conservés dans Git.

- [Spécifications](docs/SPECIFICATIONS.md)
- [Connecter Google Drive et OneDrive](docs/CONNECTEURS.md)
- [Utiliser la console](docs/CONSOLE.md)
- [Déployer avec PulsarCD](docs/PULSARCD.md) (Docker Swarm)
- [Plan et avancement](docs/PLAN.md)

> **État : prototype (lot 3 en cours).** Les dossiers Google Drive et OneDrive choisis et les dépôts Git locaux sont
> servis en lecture. Les connecteurs n'ont encore été essayés que contre des serveurs simulés.
> L'agrégation de fichiers CSV et les brouillons ne sont pas encore développés.

## Démarrer

```sh
mkdir -p data/db data/repos secrets    # à créer avant Docker, sinon ils appartiennent à root
export GITDRIVE_UID=$(id -u) GITDRIVE_GID=$(id -g)
docker compose up -d --build
docker compose exec gitdrive gitdrive workspace init atlas
docker compose exec gitdrive gitdrive console key
```

La dernière commande donne la clé de la [console](docs/CONSOLE.md), ouverte sur <http://127.0.0.1:8081>. Les étapes
1 à 4 ci-dessous peuvent aussi s'y faire, dans un explorateur de fichiers.

1. Ajouter des fichiers texte dans `data/repos/atlas/Documents/`.
2. Dans `data/repos/atlas/.gitdrive.yaml`, choisir ce qui est exposé, par exemple `mcp: excerpts`.
3. Commiter dans ce dépôt : seul le contenu commité est lu.
4. Activer la politique, puis créer un jeton :

```sh
docker compose exec gitdrive gitdrive workspace approve atlas
docker compose exec gitdrive gitdrive token create -workspace atlas -name claude-code
```

Pour ajouter un dossier Google Drive ou OneDrive, suivre [CONNECTEURS.md](docs/CONNECTEURS.md).

Un manifeste commité n'accorde aucun droit tant qu'il n'est pas approuvé. `gitdrive workspace show atlas`
affiche l'écart. `gitdrive token revoke ID` prend effet à la requête suivante.

## Connecter un client

```sh
claude mcp add --transport http gitdrive http://127.0.0.1:8080/mcp --header "Authorization: Bearer gd_…"
```

### Depuis Claude, à distance

Le domaine, `drive.vinsot.fr` par défaut (variable `GITDRIVE_DOMAIN`), doit pointer vers la machine, avec les ports 80 et 443 ouverts.

```sh
cp .env.example .env     # vérifier GITDRIVE_DOMAIN, GITDRIVE_UID et GITDRIVE_GID
docker compose -f compose.yaml -f compose.remote.yaml up -d --build
```

Caddy obtient le certificat et ne publie que `/mcp`. Si un proxy HTTPS existe déjà, garder `compose.yaml` seul
et lui faire relayer `/mcp` vers `127.0.0.1:8080`.
Si GitDrive tourne hors conteneur derrière un proxy de la même machine, le proxy doit envoyer `Host: 127.0.0.1` :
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
| `start_job` | `jobs.run`, plus `catalog.read` (`inventory`) ou `content.read` (`find_terms`) | Compter des fichiers, ou chercher des expressions dans chaque texte d'une sélection |
| `get_job`, `read_result`, `cancel_job` | `jobs.run` | Suivre, lire et arrêter un lot |

Un lot n'est visible que de la connexion qui l'a créé, et ses résultats sont effacés après sept jours. Un jeton créé avant
l'arrivée des lots n'a pas `jobs.run` : en créer un nouveau pour les utiliser.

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
