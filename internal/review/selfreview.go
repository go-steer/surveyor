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

import (
	"regexp"
	"strings"
)

// maxSelfReview caps the self-review given to the finder: a section longer
// than this is cut, not dropped.
const maxSelfReview = 8000

var (
	selfReviewHeading = regexp.MustCompile(`(?i)^(#{1,6})\s*adversarial review\b`)
	anyHeading        = regexp.MustCompile(`^(#{1,6})\s`)
	selfReviewLead    = regexp.MustCompile(`(?i)^\s*\**\s*adversarial review\s*(?::\s*\**|\**\s*:)\s*`)
)

// selfReview returns the author's adversarial review from a pull request
// description: the section under an "Adversarial review" heading (with any
// text after the label on the heading line), up to the next heading of the
// same or a higher level; or, when that has no text, the paragraph that
// starts "Adversarial review:" (how a commit body carries it) or follows
// that label on a line of its own. Repos whose review-gate check requires
// the section ask authors to record there what they checked; "" when there
// is none. Headings and labels inside code fences don't count, and HTML
// comments are dropped first (see prepare).
func selfReview(body string) string {
	lines := prepare(body)
	s := strings.TrimSpace(strings.Join(headingSection(lines), "\n"))
	if s == "" {
		s = strings.TrimSpace(strings.Join(leadParagraph(lines), "\n"))
	}
	if len(s) > maxSelfReview {
		s = strings.ToValidUTF8(s[:maxSelfReview], "")
	}
	return s
}

// headingSection is the text of the first "Adversarial review" heading's
// section.
func headingSection(lines []mdLine) []string {
	for i, l := range lines {
		m := selfReviewHeading.FindStringSubmatch(l.text)
		if l.code || m == nil {
			continue
		}
		out := []string{strings.TrimLeft(l.text[len(m[0]):], " \t:—–-")}
		for _, rest := range lines[i+1:] {
			if h := anyHeading.FindStringSubmatch(rest.text); !rest.code && h != nil && len(h[1]) <= len(m[1]) {
				break
			}
			out = append(out, rest.text)
		}
		return out
	}
	return nil
}

// leadParagraph is the first "Adversarial review:" paragraph. A label on
// its own line ("Adversarial review:" and then a list) starts its
// paragraph on the next line with text. A heading or a code fence ends
// it, before or after it starts: what follows belongs to something else.
func leadParagraph(lines []mdLine) []string {
	for i, l := range lines {
		if l.code || !selfReviewLead.MatchString(l.text) {
			continue
		}
		lead := selfReviewLead.ReplaceAllString(l.text, "")
		out := []string{lead}
		started := strings.TrimSpace(lead) != ""
		for _, rest := range lines[i+1:] {
			if rest.code || anyHeading.MatchString(rest.text) {
				break
			}
			if strings.TrimSpace(rest.text) == "" {
				if started {
					break
				}
				continue
			}
			started = true
			out = append(out, rest.text)
		}
		return out
	}
	return nil
}

// mdLine is a description line, and whether it is a code fence or inside
// one.
type mdLine struct {
	text string
	code bool
}

// fenceRun matches a line that may open or close a code fence: up to three
// spaces, then three or more backticks or tildes.
var fenceRun = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")

// prepare splits a description into lines and marks code fences as
// CommonMark reads them: a backtick fence's info string has no backtick,
// and a fence closes on a run of the same character, at least as long,
// with nothing after it. It drops the HTML comments that start a line
// outside a fence: hidden template text, not what the author wrote. One
// left open hides the rest of the description, as GitHub renders it. A
// "<!--" within prose or code is left alone, so mentioning it can't
// swallow the text after it; a line a comment leaves blank is dropped, so
// it doesn't end a paragraph.
func prepare(body string) []mdLine {
	var out []mdLine
	fence, inComment := "", false
	for _, l := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if fence != "" {
			if m := fenceRun.FindStringSubmatch(l); m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
			}
			out = append(out, mdLine{l, true})
			continue
		}
		stripped := false
		if inComment {
			i := strings.Index(l, "-->")
			if i < 0 {
				continue
			}
			l, inComment, stripped = l[i+len("-->"):], false, true
		}
		for !inComment {
			t := strings.TrimLeft(l, " \t")
			if !strings.HasPrefix(t, "<!--") {
				break
			}
			stripped = true
			i := strings.Index(t[len("<!--"):], "-->")
			if i < 0 {
				inComment = true
				break
			}
			l = t[len("<!--")+i+len("-->"):]
		}
		if inComment || (stripped && strings.TrimSpace(l) == "") {
			continue
		}
		if m := fenceRun.FindStringSubmatch(l); m != nil && (m[1][0] == '~' || !strings.Contains(m[2], "`")) {
			fence = m[1]
			out = append(out, mdLine{l, true})
			continue
		}
		out = append(out, mdLine{l, false})
	}
	return out
}

// selfReview is the pull request's adversarial review, if it has one.
func (in Input) selfReview() string { return selfReview(in.PR.Body) }
