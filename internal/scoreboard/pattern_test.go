package scoreboard

import "testing"

func TestMatchPattern(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"internal/notebook/db*.go", "internal/notebook/db_rows.go", true},
		{"internal/notebook/db*.go", "internal/notebook/sub/db.go", false},
		{"internal/apps/docs/dist/**", "internal/apps/docs/dist/a/b.js", true},
		{"internal/apps/docs/dist/**", "internal/apps/docs/distant.js", false},
		{"docs/**/x.md", "docs/x.md", true},
		{"docs/**/x.md", "docs/a/b/x.md", true},
		{"docs/agent/*.md", "docs/agent/topics/a.md", false},
		{"a.b/c+d", "a.b/c+d", true},
		{"a.b/c", "aXb/c", false},
	} {
		if got := matchPattern(c.pattern, c.name); got != c.want {
			t.Errorf("matchPattern(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}
