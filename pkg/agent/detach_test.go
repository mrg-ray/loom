// Copyright 2026 Teradata
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package agent

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/shuttle"
	"github.com/teradata-labs/loom/pkg/shuttle/builtin"
)

// sleepTool sleeps for d, or until its context is cancelled.
type sleepTool struct {
	name   string
	d      time.Duration
	detach bool
	killed atomic.Bool
	sawDet atomic.Bool
}

func (s *sleepTool) Name() string                     { return s.name }
func (s *sleepTool) Description() string              { return "sleeps" }
func (s *sleepTool) InputSchema() *shuttle.JSONSchema { return shuttle.NewObjectSchema("", nil, nil) }
func (s *sleepTool) Backend() string                  { return "" }
func (s *sleepTool) Execute(ctx context.Context, _ map[string]interface{}) (*shuttle.Result, error) {
	s.sawDet.Store(shuttle.Detached(ctx))
	select {
	case <-time.After(s.d):
		return &shuttle.Result{Success: true, Data: "slept " + s.name}, nil
	case <-ctx.Done():
		s.killed.Store(true)
		return &shuttle.Result{Success: false, Data: "partial", Error: &shuttle.Error{Code: "CANCELLED", Message: "cancelled"}}, nil
	}
}

// detachSleepTool is a sleepTool that opts in. Its limit is the call's
// "limit_ms" parameter, else 100ms.
type detachSleepTool struct{ *sleepTool }

func (detachSleepTool) Limit(in map[string]interface{}) time.Duration {
	if v, ok := in["limit_ms"].(float64); ok {
		return time.Duration(v) * time.Millisecond
	}
	return 100 * time.Millisecond
}

// stepLLM replies with steps in order, each given the advertised tool names;
// a step may block to stand for a model's thinking time.
type stepLLM struct {
	mu    sync.Mutex
	steps []func(tools []string) *llmtypes.LLMResponse
	seen  [][]string
}

func (m *stepLLM) Chat(_ context.Context, _ []llmtypes.Message, tools []shuttle.Tool) (*llmtypes.LLMResponse, error) {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name())
	}
	m.mu.Lock()
	i := len(m.seen)
	m.seen = append(m.seen, names)
	m.mu.Unlock()
	if i >= len(m.steps) {
		return &llmtypes.LLMResponse{Content: "done"}, nil
	}
	return m.steps[i](names), nil
}
func (m *stepLLM) Name() string  { return "step" }
func (m *stepLLM) Model() string { return "step-v1" }

func call(id, name string, in map[string]interface{}) *llmtypes.LLMResponse {
	if in == nil {
		in = map[string]interface{}{}
	}
	return &llmtypes.LLMResponse{ToolCalls: []llmtypes.ToolCall{{ID: id, Name: name, Input: in}}}
}

func handleAct(action string) map[string]interface{} {
	return map[string]interface{}{"id": "r-1", "action": action}
}

func thinking(d time.Duration, r *llmtypes.LLMResponse) func([]string) *llmtypes.LLMResponse {
	return func([]string) *llmtypes.LLMResponse { time.Sleep(d); return r }
}

func detachAgent(t *testing.T, llm *stepLLM, tools ...shuttle.Tool) *Agent {
	t.Helper()
	cfg := DefaultConfig()
	cfg.PatternConfig = DefaultPatternConfig()
	cfg.PatternConfig.UseLLMClassifier = false
	cfg.DetachGrace = 150 * time.Millisecond
	ag := NewAgent(&mockBackend{}, llm, WithConfig(cfg))
	for _, tl := range tools {
		ag.RegisterTool(tl)
	}
	return ag
}

func rowTexts(t *testing.T, ag *Agent, sid string) []string {
	t.Helper()
	var out []string
	for _, m := range toolRows(t, ag, sid) {
		out = append(out, m.Content)
	}
	return out
}

func has(names []string, n string) bool {
	for _, x := range names {
		if x == n {
			return true
		}
	}
	return false
}

func TestDetach_WaitGetsTheResult(t *testing.T) {
	st := &sleepTool{name: "slow", d: 250 * time.Millisecond}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "slow", nil) },
		func([]string) *llmtypes.LLMResponse { return call("c2", runningCallName, handleAct("wait")) },
		func([]string) *llmtypes.LLMResponse { return call("c3", runningCallName, handleAct("wait")) },
	}}
	ag := detachAgent(t, llm, detachSleepTool{st})

	_, err := ag.Chat(context.Background(), "det-wait", "go")
	require.NoError(t, err)

	rows := rowTexts(t, ag, "det-wait")
	require.Len(t, rows, 3)
	assert.Contains(t, rows[0], "Call r-1 (slow) is still running")
	assert.Contains(t, rows[1], "Call r-1 (slow) is still running", "the first wait reaches the limit again")
	assert.Contains(t, rows[2], "slept slow", "the second wait gets the original call's result")
	assert.False(t, st.killed.Load())
	assert.True(t, st.sawDet.Load(), "the tool sees it runs detached")

	assert.False(t, has(llm.seen[0], runningCallName), "not offered before a handle exists")
	assert.True(t, has(llm.seen[1], runningCallName), "offered while the handle is open")
	assert.False(t, has(llm.seen[3], runningCallName), "gone once the call finished")
}

