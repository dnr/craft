package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
	"github.com/spf13/cobra"
)

var suggestCmd = &cobra.Command{
	Use:   "suggest",
	Short: "Convert code edits to suggestion comments",
	Long: `Converts direct code edits into craft suggestion comments.

This compares your working copy (ignoring craft comments) against the PR head
commit, turns each difference into a comment, and restores the original code:

- Changed or deleted lines become suggestion blocks
- Added lines that are all code comments become regular craft comments
- Other added lines become a suggestion on the line above them
- Existing craft comments are kept as they are

The workflow is:
1. Make direct edits to the code (as if you were the author)
2. Run 'craft suggest' to convert those edits to suggestion comments
3. Review the generated suggestions
4. Run 'craft send' to post the suggestions to GitHub

Examples:
  craft suggest            Convert edits and commit
  craft suggest --dry-run  Show what would be done without changing files`,
	RunE: runSuggest,
	Args: cobra.NoArgs,
}

var flagSuggestDryRun bool

func init() {
	suggestCmd.Flags().BoolVar(&flagSuggestDryRun, "dry-run", false, "Show what would be done without modifying files")
	rootCmd.AddCommand(suggestCmd)
}

type suggestStats struct {
	suggestions int
	comments    int
}

func runSuggest(cmd *cobra.Command, args []string) error {
	vcs, err := DetectVCS(".")
	if err != nil {
		return err
	}
	fmt.Printf("Using %s repository at %s\n", vcs.Name(), vcs.Root())

	// Read PR state to get head commit
	opts := SerializeOptions{FS: DirFS(vcs.Root()), VCS: vcs}
	pr, err := Deserialize(opts)
	if err != nil {
		return fmt.Errorf("reading PR state: %w", err)
	}
	if pr.HeadRefOID == "" {
		return fmt.Errorf("no head commit in PR-STATE.txt, run 'craft get' first")
	}
	fmt.Printf("PR head: %s\n", shortOID(pr.HeadRefOID))

	files, err := vcs.GetModifiedFiles(pr.HeadRefOID)
	if err != nil {
		return fmt.Errorf("getting modified files: %w", err)
	}

	var total suggestStats
	for _, path := range files {
		if path == prStateFile {
			continue
		}
		stats, err := suggestFile(vcs, pr.HeadRefOID, path, flagSuggestDryRun)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: %s: %v\n", path, err)
			continue
		}
		total.suggestions += stats.suggestions
		total.comments += stats.comments
	}

	fmt.Printf("\nResults:\n")
	fmt.Printf("  %d suggestions created\n", total.suggestions)
	fmt.Printf("  %d craft comments created\n", total.comments)

	if !flagSuggestDryRun && total != (suggestStats{}) {
		fmt.Print("\nCommitting changes... ")
		commitMsg := fmt.Sprintf("craft: convert %d edits to suggestions", total.suggestions+total.comments)
		if err := vcs.Commit(commitMsg); err != nil {
			return fmt.Errorf("committing: %w", err)
		}
		fmt.Println("done")
	}

	return nil
}

// suggestFile converts code edits in one file to craft comments.
func suggestFile(vcs VCS, headCommit, path string, dryRun bool) (suggestStats, error) {
	head, err := vcs.GetFileAtCommit(headCommit, path)
	if err != nil {
		return suggestStats{}, fmt.Errorf("not in PR head, skipping (new file?)")
	}
	fullPath := filepath.Join(vcs.Root(), path)
	current, err := os.ReadFile(fullPath)
	if err != nil {
		return suggestStats{}, err
	}

	content, stats := transformFileWithSuggestions(head, string(current), path)
	if stats == (suggestStats{}) {
		return stats, nil
	}

	if dryRun {
		fmt.Printf("\n--- %s (dry-run) ---\n", path)
		for i, line := range strings.Split(content, "\n") {
			fmt.Printf("%4d: %s\n", i+1, line)
		}
		return stats, nil
	}
	if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
		return stats, fmt.Errorf("writing file: %w", err)
	}
	fmt.Printf("  %s: %d suggestions, %d comments\n", path, stats.suggestions, stats.comments)
	return stats, nil
}

// transformFileWithSuggestions converts code edits in current (relative to head)
// into craft comments, keeping existing craft comments. The code in the result
// is head's, i.e. the edits themselves are reverted.
func transformFileWithSuggestions(head, current, path string) (string, suggestStats) {
	style := getCommentStyle(path)
	headLines := strings.Split(head, "\n")
	cur := splitCraftLines(strings.Split(current, "\n"))

	// Existing craft comments attached to current code lines j1+1..j2
	craftIn := func(j1, j2 int) []string {
		var lines []string
		for j := j1 + 1; j <= j2; j++ {
			lines = append(lines, cur.craftAfter[j]...)
		}
		return lines
	}

	var stats suggestStats
	out := append([]string(nil), cur.craftAfter[0]...)
	for _, op := range diffLines(headLines, cur.code) {
		oldLines, newLines := headLines[op.I1:op.I2], cur.code[op.J1:op.J2]
		switch op.Tag {
		case 'e':
			for k, line := range oldLines {
				out = append(out, line)
				out = append(out, cur.craftAfter[op.J1+k+1]...)
			}
		case 'i':
			// Lines inserted after head line I1, which (along with any craft
			// comments on it) is already in out.
			out = append(out, craftIn(op.J1, op.J2)...)
			above := headLines[op.I1-1]
			if allCodeComments(newLines, style) {
				out = append(out, codeCommentToCraft(style, getIndent(above), newLines)...)
				stats.comments++
			} else {
				// Suggest replacing the line above with itself plus the new lines
				out = append(out, suggestionLines(style, getIndent(above), 1, append([]string{above}, newLines...))...)
				stats.suggestions++
			}
		case 'r', 'd':
			out = append(out, oldLines...)
			out = append(out, craftIn(op.J1, op.J2)...)
			out = append(out, suggestionLines(style, getIndent(oldLines[len(oldLines)-1]), len(oldLines), newLines)...)
			stats.suggestions++
		}
	}
	out = append(out, cur.trailer...)

	if stats == (suggestStats{}) {
		return current, stats
	}
	return strings.Join(out, "\n"), stats
}

