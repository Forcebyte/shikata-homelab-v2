#!/bin/bash
# Build the Go dashboard image and import it into k3s containerd on
# azamilab0 (no registry; imagePullPolicy: Never). Run on azamilab0
# with Go installed, or cross-build elsewhere and import the tar.
#   CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o gtnh-dashboard .
# then package as a docker-save tar (see git history / README) and:
#   sudo k3s ctr images import gtnh-dashboard-image.tar
set -euo pipefail
cd "$(dirname "$0")"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o gtnh-dashboard-arm64 .
echo "built gtnh-dashboard-arm64; package + import per README"
