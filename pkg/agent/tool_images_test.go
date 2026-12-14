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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/teradata-labs/loom/pkg/shuttle"
)

func TestToolResultImageBlocks(t *testing.T) {
	assert.Nil(t, toolResultImageBlocks(nil))
	assert.Nil(t, toolResultImageBlocks(&shuttle.Result{Success: true}))
	assert.Nil(t, toolResultImageBlocks(&shuttle.Result{Success: false, Images: []shuttle.Image{{MediaType: "image/png", Data: "x"}}}))

	got := toolResultImageBlocks(&shuttle.Result{Success: true, Images: []shuttle.Image{{MediaType: "image/png", Data: "iVBO"}}})
	require.Len(t, got, 1)
	assert.Equal(t, "image", got[0].Type)
	assert.Equal(t, "base64", got[0].Image.Source.Type)
	assert.Equal(t, "image/png", got[0].Image.Source.MediaType)
	assert.Equal(t, "iVBO", got[0].Image.Source.Data)
}
