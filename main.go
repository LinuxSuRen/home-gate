package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/linuxsuren/home-gate/internal/httpserver"
	"github.com/linuxsuren/home-gate/internal/relay"
	"github.com/linuxsuren/home-gate/internal/service"
	"github.com/linuxsuren/home-gate/internal/store"
	"github.com/linuxsuren/home-gate/internal/token"
	"github.com/linuxsuren/home-gate/internal/version"
)

func main() {
	// 子命令必须在 flag.Parse 之前分流，否则 install-service 的启动参数会被误解析。
	if len(os.Args) > 1 && (os.Args[1] == "install-service" || os.Args[1] == "install") {
		if err := service.InstallFromArgs(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "安装服务失败:", err)
			os.Exit(1)
		}
		return
	}

	addr := flag.String("addr", ":8080", "监听地址")
	dataDir := flag.String("data", "./data", "数据目录（SQLite）")
	issuer := flag.String("issuer", "", "主 issuer / 外部可达基础地址（如 http://115.190.122.223:7990），默认按请求 Host 推断")
	issuerAliases := flag.String("issuer-aliases", "", "额外允许的 issuer 地址（逗号分隔），按请求 Host 命中，如 http://raspberrypi.local")
	role := flag.String("role", "portal", "运行角色：portal（门户+可选隧道 agent）/ relay（公网网关）")
	relayURL := flag.String("relay-url", "", "relay 的 WebSocket 地址；非空时启用出站隧道 agent，如 wss://relay.example.com/_gate/tunnel")
	registerToken := flag.String("register-token", "", "隧道注册令牌（relay 与 agent 必须一致）")
	agentID := flag.String("agent-id", "home-gate", "隧道 agent 标识")
	allowedHosts := flag.String("allowed-hosts", "", "relay 允许注册的域名（逗号分隔）；留空表示不限制")
	extraAddrs := flag.String("extra-addrs", "", "relay 额外监听地址（逗号分隔），如 :7991,:7992")
	certFile := flag.String("cert", "", "relay TLS 证书 PEM（与 -key 同时提供时启用 HTTPS）")
	keyFile := flag.String("key", "", "relay TLS 私钥 PEM")
	showVersion := flag.Bool("version", false, "打印版本并退出")
	// 自更新回滚看门狗（由旧版进程在升级重启前拉起，正常部署无需关心）
	watchAddr := flag.String("upgrade-watch-addr", "", "内部参数：看门狗探测新进程健康的地址")
	watchExe := flag.String("upgrade-watch-exe", "", "内部参数：看门狗负责回滚的可执行文件")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.Version)
		return
	}

	if *role == "relay" {
		if *registerToken == "" {
			log.Fatal("relay 模式必须指定 -register-token")
		}
		if (*certFile == "") != (*keyFile == "") {
			log.Fatal("-cert 与 -key 必须同时提供")
		}
		addrs := splitNonEmpty(*addr)
		for _, a := range splitNonEmpty(*extraAddrs) {
			if a != *addr {
				addrs = append(addrs, a)
			}
		}
		rs := relay.NewServer(*registerToken, splitNonEmpty(*allowedHosts))
		log.Printf("home-gate %s relay 启动: %v（允许域名: %s）", version.Version, addrs, *allowedHosts)
		log.Fatal(rs.ListenAndServe(addrs, *certFile, *keyFile))
	}
	if *role != "portal" {
		log.Fatalf("未知运行角色: %s（仅支持 portal / relay）", *role)
	}

	if *watchAddr != "" {
		// 原服务启动参数经环境变量透传（\x00 分隔），回滚时按原参数拉起旧版
		var origArgs []string
		if env := os.Getenv("GATE_UPGRADE_ARGS"); env != "" {
			origArgs = strings.Split(env, "\x00")
		}
		httpserver.RunUpgradeWatchdog(*watchAddr, *watchExe, origArgs)
		return
	}

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	db, err := store.Open(filepath.Join(*dataDir, "gate.db"))
	if err != nil {
		log.Fatalf("初始化数据库失败: %v", err)
	}
	tm, err := token.NewManager(db.DB)
	if err != nil {
		log.Fatalf("初始化签名密钥失败: %v", err)
	}

	srv := httpserver.New(db, tm, *issuer, version.Version, splitNonEmpty(*issuerAliases)...)

	if *relayURL != "" {
		if *registerToken == "" {
			log.Fatal("启用 -relay-url 时必须指定 -register-token")
		}
		if *issuer == "" {
			log.Printf("警告: 隧道模式建议显式设置 -issuer 为对外门户地址（如 https://gate.example.com），否则 OIDC 发现端点可能返回内网地址")
		}
		a := relay.NewAgent(*relayURL, *registerToken, *agentID, srv.Handler(), &routeProvider{db: db})
		go func() {
			if err := a.Run(context.Background()); err != nil {
				log.Printf("relay agent 退出: %v", err)
			}
		}()
	}

	addrShown := *addr
	if addrShown == "" || addrShown[0] == ':' {
		addrShown = "localhost" + addrShown
	}
	httpsEnabled := db.GetSetting("https_enabled") == "true"
	httpsPort := db.GetSettingInt("https_port", 8443)
	httpsAddr := fmt.Sprintf(":%d", httpsPort)
	if httpsEnabled {
		if portOf(*addr) == httpsPort {
			log.Fatalf("HTTPS 端口 %d 不能与 HTTP 监听端口相同", httpsPort)
		}
		certFile, keyFile, err := httpserver.EnsureSelfSignedCert(
			filepath.Join(*dataDir, "tls"),
			append([]string{*issuer}, splitNonEmpty(*issuerAliases)...)...)
		if err != nil {
			log.Fatalf("生成自签名证书失败: %v", err)
		}
		log.Printf("home-gate %s 启动: https://localhost:%d (%s)", version.Version, httpsPort, certFile)
		log.Printf("HTTP → HTTPS 跳转: http://%s", addrShown)
		if os.Getenv("GATE_RESTART") == "1" {
			waitForPortFree(*addr)
			waitForPortFree(httpsAddr)
		}
		go func() {
			log.Fatal(http.ListenAndServe(*addr, httpserver.HTTPSRedirectHandler(httpsPort)))
		}()
		log.Fatal(http.ListenAndServeTLS(httpsAddr, certFile, keyFile, srv.Handler()))
		return
	}
	if os.Getenv("GATE_RESTART") == "1" {
		waitForPortFree(*addr) // 自更新重启：等旧进程释放端口
	}
	log.Printf("home-gate %s 启动: http://%s", version.Version, addrShown)
	log.Fatal(http.ListenAndServe(*addr, srv.Handler()))
}

