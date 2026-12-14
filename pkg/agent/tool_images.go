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
	"github.com/teradata-labs/loom/pkg/shuttle"
	"github.com/teradata-labs/loom/pkg/types"
)

// toolResultImageBlocks returns the image blocks a tool row carries for the
// provider to send inside its tool_result: one per image of a successful
// result, nil when there are none. The row's text stays in Content.
func toolResultImageBlocks(result *shuttle.Result) []types.ContentBlock {
	if result == nil || !result.Success || len(result.Images) == 0 {
		return nil
	}
	blocks := make([]types.ContentBlock, 0, len(result.Images))
	for _, img := range result.Images {
		if img.Data == "" || img.MediaType == "" {
			continue
		}
		blocks = append(blocks, types.ContentBlock{
			Type: "image",
			Image: &types.ImageContent{
				Type:   "image",
				Source: types.ImageSource{Type: "base64", MediaType: img.MediaType, Data: img.Data},
			},
		})
	}
	if len(blocks) == 0 {
		return nil
	}
	return blocks
}
