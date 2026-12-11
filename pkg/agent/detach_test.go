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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/shuttle"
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

// detachSleepTool is a sleepTool that opts in.
type detachSleepTool struct{ *sleepTool }

func (detachSleepTool) Detachable() bool { return true }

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
	cfg.DetachAfter = 100 * time.Millisecond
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
