FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X github.com/gvinsot/GitDrive/internal/server.Version=${VERSION}" \
    -o /out/vdrive ./cmd/vdrive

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
