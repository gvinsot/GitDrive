---
name: docker-image
description: Construit l'image Docker de GitDrive et vérifie qu'elle démarre avec les restrictions de production. À utiliser après une modification du Dockerfile, de compose.yaml, de deploy/ ou des dépendances système.
---

# Construire et essayer l'image

Exige un démon Docker : vérifier d'abord avec `docker info`. S'il manque, le dire et ne pas cocher la case de `docs/PLAN.md`.

```sh
docker build -t gitdrive:essai .
docker run -d --name gitdrive-essai --read-only --tmpfs /tmp --cap-drop ALL \
  -v /data/db -v /data/repos -v /secrets gitdrive:essai
docker exec gitdrive-essai gitdrive workspace init demo
docker exec gitdrive-essai sh -c 'command -v pdftotext'
docker exec gitdrive-essai gitdrive healthcheck && echo ok    # réessayer quelques secondes si besoin
docker logs gitdrive-essai
docker rm -fv gitdrive-essai
```

Ne pas utiliser `docker compose up` pour un essai : il monte `data/` et `secrets/`, les vraies données. Pour valider la syntaxe :

```sh
docker compose config -q
GITDRIVE_DOMAIN=drive.example.org docker compose -f compose.yaml -f compose.remote.yaml config -q
```

- `.dockerignore` exclut tout sauf `go.mod`, `go.sum`, `cmd` et `internal` : y ajouter tout nouveau dossier nécessaire.
- Garder l'utilisateur non root, le système de fichiers en lecture seule et `cap_drop: [ALL]`.
- Le même essai est décrit pour l'intégration continue dans `docs/ci/github-actions.yml` : garder les deux cohérents.
