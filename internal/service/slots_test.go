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
	"strings"
	"sync"
	"testing"
	"time"
)

// waitQueued waits until n acquires are waiting.
func waitQueued(t *testing.T, s *slots, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		s.mu.Lock()
		q := 0
		for _, w := range s.waiting {
			q += len(w)
		}
		s.mu.Unlock()
		if q == n {
			return
		}
	}
	t.Fatalf("%d waiters never queued", n)
}

// TestSlotsRoundRobin: with the one slot taken, a burst from App a and
// two later waiters from b are served alternately, not a's burst first.
func TestSlotsRoundRobin(t *testing.T) {
	s := newSlots(1)
	ctx := context.Background()
	if err := s.acquire(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	start := func(app, id string, queued int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.acquire(ctx, app); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			order = append(order, id)
			mu.Unlock()
			s.release()
		}()
		waitQueued(t, s, queued)
	}
	start("a", "a1", 1)
	start("a", "a2", 2)
	start("a", "a3", 3)
	start("b", "b1", 4)
	start("b", "b2", 5)
	s.release()
	wg.Wait()
	if got := strings.Join(order, " "); got != "a1 b1 a2 b2 a3" {
		t.Errorf("served %s, want a1 b1 a2 b2 a3", got)
	}
	if s.free != 1 || len(s.turn) != 0 || len(s.waiting) != 0 {
		t.Errorf("after all released: free %d, turn %v, waiting %v", s.free, s.turn, s.waiting)
	}
}

// TestSlotsCancel: a waiter whose context ends leaves the queue without
// taking a slot, and the slot still goes to the next waiter.
func TestSlotsCancel(t *testing.T) {
	s := newSlots(1)
	if err := s.acquire(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- s.acquire(ctx, "b") }()
	waitQueued(t, s, 1)
	got := make(chan struct{})
	go func() {
		if err := s.acquire(context.Background(), "c"); err == nil {
			close(got)
		}
	}()
	waitQueued(t, s, 2)
	cancel()
	if err := <-errc; err == nil {
		t.Fatal("a cancelled waiter must not get a slot")
	}
	s.release()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the slot never reached the remaining waiter")
	}
	s.release()
	if s.free != 1 || len(s.turn) != 0 {
		t.Errorf("free %d, turn %v; want 1 and none", s.free, s.turn)
	}
}

// TestSlotsHandedOverAsCancelled: a slot handed to a waiter whose context
// ends at the same time is passed on, not lost.
func TestSlotsHandedOverAsCancelled(t *testing.T) {
	for range 200 {
		s := newSlots(1)
		_ = s.acquire(context.Background(), "a")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.acquire(ctx, "b") }()
		waitQueued(t, s, 1)
		go cancel()
		s.release()
		if err := <-done; err == nil {
			s.release()
		}
		if s.free != 1 {
			t.Fatalf("free = %d after the race, want 1", s.free)
		}
	}
}
