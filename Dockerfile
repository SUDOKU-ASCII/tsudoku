# A tsudoku server. See the Docker section of docs/getting-started.md.

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
ARG GOPROXY=https://proxy.golang.org,direct
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# timetzdata: data quotas follow the calendar month in TZ.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
	go build -trimpath -tags timetzdata -ldflags "-s -w" -o /tsudoku ./cmd/tsudoku

FROM alpine:3
RUN apk add --no-cache jq
COPY --from=build /tsudoku /usr/local/bin/tsudoku
COPY docker/tsudoku-docker.sh /usr/local/bin/tsudoku-docker
RUN ln -s tsudoku-docker /usr/local/bin/tsudoku-link && ln -s tsudoku-docker /usr/local/bin/tsudoku-user
VOLUME /etc/tsudoku
EXPOSE 443/tcp 443/udp
ENTRYPOINT ["tsudoku-docker"]
