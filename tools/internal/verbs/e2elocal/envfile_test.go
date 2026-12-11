package e2elocal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEnvPlainHeredocQuotesAndComments(t *testing.T) {
	in := strings.Join([]string{
		"# a comment",
		"",
		"A=1",
		"export B=two words",
		`C="quoted"`,
		"D='single'",
		"E=",
		"TF_ENCRYPTION<<EOF_X",
		`key_provider "pbkdf2" "llz" {`,
		"  passphrase = \"p=q\"",
		"}",
		"EOF_X",
		"A=overridden",
	}, "\n")
	got, err := ParseEnv(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"A": "overridden", "B": "two words", "C": "quoted", "D": "single", "E": "",
		"TF_ENCRYPTION": "key_provider \"pbkdf2\" \"llz\" {\n  passphrase = \"p=q\"\n}",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d keys %v, want %d", len(got), got, len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

// A value may itself contain "<<" (a heredoc in a shell snippet, say). Only a
// bare NAME<<DELIM line is the multi-line form.
func TestParseEnvValueContainingDoubleAngleIsPlain(t *testing.T) {
	got, err := ParseEnv(strings.NewReader("CMD=cat <<EOF\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got["CMD"] != "cat <<EOF" {
		t.Fatalf("CMD = %q", got["CMD"])
	}
}

func TestParseEnvRejectsMalformed(t *testing.T) {
	for name, in := range map[string]string{
		"no equals":       "JUSTAWORD\n",
		"bad name":        "1ABC=x\n",
		"dash in name":    "A-B=x\n",
		"unclosed":        "X<<EOF\nbody\n",
		"empty delimiter": "X<<\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseEnv(strings.NewReader(in)); err == nil {
				t.Fatalf("accepted %q", in)
			}
		})
	}
}

func TestReadEnvFileMissingIsEmpty(t *testing.T) {
	m, err := ReadEnvFile(filepath.Join(t.TempDir(), "nope.env"))
	if err != nil || len(m) != 0 {
		t.Fatalf("got %v, %v", m, err)
	}
}

func TestReadEnvFileNamesThePathOnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.env")
	if err := os.WriteFile(p, []byte("nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ReadEnvFile(p)
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("err = %v, want it to name %s", err, p)
	}
}
