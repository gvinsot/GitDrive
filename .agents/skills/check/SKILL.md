---
name: check
description: Vérifie GitDrive (format, modules, vet, tests) et aide à cibler ou diagnostiquer un test Go. À utiliser avant chaque commit, après une modification de code, ou quand on demande de tester ou de lancer les tests.
---

# Vérifier GitDrive

```sh
scripts/check.sh          # avant chaque commit
scripts/check.sh --race   # si le changement touche la concurrence : internal/server, internal/cloud
```

Les étapes tournent en parallèle et seuls les échecs sont détaillés. La première exécution compile les
dépendances et peut prendre une minute ou deux. Les suivantes sont bien plus courtes.

## Pendant le développement

```sh
go test ./internal/server -run 'TestCloudChanges/onedrive' -v
go test ./internal/server -run TestCloudWorkers -race -count=5    # test instable
```

## En cas d'échec

- `format` : `gofmt -w cmd internal`.
- `modules` : `go mod tidy`, puis relire le diff de `go.mod`.
- `TestSpecificationExampleIsValid` : l'exemple de `docs/SPECIFICATIONS.md` §4.2 ne correspond plus à `internal/manifest`.
- `TestPDF` est ignoré sans `pdftotext` (paquet `poppler-utils`). Le signaler si le changement touche les PDF.

Corriger la cause. Ne pas affaiblir un test d'isolation, de portée ou de révocation pour le faire passer.

Pour un changement visible (outil MCP, console, commande), essayer aussi l'application : skill `run-local`.
