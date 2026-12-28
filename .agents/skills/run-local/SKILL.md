---
name: run-local
description: Lance GitDrive en local dans une instance jetable avec des données de démonstration, puis appelle ses outils MCP, sa console ou ses commandes. À utiliser pour exécuter, démarrer ou essayer l'application, ou reproduire un bug.
---

# Exécuter GitDrive en local

Tout vit dans `.dev/`, ignoré par Git. Ne pas utiliser `go run ./cmd/gitdrive serve` pour un essai : il ouvre `data/`, qui
peut contenir les vraies données du propriétaire.

```sh
scripts/dev.sh start      # compile et démarre ; à relancer après chaque modification du code
scripts/dev.sh call describe_workspace
scripts/dev.sh call search '{"query":"reconduction"}'
scripts/dev.sh call fetch '{"id":"doc_…"}'      # identifiant donné par search
scripts/dev.sh cli token list                   # toute commande d'administration
scripts/dev.sh logs
scripts/dev.sh stop       # reset : supprime aussi les données
```

MCP écoute sur le port 18080, la console sur 18081. Si un port est pris : `DEV_PORT=… DEV_CONSOLE_PORT=… scripts/dev.sh start`,
avec les mêmes variables pour `call`.

## Ajouter des données

Seul le contenu commité est indexé, en une seconde environ :

```sh
printf 'texte\n' > .dev/repos/demo/Documents/essai.md
git -C .dev/repos/demo add -A
git -C .dev/repos/demo -c user.name=dev -c user.email=dev@localhost commit -qm essai
```

Après une modification de `.dev/repos/demo/.gitdrive.yaml`, commiter puis lancer `scripts/dev.sh cli workspace approve demo`.

## Console

```sh
curl -s -c .dev/cookies -o /dev/null -H 'Origin: http://127.0.0.1:18081' \
  --data-urlencode key@.dev/console-key http://127.0.0.1:18081/login
curl -s -b .dev/cookies http://127.0.0.1:18081/spaces/demo
```

## Limites

Google Drive et OneDrive exigent de vraies applications OAuth : les essayer avec les tests `TestCloud*`, qui les simulent.

Arrêter l'instance une fois l'essai terminé.
