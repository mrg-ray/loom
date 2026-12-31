package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/teradata-labs/loom/pkg/shuttle"
)

// A call of a tool that opts in (shuttle.Detachable) runs in its own goroutine.
// When it reaches its own time limit (Detachable.Limit) it is not killed and the model is not kept
// waiting: the model gets a handle on it, and its next reply chooses, through
// running_call, to wait for it or to kill it. A reply that does neither, or the
// end of the turn, starts the grace period, after which the call is cancelled.
// The model may wait at most maxWaits times: a call still running at the
// limit of the last wait is stopped.

const (
	runningCallName    = "running_call"
	defaultDetachGrace = 60 * time.Second
	maxWaits           = 3
	killConfirmWait    = 2 * time.Second
)

type callOutcome struct {
	result *shuttle.Result
	err    error
}

// detachedCall is the handle: the call's result channel and its cancel.
type detachedCall struct {
	res     chan callOutcome // buffered: the call's goroutine never blocks on it
	cancel  context.CancelFunc
	tool    string
	limit   time.Duration // the call's own limit; each wait runs this long again
	waits   int           // waits the model has taken on it
	started time.Time
	busy    bool        // a wait or kill on it is in progress
	grace   *time.Timer // armed when a reply leaves the handle unanswered
}

// handleStore holds the open handles of each session. The zero value is ready.
type handleStore struct {
	mu    sync.Mutex
	n     int
	calls map[string]map[string]*detachedCall
}

func (s *handleStore) put(sid string, h *detachedCall) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = make(map[string]map[string]*detachedCall)
	}
	if s.calls[sid] == nil {
		s.calls[sid] = make(map[string]*detachedCall)
	}
	s.n++
	id := fmt.Sprintf("r-%d", s.n)
	s.calls[sid][id] = h
	return id
}

// take claims the handle for one wait or kill and stops its grace period.
func (s *handleStore) take(sid, id string) (*detachedCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.calls[sid][id]
	if h == nil {
		return nil, fmt.Errorf("no running call %s: it finished, was killed, or was stopped after being left unanswered", id)
	}
	if h.busy {
		return nil, fmt.Errorf("call %s is already being waited on or killed", id)
	}
	h.busy = true
	if h.grace != nil {
		h.grace.Stop()
		h.grace = nil
	}
	return h, nil
}

func (s *handleStore) release(sid, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.calls[sid][id]; h != nil {
		h.busy = false
	}
}

func (s *handleStore) drop(sid, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.calls[sid], id)
	if len(s.calls[sid]) == 0 {
		delete(s.calls, sid)
	}
}

// open returns the session's open handle ids, sorted.
func (s *handleStore) open(sid string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.calls[sid]))
	for id := range s.calls[sid] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// arm starts the grace period of every open handle of the session that is not
// in answered and not already counting down. A handle left unanswered for the
// grace period is cancelled and dropped.
func (s *handleStore) arm(sid string, answered map[string]bool, grace time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, h := range s.calls[sid] {
		if answered[id] || h.busy || h.grace != nil {
			continue
		}
		id, h := id, h
		h.grace = time.AfterFunc(grace, func() {
			s.mu.Lock()
			cur := s.calls[sid][id]
			expired := cur == h && !h.busy
			if expired {
				delete(s.calls[sid], id)
				if len(s.calls[sid]) == 0 {
					delete(s.calls, sid)
				}
			}
			s.mu.Unlock()
			if expired {
				h.cancel()
			}
		})
	}
}

// answeredHandles returns the handle ids a reply's tool calls act on.
func answeredHandles(calls []ToolCall) map[string]bool {
	out := map[string]bool{}
	for _, c := range calls {
		if c.Name != runningCallName {
			continue
		}
		if id, _ := c.Input["id"].(string); id != "" {
			out[id] = true
		}
	}
	return out
}

func (a *Agent) detachGrace() time.Duration {
	if a.config.DetachGrace <= 0 {
		return defaultDetachGrace
	}
	return a.config.DetachGrace
}

// callLimit is the own time limit of a call of a tool that opts in, or zero
// when the call is not supervised.
func (a *Agent) callLimit(name string, input map[string]interface{}) time.Duration {
	if a.tools == nil || a.executor == nil {
		return 0
	}
	t, ok := a.tools.Get(a.executor.CanonicalToolName(name))
	if !ok {
		return 0
	}
	d, ok := t.(shuttle.Detachable)
	if !ok {
		return 0
	}
	return d.Limit(input)
}

// cancelCallContext is the agent Context of a detached call: the agent's
// Context, with the cancellable, detached-marked std context underneath.
type cancelCallContext struct {
	Context
	std context.Context
}

func (c *cancelCallContext) Done() <-chan struct{}       { return c.std.Done() }
func (c *cancelCallContext) Err() error                  { return c.std.Err() }
func (c *cancelCallContext) Deadline() (time.Time, bool) { return c.std.Deadline() }
func (c *cancelCallContext) Value(key any) any           { return c.std.Value(key) }

