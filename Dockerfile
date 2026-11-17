FROM golang:1.27.0 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /out/proxylight ./cmd/proxylight && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /out/fixture ./cmd/fixture && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /out/bench-observe ./cmd/bench-observe
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ /usr/local/bin/
COPY configs /configs
ENTRYPOINT ["/usr/local/bin/proxylight"]
CMD ["-config", "/configs/minimal.yaml"]
