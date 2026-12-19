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

package service

import (
	"context"
	"fmt"
)

// Apps routes jobs and activity to the reviewer of the App they came
// through, by name (Job.App, Activity.App). Each organisation has its own
// private App, and so its own reviewer: its key, bot login, mode, approval
// repositories and authors. The models, store and workers are shared.
type Apps map[string]*Reviewer

// Run is the Server's Runner: it runs the job with its App's reviewer.
func (a Apps) Run(ctx context.Context, j Job) error {
	r, ok := a[j.App]
	if !ok {
		return fmt.Errorf("no App named %q", j.App)
	}
	return r.Run(ctx, j)
}

// Regate passes the activity to its App's reviewer; activity from an App
// not configured is ignored.
func (a Apps) Regate(ctx context.Context, act Activity) error {
	r, ok := a[act.App]
	if !ok {
		return nil
	}
	return r.Regate(ctx, act)
}
