#!/usr/bin/env node
// Copyright 2026 The Agent Substrate Authors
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

// Runs all .github/workflows/fork-*.yml unit tests.
// Run all: node --test _fork/tests/workflows
// Run one: node --test _fork/tests/workflows/pr_labels.js

import "./policy_check.js";
import "./pr_labels.js";
import "./checkpoint_labels.js";
import "./e2e_scope.js";
