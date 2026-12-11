package e2elocal

// envfile.go — read the two KEY=VALUE formats this driver consumes.
//
// It reads the GITHUB_ENV / GITHUB_OUTPUT files every step writes into. (The
// operator's credentials are .llz/secrets.env and vars.env, read by envreq like
// every other command that reads them.)
//
// Those step files are the reason this exists at all. On a runner, steps hand values to
// later steps by appending to those files, and ghaout.Append is a NO-OP when the
// variable is unset — so a laptop run that does not provide the files loses every
// handoff silently (cluster_id, OPENBAO_ROOT_TOKEN, HARBOR_URL, LKE_CLUSTER_ID,
// BOOTSTRAP_ERRORS, ...). The driver points each step at fresh files and reads
// them back with this.
//
// GitHub's format has a multi-line form, `NAME<<DELIM` … `DELIM`, which
// tf-encryption-env uses for TF_ENCRYPTION. It is supported for that reason.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

// ParseEnv reads KEY=VALUE lines and GitHub's KEY<<DELIM heredoc form.
//
// Blank lines and lines starting with `#` are skipped. A leading `export ` is
// accepted so a file written for `source` also loads. A value wrapped in one
// matching pair of single or double quotes is unwrapped; nothing else is
// interpreted — no escapes, no ${VAR} expansion — so what the file says is
// what the step receives. Later lines win over earlier ones, matching how a
// runner applies repeated GITHUB_ENV writes.
func ParseEnv(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		raw := sc.Text()
		s := strings.TrimSpace(raw)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		s = strings.TrimPrefix(s, "export ")
		if name, delim, ok := strings.Cut(s, "<<"); ok && validName(name) && !strings.Contains(name, "=") {
			if delim == "" {
				return nil, fmt.Errorf("line %d: %s<< has no delimiter", line, name)
			}
			var body []string
			closed := false
			for sc.Scan() {
				line++
				if sc.Text() == delim {
					closed = true
					break
				}
				body = append(body, sc.Text())
			}
			if !closed {
				return nil, fmt.Errorf("line %d: %s<<%s is never closed", line, name, delim)
			}
			out[name] = strings.Join(body, "\n")
			continue
		}
		name, val, ok := strings.Cut(s, "=")
		if !ok || !validName(name) {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE, got %q", line, raw)
		}
		out[name] = unquote(val)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ReadEnvFile parses path. A missing file is an empty map, not an error: the
// credential file is optional (everything can come from the environment), and
// a step that wrote nothing leaves its handoff files empty or absent.
func ReadEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m, err := ParseEnv(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}
