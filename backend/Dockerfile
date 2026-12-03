FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/nexora ./cmd/nexora && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/emulator ./cmd/emulator

FROM gcr.io/distroless/static-debian12:nonroot AS nexora
COPY --from=build /out/nexora /nexora
ENTRYPOINT ["/nexora"]

FROM gcr.io/distroless/static-debian12:nonroot AS emulator
COPY --from=build /out/emulator /emulator
ENTRYPOINT ["/emulator"]
