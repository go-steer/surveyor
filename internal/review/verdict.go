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

// Outcome summarises a review's findings and coverage for display: the CLI
// prints it and shadow mode reports it. It is computed from the verified
// findings and the coverage, never taken from model text (docs/DESIGN.md
// §6.2). It is not a review event: the approver, a separate process, owns
// the verdict and turns a Result into the required check and any approval,
// so nothing here submits REQUEST_CHANGES or approves.
type Outcome string

const (
	// OutcomeApprove: the review read the whole change and kept no
	// important finding.
	OutcomeApprove Outcome = "approve"
	// OutcomeRequestChanges: at least one important finding survived
	// verification (confirmed or plausible).
	OutcomeRequestChanges Outcome = "request_changes"
	// OutcomeComment: nothing blocking was found, but the review did not
	// read the whole change, so it cannot vouch for it.
	OutcomeComment Outcome = "comment"
)

// Outcome computes the review's conclusion. Only important findings
// block; pre-existing findings and nits are reported but never block, and
// an incomplete review never approves.
func (r *Result) Outcome() Outcome {
	if len(r.Blocking()) > 0 {
		return OutcomeRequestChanges
	}
	if !r.Coverage.Complete() {
		return OutcomeComment
	}
	return OutcomeApprove
}

// Blocking returns the kept findings that block approval.
func (r *Result) Blocking() []Finding { return r.bySeverity(SeverityImportant) }

// ShouldFix returns kept findings worth fixing that don't block.
func (r *Result) ShouldFix() []Finding { return r.bySeverity(SeverityShouldFix) }

// PreExisting returns kept findings about defects the change did not
// introduce.
func (r *Result) PreExisting() []Finding { return r.bySeverity(SeverityPreExisting) }

// Nits returns kept minor findings. A thorough finder reports many; they
// are summarised, not posted one by one.
func (r *Result) Nits() []Finding { return r.bySeverity(SeverityNit) }

func (r *Result) bySeverity(s Severity) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Severity == s {
			out = append(out, f)
		}
	}
	return out
}
