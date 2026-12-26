FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /board .

FROM gcr.io/distroless/static-debian12
COPY --from=build /board /board
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/board", "-db", "/data/board.db"]
