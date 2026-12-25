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
	"e/e.go":      "package e\n",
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
				"noise\n--- FAIL: TestFail/bad (0.00s)\n    a_test.go:15: broken\n--- FAIL: TestFail (0.00s)\nFAIL\nFAIL\texample.test/app/a\t0.00s\n",
				"ok  \texample.test/app/b\t0.00s\n",
				"FAIL\texample.test/app/c [build failed]\n",
				"FAIL\texample.test/app/d\t0.00s\n",
				"?   \texample.test/app/e\t[no test files]\n",
			},
			not: []string{"=== RUN", "quiet", "hidden", "unseen", "--- PASS", "--- SKIP"},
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

// TestRecordShowsWhatStoppedAPackage uses the recorded output of a test that
// ran out of time and of a data race. go test -json reports both under a test
// that had passed by then.
func TestRecordShowsWhatStoppedAPackage(t *testing.T) {
	for name, c := range map[string]struct{ has, not []string }{
		"timeout": {
			has: []string{
				"panic: test timed out after 3s\n\trunning tests:\n\t\tTestHangs (3s)\n\ngoroutine ",
				"example.test/rec/timeout.TestHangs(",
				"\t/src/timeout/t_test.go:11 +0x",
				"FAIL\texample.test/rec/timeout\t",
			},
			not: []string{"===", "---", "fine"},
		},
		"race": {
			has: []string{
				"==================\nWARNING: DATA RACE\nRead at 0x",
				"  example.test/rec/race.TestRacy.func1()\n      /src/race/r_test.go:15 +0x",
				"Previous write at 0x",
				"--- FAIL: TestRacy (0.05s)\n    testing.go:1865: race detected during execution of test\nFAIL\nFAIL\t",
			},
			not: []string{"=== ", "--- PASS", "fine"},
		},
	} {
		in, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := Record(bytes.NewReader(in), &out, &bytes.Buffer{}, false); err != nil {
			t.Fatal(err)
		}
		for _, want := range c.has {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: the output does not hold %q:\n%s", name, want, out.String())
			}
		}
		for _, not := range c.not {
			if strings.Contains(out.String(), not) {
				t.Errorf("%s: the output holds %q:\n%s", name, not, out.String())
			}
		}
	}
}

// TestRecordNamesTheTestOfEachLine covers tests that run at the same time.
func TestRecordNamesTheTestOfEachLine(t *testing.T) {
	const in = `{"Action":"run","Package":"x/a","Test":"TestA"}
{"Action":"output","Package":"x/a","Test":"TestA","Output":"=== RUN   TestA\n","OutputType":"frame"}
{"Action":"run","Package":"x/a","Test":"TestB"}
{"Action":"output","Package":"x/a","Test":"TestB","Output":"=== RUN   TestB\n","OutputType":"frame"}
{"Action":"run","Package":"x/a","Test":"TestC"}
{"Action":"output","Package":"x/a","Test":"TestC","Output":"=== RUN   TestC\n","OutputType":"frame"}
{"Action":"output","Package":"x/a","Test":"TestA","Output":"    a_test.go:9: got 1\n"}
{"Action":"output","Package":"x/a","Test":"TestB","Output":"    a_test.go:9: got "}
{"Action":"output","Package":"x/a","Test":"TestB","Output":"2\n"}
{"Action":"output","Package":"x/a","Test":"TestC","Output":"    a_test.go:9: got 3\n"}
{"Action":"output","Package":"x/a","Test":"TestC","Output":"        want 4\n"}
{"Action":"output","Package":"x/a","Test":"TestB","Output":"        want 5\n","OutputType":"error-continue"}
{"Action":"output","Package":"x/a","Test":"TestB","Output":"printed\n"}
{"Action":"output","Package":"x/a","Test":"TestC","Output":"--- PASS: TestC (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"x/a","Test":"TestC"}
{"Action":"output","Package":"x/a","Test":"TestB","Output":"--- FAIL: TestB (0.00s)\n","OutputType":"frame"}
{"Action":"fail","Package":"x/a","Test":"TestB"}
{"Action":"output","Package":"x/a","Output":"FAIL\tx/a\t1s\n"}
{"Action":"fail","Package":"x/a"}
`
	for _, c := range []struct {
		verbose bool
		want    string
	}{
		// TestA never ended, so its line stays where it was.
		{false, "    a_test.go:9: got 1\nprinted\n--- FAIL: TestB (0.00s)\n    a_test.go:9: got 2\n        want 5\nFAIL\tx/a\t1s\n"},
		{true, "=== RUN   TestA\n=== RUN   TestB\n=== RUN   TestC\n=== NAME  TestA\n    a_test.go:9: got 1\n=== NAME  TestB\n    a_test.go:9: got 2\n" +
			"=== NAME  TestC\n    a_test.go:9: got 3\n        want 4\n=== NAME  TestB\n        want 5\nprinted\n" +
			"--- PASS: TestC (0.00s)\n--- FAIL: TestB (0.00s)\nFAIL\tx/a\t1s\n"},
	} {
		var out bytes.Buffer
		if err := Record(strings.NewReader(in), &out, &bytes.Buffer{}, c.verbose); err != nil {
			t.Fatal(err)
		}
		if out.String() != c.want {
			t.Errorf("verbose %v: output:\n%s\nwant:\n%s", c.verbose, out.String(), c.want)
		}
	}
}

// TestRecordOfAFailureWithoutItsLine checks that the log of a failed test is
// printed also when go test does not say "--- FAIL".
func TestRecordOfAFailureWithoutItsLine(t *testing.T) {
	const in = `{"Action":"run","Package":"x/a","Test":"TestA"}
{"Action":"output","Package":"x/a","Test":"TestA","Output":"    a_test.go:9: got 1\n"}
{"Action":"fail","Package":"x/a","Test":"TestA"}
{"Action":"output","Package":"x/a","Output":"FAIL\tx/a\t1s\n"}
{"Action":"fail","Package":"x/a"}
`
	var out bytes.Buffer
	if err := Record(strings.NewReader(in), &out, &bytes.Buffer{}, false); err != nil {
		t.Fatal(err)
	}
	if want := "FAIL\tx/a\t1s\n    a_test.go:9: got 1\n"; out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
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
