FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/checkout-api ./examples/checkout-api \
 && CGO_ENABLED=0 GOOS=linux go build -o /bin/guardian ./cmd/guardian

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=builder /bin/checkout-api /usr/local/bin/checkout-api
COPY --from=builder /bin/guardian /usr/local/bin/guardian
EXPOSE 8080
ENTRYPOINT ["checkout-api"]