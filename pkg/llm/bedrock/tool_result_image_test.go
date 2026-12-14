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

package bedrock

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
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

// A tool row's image is sent inside its tool_result, after the text.
func TestToolResultImage_SDK(t *testing.T) {
	_, msgs := (&SDKClient{}).convertMessagesToSDK(imageToolTurn())
	b, err := json.Marshal(msgs)
	require.NoError(t, err)
	var wire []map[string]interface{}
	require.NoError(t, json.Unmarshal(b, &wire))
	last := wire[len(wire)-1]["content"].([]interface{})[0].(map[string]interface{})
	require.Equal(t, "tool_result", last["type"])
	parts := last["content"].([]interface{})
	require.Len(t, parts, 2)
	assert.Equal(t, "text", parts[0].(map[string]interface{})["type"])
	img := parts[1].(map[string]interface{})
	assert.Equal(t, "image", img["type"])
	src := img["source"].(map[string]interface{})
	assert.Equal(t, "base64", src["type"])
	assert.Equal(t, "image/png", src["media_type"])
	assert.Equal(t, "iVBORw0KGgo=", src["data"])
}

func TestToolResultImage_InvokeModel(t *testing.T) {
	_, msgs := (&Client{}).convertMessages(imageToolTurn())
	b, err := json.Marshal(msgs[len(msgs)-1])
	require.NoError(t, err)
	assert.Contains(t, string(b), `{"source":{"data":"iVBORw0KGgo=","media_type":"image/png","type":"base64"},"type":"image"}`)
	assert.Contains(t, string(b), `"type":"text"`)
}

func TestToolResultImage_Converse(t *testing.T) {
	_, msgs := (&Client{}).convertMessagesToConverse(imageToolTurn(), map[string]string{})
	last := msgs[len(msgs)-1]
	tr, ok := last.Content[0].(*bedrocktypes.ContentBlockMemberToolResult)
	require.True(t, ok)
	require.Len(t, tr.Value.Content, 2)
	img, ok := tr.Value.Content[1].(*bedrocktypes.ToolResultContentBlockMemberImage)
	require.True(t, ok)
	assert.Equal(t, bedrocktypes.ImageFormat("png"), img.Value.Format)
	src := img.Value.Source.(*bedrocktypes.ImageSourceMemberBytes)
	assert.Equal(t, []byte("\x89PNG\r\n\x1a\n"), src.Value)
}

// A row with no image keeps its one text block.
func TestToolResultImage_NoneStaysText(t *testing.T) {
	m := imageToolTurn()
	m[2].ContentBlocks = nil
	_, msgs := (&SDKClient{}).convertMessagesToSDK(m)
	b, _ := json.Marshal(msgs[len(msgs)-1])
	assert.NotContains(t, string(b), `"image"`)
}
