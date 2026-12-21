package main

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/httpserver"
	"github.com/nexxus-io/tenon/modules/audit"
	"github.com/nexxus-io/tenon/modules/authorization"
	"github.com/nexxus-io/tenon/modules/dict"
	"github.com/nexxus-io/tenon/modules/identity"
	"github.com/nexxus-io/tenon/modules/navigation"
	"github.com/nexxus-io/tenon/modules/organization"
	"github.com/nexxus-io/tenon/starters/nacos"
	"github.com/nexxus-io/tenon/starters/postgres"
	"github.com/nexxus-io/tenon/starters/valkey"
)

func main() {
	ctx := context.Background()

	// 1. Fail-Fast 读取 Nacos 引导配置（不静默回退 127.0.0.1）
	nacosAddrs := splitCSV(os.Getenv("TENON_NACOS_ADDRS"))
	dataID := strings.TrimSpace(os.Getenv("TENON_NACOS_DATA_ID"))
	group := strings.TrimSpace(os.Getenv("TENON_NACOS_GROUP"))

	cfgOpts := []nacos.Option{
		nacos.WithServerAddrs(nacosAddrs...),
		nacos.WithDataID(dataID),
	}
	if group != "" {
		cfgOpts = append(cfgOpts, nacos.WithGroup(group))
	}
	cfgSource, err := nacos.New(nil, cfgOpts...)
	if err != nil {
		log.Fatalf("初始化 Nacos Starter 失败（请设置 TENON_NACOS_ADDRS 与 TENON_NACOS_DATA_ID）: %v", err)
	}
	if err := cfgSource.Start(ctx); err != nil {
		log.Fatalf("拉取 Nacos 配置失败: %v", err)
	}
	defer func() { _ = cfgSource.Stop(context.Background()) }()

	// 2. 显式装配 PostgreSQL 与多实例 Valkey（DB0 鉴权 + DB1 业务缓存）
	pgStarter, err := postgres.New(cfgSource.Sub("postgres.primary"), postgres.WithInstanceName("postgres-primary"))
	if err != nil {
		log.Fatalf("初始化 PostgreSQL Starter 失败: %v", err)
	}
	authValkey, err := valkey.New(cfgSource.Sub("valkey.auth"), valkey.WithInstanceName("valkey-auth"), valkey.WithDB(0))
	if err != nil {
		log.Fatalf("初始化 Valkey DB0 (auth) 失败: %v", err)
	}
	cacheValkey, err := valkey.New(cfgSource.Sub("valkey.cache"), valkey.WithInstanceName("valkey-cache"), valkey.WithDB(1))
	if err != nil {
		log.Fatalf("初始化 Valkey DB1 (cache) 失败: %v", err)
	}

	if err := pgStarter.Start(ctx); err != nil {
		log.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	defer func() { _ = pgStarter.Stop(context.Background()) }()

	if err := authValkey.Start(ctx); err != nil {
		log.Fatalf("连接 Valkey DB0 失败: %v", err)
	}
	defer func() { _ = authValkey.Stop(context.Background()) }()

	if err := cacheValkey.Start(ctx); err != nil {
		log.Fatalf("连接 Valkey DB1 失败: %v", err)
	}
	defer func() { _ = cacheValkey.Stop(context.Background()) }()

	// 3. 创建各领域存储与缓存适配器
	userStore, err := identity.NewPostgresUserStore(pgStarter.Pool())
	if err != nil {
		log.Fatal(err)
	}
	sessionStore, err := identity.NewValkeySessionStore(authValkey.Client(), "tenon:")
	if err != nil {
		log.Fatal(err)
	}
	authzStore, err := authorization.NewPostgresAuthzStore(pgStarter.Pool())
	if err != nil {
		log.Fatal(err)
	}
	authzCache, err := authorization.NewValkeyAuthzCache(authValkey.Client(), "tenon:", 10*time.Minute)
	if err != nil {
		log.Fatal(err)
	}
	orgStore, err := organization.NewPostgresOrgStore(pgStarter.Pool())
	if err != nil {
		log.Fatal(err)
	}
	menuStore, err := navigation.NewPostgresMenuStore(pgStarter.Pool())
	if err != nil {
		log.Fatal(err)
	}
	auditStore, err := audit.NewPostgresAuditStore(pgStarter.Pool())
	if err != nil {
		log.Fatal(err)
	}
	dictStore, err := dict.NewPostgresDictStore(pgStarter.Pool())
	if err != nil {
		log.Fatal(err)
	}
	dictCache, err := dict.NewValkeyDictCache(cacheValkey.Client(), "tenon:", 10*time.Minute)
	if err != nil {
		log.Fatal(err)
	}

	httpAddr := strings.TrimSpace(os.Getenv("TENON_HTTP_ADDR"))
	if httpAddr == "" {
		httpAddr = ":8080"
	}

	// 4. 组合根显式装配全部业务域模块与 HTTP 服务
	bundle, err := BuildApp(AppDeps{
		AppName:        "tenon-minimal-app",
		HTTPServerOpts: []httpserver.Option{httpserver.WithAddr(httpAddr)},
		UserStore:      userStore,
		SessionStore:   sessionStore,
		AuthzStore:     authzStore,
		AuthzCache:     authzCache,
		OrgStore:       orgStore,
		MenuStore:      menuStore,
		AuditStore:     auditStore,
		DictStore:      dictStore,
		DictCache:      dictCache,
	})
	if err != nil {
		log.Fatalf("装配应用失败: %v", err)
	}

	// 注册基础设施健康检查探针
	_ = bundle.App.RegisterHealthCheck("nacos", cfgSource)
	_ = bundle.App.RegisterHealthCheck("postgres-primary", pgStarter)
	_ = bundle.App.RegisterHealthCheck("valkey-auth", authValkey)
	_ = bundle.App.RegisterHealthCheck("valkey-cache", cacheValkey)
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = bundle.Bus.Close(stopCtx)
	}()

	var _ *tenon.App = bundle.App
	if err := bundle.App.Run(ctx); err != nil {
		log.Fatalf("应用退出异常: %v", err)
	}
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
