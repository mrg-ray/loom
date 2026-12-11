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

//go:build !windows

package builtin

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/teradata-labs/loom/pkg/shuttle"
)

func TestShellLimitIsTheCallsOwnTimeout(t *testing.T) {
	tool := NewShellExecuteTool("")
	var d shuttle.Detachable = tool
	assert.Equal(t, DefaultShellTimeout*time.Second, d.Limit(map[string]interface{}{"command": "true"}))
	assert.Equal(t, 7*time.Second, d.Limit(map[string]interface{}{"timeout_seconds": float64(7)}))
	assert.Equal(t, MaxShellTimeout*time.Second, d.Limit(map[string]interface{}{"timeout_seconds": float64(99999)}))
}

// A supervised call runs no clock of its own: it outlives its timeout and is
// stopped only by cancelling its context. An unsupervised one still times out.
func TestShellSupervisedRunsNoClockOfItsOwn(t *testing.T) {
	tool := NewShellExecuteTool("")
	params := func() map[string]interface{} {
		return map[string]interface{}{"command": "sleep 2; echo finished", "timeout_seconds": float64(1)}
	}

	r, err := tool.Execute(shuttle.WithDetached(context.Background()), params())
	require.NoError(t, err)
	require.True(t, r.Success, "supervised: past its 1s timeout, it finishes")
	assert.Contains(t, r.Data.(map[string]interface{})["stdout"], "finished")

	r, err = tool.Execute(context.Background(), params())
	require.NoError(t, err)
	require.False(t, r.Success)
	assert.Equal(t, "TIMEOUT", r.Error.Code, "unsupervised: its own 1s timeout still applies")

	ctx, cancel := context.WithCancel(shuttle.WithDetached(context.Background()))
	time.AfterFunc(300*time.Millisecond, cancel)
	began := time.Now()
	r, err = tool.Execute(ctx, map[string]interface{}{"command": "sleep 30", "timeout_seconds": float64(1)})
	require.NoError(t, err)
	require.False(t, r.Success)
	assert.Less(t, time.Since(began), 3*time.Second, "cancelling the context kills the command")
	assert.Equal(t, "STOPPED", r.Error.Code, "a stop is not reported as a timeout")
	assert.Equal(t, false, r.Data.(map[string]interface{})["timed_out"])
}
