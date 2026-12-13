# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/scheduler ./cmd/scheduler

FROM build AS test
CMD ["go", "test", "-count=1", "-v", "./..."]

# Jobs are shell commands: the runtime image must keep /bin/sh (no scratch or distroless).
FROM alpine:3.22 AS runtime
RUN apk add --no-cache bash curl
COPY --from=build /out/scheduler /usr/local/bin/scheduler
ENV SCHEDULER_ADDR=:8080
ENV SCHEDULER_DB=/data/scheduler.db
EXPOSE 8080
ENTRYPOINT ["scheduler"]
