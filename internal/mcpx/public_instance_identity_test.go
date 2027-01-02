package mcpx

import (
	"fmt"
	"testing"
)

func TestPublicInstanceOffBaseline(t *testing.T) {
	stubHostAddrs(t)
	for _, ap := range []bool{false, true} {
		t.Run(fmt.Sprintf("autopilot=%v", ap), func(t *testing.T) {
			e := newEnv(t)
			id := pendingDelete(t, e, "mode-identity")
			if ap {
				setAutopilot(t, e, "")
			}
			before := agentSurface(t, e, id)
			publicInstanceOn(t, e)
			public := agentSurface(t, e, id)
			for _, key := range []string{"instructions", "tools/list"} {
				if public[key] == before[key] {
					t.Fatalf("public mode did not change %s", key)
				}
			}
			if _, err := e.svc.SetPublicInstance(t.Context(), false, "", "test"); err != nil {
				t.Fatal(err)
			}
			after := agentSurface(t, e, id)
			if len(after) != len(before) {
				t.Fatalf("public mode changed the number of responses from %d to %d", len(before), len(after))
			}
			for key, want := range before {
				if got, ok := after[key]; !ok || got != want {
					t.Errorf("%s changed after public mode was turned off", key)
				}
			}
		})
	}
}
