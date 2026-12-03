package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/server"
	"github.com/LuuKhoaHoc/router-mux/internal/version"
)

func cmdServe(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "serve", strs: []string{"host"}, ints: []string{"port"}}, args)
	if done {
		return rc
	}
	host, port := p.strs["host"], p.ints["port"]
	cfg := config.Load(c.config)
	overridden := host != "" || port != 0
	if overridden {
		sv, _ := cfg.Raw["server"].(map[string]any)
		if sv == nil {
			sv = map[string]any{}
			cfg.Raw["server"] = sv
		}
		if host != "" {
			sv["host"] = host
		}
		if port != 0 {
			sv["port"] = int64(port)
		}
		cfg.Revalidate()
	}
	if len(cfg.Errors) > 0 {
		for _, e := range cfg.Errors {
			fmt.Fprintf(c.err, "error: %s\n", e)
		}
		return 2
	}
	if config.Truthy(cfg.Section("auth")["required"]) && token(cfg) == "" {
		fmt.Fprintln(c.err, "error: no token: run `router-mux init` first")
		return 2
	}
	for _, w := range cfg.Warnings {
		fmt.Fprintf(c.err, "warn: %s\n", w)
	}
	var pinned *config.Config
	if overridden {
		pinned = cfg
	}
	app, err := server.NewApp(pinned, cfg.Path)
	if err != nil {
		fmt.Fprintf(c.err, "error: %v\n", err)
		return 2
	}
	srv, ln, err := server.Listen(app, "", -1)
	if err != nil {
		fmt.Fprintf(c.err, "error: %v\n", err)
		return 1
	}
	_, provs := app.Current()
	names := strings.Join(provs.Names(), ", ")
	if names == "" {
		names = "(none)"
	}
	fmt.Fprintf(c.err, "router-mux %s on http://%s/v1  providers: %s\n", version.Version, ln.Addr(), names)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(c.err, "error: %v\n", err)
			return 1
		}
	case <-sig:
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(sctx) != nil {
			_ = srv.Close()
		}
	}
	return 0
}
