// Copyright (c) 2026 Lark Technologies Pte. Ltd.
// SPDX-License-Identifier: MIT

package slides

import (
	"strings"
	"testing"

	"github.com/larksuite/cli/errs"
	"github.com/larksuite/cli/internal/cmdutil"
	"github.com/larksuite/cli/internal/httpmock"
)

// lintBlockMessage is the document the backend sends when the layout lint refuses
// a write. Written out as literal JSON rather than marshalled from the parser's
// own structs so a change to the server's field names has to be noticed here
// instead of being absorbed silently by both sides at once.
//
// The second finding carries a measurement and a related_objects pair, which this
// parser has no field for and which differ from rule to rule — they are here
// because the verbatim assertion below is what proves the CLI does not have to
// model a finding in order to deliver one.
const lintBlockMessage = `{"message":"xml lint blocked","blocked":2,"block_level":"error","issues":[` +
	`{"level":"error","code":"text_overflow","slide_number":1,"path":"presentation/slide/data/shape[2]",` +
	`"message":"text is 340pt tall in a 180pt shape","hint":"shorten the text or raise height"},` +
	`{"level":"error","code":"bbox_overlap","slide_number":1,` +
	`"message":"element ends at x=1080, slide is 960 wide",` +
	`"measurement":{"intersection_area":94.848,"width":9.88,"height":9.6},` +
	`"related_objects":[{"element_id":"bhT","xml_path":"slide[1]/data/shape[3]",` +
	`"bbox":{"x":36,"y":36,"width":9.88,"height":9.6}}]}]}`

// TestLintErrorKeepsTheReportVerbatimAndAddsTheEscapeHatch pins the division of
// labour: the finding is the server's to word and travels untouched, the flag is
// the CLI's to mention and travels in the hint.
//
// The message is asserted byte-for-byte because the same refusal also reaches
// callers through `lark-cli api`, where nothing rewrites it. Rendering it here
// would give one refusal two message formats depending on which command produced
// it, and a caller could not parse the field one way.
func TestLintErrorKeepsTheReportVerbatimAndAddsTheEscapeHatch(t *testing.T) {
	t.Parallel()

	f, stdout, _, reg := cmdutil.TestFactory(t, slidesTestConfig(t, ""))
	reg.Register(&httpmock.Stub{
		Method: "POST",
		URL:    "/open-apis/slides_ai/v1/xml_presentations/pres_lint/slide",
		Body:   map[string]interface{}{"code": 4001000, "msg": lintBlockMessage},
	})

	err := runSlidesShortcut(t, f, stdout, SlidesAddSlide, []string{
		"+add-slide",
		"--presentation", "pres_lint",
		"--slide", testPageXML,
		"--as", "user",
	})
	if err == nil {
		t.Fatal("expected the lint block to surface as an error")
	}
	problem, ok := errs.ProblemOf(err)
	if !ok {
		t.Fatalf("err = %v, want typed problem metadata", err)
	}
	if problem.Category != errs.CategoryAPI {
		t.Fatalf("Category = %q, want %q: the backend rejection must survive enrichment",
			problem.Category, errs.CategoryAPI)
	}
	// Byte-for-byte, not "contains": every field of every issue reaches the
	// caller in the shape the server chose, so the same parse works whether the
	// refusal came through a shortcut or through `lark-cli api`.
	if problem.Message != lintBlockMessage {
		t.Fatalf("Message = %q, want the server document verbatim:\n%q", problem.Message, lintBlockMessage)
	}
	// The hint carries only what the document cannot say for itself.
	for _, want := range []string{
		"xml lint blocked: 2 blocking issue(s)",
		"on slide 1",
		"--no-lint",
	} {
		if !strings.Contains(problem.Hint, want) {
			t.Fatalf("Hint lost %q\ngot: %q", want, problem.Hint)
		}
	}
	// The hint summarises, it does not restate: repeating the findings would put
	// two copies of the same list in one error, and the copies drift.
	if strings.Contains(problem.Hint, "text is 340pt tall") {
		t.Fatalf("Hint = %q, want a summary rather than a second copy of the findings", problem.Hint)
	}
}

