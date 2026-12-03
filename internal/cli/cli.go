// Package cli is the router-mux command line.
package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LuuKhoaHoc/router-mux/internal/version"
)

type ctx struct {
	out, err io.Writer
	config   string
}

func (c *ctx) outf(format string, a ...any) { fmt.Fprintf(c.out, format+"\n", a...) }
func (c *ctx) errf(format string, a ...any) { fmt.Fprintf(c.err, format+"\n", a...) }

// spec describes one subcommand's options, like an argparse subparser.
type spec struct {
	name    string
	bools   []string            // --flag
	strs    []string            // --flag VALUE
	ints    []string            // --flag N
	multi   []string            // --flag VALUE (repeatable)
	choices map[string][]string // allowed values of a string option
	pos     []posArg
}

type posArg struct {
	name     string
	optional bool
	choices  []string
	def      string
}

type parsed struct {
	bools map[string]bool
	strs  map[string]string
	ints  map[string]int
	multi map[string][]string
	pos   []string
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// parse follows argparse closely enough for these commands: --opt VALUE, --opt=VALUE, options anywhere, exit code 2 on misuse.
func (c *ctx) parse(s spec, args []string) (*parsed, int, bool) {
	p := &parsed{bools: map[string]bool{}, strs: map[string]string{}, ints: map[string]int{}, multi: map[string][]string{}}
	usage := func(msg string) (*parsed, int, bool) {
		c.errf("usage: router-mux %s [options]\nrouter-mux %s: error: %s", s.name, s.name, msg)
		return nil, 2, true
	}
	var positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" || a == "--help" {
			c.outf("usage: router-mux %s [options]", s.name)
			return nil, 0, true
		}
		if !strings.HasPrefix(a, "--") || a == "--" {
			positionals = append(positionals, a)
			continue
		}
		name, val, hasVal := strings.Cut(a[2:], "=")
		switch {
		case has(s.bools, name):
			if hasVal {
				return usage("argument --" + name + ": ignored explicit argument " + strconv.Quote(val))
			}
			p.bools[name] = true
		case has(s.strs, name) || has(s.ints, name) || has(s.multi, name):
			if !hasVal {
				if i+1 >= len(args) {
					return usage("argument --" + name + ": expected one argument")
				}
				i++
				val = args[i]
			}
			if ch, ok := s.choices[name]; ok && !has(ch, val) {
				return usage(fmt.Sprintf("argument --%s: invalid choice: '%s' (choose from %s)", name, val, quoteList(ch)))
			}
			switch {
			case has(s.ints, name):
				n, err := strconv.Atoi(val)
				if err != nil {
					return usage(fmt.Sprintf("argument --%s: invalid int value: '%s'", name, val))
				}
				p.ints[name] = n
			case has(s.multi, name):
				p.multi[name] = append(p.multi[name], val)
			default:
				p.strs[name] = val
			}
		default:
			return usage("unrecognized arguments: " + a)
		}
	}
	if len(positionals) > len(s.pos) {
		return usage("unrecognized arguments: " + strings.Join(positionals[len(s.pos):], " "))
	}
	for i, pa := range s.pos {
		v := pa.def
		if i < len(positionals) {
			v = positionals[i]
		} else if !pa.optional {
			return usage("the following arguments are required: " + pa.name)
		}
		if len(pa.choices) > 0 && (i < len(positionals) || pa.def != "") && !has(pa.choices, v) {
			return usage(fmt.Sprintf("argument %s: invalid choice: '%s' (choose from %s)", pa.name, v, quoteList(pa.choices)))
		}
		p.pos = append(p.pos, v)
	}
	return p, 0, false
}

func quoteList(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = "'" + s + "'"
	}
	return strings.Join(q, ", ")
}

// padR / padL pad by rune count like Python's format specs.
func padR(s string, n int) string {
	if k := utf8.RuneCountInString(s); k < n {
		return s + strings.Repeat(" ", n-k)
	}
	return s
}

func padL(s string, n int) string {
	if k := utf8.RuneCountInString(s); k < n {
		return strings.Repeat(" ", n-k) + s
	}
	return s
}

const usageText = `usage: router-mux [-h] [--version] [--config CONFIG] <command> ...

One local endpoint (OpenAI + Anthropic compatible) in front of many AI providers.

commands:
  init        create config and token
  token       print the token clients use as API key
  serve       run the server
  doctor      check config, token, keys and the running mux
  providers   list configured providers
  models      list models through the running mux
  discover    find providers configured in other tools, env vars and local servers
  link        plug the mux into a tool (dry run unless --apply)
  unlink      remove what link added (dry run unless --apply)
  effort      show or set the reasoning effort (live, no restart)
  fast        show or switch fast mode (live, no restart)
  stats       request statistics from the ledger
  service     install/remove a background service (systemd user unit or launchd agent)
`

var commands = map[string]func(*ctx, []string) int{}

func init() {
	commands["init"] = cmdInit
	commands["token"] = cmdToken
	commands["serve"] = cmdServe
	commands["doctor"] = cmdDoctor
	commands["providers"] = cmdProviders
	commands["models"] = cmdModels
	commands["discover"] = cmdDiscover
	commands["link"] = func(c *ctx, a []string) int { return cmdLink(c, a, false) }
	commands["unlink"] = func(c *ctx, a []string) int { return cmdLink(c, a, true) }
	commands["effort"] = cmdEffort
	commands["fast"] = cmdFast
	commands["stats"] = cmdStats
	commands["service"] = cmdService
}

// Run executes one command line and returns the exit code.
func Run(args []string, stdout, stderr io.Writer) (rc int) {
	c := &ctx{out: stdout, err: stderr}
	for len(args) > 0 {
		a := args[0]
		switch {
		case a == "--version":
			c.outf("router-mux %s", version.Version)
			return 0
		case a == "-h" || a == "--help":
			fmt.Fprint(stdout, usageText)
			return 0
		case a == "--config":
			if len(args) < 2 {
				c.errf("router-mux: error: argument --config: expected one argument")
				return 2
			}
			c.config, args = args[1], args[2:]
			continue
		case strings.HasPrefix(a, "--config="):
			c.config, args = a[len("--config="):], args[1:]
			continue
		}
		break
	}
	if len(args) == 0 {
		c.errf("router-mux: error: the following arguments are required: cmd")
		return 2
	}
	h, ok := commands[args[0]]
	if !ok {
		names := make([]string, 0, len(commands))
		for _, n := range []string{"init", "token", "serve", "doctor", "providers", "models", "discover", "link", "unlink", "effort", "fast", "stats", "service"} {
			names = append(names, n)
		}
		c.errf("router-mux: error: argument cmd: invalid choice: '%s' (choose from %s)", args[0], quoteList(names))
		return 2
	}
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(exitCode); ok {
				rc = int(e)
				return
			}
			panic(r)
		}
	}()
	return h(c, args[1:])
}

type exitCode int

var _ = os.Stdout