func portOf(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		// 支持 ":8443" 这种没有主机部分的写法
		if strings.HasPrefix(addr, ":") {
			port = strings.TrimPrefix(addr, ":")
		} else {
			return 0
		}
	}
	n, _ := strconv.Atoi(port)
	return n
}

// splitNonEmpty 按逗号切分并忽略空项，避免空 flag 产生一个空元素。
func splitNonEmpty(s string) []string {
	out := []string{}
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// routeProvider 从 SQLite 读取启用的代理路由，供隧道 agent 注册与心跳同步。
type routeProvider struct {
	db *store.DB
}

func (p *routeProvider) Routes() []relay.RouteDecl {
	routes, err := p.db.ListActiveProxyRoutes()
	if err != nil {
		log.Printf("加载代理路由失败: %v", err)
		return nil
	}
	out := make([]relay.RouteDecl, 0, len(routes))
	for _, rt := range routes {
		out = append(out, relay.RouteDecl{
			Host: rt.Host, Path: rt.Path, Target: rt.Target, Remark: rt.Remark,
		})
	}
	return out
}

// waitForPortFree 轮询直至地址不可达（旧进程已退出），每次约 0.6 秒，最多约 30 秒。
func waitForPortFree(addr string) {
	target := addr
	if strings.HasPrefix(target, ":") {
		target = "localhost" + target
	}
	log.Printf("自更新重启：等待旧进程释放端口 %s…", target)
	for i := 0; i < 50; i++ {
		conn, err := net.DialTimeout("tcp", target, 300*time.Millisecond)
		if err != nil {
			return // 端口已释放
		}
		conn.Close()
		time.Sleep(300 * time.Millisecond)
	}
	log.Println("等待端口释放超时，继续尝试启动…")
}
