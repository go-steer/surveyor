# surveyor serve: the webhook service for the go-steer-surveyor App.
# The runtime image keeps the Go toolchain and git: a review checks out the
# pull request and downloads its Go dependencies so the reviewer can read
# them (internal/source).
FROM golang:1.26.11@sha256:6e59e17a20f13c102e49d82dffab66d41cffe6c266b225d82794328aea859ab5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/surveyor ./cmd/surveyor

FROM golang:1.26.11@sha256:6e59e17a20f13c102e49d82dffab66d41cffe6c266b225d82794328aea859ab5
RUN useradd --create-home --uid 10001 surveyor
COPY --from=build /out/surveyor /usr/local/bin/surveyor
USER 10001
ENV HOME=/home/surveyor
ENTRYPOINT ["surveyor"]
CMD ["serve"]
