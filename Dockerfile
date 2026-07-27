FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/enduro-live ./cmd/server

FROM alpine:3.22
RUN addgroup -S enduro && adduser -S -G enduro enduro
USER enduro
COPY --from=build /out/enduro-live /usr/local/bin/enduro-live
EXPOSE 8080
ENTRYPOINT ["enduro-live"]
