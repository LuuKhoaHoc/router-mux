// Package secrets resolves secret references: config files hold pointers to a secret, never the value.
//
//	env:NAME            environment variable
//	file:/path          whole file, trimmed
//	key:/path#a.b.c     one value inside a JSON/JSONC/TOML/YAML file (how discovery points at another tool's key)
//	cmd:program arg...  stdout of a command, run without a shell (password managers, secret-tool, pass)
//	anything else       a literal value (works, but `router-mux doctor` warns about it)
//
// Resolution happens per request, so a rotated key is picked up without a restart. Values are never logged.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/fileformats"
	"github.com/LuuKhoaHoc/router-mux/internal/paths"
)

var ref = regexp.MustCompile(`(?s)^(env|file|key|cmd):(.*)$`)

type pattern struct {
	label string
	rx    *regexp.Regexp
}

// patterns are token shapes that must never leave the machine inside a prompt (outbound filter and secret scan).
var patterns = []pattern{
	{"openai", regexp.MustCompile(`sk-(?:proj-|svcacct-|ant-)?[A-Za-z0-9_\-]{20,}`)},
	{"github", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`)},
	{"gitlab", regexp.MustCompile(`glpat-[A-Za-z0-9_\-]{15,}`)},
	{"aws-access-key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"slack", regexp.MustCompile(`xox[abprs]-[A-Za-z0-9\-]{10,}`)},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`)},
	{"private-key", regexp.MustCompile(`-----BEGIN (?:[A-Z]+ )?PRIVATE KEY-----`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}`)},
}

// Error is a failed resolution; its text never contains the secret.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Literal is a secret value that must be redacted under a label.
type Literal struct{ Label, Value string }

func IsRef(s string) bool { return ref.MatchString(s) }

// ToolEnv is the environment for helper commands: a systemd/launchd service has a short PATH, so the usual
// per-user bin dirs are appended.
func ToolEnv() []string {
	h, _ := os.UserHomeDir()
	extra := []string{h + "/.local/bin", h + "/.cargo/bin", h + "/.bun/bin", h + "/go/bin", "/usr/local/bin", "/opt/homebrew/bin"}
	cur := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))
	have := map[string]bool{}
	for _, c := range cur {
		have[c] = true
	}
	for _, d := range extra {
		if !have[d] {
			cur = append(cur, d)
		}
	}
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	return append(env, "PATH="+strings.Join(cur, string(os.PathListSeparator)))
}

// LookPath finds an executable on the extended PATH.
func LookPath(name string) string {
	if strings.ContainsRune(name, '/') {
		return name
	}
	for _, kv := range ToolEnv() {
		if strings.HasPrefix(kv, "PATH=") {
			for _, d := range strings.Split(kv[5:], string(os.PathListSeparator)) {
				p := d + "/" + name
				if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
					return p
				}
			}
		}
	}
	return ""
}

// Split is a POSIX-shell-like word splitter (Python's shlex.split): quotes and backslashes, no expansion.
func Split(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in, started := byte(0), false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case in == '\'':
			if c == '\'' {
				in = 0
			} else {
				cur.WriteByte(c)
			}
		case in == '"':
			switch {
			case c == '"':
				in = 0
			case c == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0:
				i++
				cur.WriteByte(s[i])
			default:
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			in, started = c, true
		case c == '\\':
			if i+1 >= len(s) {
				return nil, errors.New("No escaped character")
			}
			i++
			cur.WriteByte(s[i])
			started = true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if started || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteByte(c)
		}
	}
	if in != 0 {
		return nil, errors.New("No closing quotation")
	}
	if started || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out, nil
}

// Resolve returns the secret a reference points to. The error never includes the value.
func Resolve(r string, required bool) (string, error) {
	if r == "" {
		if required {
			return "", &Error{"empty secret reference"}
		}
		return "", nil
	}
	m := ref.FindStringSubmatch(r)
	if m == nil {
		return r, nil
	}
	kind, arg := m[1], m[2]
	var val string
	switch kind {
	case "env":
		val = os.Getenv(strings.TrimSpace(arg))
	case "file":
		b, err := os.ReadFile(paths.Expand(strings.TrimSpace(arg)))
		if err != nil {
			return "", &Error{"cannot resolve file: reference (OSError)"}
		}
		val = strings.TrimSpace(string(b))
	case "key":
		path, dotted, _ := strings.Cut(arg, "#")
		doc, err := fileformats.LoadAny(paths.Expand(strings.TrimSpace(path)))
		if err != nil {
			return "", &Error{"cannot resolve key: reference (OSError)"}
		}
		v, err := fileformats.Dig(doc, strings.TrimSpace(dotted))
		if err != nil {
			return "", &Error{"cannot resolve key: reference (KeyError)"}
		}
		val, _ = v.(string)
	default:
		argv, err := Split(arg)
		if err != nil || len(argv) == 0 {
			return "", &Error{"cannot resolve cmd: reference (ValueError)"}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		bin := LookPath(argv[0])
		if bin == "" {
			return "", &Error{"cannot resolve cmd: reference (OSError)"}
		}
		cmd := exec.CommandContext(ctx, bin, argv[1:]...)
		cmd.Env = ToolEnv()
		out, err := cmd.Output()
		var ee *exec.ExitError
		switch {
		case err == nil:
			val = strings.TrimSpace(string(out))
		case errors.As(err, &ee):
			val = ""
		default:
			return "", &Error{"cannot resolve cmd: reference (OSError)"}
		}
	}
	if val == "" && required {
		tgt, _, _ := strings.Cut(arg, "#")
		tgt = strings.TrimSpace(tgt)
		if r := []rune(tgt); len(r) > 60 {
			tgt = string(r[:60])
		}
		return "", &Error{fmt.Sprintf("%s: reference resolved to nothing (%s)", kind, tgt)}
	}
	return val, nil
}

// Describe is a safe label for logs and `doctor`: the reference kind and target, or "<literal>".
func Describe(r string) string {
	m := ref.FindStringSubmatch(r)
	if m == nil {
		return "<literal>"
	}
	tgt, _, _ := strings.Cut(m[2], "#")
	tgt = strings.TrimSpace(tgt)
	if rs := []rune(tgt); len(rs) > 60 {
		tgt = string(rs[:60])
	}
	return m[1] + ":" + tgt
}

// Scan names the secret shapes found in text (for audits); it never returns the matches.
func Scan(text string) []string {
	var out []string
	for _, p := range patterns {
		if p.rx.MatchString(text) {
			out = append(out, p.label)
		}
	}
	sort.Strings(out)
	return out
}

// Redact replaces known secret values (and token shapes) with [REDACTED:<label>]; it returns the labels that hit.
func Redact(text string, lits []Literal, withPatterns bool) (string, []string) {
	hit := []string{}
	for _, l := range lits {
		if l.Value != "" && len(l.Value) >= 8 && strings.Contains(text, l.Value) {
			text = strings.ReplaceAll(text, l.Value, "[REDACTED:"+l.Label+"]")
			hit = append(hit, l.Label)
		}
	}
	if withPatterns {
		for _, p := range patterns {
			if p.rx.MatchString(text) {
				text = p.rx.ReplaceAllLiteralString(text, "[REDACTED:"+p.label+"]")
				hit = append(hit, p.label)
			}
		}
	}
	return text, hit
}