// runDetached runs the call in its own goroutine and returns its result, or a
// handle on it when it is still running at its own limit.
func (a *Agent) runDetached(ctx Context, pc *preparedCall, sid string, limit time.Duration) (*shuttle.Result, error) {
	std, cancel := context.WithCancel(shuttle.WithDetached(ctx))
	cctx := &cancelCallContext{Context: ctx, std: std}
	h := &detachedCall{res: make(chan callOutcome, 1), cancel: cancel, tool: pc.call.Name, limit: limit, started: time.Now()}
	go func() {
		r, err := a.runTool(cctx, pc.call.Name, pc.call.Input, sid)
		h.res <- callOutcome{r, err}
	}()
	return a.awaitHandle(sid, h, "")
}

// awaitHandle waits up to the call's own limit for its result. A call still
// running is put in the store, or kept there, and a handle note is returned.
func (a *Agent) awaitHandle(sid string, h *detachedCall, id string) (*shuttle.Result, error) {
	limit := time.NewTimer(h.limit)
	defer limit.Stop()
	select {
	case o := <-h.res:
		if id != "" {
			a.handles.drop(sid, id)
		}
		h.cancel()
		return o.result, o.err
	case <-limit.C:
		if id == "" {
			id = a.handles.put(sid, h)
		} else if h.waits >= maxWaits {
			return a.stopHandle(sid, id, h, fmt.Sprintf("Call %s (%s) was stopped: still running after %s and %d waits, the most allowed.",
				id, h.tool, time.Since(h.started).Round(time.Second), maxWaits))
		} else {
			a.handles.release(sid, id)
		}
		return a.stillRunning(id, h), nil
	}
}

func (a *Agent) stillRunning(id string, h *detachedCall) *shuttle.Result {
	left := maxWaits - h.waits
	msg := fmt.Sprintf("Call %s (%s) is still running after %s; it keeps running in the background. "+
		"Choose now with %s: action \"wait\" to wait up to %s more for its result (%d of %d waits left; "+
		"still running after the last, it is stopped), or action \"kill\" to stop it. "+
		"If your next reply does neither, it is stopped %s later. Do not start it again.",
		id, h.tool, time.Since(h.started).Round(time.Second), runningCallName, h.limit, left, maxWaits, a.detachGrace())
	return &shuttle.Result{
		Success:  true,
		Data:     msg,
		Metadata: map[string]interface{}{"status": "running", "call_id": id},
	}
}

// runRunningCall acts on a handle: wait for the call, or kill it.
func (a *Agent) runRunningCall(sid string, input map[string]interface{}) (*shuttle.Result, error) {
	id, _ := input["id"].(string)
	action, _ := input["action"].(string)
	if action != "wait" && action != "kill" {
		return errResult("INVALID_PARAMS", `action must be "wait" or "kill"`), nil
	}
	h, err := a.handles.take(sid, id)
	if err != nil {
		return errResult("NO_RUNNING_CALL", err.Error()), nil
	}
	if action == "wait" {
		h.waits++
		return a.awaitHandle(sid, h, id)
	}
	return a.stopHandle(sid, id, h, fmt.Sprintf("Call %s (%s) was killed.", id, h.tool))
}

// stopHandle cancels the call, drops its handle and reports msg with the
// call's output up to the stop.
func (a *Agent) stopHandle(sid, id string, h *detachedCall, msg string) (*shuttle.Result, error) {
	h.cancel()
	defer a.handles.drop(sid, id)
	select {
	case o := <-h.res:
		if o.result != nil && o.result.Data != nil {
			msg += fmt.Sprintf(" Its output up to the stop: %s", renderData(o.result.Data))
		}
		return &shuttle.Result{Success: true, Data: msg, Metadata: map[string]interface{}{"status": "killed", "call_id": id}}, nil
	case <-time.After(killConfirmWait):
		return errResult("KILL_UNCONFIRMED", fmt.Sprintf("call %s was cancelled but has not confirmed it stopped", id)), nil
	}
}

func errResult(code, msg string) *shuttle.Result {
	return &shuttle.Result{Success: false, Error: &shuttle.Error{Code: code, Message: msg}}
}

func renderData(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// runningCallTool is what the model is offered while a handle is open. Its
// calls are handled by the agent itself (runCall); they never reach a tool.
type runningCallTool struct{ open []string }

func (t runningCallTool) Name() string { return runningCallName }
func (t runningCallTool) Description() string {
	return fmt.Sprintf("Act on a call that is still running in the background (open: %v): "+
		"wait for its result, or kill it.", t.open)
}
func (t runningCallTool) InputSchema() *shuttle.JSONSchema {
	action := shuttle.NewStringSchema("wait: wait for the call's result. kill: stop the call.")
	action.Enum = []interface{}{"wait", "kill"}
	return shuttle.NewObjectSchema("", map[string]*shuttle.JSONSchema{
		"id":     shuttle.NewStringSchema("The running call's id, e.g. r-1."),
		"action": action,
	}, []string{"id", "action"})
}
func (t runningCallTool) Execute(context.Context, map[string]interface{}) (*shuttle.Result, error) {
	return errResult("NOT_DISPATCHABLE", "running_call is handled by the agent"), nil
}
func (t runningCallTool) Backend() string { return "" }
