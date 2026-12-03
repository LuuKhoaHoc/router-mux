package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/LuuKhoaHoc/router-mux/internal/paths"
)

const systemdUnit = `[Unit]
Description=router-mux: one local endpoint for many AI providers

[Service]
%sExecStart=%s serve
Restart=always
RestartSec=2
TimeoutStopSec=3
KillMode=mixed

[Install]
WantedBy=default.target
`

const launchdPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>io.github.router-mux</string>
<key>ProgramArguments</key><array><string>%s</string><string>serve</string></array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
</dict></plist>
`

func run(name string, args ...string) { _ = exec.Command(name, args...).Run() }

func cmdService(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "service", multi: []string{"env-file"}, pos: []posArg{{name: "action", choices: []string{"install", "uninstall"}}}}, args)
	if done {
		return rc
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "router-mux"
	}
	home, _ := os.UserHomeDir()
	install := p.pos[0] == "install"
	switch runtime.GOOS {
	case "linux":
		unit := filepath.Join(home, ".config", "systemd", "user", "router-mux.service")
		if install {
			if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
				c.errf("error: %v", err)
				return 1
			}
			// A service does not see your shell profile: provider keys referenced as env:NAME must come from a KEY=value file.
			files := []string{}
			for _, f := range p.multi["env-file"] {
				files = append(files, paths.Expand(f))
			}
			files = append(files, filepath.Join(paths.ConfigDir(), "env"))
			env := ""
			for _, f := range files {
				env += "EnvironmentFile=-" + f + "\n" // "-": a missing file is fine
			}
			if h := os.Getenv("ROUTER_MUX_HOME"); h != "" { // a relocated config dir must reach the service too
				env += "Environment=ROUTER_MUX_HOME=" + h + "\n"
			}
			if err := os.WriteFile(unit, []byte(strings.Replace(strings.Replace(systemdUnit, "%s", env, 1), "%s", exe, 1)), 0o644); err != nil {
				c.errf("error: %v", err)
				return 1
			}
			run("systemctl", "--user", "daemon-reload")
			run("systemctl", "--user", "enable", "--now", "router-mux")
			c.outf("installed %s and started it. logs: journalctl --user -u router-mux", unit)
		} else {
			run("systemctl", "--user", "disable", "--now", "router-mux")
			_ = os.Remove(unit)
			c.outf("removed the user service")
		}
	case "darwin":
		plist := filepath.Join(home, "Library", "LaunchAgents", "io.github.router-mux.plist")
		if install {
			_ = os.MkdirAll(filepath.Dir(plist), 0o755)
			if err := os.WriteFile(plist, []byte(strings.Replace(launchdPlist, "%s", exe, 1)), 0o644); err != nil {
				c.errf("error: %v", err)
				return 1
			}
			run("launchctl", "load", "-w", plist)
			c.outf("installed %s", plist)
		} else {
			run("launchctl", "unload", "-w", plist)
			_ = os.Remove(plist)
			c.outf("removed the launch agent")
		}
	default:
		c.outf("no service helper for this OS: run `router-mux serve` from Task Scheduler / your own supervisor")
	}
	return 0
}
