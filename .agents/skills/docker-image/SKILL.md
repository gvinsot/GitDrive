---
name: docker-image
description: Construit l'image Docker de VDrive et vérifie qu'elle démarre avec les restrictions de production. À utiliser après une modification du Dockerfile, de compose.yaml, de deploy/ ou des dépendances système.
---

# Construire et essayer l'image

Exige un démon Docker : vérifier d'abord avec `docker info`. S'il manque, le dire et ne pas cocher la case de `docs/PLAN.md`.

```sh
docker build -t vdrive:essai .
docker run -d --name vdrive-essai --read-only --tmpfs /tmp --cap-drop ALL \
  -v /data/db -v /data/repos -v /secrets vdrive:essai
docker exec vdrive-essai vdrive workspace init demo
docker exec vdrive-essai sh -c 'command -v pdftotext'
docker exec vdrive-essai vdrive healthcheck && echo ok    # réessayer quelques secondes si besoin
docker logs vdrive-essai
docker rm -fv vdrive-essai
```

Ne pas utiliser `docker compose up` pour un essai : il monte `data/` et `secrets/`, les vraies données. Pour valider la syntaxe :

```sh
docker compose config -q
GITDRIVE_DOMAIN=drive.vinsot.fr docker compose -f compose.yaml -f compose.remote.yaml config -q
```

- `.dockerignore` exclut tout sauf `go.mod`, `go.sum`, `cmd`, `internal` et les fichiers de l'étape `test` : y ajouter tout nouveau
  dossier nécessaire, et tout fichier hors de `cmd` et `internal` qu'un test lit.
- L'étape `test` lance `scripts/check.sh` avant chaque déploiement par PulsarCD (`docs/PULSARCD.md`). L'essayer aussi :
  `docker build --target test -t vdrive:test . && docker run --rm vdrive:test`. L'image de production reste la dernière étape.
- Garder l'utilisateur non root, le système de fichiers en lecture seule et `cap_drop: [ALL]`.
- Le même essai est décrit pour l'intégration continue dans `docs/ci/github-actions.yml` : garder les deux cohérents.
