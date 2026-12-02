package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}

func main() {
	dsn := env("DATABASE_URL", "postgres://pingmon:pingmon@127.0.0.1:15432/pingmon?sslmode=disable")
	dataDir := env("DATA_DIR", "/data")

	if len(os.Args) > 1 && (os.Args[1] == "-v" || os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println("PingMon " + versionString())
		return
	}
	if len(os.Args) > 1 && os.Args[1] != "reset-admin" {
		fmt.Println("PingMon " + versionString() + "\n用法：\n  pingmon                    启动服务（读取 DATABASE_URL、LISTEN、DATA_DIR 等环境变量）\n  pingmon reset-admin [密码]  重置 admin 密码（不填则随机生成）\n  pingmon -v                 显示版本号")
		if a := os.Args[1]; a == "-h" || a == "--help" || a == "help" {
			return
		}
		os.Exit(2)
	}
	if len(os.Args) > 1 && os.Args[1] == "reset-admin" {
		ctx := context.Background()
		db := connectDB(ctx, dsn)
		pw := randomPassword(16)
		if len(os.Args) > 2 {
			pw = os.Args[2]
		}
		if err := setPassword(ctx, db, "admin", pw); err != nil {
			log.Fatal(err)
		}
		db.Exec(ctx, `UPDATE users SET role='admin' WHERE username='admin'`)
		writePwFile(dataDir, pw)
		fmt.Printf("admin 密码已重置为: %s\n", pw)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db := connectDB(ctx, dsn)
	migrate(ctx, db)
	ensureAdmin(ctx, db, dataDir)

	cfg := &ConfigStore{db: db}
	cfg.Load(ctx)
	hub := NewHub()
	eng := NewEngine(db, hub, envInt("ICMP_PPS", 5000), envInt("TCP_CONCURRENCY", 512), envInt("HTTP_CONCURRENCY", 128))
	am := NewAlertMgr(db, eng, hub, cfg)
	eng.alerts = am
	if err := eng.Load(ctx); err != nil {
		log.Fatalf("load: %v", err)
	}
	go eng.Run(ctx)
	go am.Run(ctx)

	static, _ := fs.Sub(webFS, "web")
	api := &API{e: eng, db: db, auth: NewAuth(db), hub: hub, cfg: cfg, alert: am, ntp: &NTPMgr{}}
	go api.ntpLoop(ctx)
	go api.backupLoop(ctx)
	srv := &http.Server{Addr: env("LISTEN", ":8088"), Handler: api.Handler(static), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		srv.Shutdown(sctx)
	}()
	log.Printf("PingMon %s listening on %s", versionString(), srv.Addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // let final flush finish
}
