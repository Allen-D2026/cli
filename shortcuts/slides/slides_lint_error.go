// Copyright (c) 2026 Lark Technologies Pte. Ltd.
// SPDX-License-Identifier: MIT

package slides

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/larksuite/cli/errs"
)

// lintBlockDetail is the JSON the backend puts in the error message when the
// layout lint refuses a write. Only the fields this hint is built from are named;
// everything else the document carries — including the per-rule measurements on
// each finding — lands in the ignored remainder rather than breaking the parse,
// and reaches the caller through the message itself, which is left verbatim.
type lintBlockDetail struct {
	Message string `json:"message"`
	// Blocked counts what refused the write. It is not len(Issues): the document
	// reports every finding on the page, and only the ones at or above BlockLevel
	// are why the write failed. The summary line quotes this one.
	Blocked int `json:"blocked"`
	// BlockLevel names the severity from which a finding blocked. It is what
	// separates Issues into the two groups, since nothing in a finding says which
	// of them it is — the same warning blocks under one configuration and merely
	// informs under another.
	BlockLevel string `json:"block_level"`
	// Issues is the whole report, blockers and advisories alike.
	Issues []lintBlockIssue `json:"issues"`
	// SchemaIssues is the schema-sanitize report, carried as its own field so the
	// message stays parseable as a whole.
	SchemaIssues string `json:"schema_issues"`
}

// lintBlockIssue names the four fields this file sorts and counts by. A finding
// carries more than this — which numbers depends on which rule reported it — and
// the rest is not decoded here because nothing here would do anything with it.
// It is not lost: the document it came in is what the caller reads.
type lintBlockIssue struct {
	Level       string `json:"level"`
	Code        string `json:"code"`
	SlideNumber int    `json:"slide_number"`
}

// lintLevelRank orders severities so a finding can be compared against the
// document's own block level. An unrecognised severity ranks above error, which
// is how the server ranks it too: a level added later must read as blocking
// rather than be quietly filed as advice.
func lintLevelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "info":
		return 1
	case "warning":
		return 2
	case "error":
		return 3
	default:
		return 4
	}
}

// lintBlockers picks out the findings that refused the write.
//
// A document with no block_level is one from a server that predates the field,
// where the issues list held blockers and nothing else — so all of them are
// blockers, which is what that server meant.
func lintBlockers(detail lintBlockDetail) []lintBlockIssue {
	if detail.BlockLevel == "" {
		return detail.Issues
	}
	threshold := lintLevelRank(detail.BlockLevel)
	blockers := make([]lintBlockIssue, 0, len(detail.Issues))
	for _, issue := range detail.Issues {
		if lintLevelRank(issue.Level) >= threshold {
			blockers = append(blockers, issue)
		}
	}
	return blockers
}

// lintRemediationHint names the escape hatch. The backend cannot write this line
// itself: --no-lint is a CLI flag and the server has never heard of it.
// The opening says "the page" and not "nothing": on the per-page paths the
// refusal can arrive after the deck and some of its pages already exist, and a
// blanket "nothing was written" would contradict the progress hint sitting next
// to it. One page is the unit the gate refuses on every path, so it is what this
// says.
const lintRemediationHint = "the page was not written. Fix the issues listed in the message and retry;" +
	" if the lint is wrong about a page that has to ship as-is, re-run with --no-lint"

