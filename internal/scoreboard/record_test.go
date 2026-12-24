package scoreboard

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// recordedModule holds a test of every outcome.
var recordedModule = map[string]string{
	"go.mod": "module example.test/app\n\ngo 1.27\n",
	"a/a_test.go": `package a

import (
	"fmt"
	"testing"
)

func TestPass(t *testing.T) { fmt.Println("noise"); t.Log("quiet") }
func TestSub(t *testing.T) {
	t.Run("one two", func(t *testing.T) {})
	t.Run("skips", func(t *testing.T) { t.Skip("no browser") })
}
func TestFail(t *testing.T) {
	t.Run("good", func(t *testing.T) { t.Log("hidden") })
	t.Run("bad", func(t *testing.T) { t.Error("broken") })
}
`,
	"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestQuiet(t *testing.T) { t.Log(\"unseen\") }\n",
	"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestDoesNotBuild(t *testing.T) { undefined() }\n",
	"d/d_test.go": "package d\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestExit(t *testing.T) { t.Run(\"in\", func(t *testing.T) { os.Exit(3) }) }\n",
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		name = filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// goTestJSON is the real output of go test -json in a module.
func goTestJSON(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("go", append([]string{"test", "-json", "-count=1"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "GOPROXY=off")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output() // fails on purpose in most cases
	if len(out) == 0 {
		t.Fatalf("go test: %v\n%s", err, stderr.String())
	}
	return out
}

var timesRE = regexp.MustCompile(`\d+\.\d+s`)

func TestRecord(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, recordedModule)
	in := goTestJSON(t, dir, "-p=1", "./...")
	in = append([]byte("not JSON\n"), in...)

	wantResults := []string{
		`{"package":"example.test/app/a","test":"TestFail","result":"fail"}`,
		`{"package":"example.test/app/a","test":"TestFail/bad","result":"fail"}`,
		`{"package":"example.test/app/a","test":"TestFail/good","result":"pass"}`,
		`{"package":"example.test/app/a","test":"TestPass","result":"pass"}`,
		`{"package":"example.test/app/a","test":"TestSub","result":"pass"}`,
		`{"package":"example.test/app/a","test":"TestSub/one_two","result":"pass"}`,
		`{"package":"example.test/app/a","test":"TestSub/skips","result":"skip"}`,
		`{"package":"example.test/app/b","test":"TestQuiet","result":"pass"}`,
		`{"package":"example.test/app/d","test":"TestExit","result":"unfinished"}`,
		`{"package":"example.test/app/d","test":"TestExit/in","result":"unfinished"}`,
	}
	for _, c := range []struct {
		verbose  bool
		has, not []string
	}{
		{
			verbose: false,
			has: []string{
				"not JSON\n",
				"undefined: undefined\n",
				"    a_test.go:15: broken\n--- FAIL: TestFail/bad (0.00s)\n--- FAIL: TestFail (0.00s)\nFAIL\nFAIL\texample.test/app/a\t0.00s\n",
				"ok  \texample.test/app/b\t0.00s\n",
				"FAIL\texample.test/app/c [build failed]\n",
				"FAIL\texample.test/app/d\t0.00s\n",
			},
			not: []string{"=== RUN", "noise", "quiet", "hidden", "unseen", "--- PASS", "--- SKIP"},
		},
		{
			verbose: true,
			has: []string{
				"=== RUN   TestPass\nnoise\n    a_test.go:8: quiet\n--- PASS: TestPass (0.00s)\n",
				"    a_test.go:11: no browser\n--- SKIP: TestSub/skips (0.00s)\n",
				"    a_test.go:15: broken\n",
				"    b_test.go:5: unseen\n",
				"PASS\nok  \texample.test/app/b\t0.00s\n",
			},
		},
	} {
		var out, results bytes.Buffer
		if err := Record(bytes.NewReader(in), &out, &results, c.verbose); err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSuffix(results.String(), "\n"), "\n")
		slices.Sort(got)
		if !slices.Equal(got, wantResults) {
			t.Errorf("verbose %v: results:\n%s\nwant:\n%s", c.verbose, strings.Join(got, "\n"), strings.Join(wantResults, "\n"))
		}
		printed := timesRE.ReplaceAllString(out.String(), "0.00s")
		for _, want := range c.has {
			if !strings.Contains(printed, want) {
				t.Errorf("verbose %v: the output does not hold %q:\n%s", c.verbose, want, printed)
			}
		}
		for _, not := range c.not {
			if strings.Contains(printed, not) {
				t.Errorf("verbose %v: the output holds %q:\n%s", c.verbose, not, printed)
			}
		}
	}
}

// TestRecordKeepsPackagesApart checks that the lines of packages that run at
// the same time are not mixed.
func TestRecordKeepsPackagesApart(t *testing.T) {
	in := `{"Action":"start","Package":"x/a"}
{"Action":"start","Package":"x/b"}
{"Action":"run","Package":"x/a","Test":"TestA"}
{"Action":"output","Package":"x/a","Test":"TestA","Output":"a1\n"}
{"Action":"run","Package":"x/b","Test":"TestB"}
{"Action":"output","Package":"x/b","Test":"TestB","Output":"b1\n"}
{"Action":"output","Package":"x/a","Test":"TestA","Output":"a2\n"}
{"Action":"pass","Package":"x/b","Test":"TestB"}
{"Action":"output","Package":"x/b","Output":"ok  \tx/b\t1s\n"}
{"Action":"pass","Package":"x/b"}
{"Action":"output","Package":"x/a","Test":"TestA","Output":"a3\n"}
`
	var out, results bytes.Buffer
	if err := Record(strings.NewReader(in), &out, &results, true); err != nil {
		t.Fatal(err)
	}
	if want := "a1\na2\na3\nb1\nok  \tx/b\t1s\n"; out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
	}
	// The input ends before package a does, as when the job is stopped.
	want := `{"package":"x/b","test":"TestB","result":"pass"}
{"package":"x/a","test":"TestA","result":"unfinished"}
`
	if results.String() != want {
		t.Errorf("results %q, want %q", results.String(), want)
	}
}
