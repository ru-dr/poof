# build: a static binary with the ui embedded
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.1.0
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X poof/internal/server.Version=${VERSION}" -o /out/poof ./cmd/poof

# run: no shell, no package manager, non-root
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/poof /poof
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/poof"]
