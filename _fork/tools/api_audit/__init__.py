# Copyright 2026 The Agent Substrate Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""API, state, and schema divergence auditor package for gke-labs/substrate-rl.

Run with `python3 _fork/tools/api_audit scan ...`.
Keep this package, .agents/skills/fork-api-audit/SKILL.md,
_fork/tools/checkpoint.py (which renders `## API Changes` in checkpoint reports),
and .github/workflows/fork-policy-check.yml (which calls `scan`) in sync.
"""
