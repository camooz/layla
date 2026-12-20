# syntax=docker/dockerfile:1

FROM golang:1.26 AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/ratel ./cmd/ratel

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ratel /ratel
COPY --from=build /src/config.yaml /etc/ratel/config.yaml
EXPOSE 50051 9090
USER nonroot:nonroot
ENTRYPOINT ["/ratel"]
CMD ["-config", "/etc/ratel/config.yaml"]