// TestLintErrorSeparatesBlockersFromAdvisories covers the document that reports
// more than the refusal. The issues list is the whole report now, so the hint has
// two jobs that pull against each other: name the pages that have to be fixed
// before a retry can succeed, and still say that the message holds findings
// beyond those. Naming the advisory pages as well would tell the caller to go fix
// slides that were never why the write failed.
func TestLintErrorSeparatesBlockersFromAdvisories(t *testing.T) {
	t.Parallel()

	msg := `{"message":"xml lint blocked","blocked":1,"block_level":"error",` +
		`"summary":{"slide_count":3,"error_count":1,"warning_count":1,"info_count":1,` +
		`"status":"fail","screenshot_review_required":true},` +
		`"schema_issues":"dropped unknown attribute shadow on shape[1]","issues":[` +
		`{"level":"error","code":"out_of_bounds","message":"element ends at x=1080, slide is 960 wide"},` +
		`{"level":"warning","code":"sparse_slide_content","slide_number":2,"message":"coverage 12.8% below 15.0%"},` +
		`{"level":"info","code":"table_resolved_size_mismatch","slide_number":3,"message":"table is 12pt narrower than declared"}]}`

	enriched := enrichSlidesLintError(errs.NewAPIError(errs.SubtypeInvalidParameters, "%s", msg))
	problem, ok := errs.ProblemOf(enriched)
	if !ok {
		t.Fatalf("err = %v, want typed problem metadata", enriched)
	}
	if problem.Message != msg {
		t.Fatalf("Message = %q, want the server document verbatim", problem.Message)
	}
	for _, want := range []string{
		// One of three findings refused the write; the count is the server's own
		// field rather than len(issues), which now counts the advisories too.
		"xml lint blocked: 1 blocking issue(s)",
		// No slide_number on the blocker, so it is scoped to the deck rather than
		// silently reported as page 0.
		"on the document itself",
		"the message also lists 2 non-blocking finding(s)",
		"the message also carries schema_issues",
	} {
		if !strings.Contains(problem.Hint, want) {
			t.Fatalf("Hint lost %q\ngot: %q", want, problem.Hint)
		}
	}
	// The advisories sit on slides 2 and 3, and neither is a page the caller has
	// to change to get this write through.
	for _, unwanted := range []string{"slide 2", "slide 3"} {
		if strings.Contains(problem.Hint, unwanted) {
			t.Fatalf("Hint = %q, want %q left out: it is where an advisory sits, not where the write was refused",
				problem.Hint, unwanted)
		}
	}
}

// TestLintErrorReadsAnOlderRefusalAsAllBlocking covers the server that predates
// block_level, whose issues list held blockers and nothing else. Without the
// field there is nothing to sort the list by, so treating every finding as a
// blocker is what that server meant — and it is the safe direction: naming a page
// that turns out to be clean costs a look, while omitting one costs a retry.
func TestLintErrorReadsAnOlderRefusalAsAllBlocking(t *testing.T) {
	t.Parallel()

	msg := `{"message":"xml lint blocked","blocked":2,"issues":[` +
		`{"level":"error","code":"out_of_bounds","slide_number":4,"message":"x"},` +
		`{"level":"error","code":"text_overflow","slide_number":7,"message":"y"}]}`

	enriched := enrichSlidesLintError(errs.NewAPIError(errs.SubtypeInvalidParameters, "%s", msg))
	problem, ok := errs.ProblemOf(enriched)
	if !ok {
		t.Fatalf("err = %v, want typed problem metadata", enriched)
	}
	for _, want := range []string{"2 blocking issue(s)", "on slide 4, slide 7"} {
		if !strings.Contains(problem.Hint, want) {
			t.Fatalf("Hint lost %q\ngot: %q", want, problem.Hint)
		}
	}
	if strings.Contains(problem.Hint, "non-blocking") {
		t.Fatalf("Hint = %q, want no advisory note: blocked equals the number of findings", problem.Hint)
	}
}

// TestLintErrorLeavesOtherFailuresAlone guards the detection. The helper runs on
// every write path including ones the backend does not lint, so a false positive
// would staple "re-run with --no-lint" onto unrelated failures — advice that does
// nothing and sends the caller down the wrong path.
func TestLintErrorLeavesOtherFailuresAlone(t *testing.T) {
	t.Parallel()

	f, stdout, _, reg := cmdutil.TestFactory(t, slidesTestConfig(t, ""))
	reg.Register(&httpmock.Stub{
		Method: "POST",
		URL:    "/open-apis/slides_ai/v1/xml_presentations/pres_other/slide",
		Body:   map[string]interface{}{"code": 3350001, "msg": "invalid slide xml"},
	})

	err := runSlidesShortcut(t, f, stdout, SlidesAddSlide, []string{
		"+add-slide",
		"--presentation", "pres_other",
		"--slide", testPageXML,
		"--as", "user",
	})
	if err == nil {
		t.Fatal("expected the backend rejection to surface")
	}
	problem, ok := errs.ProblemOf(err)
	if !ok {
		t.Fatalf("err = %v, want typed problem metadata", err)
	}
	if strings.Contains(problem.Hint, "--no-lint") {
		t.Fatalf("Hint = %q, want no lint advice on a non-lint failure", problem.Hint)
	}
	// The 3350001 checklist still lands, so lint enrichment running first has not
	// displaced the existing fallback.
	if !strings.Contains(problem.Hint, "block_id not found in current slide") {
		t.Fatalf("Hint = %q, want the existing 3350001 checklist", problem.Hint)
	}
}