func TestDetach_KillStopsTheCall(t *testing.T) {
	st := &sleepTool{name: "slow", d: 10 * time.Second}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "slow", nil) },
		func([]string) *llmtypes.LLMResponse { return call("c2", runningCallName, handleAct("kill")) },
	}}
	ag := detachAgent(t, llm, detachSleepTool{st})

	start := time.Now()
	_, err := ag.Chat(context.Background(), "det-kill", "go")
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 3*time.Second)

	rows := rowTexts(t, ag, "det-kill")
	require.Len(t, rows, 2)
	assert.Contains(t, rows[1], "Call r-1 (slow) was killed")
	assert.True(t, st.killed.Load(), "the call's context was cancelled")
	assert.Empty(t, ag.handles.open("det-kill"))
}

func TestDetach_UnansweredAtTurnEndStoppedAfterGrace(t *testing.T) {
	st := &sleepTool{name: "slow", d: 10 * time.Second}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "slow", nil) },
		func([]string) *llmtypes.LLMResponse { return &llmtypes.LLMResponse{Content: "finished"} },
	}}
	ag := detachAgent(t, llm, detachSleepTool{st})

	_, err := ag.Chat(context.Background(), "det-end", "go")
	require.NoError(t, err)
	assert.False(t, st.killed.Load(), "still within the grace period")
	assert.Eventually(t, st.killed.Load, 2*time.Second, 10*time.Millisecond, "stopped once the grace period ran out")
	assert.Empty(t, ag.handles.open("det-end"))
}

func TestDetach_ReplyDoingSomethingElseStartsGrace(t *testing.T) {
	st := &sleepTool{name: "slow", d: 10 * time.Second}
	quick := &sleepTool{name: "quick", d: time.Millisecond}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "slow", nil) },
		func([]string) *llmtypes.LLMResponse { return call("c2", "quick", nil) },
		thinking(400*time.Millisecond, call("c3", runningCallName, handleAct("wait"))),
	}}
	ag := detachAgent(t, llm, detachSleepTool{st}, quick)

	_, err := ag.Chat(context.Background(), "det-other", "go")
	require.NoError(t, err)

	rows := rowTexts(t, ag, "det-other")
	require.Len(t, rows, 3)
	assert.Contains(t, rows[2], "NO_RUNNING_CALL", "left unanswered for the grace period, the call was stopped")
	assert.True(t, st.killed.Load())
}

func TestDetach_ThinkingTimeDoesNotCount(t *testing.T) {
	st := &sleepTool{name: "slow", d: 600 * time.Millisecond}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "slow", nil) },
		// Thinks for longer than the grace period, then waits.
		thinking(400*time.Millisecond, call("c2", runningCallName, handleAct("wait"))),
	}}
	ag := detachAgent(t, llm, detachSleepTool{st})

	_, err := ag.Chat(context.Background(), "det-think", "go")
	require.NoError(t, err)

	rows := rowTexts(t, ag, "det-think")
	require.Len(t, rows, 2)
	assert.Contains(t, rows[1], "slept slow")
	assert.False(t, st.killed.Load())
}

func TestDetach_ToolNotOptedInBlocksAsBefore(t *testing.T) {
	st := &sleepTool{name: "plain", d: 300 * time.Millisecond}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "plain", nil) },
	}}
	ag := detachAgent(t, llm, st)

	_, err := ag.Chat(context.Background(), "det-plain", "go")
	require.NoError(t, err)

	rows := rowTexts(t, ag, "det-plain")
	require.Len(t, rows, 1)
	assert.Contains(t, rows[0], "slept plain")
	assert.False(t, st.sawDet.Load())
	for i, seen := range llm.seen {
		assert.False(t, has(seen, runningCallName), fmt.Sprintf("provider call %d", i))
	}
}

func TestDetach_UnknownHandle(t *testing.T) {
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", runningCallName, handleAct("wait")) },
	}}
	ag := detachAgent(t, llm)
	_, err := ag.Chat(context.Background(), "det-none", "go")
	require.NoError(t, err)
	rows := rowTexts(t, ag, "det-none")
	require.Len(t, rows, 1)
	assert.True(t, strings.Contains(rows[0], "no running call r-1"), rows[0])
}

