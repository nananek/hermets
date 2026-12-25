# syntax=docker/dockerfile:1
FROM golang:1.27.4 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/hermets-gatekeeper ./cmd/hermets-gatekeeper

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/hermets-gatekeeper /hermets-gatekeeper
USER nonroot:nonroot
ENTRYPOINT ["/hermets-gatekeeper"]
CMD ["run", "--config", "/etc/hermets-gatekeeper/config.yaml"]
