FROM node:22-alpine AS frontend
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY cmd/server ./cmd/server
COPY internal ./internal
COPY pkg ./pkg
COPY web/embed.go ./web/embed.go
COPY --from=frontend /src/web/dist ./web/dist
ARG VERSION
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath \
    -ldflags="-s -w ${VERSION:+-X github.com/Bayes-Cluster/Next-Hephaestus/internal/buildinfo.Version=$VERSION}" \
    -o /out/hephaestus-server ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/hephaestus-server /usr/local/bin/hephaestus-server
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/hephaestus-server"]
CMD ["-config", "/etc/hephaestus/server.yaml"]
