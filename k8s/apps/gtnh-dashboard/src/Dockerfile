FROM golang:1.25-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /gtnh-dashboard .
FROM scratch
COPY --chmod=755 --from=build /gtnh-dashboard /gtnh-dashboard
USER 1000:1000
ENTRYPOINT ["/gtnh-dashboard"]