// The clock is the call's own limit: a call that finishes inside it returns
// its result with no handle; a limit of zero leaves the call unsupervised.
func TestDetach_TheClockIsTheCallsOwnLimit(t *testing.T) {
	inside := detachSleepTool{&sleepTool{name: "own", d: 200 * time.Millisecond}}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse {
			return call("c1", "own", map[string]interface{}{"limit_ms": float64(1000)})
		},
	}}
	ag := detachAgent(t, llm, inside)
	_, err := ag.Chat(context.Background(), "det-own", "go")
	require.NoError(t, err)
	rows := rowTexts(t, ag, "det-own")
	require.Len(t, rows, 1)
	assert.Contains(t, rows[0], "slept own", "200ms inside a 1s limit: the result, no handle")
	assert.True(t, inside.sawDet.Load(), "the call ran supervised")

	off := detachSleepTool{&sleepTool{name: "off", d: 200 * time.Millisecond}}
	llm2 := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse {
			return call("c1", "off", map[string]interface{}{"limit_ms": float64(0)})
		},
	}}
	ag2 := detachAgent(t, llm2, off)
	_, err = ag2.Chat(context.Background(), "det-off", "go")
	require.NoError(t, err)
	rows = rowTexts(t, ag2, "det-off")
	require.Len(t, rows, 1)
	assert.Contains(t, rows[0], "slept off")
	assert.False(t, off.sawDet.Load(), "limit zero: not supervised")
}

// Loom's own shell, end to end: at its own timeout_seconds the model gets the
// choice, and a wait brings the command's real result.
func TestDetach_LoomShellWaitsPastItsOwnTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep")
	}
	sh := builtin.NewShellExecuteTool("")
	in := map[string]interface{}{"command": "sleep 2; echo finished", "timeout_seconds": float64(1)}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "shell_execute", in) },
		func([]string) *llmtypes.LLMResponse { return call("c2", runningCallName, handleAct("wait")) },
		func([]string) *llmtypes.LLMResponse { return call("c3", runningCallName, handleAct("wait")) },
	}}
	ag := detachAgent(t, llm, sh)
	_, err := ag.Chat(context.Background(), "det-loomshell", "go")
	require.NoError(t, err)
	rows := rowTexts(t, ag, "det-loomshell")
	require.GreaterOrEqual(t, len(rows), 2)
	assert.Contains(t, rows[0], "Call r-1 (shell_execute) is still running", "at its own 1s limit")
	assert.Contains(t, strings.Join(rows[1:], "\n"), "finished", "the wait brings the real result")
	assert.NotContains(t, strings.Join(rows, "\n"), "TIMEOUT")
}

// The model may wait at most three times: a call still running at the limit of
// the third wait is stopped, and its handle is gone.
func TestDetach_StoppedAfterThreeWaits(t *testing.T) {
	st := &sleepTool{name: "long", d: 5 * time.Second}
	wait := func(id string) func([]string) *llmtypes.LLMResponse {
		return func([]string) *llmtypes.LLMResponse { return call(id, runningCallName, handleAct("wait")) }
	}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "long", nil) },
		wait("c2"), wait("c3"), wait("c4"), wait("c5"),
	}}
	ag := detachAgent(t, llm, detachSleepTool{st})
	_, err := ag.Chat(context.Background(), "det-three", "go")
	require.NoError(t, err)

	rows := rowTexts(t, ag, "det-three")
	require.Len(t, rows, 5)
	assert.Contains(t, rows[0], "3 of 3 waits left")
	assert.Contains(t, rows[1], "2 of 3 waits left")
	assert.Contains(t, rows[2], "1 of 3 waits left")
	assert.Contains(t, rows[3], "was stopped: still running after", "the third wait reaches the limit: stopped")
	assert.Contains(t, rows[3], "3 waits, the most allowed")
	assert.Contains(t, rows[4], "no running call r-1")
	assert.True(t, st.killed.Load(), "the call was cancelled")
}

// Killing Loom's own shell is reported as a kill, not as a timeout.
func TestDetach_LoomShellKillIsNotATimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep")
	}
	sh := builtin.NewShellExecuteTool("")
	in := map[string]interface{}{"command": "sleep 30", "timeout_seconds": float64(1)}
	llm := &stepLLM{steps: []func([]string) *llmtypes.LLMResponse{
		func([]string) *llmtypes.LLMResponse { return call("c1", "shell_execute", in) },
		func([]string) *llmtypes.LLMResponse { return call("c2", runningCallName, handleAct("kill")) },
	}}
	ag := detachAgent(t, llm, sh)
	began := time.Now()
	_, err := ag.Chat(context.Background(), "det-loomkill", "go")
	require.NoError(t, err)
	assert.Less(t, time.Since(began), 10*time.Second)
	rows := rowTexts(t, ag, "det-loomkill")
	require.Len(t, rows, 2)
	assert.Contains(t, rows[1], "Call r-1 (shell_execute) was killed")
	assert.Contains(t, rows[1], `"timed_out":false`)
	assert.NotContains(t, rows[1], "TIMEOUT")
}
