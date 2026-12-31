FROM golang:1.27-alpine AS deps
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

FROM deps AS build
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X github.com/gvinsot/GitDrive/internal/server.Version=${VERSION}" \
    -o /out/vdrive ./cmd/vdrive

# Vérifications du projet, lancées par le service « test » de devops/ avant chaque déploiement :
#   docker build --target test -t vdrive:test . && docker run --rm vdrive:test
# Doit rester avant la dernière étape, qui est l'image de production.
FROM deps AS test
RUN apk add --no-cache bash git poppler-utils
# « go mod tidy » lit aussi les modules de test des dépendances. Les télécharger complète go.sum, d'où la nouvelle copie.
RUN go mod download all
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
COPY docs/SPECIFICATIONS.md ./docs/
COPY scripts/check.sh ./scripts/
ENV CGO_ENABLED=0
CMD ["scripts/check.sh"]

FROM alpine:3.24
RUN apk add --no-cache ca-certificates git poppler-utils \
 && mkdir -p /data/db /data/repos /secrets && chown -R 1000:1000 /data /secrets
COPY --from=build /out/vdrive /usr/local/bin/vdrive
# Ancien nom de la commande : la stack de devops/ et des scripts existants l'appellent encore.
RUN ln -s vdrive /usr/local/bin/gitdrive
ENV GITDRIVE_ADDR=:8080 GITDRIVE_CONSOLE_ADDR=:8081 GITDRIVE_DB_DIR=/data/db GITDRIVE_REPOS_DIR=/data/repos \
    GITDRIVE_KEY_FILE=/secrets/gitdrive.key
USER 1000:1000
EXPOSE 8080 8081
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["vdrive", "healthcheck"]
ENTRYPOINT ["vdrive"]
CMD ["serve"]
