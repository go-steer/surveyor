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
	"slices"
	"sync"
)

// slots bounds the reviews running at once. When every slot is taken,
// waiting reviews are served round-robin by App, first come first served
// within one, so a burst of pull requests in one organisation can't
// starve another.
type slots struct {
	mu   sync.Mutex
	free int
	// waiting holds each App's waiters in arrival order; turn is the
	// Apps with waiters, in the order they are next served.
	waiting map[string][]chan struct{}
	turn    []string
}

func newSlots(n int) *slots { return &slots{free: n, waiting: map[string][]chan struct{}{}} }

// acquire takes a slot for app, waiting until one is handed over or ctx
// ends. Every successful acquire must be followed by one release.
func (s *slots) acquire(ctx context.Context, app string) error {
	s.mu.Lock()
	if s.free > 0 {
		s.free--
		s.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	if len(s.waiting[app]) == 0 {
		s.turn = append(s.turn, app)
	}
	s.waiting[app] = append(s.waiting[app], ch)
	s.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	q := s.waiting[app]
	if i := slices.Index(q, ch); i >= 0 {
		s.waiting[app] = slices.Delete(q, i, i+1)
		if len(s.waiting[app]) == 0 {
			s.drop(app)
		}
		s.mu.Unlock()
		return ctx.Err()
	}
	s.mu.Unlock()
	// The slot was handed over as ctx ended: pass it on.
	s.release()
	return ctx.Err()
}

// release hands the slot to the next App's oldest waiter, or frees it.
func (s *slots) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.turn) == 0 {
		s.free++
		return
	}
	app := s.turn[0]
	s.turn = s.turn[1:]
	q := s.waiting[app]
	ch := q[0]
	if q = q[1:]; len(q) > 0 {
		s.waiting[app] = q
		s.turn = append(s.turn, app) // back of the line
	} else {
		delete(s.waiting, app)
	}
	close(ch)
}

func (s *slots) drop(app string) {
	delete(s.waiting, app)
	if i := slices.Index(s.turn, app); i >= 0 {
		s.turn = slices.Delete(s.turn, i, i+1)
	}
}
