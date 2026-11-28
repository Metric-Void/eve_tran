# syntax=docker/dockerfile:1
FROM golang:1.26-bookworm AS development
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM development AS test
ENV GOCACHE=/root/.cache/go-build
CMD ["go", "test", "-race", "-count=1", "-timeout", "3m", "./..."]

FROM development AS build
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/eve-tran ./cmd/eve-tran

FROM gcr.io/distroless/static-debian12:nonroot AS runtime
COPY --from=build /out/eve-tran /eve-tran
EXPOSE 8080
ENTRYPOINT ["/eve-tran"]
CMD ["-config", "/configuration/config.yaml"]
