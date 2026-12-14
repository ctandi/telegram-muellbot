# syntax=docker/dockerfile:1

# ---- Stage 1: build the program -------------------------------------------
FROM golang:1.27-alpine AS build
WORKDIR /src

# Download the libraries first. This layer is cached as long as go.mod/go.sum
# don't change, which makes rebuilds much faster.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
# CGO_ENABLED=0 gives one fully static file that runs in the minimal image below.
# The pure-Go SQLite driver makes this possible.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/muellbot ./cmd/muellbot \
 && mkdir -p /out/data

# ---- Stage 2: the image that actually runs --------------------------------
# "distroless/static" contains almost nothing: no shell, no package manager.
# That is why the health check is part of the program itself ("muellbot healthcheck").
FROM gcr.io/distroless/static-debian13

COPY --from=build /out/muellbot /muellbot
# An empty data folder owned by the user the bot runs as. On TrueNAS the real data
# folder is mounted over it (see docker-compose.yml); without a mount, the bot still works,
# but the data is lost when the container is removed.
COPY --from=build --chown=568:568 /out/data /data

# 568 is the "apps" user on TrueNAS. A dataset created with the Apps preset belongs to it,
# so the bot can write there without any permission fiddling.
USER 568:568
ENV DB_PATH=/data/muellbot.db
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD ["/muellbot", "healthcheck"]

ENTRYPOINT ["/muellbot"]