// TestLintErrorLeavesForeignJSONAlone is the other half of the detection. The
// backend reports nodeServer validation failures through the same field as JSON,
// so "looks like a document" is not enough to claim a message — rewriting one of
// those would replace a real diagnosis with a rendering of fields this parser
// does not have.
func TestLintErrorLeavesForeignJSONAlone(t *testing.T) {
	t.Parallel()

	for name, msg := range map[string]string{
		"node server shape": `{"code":"SCHEMA_INVALID","errors":[{"line":3,"detail":"unexpected element"}]}`,
		"no blocked count":  `{"message":"xml lint blocked","issues":[{"level":"error","code":"out_of_bounds","message":"x"}]}`,
		"issues unlevelled": `{"message":"xml lint blocked","blocked":1,"issues":[{"message":"x"}]}`,
		"not json":          "invalid param",
	} {
		t.Run(name, func(t *testing.T) {
			original := errs.NewAPIError(errs.SubtypeInvalidParameters, "%s", msg)
			enriched := enrichSlidesLintError(original)
			problem, ok := errs.ProblemOf(enriched)
			if !ok {
				t.Fatalf("err = %v, want typed problem metadata", enriched)
			}
			if problem.Message != msg {
				t.Fatalf("Message = %q, want it passed through unchanged", problem.Message)
			}
			if strings.Contains(problem.Hint, "--no-lint") {
				t.Fatalf("Hint = %q, want no lint advice on a message this helper does not own", problem.Hint)
			}
		})
	}
}

// TestLintErrorSurvivesTheImageProgressHint covers the two enrichers landing on
// the same error. Both write to Hint, and a caller that uploaded images needs
// both facts: the pages were rejected, and the uploads already happened.
func TestLintErrorSurvivesTheImageProgressHint(t *testing.T) {
	t.Parallel()

	err := errs.NewAPIError(errs.SubtypeInvalidParameters, "%s", lintBlockMessage)
	enriched := appendSlidesProgressHint(enrichSlidesLintError(err), "2 image(s) were uploaded before the page failed")

	problem, ok := errs.ProblemOf(enriched)
	if !ok {
		t.Fatalf("err = %v, want typed problem metadata", enriched)
	}
	if !strings.Contains(problem.Hint, "--no-lint") {
		t.Fatalf("Hint = %q, want the lint escape hatch", problem.Hint)
	}
	if !strings.Contains(problem.Hint, "2 image(s) were uploaded") {
		t.Fatalf("Hint = %q, want the upload progress note", problem.Hint)
	}
}

// TestLintErrorScopesTheRefusalToThePage pins the wording against the case that
// exposed it. On +create the refusal can arrive after the deck and some of its
// pages are already on the server, and the orchestration hint says exactly that
// — so a lint hint claiming nothing was written puts two contradictory
// statements in the same message and the caller cannot tell which is true.
func TestLintErrorScopesTheRefusalToThePage(t *testing.T) {
	t.Parallel()

	err := errs.NewAPIError(errs.SubtypeInvalidParameters, "%s", lintBlockMessage)
	// The order +create produces: the lint enricher first, then the progress
	// note about what already landed.
	enriched := appendSlidesProgressHint(enrichSlidesLintError(err),
		"adding slide 2/3 failed; presentation pres_abc was created, 1 slide(s) added before failure")

	problem, ok := errs.ProblemOf(enriched)
	if !ok {
		t.Fatalf("err = %v, want typed problem metadata", enriched)
	}
	if strings.Contains(problem.Hint, "nothing was written") {
		t.Fatalf("Hint = %q, want no blanket claim that nothing was written: the same hint reports a created presentation and added slides", problem.Hint)
	}
	if !strings.Contains(problem.Hint, "the page was not written") {
		t.Fatalf("Hint = %q, want the refusal scoped to the page the gate rejected", problem.Hint)
	}
	if !strings.Contains(problem.Hint, "was created") {
		t.Fatalf("Hint = %q, want the orchestration progress preserved alongside it", problem.Hint)
	}
}

// TestLintErrorPassesNilThrough keeps the helper safe to fold into a return
// expression on a path that may not have failed.
func TestLintErrorPassesNilThrough(t *testing.T) {
	t.Parallel()

	if got := enrichSlidesLintError(nil); got != nil {
		t.Fatalf("enrichSlidesLintError(nil) = %v, want nil", got)
	}
}
