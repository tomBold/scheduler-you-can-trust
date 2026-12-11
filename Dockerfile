# syntax=docker/dockerfile:1

# build: compiles the service. Also the base for the test stage.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/scheduler ./cmd/scheduler

# test: runs the whole test suite on Linux
# (`docker compose run --rm --build test`).
FROM build AS test
CMD ["go", "test", "-count=1", "./..."]

# runtime: the image `docker compose up` runs. Alpine rather than scratch
# because jobs are shell commands and need /bin/sh.
FROM alpine:3.22 AS runtime
COPY --from=build /out/scheduler /usr/local/bin/scheduler
ENV SCHEDULER_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["scheduler"]
