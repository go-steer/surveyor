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

package review

import "testing"

func TestOutcome(t *testing.T) {
	important := Finding{Severity: SeverityImportant, Verdict: VerdictPlausible}
	nit := Finding{Severity: SeverityNit, Verdict: VerdictConfirmed}
	pre := Finding{Severity: SeverityPreExisting, Verdict: VerdictConfirmed}
	for _, tc := range []struct {
		name string
		r    Result
		want Outcome
	}{
		{"clean and complete", Result{}, OutcomeApprove},
		{"nits and pre-existing never block", Result{Findings: []Finding{nit, pre}}, OutcomeApprove},
		{"a plausible important finding blocks", Result{Findings: []Finding{nit, important}}, OutcomeRequestChanges},
		{"incomplete never approves", Result{Coverage: Coverage{DiffTruncated: true}}, OutcomeComment},
		{"a cut finder is incomplete", Result{Coverage: Coverage{FinderCut: true}, Findings: []Finding{nit}}, OutcomeComment},
		{"blocking wins over incomplete", Result{Coverage: Coverage{FinderHitCap: true}, Findings: []Finding{important}}, OutcomeRequestChanges},
	} {
		if got := tc.r.Outcome(); got != tc.want {
			t.Errorf("%s: Outcome() = %q, want %q", tc.name, got, tc.want)
		}
	}
	r := Result{Findings: []Finding{nit, important, pre, nit}}
	if len(r.Blocking()) != 1 || len(r.PreExisting()) != 1 || len(r.Nits()) != 2 {
		t.Errorf("split = %d blocking, %d pre-existing, %d nits; want 1, 1, 2", len(r.Blocking()), len(r.PreExisting()), len(r.Nits()))
	}
}

func TestSettleSeverity(t *testing.T) {
	for _, c := range []struct{ claimed, verified, want Severity }{
		{SeverityImportant, "", SeverityImportant},
		{SeverityImportant, SeverityShouldFix, SeverityShouldFix},
		{SeverityImportant, SeverityNit, SeverityNit},
		{SeverityShouldFix, SeverityImportant, SeverityShouldFix}, // never raised
		{SeverityNit, SeverityShouldFix, SeverityNit},
		{SeverityImportant, SeverityPreExisting, SeverityPreExisting},
		{SeverityPreExisting, SeverityImportant, SeverityPreExisting},
	} {
		if got := settle(c.claimed, c.verified); got != c.want {
			t.Errorf("settle(%s, %s) = %s, want %s", c.claimed, c.verified, got, c.want)
		}
	}
	r := &Result{Findings: []Finding{{Severity: SeverityShouldFix}, {Severity: SeverityNit}}}
	if len(r.ShouldFix()) != 1 || r.Outcome() != OutcomeApprove {
		t.Errorf("should-fix findings don't block: %v, %v", r.ShouldFix(), r.Outcome())
	}
}
