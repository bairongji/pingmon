# PingMon

网页版主机 / 网络监控（自研，Go + Vue 3 + PostgreSQL），照 KS-Soft Advanced Host Monitor 的使用习惯做，主要给**纯内网**环境用。

## 功能（v1.2.0）

- **监控**：ICMP / TCP / HTTP，文件夹分层，设置可继承，暂停、维护窗口
- **看板**：状态墙（支持大屏）、状态日志、告警记录、在线率报表、宿主机 CPU / 内存 / 硬盘 / 带宽
- **告警**：同文件夹合并、大面积掉线合并、限速汇总；Webhook（通用 / 企业微信 / 钉钉 / 飞书，失败重试 3 次；内网可经外联代理 / egress-gw 发出）、浏览器弹窗和声音
- **断网识别**：监控机自己断网时不乱报（「设置 > 告警通道 > 断网判断基准」填内网地址后开启）
- **其他**：管理员 / 只读两种账号、登录限流；配置备份恢复（每天 03:00 自动备份）；NTP 时间检测与宿主机对时联动；CSV 导入导出（导入可按目标给已有监控点补录资产标签号等，v1.1.0）

## 下载安装（内网离线）

从发行版下载最新版完整离线包：

- **GitHub**：[releases](https://github.com/bairongji/pingmon/releases/latest)，单个文件 `pingmon-offline-v<版本>.tar.gz`，直接下载
- **gitee**：[发行版](https://gitee.com/laobai1990/pingmon/releases)，单个附件限 100MB，切成了 `.part` 分块，先合并：`cat pingmon-offline-v1.2.0.tar.gz.part* > pingmon-offline-v1.2.0.tar.gz`

```bash
sha256sum pingmon-offline-v1.2.0.tar.gz        # 和发行版页面上的值对一下
tar xzf pingmon-offline-v1.2.0.tar.gz && cd pingmon-offline-v1.2.0
sudo ./install.sh                                # 默认 80 端口；--port 8088 换端口
```

- 包里自带 Docker 27.5.1 静态版和全部镜像，**什么都没装、不能上外网的 x86_64 Linux 也能直接装**
- 两个容器都用主机网络，不建 docker0 网桥，不占用 172.x / 192.168.x 网段
- **已经装了旧版**的机器不要重装，下载 `pingmon-upgrade-v<版本>.tar.gz`（只有程序镜像，不到 10 MB），解开后 `sudo ./upgrade.sh`，数据保留，详见包里的「升级说明.md」
- 装完屏幕显示网址和初始管理员密码；装好后必做的设置、升级、备份见 [部署说明.md](部署说明.md)

## 仓库结构

| 路径 | 内容 |
|---|---|
| `src/` | 源码：`main.go` 启动，`engine.go` 调度/状态判定，`probe.go` 探测，`alert.go` 告警，`api.go` 接口，`web/` 前端（Vue 3 全局版，无构建步骤） |
| `src/源码说明.md` | 架构、权限与数据流（审计用）、每次改动记录 |
| `src/版本记录.md` | 版本更新记录 |
| `install.sh`、`docker-compose.yml`、`systemd/`、`部署说明.md` | 离线安装包里的文件 |
| `upgrade.sh`、`deploy/升级说明.md` | 升级包里的文件（已装机器升级用） |
| `deploy/build.sh` | 打离线安装包和升级包 |

## 发新版

1. 改代码；`src/version.go` 的 `Version` 升一档（修 bug +0.0.1，加功能 +0.1.0），`src/版本记录.md` 最上面记一条。**版本号不复用。**
2. 在能联网、有 docker 的 x86_64 机器上：`deploy/build.sh` → `dist/pingmon-offline-v<版本>.tar.gz`（全新安装）和 `dist/pingmon-upgrade-v<版本>.tar.gz`（升级）
3. 换端口和目录实测安装一遍、从上一版用升级包升级一遍，再挂发行版：GitHub 直接传整个文件；gitee 按 70MB 切块：`split -b 70M -d -a 2 包.tar.gz 包.tar.gz.part`

构建机连不上 Docker Hub 时，先在别处 pull `golang:1.23.4-alpine`、`alpine:3.20`、`postgres:16-alpine` 再 `docker save | docker load` 过去。

## 历史

2026-11 由用户和 hark 开发、Claude 参与审查调优；v1.0.0（2026-11-09）为内网首发版。原开发机清理后，源码于 2026-12-01 从 v1.0.0 离线包恢复入库。
