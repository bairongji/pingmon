#!/bin/bash
# PingMon 内网离线安装。用法：sudo ./install.sh [--port 80] [--dir /opt/pingmon] [--docker-pool 198.18.0.0/24]
set -euo pipefail
PORT=80
DIR=/opt/pingmon
# Docker 自己的地址池。PingMon 两个容器都用主机网络、不用它，这里只是保险：
# 默认的 172.17-172.31 / 192.168 很容易和内网撞车，改到一个很少用的小网段
POOL=198.18.0.0/24
while [ $# -gt 0 ]; do
  case "$1" in
    --port) PORT="$2"; shift 2;;
    --dir) DIR="$2"; shift 2;;
    --docker-pool) POOL="$2"; shift 2;;
    -h|--help) sed -n 2p "$0"; exit 0;;
    *) echo "未知参数：$1"; exit 2;;
  esac
done
HERE="$(cd "$(dirname "$0")" && pwd)"
VER=$(cat "$HERE/VERSION" 2>/dev/null || echo "?")
say() { echo -e "\033[1;34m==>\033[0m $*"; }
die() { echo -e "\033[1;31m错误：\033[0m$*" >&2; exit 1; }

say "安装 PingMon v$VER"
[ "$(id -u)" = 0 ] || die "请用 root 运行（sudo ./install.sh）"
[ "$(uname -m)" = x86_64 ] || die "这个安装包只支持 x86_64（amd64）机器，当前是 $(uname -m)"
command -v systemctl >/dev/null && [ -d /run/systemd/system ] || die "这台机器没有用 systemd 管理服务，安装脚本不支持"
for c in tar gzip od head sed grep; do command -v $c >/dev/null || die "缺少基础命令：$c"; done

