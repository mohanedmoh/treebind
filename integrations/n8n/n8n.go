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

// Package n8n has the driver of n8n, which the bridge brings along (docs/adr/0103).
package n8n

import _ "embed"

// Driver is the script, which the Node.js of the image of n8n runs.
//
//go:embed driver.mjs
var Driver []byte
