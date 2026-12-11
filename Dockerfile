FROM golang:1.26-alpine AS builder

# Install dependencies for copy
RUN apk add -U --no-cache ca-certificates tzdata git

# Use an valid GOPATH and copy the files
WORKDIR /go/src/github.com/cooperspencer/gickup
COPY go.mod .
COPY go.sum .
RUN go mod tidy
COPY . .

# Fetching dependencies and build the app
RUN go get -d -v ./...
RUN CGO_ENABLED=0 go build -a -installsuffix cgo -o gickup .

# Use alpine as production environment -> Small builds
FROM alpine:3.20 AS base
RUN apk add -U --no-cache ca-certificates tzdata git git-lfs openssh
RUN git lfs install --system

# Copy the main executable from the builder
COPY --from=builder /go/src/github.com/cooperspencer/gickup/gickup /gickup/gickup

ENTRYPOINT [ "/gickup/gickup" ]
CMD [ "/gickup/conf.yml" ]

FROM base AS rootless
RUN addgroup -g 65532 gickup \
    && adduser -D -u 65532 -G gickup -h /home/gickup -s /sbin/nologin gickup \
    && mkdir -p /home/gickup/.ssh \
    && chmod 755 /home/gickup \
    && chmod 700 /home/gickup/.ssh \
    && chown 65532:65532 /home/gickup /home/gickup/.ssh

ENV HOME=/home/gickup
WORKDIR /home/gickup
USER 65532:65532

FROM base AS production
WORKDIR /