[[ "$POOL" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}/(1[6-9]|2[0-8])$ ]] || die "--docker-pool 格式不对：$POOL（例：198.18.0.0/24，前缀 16～28）"
POOLSIZE=${POOL#*/}; [ "$POOLSIZE" -lt 28 ] && SUB=28 || SUB=$POOLSIZE
[[ "$PORT" =~ ^[0-9]+$ ]] && [ "$PORT" -ge 1 ] && [ "$PORT" -le 65535 ] || die "端口不对：$PORT"
if command -v ss >/dev/null && ss -ltnH "sport = :$PORT" | grep -q .; then
  die "端口 $PORT 已被占用：\n$(ss -ltnp "sport = :$PORT")\n换一个端口：./install.sh --port 8088"
fi
if command -v ss >/dev/null && ss -ltnH "sport = :15432" | grep -q .; then
  die "端口 15432（PingMon 数据库，只监听本机）已被占用：\n$(ss -ltnp "sport = :15432")"
fi

# ---- Docker：没有就装包里带的静态版（docker 27.5.1 + compose v2.33.0），不联网 ----
if ! command -v docker >/dev/null; then
  say "这台机器没有 Docker，先安装包里自带的 Docker 27.5.1"
  grep -qw overlay /proc/filesystems || modprobe overlay 2>/dev/null || true
  tar xzf "$HERE/docker/docker-27.5.1.tgz" -C /tmp
  install -m 755 /tmp/docker/* /usr/local/bin/ && rm -rf /tmp/docker
  mkdir -p /etc/docker
  if [ ! -f /etc/docker/daemon.json ]; then
    # bridge:none = 不建 docker0 网桥、不往路由表加 172.17.0.0/16（否则内网 172.17.x 的设备会 ping 不通）
    IPT=""
    if ! command -v iptables >/dev/null; then
      say "机器上没有 iptables：Docker 不管理防火墙规则（PingMon 两个容器都用主机网络，不受影响）"
      IPT=',"iptables":false,"ip6tables":false'
    fi
    printf '{"log-driver":"json-file","log-opts":{"max-size":"20m","max-file":"3"},"live-restore":true,"bridge":"none","default-address-pools":[{"base":"%s","size":%s}]%s}\n' "$POOL" "$SUB" "$IPT" > /etc/docker/daemon.json
    say "Docker 不建 docker0 网桥，自有地址池限定在 $POOL（不占用 172.x / 192.168.x）"
  fi
  cp "$HERE/docker/docker.service" /etc/systemd/system/docker.service
  systemctl daemon-reload
  systemctl enable --now docker >/dev/null 2>&1 || true
  for i in $(seq 1 30); do docker info >/dev/null 2>&1 && break; sleep 1; done
  docker info >/dev/null 2>&1 || die "Docker 启动失败，看日志：journalctl -u docker --no-pager | tail -50"
fi
if ! docker compose version >/dev/null 2>&1; then
  say "安装 docker compose 插件 v2.33.0"
  mkdir -p /usr/local/lib/docker/cli-plugins
  install -m 755 "$HERE/docker/docker-compose-linux-x86_64" /usr/local/lib/docker/cli-plugins/docker-compose
fi
docker compose version >/dev/null 2>&1 || die "docker compose 插件不可用"
docker info >/dev/null 2>&1 || die "docker 服务没有运行：systemctl start docker"
if docker ps -a --format '{{.Names}}' | grep -qx pingmon-app; then
  die "这台机器上已经有 pingmon-app 容器。升级请看部署说明.md 的「升级」一节"
fi

say "导入镜像（约 1 分钟）"
for f in "$HERE"/images/*.tar.gz; do gunzip -c "$f" | docker load; done
docker image inspect "pingmon:$VER" postgres:16-alpine >/dev/null || die "镜像导入失败"

say "准备目录 $DIR"
mkdir -p "$DIR/data" "$DIR/pgdata"
cp "$HERE/docker-compose.yml" "$DIR/docker-compose.yml"
echo "$VER" > "$DIR/VERSION"
if [ ! -f "$DIR/.env" ]; then
  PW=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
  printf 'PG_PASSWORD=%s\nPINGMON_PORT=%s\n' "$PW" "$PORT" > "$DIR/.env"
  chmod 600 "$DIR/.env"
else
  sed -i "s/^PINGMON_PORT=.*/PINGMON_PORT=$PORT/" "$DIR/.env"; grep -q '^PINGMON_PORT=' "$DIR/.env" || echo "PINGMON_PORT=$PORT" >> "$DIR/.env"
fi
mkdir -p /etc/systemd/timesyncd.conf.d

# 网页「系统 > 时间同步 > 设为宿主机对时服务器」需要宿主机用 systemd-timesyncd，并装这两个单元
if systemctl list-unit-files systemd-timesyncd.service >/dev/null 2>&1 && systemctl list-unit-files systemd-timesyncd.service | grep -q timesyncd; then
  say "安装对时联动（systemd-timesyncd）"
  cp "$HERE/systemd/pingmon-ntp.path" "$HERE/systemd/pingmon-ntp.service" /etc/systemd/system/
  systemctl daemon-reload
  systemctl enable --now pingmon-ntp.path >/dev/null 2>&1 || true
else
  say "宿主机没有 systemd-timesyncd，跳过对时联动（网页上仍可检测时间偏差）"
fi

say "启动"
cd "$DIR"
docker compose up -d
# 不依赖 curl：用 bash 的 /dev/tcp 发一个 HTTP 请求，看到 "200 OK" 就算启动成功
up() { exec 3<>"/dev/tcp/127.0.0.1/$PORT" || return 1; printf 'GET / HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3; head -1 <&3 | grep -q ' 200'; local r=$?; exec 3>&- 3<&-; return $r; }
ok=0
for i in $(seq 1 60); do
  if up 2>/dev/null; then ok=1; break; fi
  sleep 2
done
[ "$ok" = 1 ] || die "启动后访问不了 http://127.0.0.1:$PORT/ ，看日志：docker logs pingmon-app"

# 确认 Docker 没有往路由表里加网段（会让同网段的内网设备 ping 不通）
DROUTES=$(ip -4 route 2>/dev/null | grep -E "dev (docker0|br-[0-9a-f]+)" || true)
if [ -n "$DROUTES" ]; then
  echo -e "\033[1;33m注意：\033[0mDocker 在路由表里占用了下面的网段，这些网段里的内网设备会 ping 不通："
  echo "$DROUTES"
  echo "（机器上原来就有 Docker 时会这样。处理方法见部署说明.md「Docker 网段」一节）"
fi

IP=$(hostname -I 2>/dev/null | awk '{print $1}')
URL="http://${IP:-本机IP}"; [ "$PORT" = 80 ] || URL="$URL:$PORT"
echo
say "PingMon v$VER 安装完成：$URL （内网域名指向 ${IP:-本机IP} 后也可以用域名访问）"
if [ -f "$DIR/data/initial-admin-password.txt" ]; then
  echo "初始管理员账号："; sed -n '1,2p' "$DIR/data/initial-admin-password.txt"
  echo "登录后请马上在「设置 > 修改我的密码」改密码，然后删除 $DIR/data/initial-admin-password.txt"
fi
echo "接下来请按部署说明.md 的「装好后必做」一节设置断网判断基准、时间同步等。"
