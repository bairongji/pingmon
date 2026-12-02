#!/usr/bin/env bash
# 构建 PingMon 内网离线安装包 dist/pingmon-offline-v<版本>.tar.gz，和给已装机器用的升级包 dist/pingmon-upgrade-v<版本>.tar.gz
# 在能联网、装了 docker 的 x86_64 机器上，于仓库根目录运行：deploy/build.sh
# 版本号取 src/version.go 的 Version；发版前先改它并在 src/版本记录.md 记一条（版本号不复用）。
# 构建机连不上 Docker Hub 时，先在别处 pull golang:1.23.4-alpine、alpine:3.20、postgres:16-alpine 再 docker save | docker load 过去。
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"; cd "$ROOT"
[ "$(uname -m)" = x86_64 ] || { echo "请在 x86_64 机器上构建" >&2; exit 1; }
VER=$(sed -n 's/.*Version *= *"v\{0,1\}\([0-9][0-9.]*\)".*/\1/p' src/version.go | head -1)
[ -n "$VER" ] || { echo "src/version.go 里没找到 Version" >&2; exit 1; }
PKG="pingmon-offline-v$VER"; WORK="$ROOT/deploy/.build"; DIST="$ROOT/dist"
DOCKER_VER=27.5.1; COMPOSE_VER=v2.33.0; PG_IMAGE=postgres:16-alpine
rm -rf "$WORK" && mkdir -p "$WORK/img" "$DIST"

echo "==> 编译 PingMon v$VER"
docker run --rm -v "$ROOT/src":/src -v pingmon-gocache:/go -w /src -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 -e GOFLAGS=-buildvcs=false \
  -e GOPROXY="${GOPROXY:-https://proxy.golang.org,https://goproxy.cn,direct}" \
  golang:1.23.4-alpine go build -trimpath -ldflags="-s -w -X main.BuildTime=$(date +%F_%H:%M)" -o /src/.pingmon-build .
mv src/.pingmon-build "$WORK/img/pingmon"; cp src/deploy/Dockerfile "$WORK/img/"
docker build -q -t "pingmon:$VER" "$WORK/img"
docker image inspect "$PG_IMAGE" >/dev/null 2>&1 || docker pull -q "$PG_IMAGE"

echo "==> 组装 $PKG"
P="$WORK/$PKG"; mkdir -p "$P/images" "$P/docker" "$P/systemd"
docker save "pingmon:$VER" "$PG_IMAGE" | gzip -6 > "$P/images/pingmon-images.tar.gz"
curl -fsSL -o "$P/docker/docker-$DOCKER_VER.tgz" "https://download.docker.com/linux/static/stable/x86_64/docker-$DOCKER_VER.tgz"
curl -fsSL -o "$P/docker/docker-compose-linux-x86_64" "https://github.com/docker/compose/releases/download/$COMPOSE_VER/docker-compose-linux-x86_64"
cp deploy/docker.service "$P/docker/"
cp systemd/* "$P/systemd/"
sed "s#image: pingmon:.*#image: pingmon:$VER#" docker-compose.yml > "$P/docker-compose.yml"
cp install.sh 部署说明.md "$P/"; chmod 755 "$P/install.sh"
cp -r src "$P/src"; rm -rf "$P/src/.pingmon-build"
echo "$VER" > "$P/VERSION"
(cd "$P" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
tar -C "$WORK" -czf "$DIST/$PKG.tar.gz" "$PKG"
(cd "$DIST" && sha256sum "$PKG.tar.gz" > "$PKG.tar.gz.sha256")
echo "==> 完成：$DIST/$PKG.tar.gz ($(du -h "$DIST/$PKG.tar.gz" | cut -f1))"

# 升级包：只带程序镜像（postgres 不变），配 upgrade.sh
UPK="pingmon-upgrade-v$VER"; U="$WORK/$UPK"; mkdir -p "$U/images"
docker save "pingmon:$VER" | gzip -6 > "$U/images/pingmon-app-image.tar.gz"
cp upgrade.sh "$U/"; chmod 755 "$U/upgrade.sh"
cp deploy/升级说明.md src/版本记录.md "$U/"
echo "$VER" > "$U/VERSION"
(cd "$U" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
tar -C "$WORK" -czf "$DIST/$UPK.tar.gz" "$UPK"
(cd "$DIST" && sha256sum "$UPK.tar.gz" > "$UPK.tar.gz.sha256")
echo "==> 完成：$DIST/$UPK.tar.gz ($(du -h "$DIST/$UPK.tar.gz" | cut -f1))"
