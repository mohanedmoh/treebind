//go:build !linux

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

package layout

import "context"

// TakeBack takes nothing back where the agent does not run: the agent and the kubelet run on Linux, and the take-back uses
// calls that only Linux has. A state directory that is open to the group is refused by Prepare, as it always was.
func (l Layout) TakeBack(context.Context) (*TakenBack, error) { return nil, nil }

// FinishTakeBack has nothing to finish where the agent does not run.
func (l Layout) FinishTakeBack(context.Context, func(context.Context) error) (*TakenBack, error) {
	return nil, nil
}
