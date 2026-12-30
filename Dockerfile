FROM --platform=$BUILDPLATFORM node:20.13-alpine AS frontend

WORKDIR /
COPY frontend/package*.json ./app/

RUN npm --prefix app install
COPY frontend app
# vite writes the build to ../web/dist/app
RUN mkdir -p /web/dist && npm run --prefix app build


FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web web
COPY --from=frontend /web/dist/app web/dist/app
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/pastefy ./cmd/pastefy

FROM alpine:3
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/pastefy /usr/local/bin/pastefy
# The working directory is / as in the Java image, so relative paths (.env, admin-initial-password) stay the same
WORKDIR /

EXPOSE 80
ENTRYPOINT ["/usr/local/bin/pastefy", "start"]
