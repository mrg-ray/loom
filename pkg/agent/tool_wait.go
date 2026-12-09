package agent

import (
	"context"
	"fmt"

	"github.com/teradata-labs/loom/pkg/shuttle"
	"strings"
	"time"
)

// Only opt-in tool bodies call this after their operation actually starts.
// A constrained model decision cannot dispatch another command or change a grant.
func (a *Agent) toolWaitDecision(s *Session, pc *preparedCall) shuttle.WaitDecision {
	return func(ctx context.Context, elapsed time.Duration) (bool, error) {
		goal := ""
		if s != nil {
			msgs := s.GetMessages()
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].Role == "user" && !IsSystemReminder(msgs[i]) {
					goal = msgs[i].Content
					break
				}
			}
		}
		q, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		r, err := a.currentLLM().Chat(q, []Message{{Role: "system", Content: "Choose the disposition of the one running tool call. Reply with exactly WAIT or KILL. WAIT continues the original call until it finishes or the next wait interval elapses. KILL requests cancellation. Do not relaunch or poll."}, {Role: "user", Content: fmt.Sprintf("Task: %s\n\nStatus: %s is still running after %s. Only the wait interval ended, not the work. Choose based on the task.", goal, pc.call.Name+" "+canonicalJSON(pc.call.Input), elapsed.Round(time.Second))}}, nil)
		if err != nil {
			return false, fmt.Errorf("wait decision: %w", err)
		}
		if r != nil {
			pc.waitCalls++
			addUsage(&pc.waitUsage, r.Usage)
			switch strings.ToUpper(strings.TrimSpace(r.Content)) {
			case "WAIT":
				return false, nil
			case "KILL":
				return true, nil
			}
		}
		return false, fmt.Errorf("invalid wait decision: expected WAIT or KILL")
	}
}

type waitableCallContext struct {
	Context
	values context.Context
}

func (c *waitableCallContext) Value(key any) any { return c.values.Value(key) }