// diffLines diffs two files' lines, ignoring trailing whitespace.
// Insertions at the very top are folded into a replacement of the first line,
// so that every opcode has a head line to attach a comment to.
func diffLines(a, b []string) []difflib.OpCode {
	trim := func(lines []string) []string {
		out := make([]string, len(lines))
		for i, l := range lines {
			out[i] = strings.TrimRight(l, " \t\r")
		}
		return out
	}
	ops := difflib.NewMatcherWithJunk(trim(a), trim(b), false, nil).GetOpCodes()

	if len(ops) >= 2 && ops[0].Tag == 'i' && ops[0].I1 == 0 && ops[1].Tag == 'e' {
		ops[0] = difflib.OpCode{Tag: 'r', I1: 0, I2: 1, J1: 0, J2: ops[0].J2 + 1}
		ops[1].I1++
		ops[1].J1++
		if ops[1].I1 == ops[1].I2 {
			ops = append(ops[:1], ops[2:]...)
		}
	}
	return ops
}

// codeChangeLines returns the head line numbers where current's code (ignoring
// craft comments) differs from head.
func codeChangeLines(head, current string) []int {
	code, _ := stripCraftLines(strings.Split(current, "\n"))
	var lines []int
	for _, op := range diffLines(strings.Split(head, "\n"), code) {
		if op.Tag != 'e' {
			lines = append(lines, op.I1+1)
		}
	}
	return lines
}

// CheckForNonCraftChanges checks if there are any code changes that haven't been
// converted to craft comments/suggestions. Returns an error if found.
func CheckForNonCraftChanges(vcs VCS, headCommit string) error {
	files, err := vcs.GetModifiedFiles(headCommit)
	if err != nil {
		return err
	}

	var problems []string
	for _, path := range files {
		if path == prStateFile {
			continue
		}
		current, err := os.ReadFile(filepath.Join(vcs.Root(), path))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: deleted", path))
			continue
		}
		head, err := vcs.GetFileAtCommit(headCommit, path)
		if err != nil {
			// Not in the PR head. That's fine if it only holds comments on a file
			// the PR deleted.
			code, _ := stripCraftLines(strings.Split(string(current), "\n"))
			if strings.TrimSpace(strings.Join(code, "")) != "" {
				problems = append(problems, fmt.Sprintf("%s: new file", path))
			}
			continue
		}
		for _, line := range codeChangeLines(head, string(current)) {
			problems = append(problems, fmt.Sprintf("%s:%d: code change", path, line))
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("found non-craft code changes:\n  %s\n\nRun 'craft suggest' to convert code changes to suggestions", strings.Join(problems, "\n  "))
	}
	return nil
}

// isCodeCommentLine checks if a line is a code comment (starts with comment prefix).
func isCodeCommentLine(line string, style commentStyle) bool {
	return strings.HasPrefix(strings.TrimSpace(line), style.linePrefix)
}

// allCodeComments checks if lines are all code comments or blank, with at least one comment.
func allCodeComments(lines []string, style commentStyle) bool {
	found := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !isCodeCommentLine(line, style) {
			return false
		}
		found = true
	}
	return found
}

// suggestionLines creates a suggestion comment replacing the rangeLen lines
// ending at the line it's attached to.
func suggestionLines(style commentStyle, indent string, rangeLen int, newLines []string) []string {
	h := Header{IsNew: true}
	if rangeLen > 1 {
		h.Range = -(rangeLen - 1)
	}
	line := func(box, content string) string {
		return indent + formatCraftLine(style.linePrefix, box, content)
	}
	lines := []string{line(boxThread, formatHeader(h)), line(boxBody, "```suggestion")}
	for _, l := range newLines {
		lines = append(lines, line(boxBody, l))
	}
	return append(lines, line(boxBody, "```"))
}

// codeCommentToCraft converts code comments to a new craft comment.
func codeCommentToCraft(style commentStyle, indent string, commentLines []string) []string {
	lines := []string{indent + formatCraftLine(style.linePrefix, boxThread, formatHeader(Header{IsNew: true}))}
	for _, l := range commentLines {
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), style.linePrefix))
		lines = append(lines, indent+formatCraftLine(style.linePrefix, boxBody, text))
	}
	return lines
}
