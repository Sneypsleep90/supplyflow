FROM golang:1.27.4-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/supplyflow ./cmd/supplyflow

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/supplyflow /supplyflow
EXPOSE 8080
ENTRYPOINT ["/supplyflow"]
