# syntax=docker/dockerfile:1

FROM golang:1.26 AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/layla ./cmd/layla

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/layla /layla
COPY --from=build /src/config.yaml /etc/layla/config.yaml
EXPOSE 50051 9090
USER nonroot:nonroot
ENTRYPOINT ["/layla"]
CMD ["-config", "/etc/layla/config.yaml"]
