# The Kaze control plane as a container image. Build it from the repository
# root:
#
#   docker build -f deploy/Dockerfile -t kaze .
#
# The image holds one static binary. The same binary is the agent, so a
# server can get its copy from the image, see deploy/README.md.

# The dashboard is built first. Its files are embedded in the binary below.
FROM node:24-alpine AS dashboard

WORKDIR /web

COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY web ./
RUN npm run build

FROM golang:1.27-alpine AS build

WORKDIR /src

# The module files first: the downloaded modules are then cached until one
# of the two changes.
COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY api ./api
COPY web/embed.go web/embed_stub.go ./web/
COPY --from=dashboard /web/dist ./web/dist

ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown

RUN CGO_ENABLED=0 go build -trimpath -tags embedui \
    -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
    -o /out/kaze ./cmd/kaze

# No shell, no package manager, and not root.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/kaze /usr/local/bin/kaze

# Inside a container Kaze must listen on every address; publish the port to
# the reverse proxy only.
ENV KAZE_LISTEN_ADDR=:8080
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/kaze"]
CMD ["server"]
