package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordCreatesTheDirectory(t *testing.T) {
	const events = `{"Action":"run","Package":"example.com/a","Test":"TestA"}
{"Action":"output","Package":"example.com/a","Test":"TestA","Output":"--- PASS: TestA (0.00s)\n"}
{"Action":"pass","Package":"example.com/a","Test":"TestA"}
{"Action":"output","Package":"example.com/a","Output":"ok  \texample.com/a\t0.01s\n"}
{"Action":"pass","Package":"example.com/a"}
`
	file := filepath.Join(t.TempDir(), "scoreboard.test.core", "1.jsonl")
	var out, errOut strings.Builder
	if code := run(t.Context(), []string{"record", "-o", file}, strings.NewReader(events), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if want := "ok  \texample.com/a\t0.01s\n"; out.String() != want {
		t.Errorf("printed %q, want %q", out.String(), want)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"package":"example.com/a","test":"TestA","result":"pass"}` + "\n"; string(got) != want {
		t.Errorf("recorded %q, want %q", got, want)
	}
}

// Without the event, or without an answer, nothing is accepted and the file
// says so.
func TestAcceptedWithoutAnEvent(t *testing.T) {
	t.Setenv("GITHUB_EVENT_PATH", filepath.Join(t.TempDir(), "none.json"))
	file := filepath.Join(t.TempDir(), "accepted")
	var out, errOut strings.Builder
	if code := run(t.Context(), []string{"accepted", "-o", file}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "# ") || strings.Count(string(got), "\n") != 1 {
		t.Errorf("wrote %q, want one note", got)
	}
}

func TestExitCodes(t *testing.T) {
	empty := t.TempDir()
	for _, c := range []struct {
		args string
		want int
	}{
		{"", exitError},
		{"score", exitError},
		{"check -unknown", exitError},
		{"check extra", exitError},
		{"record", exitError},
		{"evidence -lanes all .", exitError},
		{"evidence -lanes pr", exitError},
		{"gate -main HEAD", exitError},
		{"measure -all site.pages", exitError},
		{"trial", exitError},
		{"-root " + empty + " check", exitError},
	} {
		var out, errOut strings.Builder
		if got := run(t.Context(), strings.Fields(c.args), strings.NewReader(""), &out, &errOut); got != c.want {
			t.Errorf("scoreboard %s: exit %d, want %d", c.args, got, c.want)
		}
		if errOut.Len() == 0 {
			t.Errorf("scoreboard %s explains nothing", c.args)
		}
	}
}
