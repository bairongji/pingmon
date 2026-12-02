#!/bin/bash
# PingMon 内网离线升级。用法：sudo ./upgrade.sh [--dir /opt/pingmon]
# 过程：整库备份 → 留一份当前配置以便回退 → 导入新镜像 → 只重启程序容器（数据库不动）→ 确认能访问。
set -euo pipefail
DIR=/opt/pingmon
while [ $# -gt 0 ]; do
  case "$1" in
    --dir) DIR="$2"; shift 2;;
    -h|--help) sed -n 2,3p "$0"; exit 0;;
    *) echo "未知参数：$1"; exit 2;;
  esac
done
HERE="$(cd "$(dirname "$0")" && pwd)"
VER=$(cat "$HERE/VERSION")
say() { echo -e "\033[1;34m==>\033[0m $*"; }
die() { echo -e "\033[1;31m错误：\033[0m$*" >&2; exit 1; }

say "升级 PingMon 到 v$VER"
[ "$(id -u)" = 0 ] || die "请用 root 运行（sudo ./upgrade.sh）"
[ -f "$DIR/docker-compose.yml" ] && [ -f "$DIR/.env" ] || die "$DIR 下没有找到已安装的 PingMon（装在别处请加 --dir 目录）"
command -v docker >/dev/null && docker compose version >/dev/null 2>&1 || die "没有 docker / docker compose"
docker ps --format '{{.Names}}' | grep -qx pingmon-db || die "数据库容器 pingmon-db 没在运行，先 cd $DIR && docker compose up -d"
OLD=$(cat "$DIR/VERSION" 2>/dev/null || sed -n 's/.*image: *pingmon:\(.*\)/\1/p' "$DIR/docker-compose.yml" | head -1)
[ "$OLD" = "$VER" ] && die "已经是 v$VER，不用升级"
if [ -n "$OLD" ] && [ "$(printf '%s\n%s\n' "$OLD" "$VER" | sort -V | tail -1)" != "$VER" ]; then
  die "当前是 v$OLD，比升级包 v$VER 还新，不能降级（回退见升级说明.md）"
fi
say "当前版本 v${OLD:-未知}"
PORT=$(sed -n 's/^PINGMON_PORT=//p' "$DIR/.env" | head -1); PORT=${PORT:-80}

(cd "$HERE" && sha256sum -c --quiet SHA256SUMS) || die "升级包文件校验失败，请重新拷贝"

TS=$(date +%Y%m%d-%H%M%S)
BK="$DIR/upgrade-backup/v${OLD:-old}-$TS"
mkdir -p "$BK"
say "整库备份到 $BK/pingmon-db.sql.gz"
docker exec pingmon-db pg_dump -U pingmon pingmon | gzip > "$BK/pingmon-db.sql.gz" || die "数据库备份失败，未做任何改动"
[ -s "$BK/pingmon-db.sql.gz" ] && gzip -t "$BK/pingmon-db.sql.gz" || die "数据库备份失败，未做任何改动"
cp -p "$DIR/docker-compose.yml" "$BK/"; cp -p "$DIR/VERSION" "$BK/" 2>/dev/null || true

say "导入新镜像 pingmon:$VER"
for f in "$HERE"/images/*.tar.gz; do gunzip -c "$f" | docker load; done
docker image inspect "pingmon:$VER" >/dev/null || die "镜像导入失败，未做任何改动"

say "切换到新版本"
sed -i "s#^\(\s*image:\s*\)pingmon:.*#\1pingmon:$VER#" "$DIR/docker-compose.yml"
grep -q "image: pingmon:$VER" "$DIR/docker-compose.yml" || die "改 docker-compose.yml 失败"
echo "$VER" > "$DIR/VERSION"
cd "$DIR"
docker compose up -d --no-deps app

up() { exec 3<>"/dev/tcp/127.0.0.1/$PORT" || return 1; printf 'GET / HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3; head -1 <&3 | grep -q ' 200'; local r=$?; exec 3>&- 3<&-; return $r; }
ok=0
for i in $(seq 1 60); do
  if up 2>/dev/null; then ok=1; break; fi
  sleep 2
done
if [ "$ok" != 1 ]; then
  echo -e "\033[1;31m新版本启动后访问不了 http://127.0.0.1:$PORT/\033[0m，看日志：docker logs --tail 50 pingmon-app"
  echo "回退到 v$OLD：cp $BK/docker-compose.yml $BK/VERSION $DIR/ && cd $DIR && docker compose up -d --no-deps app"
  exit 1
fi
say "PingMon 已升级到 v$VER（原 v${OLD:-未知}）。浏览器里刷新页面即可，顶栏小字应显示 v$VER"
echo "备份和旧配置在 $BK ；回退方法见升级说明.md"
