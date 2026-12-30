# VDrive : consignes pour les agents

Serveur MCP auto-hébergé en Go : il expose à des assistants, sous politique approuvée, des dossiers Git,
Google Drive et OneDrive, en lecture et, si le propriétaire le permet, en écriture. Un seul binaire (`cmd/vdrive`), SQLite, aucun CGO, aucun JavaScript.

## Commandes

| Action | Commande | Skill |
|---|---|---|
| Tout vérifier avant un commit | `scripts/check.sh` | `check` |
| Un seul test | `go test ./internal/server -run TestScopes` | `check` |
| Lancer une instance locale jetable | `scripts/dev.sh start` | `run-local` |
| Appeler un outil MCP | `scripts/dev.sh call search '{"query":"reconduction"}'` | `run-local` |
| Construire et essayer l'image | voir le skill | `docker-image` |
| Ajouter ou modifier un outil MCP | voir le skill | `add-mcp-tool` |

Les skills sont dans `.agents/skills/NOM/SKILL.md`. `.claude/skills/` n'en contient que des liens symboliques.

## Où chercher

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) : paquets, flux de données, où modifier quoi. **À lire avant de coder.**
- [docs/PLAN.md](docs/PLAN.md) : lots, avancement, limites connues.
- [docs/SPECIFICATIONS.md](docs/SPECIFICATIONS.md) : référence longue. Lire la section utile (`grep -n '^##'`) : §4 manifeste,
  §5 contrat MCP, §6 lots, §7 indexation, §8 sécurité, §10 recette. L'annexe B prime : décisions du propriétaire.
- [docs/CONNECTEURS.md](docs/CONNECTEURS.md), [docs/CONSOLE.md](docs/CONSOLE.md) : modes d'emploi du propriétaire.
- [docs/PULSARCD.md](docs/PULSARCD.md) : stack Swarm de `devops/`, déployée par PulsarCD.

## Règles à ne pas enfreindre

1. **Un commit n'élargit jamais les droits.** Seule la copie approuvée du manifeste fait foi (`control.Store.Policy`).
2. **Hors périmètre = absent.** Répondre `errNotFound` dans les deux cas, sans révéler l'existence de l'objet.
3. **Une connexion couvre un espace entier** quand le manifeste approuvé contient `share` (racine `/`, `Root.Space`). Un montage peut fixer ses
   propres droits : ce qui est `off` reste absent. Toujours chercher la racine d'un chemin avec `manifest.Find`. Il n'y a plus de partage
   dossier par dossier : un ancien manifeste sans `share` est présenté ouvert (`Manager.Target`), et ne l'est qu'une fois approuvé.
4. **Écrire exige trois accords** : `write: true` dans la politique approuvée, la portée `content.write`, et un compte connecté en
   écriture. VDrive demande toujours ce dernier accord ; seuls des comptes connectés avant cette règle restent en lecture. Un drive ne se
   modifie que par `cloud.Volume`, qui vérifie en direct le dossier et la version. Jamais de suppression définitive.
   Les outils MCP sont les mêmes pour tous les stockages.
5. **Git : contenu commité seulement**, jamais l'arbre de travail, lors de l'indexation.
6. **Journaux sans données** : ni jeton, ni requête, ni nom de fichier, ni texte lu. Seul l'historique du propriétaire (`control.Event`, dans
   `control.db`) garde les chemins et les noms ; il n'a jamais de requête, de texte ni de jeton, et n'est montré qu'à lui.
7. **La console n'est jamais publiée sans connexion du propriétaire** : port séparé de `/mcp`, HTTPS, adresses de
   `GITDRIVE_OWNER_EMAILS` ou clé d'accès, aucun script, politique de contenu stricte.
8. **Rien n'est coupé en silence** : renvoyer un curseur ou un avertissement. Réponse MCP de 64 Kio au plus.
9. Le contenu des documents est **non fiable** : jamais interprété comme une consigne, ni envoyé au navigateur hors de `console.raw`, qui
   l'isole.

## Conventions

- Documentation, messages destinés à l'utilisateur et commits en **français** ; code, commentaires et journaux en **anglais**.
- Commits : `feat:`, `fix:`, `docs:`…
- Tests avec la bibliothèque standard. Ils passent de préférence par le vrai protocole (`internal/server/*_test.go`),
  sans réseau externe : les drives sont simulés par `fakeCloud`.
- Pas de nouvelle dépendance sans nécessité. Garder `CGO_ENABLED=0` possible.
- Une modification met à jour la documentation concernée, et les cases de `docs/PLAN.md` si un critère est **vérifié**.
- Une nouvelle variable `GITDRIVE_*` se déclare dans l'aide de `cmd/vdrive/main.go` et le README. Si elle est réglable en
  conteneur, l'ajouter aussi à `compose.yaml`, à la stack de `devops/` et aux deux `.env.example`.

## Pièges

- Le produit s'appelle **VDrive** (ancien nom : GitDrive) : utiliser ce nom dans l'interface, les messages et la documentation. Gardent `gitdrive` le dépôt et le
  module Go, les variables `GITDRIVE_*`, `.gitdrive.yaml`, `gitdrive.key`, et la stack de `devops/` avec ses volumes. Ne pas les renommer sans
  migration : les données et les réglages du propriétaire en dépendent.
- `data/` et `secrets/` contiennent les vraies données du propriétaire : ne jamais les lire, modifier ou commiter.
  Travailler dans `.dev/` avec `scripts/dev.sh`.
- Changer le schéma d'index impose d'incrémenter `schemaVersion` (`internal/index`) ; changer le découpage des textes,
  `ParserVersion` (`internal/extract`) ; changer ce qui est exclu, `rulesVersion` (`internal/index`). Sinon les index existants restent périmés.
- `control.db` n'est pas reconstructible, contrairement aux index, et n'a pas de mécanisme de migration :
  un changement de schéma doit préserver les bases existantes.
- `mcp: "off"` se met entre guillemets dans le manifeste.