// enrichSlidesLintError adds what the CLI knows about a layout-lint refusal, and
// leaves every other error alone.
//
// The refusal arrives as a JSON document in the message field — the shape the
// backend also uses for nodeServer validation failures — and it stays there
// verbatim. The same refusal reaches callers two ways: through these shortcuts,
// and through `lark-cli api` calling the endpoint directly, where nothing
// rewrites it. Rendering the document to prose here would mean the same refusal
// has two different message formats depending on which command produced it, so a
// caller could not parse one field one way. Verbatim also matches
// ERROR_CONTRACT.md's "propagate typed errors unchanged": the server named the
// offending element, the page it sits on, and how to fix it.
//
// What the backend cannot say is added as a hint instead: the issue count, the
// pages involved, and --no-lint, which is a CLI flag the server has never heard
// of. That is the one thing this layer knows and the report does not, which is
// the only reason this enrichment exists at all.
//
// Detection is by document shape, not by status code, because the OpenAPI
// gateway remaps engine codes per its own table and the code the CLI sees is not
// the code the engine sent. A message that is not this document is returned
// untouched, so the helper is safe on write paths whose backend does not lint.
func enrichSlidesLintError(err error) error {
	if err == nil {
		return nil
	}
	p, ok := errs.ProblemOf(err)
	if !ok {
		return err
	}
	detail, ok := parseLintBlockDetail(p.Message)
	if !ok {
		return err
	}
	// Reuses the progress-hint helper for its append-preserving-classification
	// behaviour, not for its orchestration meaning.
	return appendSlidesProgressHint(err, lintBlockHint(detail))
}

// parseLintBlockDetail recognises the refusal document. It insists on a blocked
// count and on issues that carry both a level and a code, because a bare "has an
// issues array" test would also match unrelated backend errors that report
// through the same field — and a false positive here rewrites a message the CLI
// does not understand.
func parseLintBlockDetail(message string) (lintBlockDetail, bool) {
	var detail lintBlockDetail
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "{") {
		return detail, false
	}
	if err := json.Unmarshal([]byte(trimmed), &detail); err != nil {
		return detail, false
	}
	if detail.Blocked <= 0 || len(detail.Issues) == 0 {
		return detail, false
	}
	for _, issue := range detail.Issues {
		if issue.Level == "" || issue.Code == "" {
			return detail, false
		}
	}
	return detail, true
}

// lintBlockHint summarises the refusal without restating it. The findings
// themselves stay in the message, so this says only what a caller needs before
// deciding whether to read them: how many refused the write, which pages those
// sit on, that the message holds more than the refusal, and what to do next.
//
// The advisories are counted rather than located. They did not cost the caller
// the write, so leading with their pages would misreport what has to be fixed to
// retry — but they are real defects on a page about to ship, and a caller who is
// not told the message holds them will read the blockers and stop. Same for the
// schema findings, which travel in their own field and are easy to miss inside a
// long document.
func lintBlockHint(detail lintBlockDetail) string {
	head := detail.Message
	if head == "" {
		head = "xml lint blocked"
	}
	parts := []string{fmt.Sprintf("%s: %d blocking issue(s)", head, detail.Blocked)}
	if pages := lintBlockPages(lintBlockers(detail)); pages != "" {
		parts = append(parts, "on "+pages)
	}
	if advisories := len(detail.Issues) - detail.Blocked; advisories > 0 {
		parts = append(parts, fmt.Sprintf("the message also lists %d non-blocking finding(s)", advisories))
	}
	if detail.SchemaIssues != "" {
		parts = append(parts, "the message also carries schema_issues")
	}
	return strings.Join(parts, ", ") + ". " + lintRemediationHint
}

// lintBlockPages names the pages the blocking findings sit on, so a caller knows
// where to look before parsing anything. Document-scoped findings have no page
// number and are reported as such. The list is capped because a deck can fail on
// every page and a hint that names forty of them helps nobody — the message
// still has all of them.
func lintBlockPages(issues []lintBlockIssue) string {
	const maxNamed = 5
	var named []string
	seen := map[int]bool{}
	document := false
	for _, issue := range issues {
		if issue.SlideNumber <= 0 {
			document = true
			continue
		}
		if seen[issue.SlideNumber] {
			continue
		}
		seen[issue.SlideNumber] = true
		if len(named) < maxNamed {
			named = append(named, fmt.Sprintf("slide %d", issue.SlideNumber))
		}
	}
	if rest := len(seen) - len(named); rest > 0 {
		named = append(named, fmt.Sprintf("and %d more page(s)", rest))
	}
	if document {
		named = append(named, "the document itself")
	}
	return strings.Join(named, ", ")
}
