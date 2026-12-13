# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/scheduler ./cmd/scheduler

FROM golang:1.26-alpine AS gotestsum
RUN go install gotest.tools/gotestsum@v1.13.0

FROM build AS test
COPY --from=gotestsum /go/bin/gotestsum /go/bin/gotestsum
CMD ["gotestsum", "--format", "testname", "--format-hide-empty-pkg", "--", "-count=1", "./..."]

# Jobs are shell commands: the runtime image must keep /bin/sh (no scratch or distroless).
FROM alpine:3.22 AS runtime
RUN apk add --no-cache bash curl
COPY --from=build /out/scheduler /usr/local/bin/scheduler
ENV SCHEDULER_ADDR=:8080
ENV SCHEDULER_DB=/data/scheduler.db
EXPOSE 8080
ENTRYPOINT ["scheduler"]
