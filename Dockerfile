FROM golang:1.24-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/githubwatch .

FROM alpine:3.22

RUN apk add --no-cache ca-certificates \
    && addgroup -S -g 65532 nonroot \
    && adduser -S -D -H -u 65532 -G nonroot nonroot \
    && mkdir -p /app/data \
    && chown -R 65532:65532 /app

WORKDIR /app
COPY --from=build /out/githubwatch /app/githubwatch
USER 65532:65532
VOLUME ["/app/data"]

ENTRYPOINT ["/app/githubwatch"]
