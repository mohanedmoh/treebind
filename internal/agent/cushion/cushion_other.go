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

package cushion

// Cushion is none where the agent does not run: it runs on Linux, and the cushion is for a kernel of Linux.
type Cushion struct{}

// New makes none.
func New(string, string) *Cushion { return nil }

// Begin does nothing.
func (*Cushion) Begin() (end func()) { return func() {} }
