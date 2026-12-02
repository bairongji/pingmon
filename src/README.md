# PingMon

照 KS-Soft Advanced Host Monitor 习惯做的网页版主机监控。单个 Go 程序（探测 + 告警 + API + 内嵌网页）+ PostgreSQL。

- 代码：main.go（启动）、engine.go（调度/状态判定/写库/实时推送）、probe.go（ICMP 原始套接字批量、TCP、HTTP）、alert.go（按文件夹合并、限速、Webhook、SSE hub）、api.go、csvio.go（导入导出）、auth.go、db.go（表结构）、model.go
- 网页：web/（Vue 3 全局版内嵌，无构建步骤）
- 部署：deploy/（Dockerfile、docker-compose.yml）
- 环境变量：DATABASE_URL、LISTEN(:8088)、DATA_DIR(/data)、ICMP_PPS(5000)、TCP_CONCURRENCY(512)、HTTP_CONCURRENCY(128)

状态判定：成功→正常（回复>慢阈值→慢）；失败→按「重试间隔」快速重试，连续 N 次失败→掉线。
设置继承：根文件夹「全部」= 全局默认；子文件夹/测试为空即继承。
告警：同文件夹的掉线先攒「合并等待窗口」秒，≥ 文件夹合并阈值 → 一条大面积掉线，之后冷却期内新增掉线继续合并；Webhook 按条/分钟限速，超出的并入汇总。
