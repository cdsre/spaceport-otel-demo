FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG VERSION=dev
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /spaceport ./cmd/spaceport

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /spaceport /spaceport
ENTRYPOINT ["/spaceport"]
