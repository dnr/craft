package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsCodeCommentLine(t *testing.T) {
	goStyle := commentStyle{linePrefix: "//"}
	pyStyle := commentStyle{linePrefix: "#"}

	tests := []struct {
		line     string
		style    commentStyle
		expected bool
	}{
		{"// comment", goStyle, true},
		{"    // indented comment", goStyle, true},
		{"code()", goStyle, false},
		{"# python comment", pyStyle, true},
		{"    # indented", pyStyle, true},
		{"code", pyStyle, false},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.expected, isCodeCommentLine(tt.line, tt.style), "line: %q, prefix: %q", tt.line, tt.style.linePrefix)
	}
}

func TestTransformFileWithSuggestions(t *testing.T) {
	// Golden test that exercises the full transformation:
	// 1. Code change -> suggestion
	// 2. Code comment addition -> craft comment
	// 3. Pure code addition -> suggestion on the line above
	before := `package main

func example() {
	oldCode := "this will be changed"
	keepThis := true
	alsoKeep := false
}
`

	after := `package main

func example() {
	newCode := "this was changed"
	keepThis := true
	// This is a review comment
	alsoKeep := false
	pureAddition := "this is new code"
}
`

	// Note: craft comments should match the indentation of the code they follow
	expected := `package main

func example() {
	oldCode := "this will be changed"
	// ╓───── new
	// ║ ` + "```" + `suggestion
	// ║ 	newCode := "this was changed"
	// ║ ` + "```" + `
	keepThis := true
	// ╓───── new
	// ║ This is a review comment
	alsoKeep := false
	// ╓───── new
	// ║ ` + "```" + `suggestion
	// ║ 	alsoKeep := false
	// ║ 	pureAddition := "this is new code"
	// ║ ` + "```" + `
}
`

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 2, stats.suggestions)
	assert.Equal(t, 1, stats.comments)
	assert.Equal(t, expected, result)
}

func TestTransformMultiLineChange(t *testing.T) {
	before := `func foo() {
	line1 := 1
	line2 := 2
	line3 := 3
}
`

	after := `func foo() {
	newLine1 := "a"
	newLine2 := "b"
}
`

	// range -2 means 3 lines are being replaced
	expected := "func foo() {\n" +
		"\tline1 := 1\n" +
		"\tline2 := 2\n" +
		"\tline3 := 3\n" +
		"\t// ╓───── new" + headerFieldSep + "range -2\n" +
		"\t// ║ ```suggestion\n" +
		"\t// ║ \tnewLine1 := \"a\"\n" +
		"\t// ║ \tnewLine2 := \"b\"\n" +
		"\t// ║ ```\n" +
		"}\n"

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformDeletion(t *testing.T) {
	before := `func foo() {
	keep := 1
	delete1 := 2
	delete2 := 3
	alsoKeep := 4
}
`

	after := `func foo() {
	keep := 1
	alsoKeep := 4
}
`

	expected := `func foo() {
	keep := 1
	delete1 := 2
	delete2 := 3
	// ╓───── new` + headerFieldSep + `range -1
	// ║ ` + "```" + `suggestion
	// ║ ` + "```" + `
	alsoKeep := 4
}
`

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformPythonFile(t *testing.T) {
	before := `def example():
    old_code = "change me"
    return True
`

	after := `def example():
    new_code = "changed"
    return True
`

	expected := `def example():
    old_code = "change me"
    # ╓───── new
    # ║ ` + "```" + `suggestion
    # ║     new_code = "changed"
    # ║ ` + "```" + `
    return True
`

	result, stats := transformFileWithSuggestions(before, after, "test.py")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformCodeCommentAlone(t *testing.T) {
	before := `func foo() {
	x := 1
	y := 2
}
`

	after := `func foo() {
	x := 1
	// this is a review comment
	y := 2
}
`

	expected := `func foo() {
	x := 1
	// ╓───── new
	// ║ this is a review comment
	y := 2
}
`

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 0, stats.suggestions)
	assert.Equal(t, 1, stats.comments)
	assert.Equal(t, expected, result)
}

func TestTransformCraftCommentNextToCodeChange(t *testing.T) {
	before := `func foo() {
	x := 1
	y := 2
}
`

	// A craft comment directly above an edited line doesn't get in the way
	after := `func foo() {
	x := 1
	// ╓───── new
	// ║ existing craft comment
	newY := 22
}
`

	expected := `func foo() {
	x := 1
	// ╓───── new
	// ║ existing craft comment
	y := 2
	// ╓───── new
	// ║ ` + "```" + `suggestion
	// ║ 	newY := 22
	// ║ ` + "```" + `
}
`

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformCraftCommentOnChangedLine(t *testing.T) {
	before := `a
b
c
`

	// Existing comment thread on a line that was then edited
	after := `a
B
// ╓───── @alice ─ at 2025-01-15 12:34 ─ prrc kwDOPgi5ks6AAA111
// ║ Should this be uppercase?
c
`

	expected := `a
b
// ╓───── @alice ─ at 2025-01-15 12:34 ─ prrc kwDOPgi5ks6AAA111
// ║ Should this be uppercase?
// ╓───── new
// ║ ` + "```" + `suggestion
// ║ B
// ║ ` + "```" + `
c
`

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformPreservesPureCraftComments(t *testing.T) {
	before := `func foo() {
	x := 1
	y := 2
}
`

	after := `func foo() {
	// ╓───── new
	// ║ a standalone craft comment
	x := 1
	y := 2
}
`

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, suggestStats{}, stats)
	assert.Equal(t, after, result)
}

func TestTransformPreservesOutdatedSection(t *testing.T) {
	before := "a\nb\n"
	// As serialized: the file's own trailing newline, then a blank line, then the section
	after := "a\nB\n\n\n// ━━━━━━━━━ outdated comments\n// ╓───── @bob ─ outdated ─ origline 9 ─ prrc x\n// ║ old"

	expected := "a\nb\n// ╓───── new\n// ║ ```suggestion\n// ║ B\n// ║ ```\n\n\n// ━━━━━━━━━ outdated comments\n// ╓───── @bob ─ outdated ─ origline 9 ─ prrc x\n// ║ old"

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformInsertAtTop(t *testing.T) {
	before := "a\nb\n"
	after := "new\na\nb\n"

	expected := "a\n// ╓───── new\n// ║ ```suggestion\n// ║ new\n// ║ a\n// ║ ```\nb\n"

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, 1, stats.suggestions)
	assert.Equal(t, expected, result)
}

func TestTransformIgnoresTrailingWhitespace(t *testing.T) {
	before := "a  \nb\n"
	after := "a\nb\n"

	result, stats := transformFileWithSuggestions(before, after, "test.go")

	assert.Equal(t, suggestStats{}, stats)
	assert.Equal(t, after, result)
}

func TestCodeChangeLines(t *testing.T) {
	head := "a\nb\nc\nd\n"

	// Only craft comments added, in a different comment syntax: no changes
	assert.Empty(t, codeChangeLines(head, "a\n<!-- ╓───── new\n<!-- ║ hi\nb\nc\nd\n"))

	// Craft comments plus outdated section: no changes
	assert.Empty(t, codeChangeLines(head, "a\nb\nc\nd\n\n\n// ━━━━━━━━━ outdated comments\n// ╓───── @x ─ prrc y\n// ║ z"))

	// Edits on lines 2 and 4
	assert.Equal(t, []int{2, 4}, codeChangeLines(head, "a\nB\nc\n// ╓───── new\n// ║ hi\nD\n"))
}
