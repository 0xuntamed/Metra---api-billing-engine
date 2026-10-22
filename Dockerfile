# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/metra ./cmd/metra

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/metra /metra
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/metra"]
CMD ["serve"]
