// Copyright 2026 Google LLC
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

package plugin

import (
	"testing"

	"pgregory.net/rapid"
)

// synctestCheck runs a rapid property with each generated trial and shrink
// attempt inside a fresh testing/synctest bubble via rapid.SyncTest. Register
// per-trial teardown with rt.Cleanup so it runs inside the bubble before exit.
func synctestCheck(t *testing.T, prop func(rt *rapid.T)) {
	t.Helper()
	rapid.Check(t, func(rt *rapid.T) {
		rapid.SyncTest(rt, prop)
	})
}
