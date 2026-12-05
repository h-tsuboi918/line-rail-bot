FROM golang:1.27.4-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY homebot.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /homebot .

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /homebot /usr/local/bin/homebot
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/homebot"]
