package runtimeref

import (
	"fmt"
	"strings"
	"testing"
)

// The instructions of a read token replace the approval sentence once, in each mode that a read token gets (Autopilot
// off, public instance on or off), and stay within the size of every server's instructions (rule 41).
func TestReadInstructions(t *testing.T) {
	for _, limit := range []int64{1000, 20 << 20} {
		for _, public := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/public=%t", limit, public), func(t *testing.T) {
				md := ServerInstructions(limit, false, public)
				if n := strings.Count(md, readInstruction.old); n != 1 {
					t.Fatalf("the anchor occurs %d times", n)
				}
				read := ReadInstructions(md)
				if strings.Contains(read, readInstruction.old) || strings.Count(read, readInstruction.new) != 1 || strings.Contains(read, "approval_url") {
					t.Errorf("read instructions:\n%s", read)
				}
				if len(read) > 2300 {
					t.Errorf("read instructions are %d bytes, limit 2300", len(read))
				}
			})
		}
	}
}
