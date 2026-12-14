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

package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmtypes "github.com/teradata-labs/loom/pkg/llm/types"
	"github.com/teradata-labs/loom/pkg/types"
)

func imageToolRow() llmtypes.Message {
	return llmtypes.Message{
		Role: "tool", ToolUseID: "tu_1", Content: `{"image_path":"/tmp/a.png"}`,
		ContentBlocks: []types.ContentBlock{{Type: "image", Image: &types.ImageContent{Type: "image",
			Source: types.ImageSource{Type: "base64", MediaType: "image/png", Data: "iVBORw0KGgo="}}}},
	}
}

func imageToolTurn() []llmtypes.Message {
	return []llmtypes.Message{
		{Role: "user", Content: "look"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "tu_1", Name: "analyze_image", Input: map[string]interface{}{"image_path": "/tmp/a.png"}}}},
		imageToolRow(),
	}
}

func TestToolResultImage_Anthropic(t *testing.T) {
	_, msgs := (&Client{}).convertMessages(imageToolTurn())
	b, err := json.Marshal(msgs[len(msgs)-1])
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, `"type":"tool_result"`)
	assert.Contains(t, s, `"source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}`)
	assert.Contains(t, s, `"text":"{\"image_path\":\"/tmp/a.png\"}"`)
}
