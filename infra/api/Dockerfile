# Go API image (backend-go/: the same endpoints as the Django backend, on the same port 8000). Build from the
# repo root:  docker build -f infra/api/Dockerfile -t lovecabinet-api .
# Same environment variables as the Django image (SECRET_KEY, POSTGRES_*, MINIO_*, MEDIA_*, ...). Django's image
# still runs the migrations (the `migrate` service); this one only serves requests.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY backend-go/go.mod backend-go/go.sum ./
RUN go mod download
COPY backend-go/ .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /api ./cmd/api

# Alpine (not distroless): a shell for the compose health check, shared with the Django image
FROM alpine:3.22
RUN adduser -D -u 10001 app
COPY --from=build /api /api
USER 10001
ARG APP_VERSION=dev
ENV APP_VERSION=$APP_VERSION
EXPOSE 8000
ENTRYPOINT ["/api"]
