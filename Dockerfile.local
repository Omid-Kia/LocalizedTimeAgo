FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/onboarding .
FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
    && adduser -D -H -u 10001 app
COPY --from=build /out/onboarding /usr/local/bin/onboarding
USER 10001
EXPOSE 8080
ENTRYPOINT ["onboarding"]
CMD ["serve"]