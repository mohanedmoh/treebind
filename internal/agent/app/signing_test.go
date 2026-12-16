/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package app

import (
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/push"
)

func TestAKeyThatCannotBeUsedIsTriedAgainLater(t *testing.T) {
	if !backsOff(pull.ReasonSigningFailed) || !backsOffPush(push.ReasonSigningFailed) {
		t.Error("a pull or a push that cannot sign is tried again at every interval, want it to wait longer each time")
	}
}
