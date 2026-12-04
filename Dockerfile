FROM golang:1.23-bookworm AS builder

WORKDIR /src

ENV GOPATH=/go
RUN mkdir -p /go/pkg

COPY go.mod go.sum ./
RUN go mod download

COPY . .


FROM builder AS prod-builder

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags='-s -w' -o /out/usdm-preview ./cmd/usdm-preview


FROM gcr.io/distroless/static-debian12 AS runtime

WORKDIR /app
COPY --from=prod-builder /out/usdm-preview /app/usdm-preview

EXPOSE 8080

USER nonroot:nonroot
ENTRYPOINT ["/app/usdm-preview"]


FROM golang:1.23-bookworm AS dev

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git curl \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /workspace

COPY --from=builder /go/pkg /go/pkg

EXPOSE 8080

CMD ["bash", "-c", "go version && sleep infinity"]
