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
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teradata-labs/loom/pkg/llm/anthropic"
)

const okStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"back\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// A streamed call whose connection is dropped before the answer begins is
// sent again, over real HTTP, and the turn goes on with the answer.
func TestAStreamedCallWhoseConnectionDropsBeforeTheAnswerIsSentAgain(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close() // the connection dies before any response
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(okStream))
	}))
	defer srv.Close()

	client := anthropic.NewClient(anthropic.Config{APIKey: "k", Model: "m", Endpoint: srv.URL})
	ag := NewAgent(nil, client)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	resp, err := ag.ChatWithProgress(ctx, "s-connect-retry", "hello", func(ProgressEvent) {})
	if err != nil {
		t.Fatalf("the turn failed on a dropped connection: %v", err)
	}
	if resp.Content != "back" {
		t.Fatalf("answer = %q, want %q", resp.Content, "back")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2 (one dropped, one answered)", got)
	}
}

// What counts as the connection failing, and what does not.
func TestIsConnectFailure(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{errors.New(`HTTP request failed: Post "https://gw/v1/messages": net/http: TLS handshake timeout`), true},
		{fmt.Errorf("HTTP request failed: %w", &netOpErr), true},
		{errors.New(`Post "https://gw/v1/messages": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`), false},
		{context.Canceled, false},
		{errors.New("API error (status 400): bad request"), false},
		{nil, false},
	} {
		if got := isConnectFailure(c.err); got != c.want {
			t.Errorf("isConnectFailure(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

var netOpErr = net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
