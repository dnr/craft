package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"rsc.io/markdown"
)

const (
	// Box drawing characters for craft comments
	boxThread = "╓" // start of new thread (header line)
	boxReply  = "╟" // reply within thread (header line)
	boxBody   = "║" // body line

	headerStart    = "─────"
	headerFieldSep = " ─ "
	prStateFile    = "PR-STATE.txt"
	defaultWrap    = 80 // Default wrap width for comment text

	outdatedCommentsHeader = "━━━━━━━━━ outdated comments"
)

// getIndent returns the leading whitespace of a line.
func getIndent(line string) string {
	for i, c := range line {
		if c != ' ' && c != '\t' {
			return line[:i]
		}
	}
	return line // all whitespace
}

// wrapCommentBody wraps a comment body to fit within the given width,
// accounting for the prefix that will be added to each line.
func wrapCommentBody(body string, prefixLen int) string {
	width := defaultWrap - prefixLen
	if width < 20 {
		width = 20 // minimum reasonable width
	}

	p := markdown.Parser{}
	doc := p.Parse(body)
	wrapped := Wrap(doc, width)
	result := markdown.Format(wrapped)

	// Trim trailing newline that Format adds
	return strings.TrimSuffix(result, "\n")
}

// unwrapCommentBody joins soft-wrapped lines in a comment body.
func unwrapCommentBody(body string) string {
	p := markdown.Parser{}
	doc := p.Parse(body)
	unwrapped := Unwrap(doc)
	result := markdown.Format(unwrapped)

	// Trim trailing newline that Format adds
	return strings.TrimSuffix(result, "\n")
}

// commentStyle defines how comments work for a language.
type commentStyle struct {
	linePrefix string // e.g., "//" or "#"
}

var commentStyles = map[string]commentStyle{
	".go":    {linePrefix: "//"},
	".js":    {linePrefix: "//"},
	".ts":    {linePrefix: "//"},
	".tsx":   {linePrefix: "//"},
	".jsx":   {linePrefix: "//"},
	".java":  {linePrefix: "//"},
	".c":     {linePrefix: "//"},
	".cpp":   {linePrefix: "//"},
	".cc":    {linePrefix: "//"},
	".h":     {linePrefix: "//"},
	".hpp":   {linePrefix: "//"},
	".rs":    {linePrefix: "//"},
	".swift": {linePrefix: "//"},
	".kt":    {linePrefix: "//"},
	".scala": {linePrefix: "//"},
	".py":    {linePrefix: "#"},
	".rb":    {linePrefix: "#"},
	".sh":    {linePrefix: "#"},
	".bash":  {linePrefix: "#"},
	".zsh":   {linePrefix: "#"},
	".pl":    {linePrefix: "#"},
	".pm":    {linePrefix: "#"},
	".r":     {linePrefix: "#"},
	".R":     {linePrefix: "#"},
	".yaml":  {linePrefix: "#"},
	".yml":   {linePrefix: "#"},
	".toml":  {linePrefix: "#"},
	".tf":    {linePrefix: "#"},
	".lua":   {linePrefix: "--"},
	".hs":    {linePrefix: "--"},
	".sql":   {linePrefix: "--"},
	".elm":   {linePrefix: "--"},
	".erl":   {linePrefix: "%"},
	".ex":    {linePrefix: "#"},
	".exs":   {linePrefix: "#"},
	".clj":   {linePrefix: ";;"},
	".lisp":  {linePrefix: ";;"},
	".scm":   {linePrefix: ";;"},
	".vim":   {linePrefix: "\""},
	".el":    {linePrefix: ";;"},
	".cs":    {linePrefix: "//"},
	".php":   {linePrefix: "//"},
	".proto": {linePrefix: "//"},
	".bzl":   {linePrefix: "#"},
	".nix":   {linePrefix: "#"},
	".mk":    {linePrefix: "#"},
	// Matched by full file name
	"Makefile":   {linePrefix: "#"},
	"Dockerfile": {linePrefix: "#"},
	"BUILD":      {linePrefix: "#"},
}

// getCommentStyle returns the comment style used when writing craft comments.
// Parsing doesn't depend on it (see craftLineRe).
func getCommentStyle(path string) commentStyle {
	if style, ok := commentStyles[filepath.Ext(path)]; ok {
		return style
	}
	if style, ok := commentStyles[filepath.Base(path)]; ok {
		return style
	}
	// Default to // for unknown extensions
	return commentStyle{linePrefix: "//"}
}

// formatCraftLine formats a line of craft content for a source file.
// boxChar should be boxThread, boxReply, or boxBody.
// For headers (starting with ─), no space between box char and content: ╓─────
// For body lines, space after box char: ║ text
func formatCraftLine(linePrefix, boxChar, content string) string {
	if strings.HasPrefix(content, "─") {
		return linePrefix + " " + boxChar + content
	}
	if content == "" {
		return linePrefix + " " + boxChar
	}
	return linePrefix + " " + boxChar + " " + content
}

// craftLineRe matches a craft line: optional indent, a short comment prefix made
// of punctuation (e.g. "//", "#", "--", "<!--"), a space, then a box char. The
// prefix is matched loosely so that comments written by an editor with a
// different idea of the comment syntax (e.g. vim's 'commentstring') are still
// recognized.
var craftLineRe = regexp.MustCompile(`^\s*[^\s\w]{1,4} (` + boxThread + `|` + boxReply + `|` + boxBody + `) ?(.*)$`)

// parseCraftLine checks if a line is a craft comment line.
// Returns the box char and remaining content.
func parseCraftLine(line string) (boxChar, content string, ok bool) {
	m := craftLineRe.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// isOutdatedHeader checks if a line is the header of the outdated comments section.
func isOutdatedHeader(line string) bool {
	return strings.HasSuffix(strings.TrimSpace(line), outdatedCommentsHeader)
}

// craftSplit is a file's content separated into code and craft comments.
type craftSplit struct {
	code []string
	// craftAfter[n] holds the craft lines that follow code line n (1-based;
	// 0 means before the first line).
	craftAfter map[int][]string
	// trailer holds the outdated comments section, including the blank line
	// that serialization puts before it.
	trailer []string
}

// splitCraftLines separates craft comment lines from code lines.
func splitCraftLines(lines []string) craftSplit {
	s := craftSplit{craftAfter: make(map[int][]string)}
	for i, line := range lines {
		if isOutdatedHeader(line) {
			if n := len(s.code); n > 0 && s.code[n-1] == "" {
				s.code = s.code[:n-1]
				s.trailer = append(s.trailer, "")
			}
			s.trailer = append(s.trailer, lines[i:]...)
			break
		}
		if _, _, ok := parseCraftLine(line); ok {
			s.craftAfter[len(s.code)] = append(s.craftAfter[len(s.code)], line)
		} else {
			s.code = append(s.code, line)
		}
	}
	return s
}

// stripCraftLines removes craft comments and the outdated comments section.
// Returns the remaining lines and whether anything was removed.
func stripCraftLines(lines []string) ([]string, bool) {
	code := splitCraftLines(lines).code
	return code, len(code) != len(lines)
}

// Header represents a parsed comment header.
type Header struct {
	Author     string
	Timestamp  time.Time
	NodeID     string // Full node ID like "PRRC_kwDOPgi5ks6ZBMOo"
	IsNew      bool
	IsFile     bool // file-level comment
	Range      int  // negative number for range comments (e.g., -12 means 12 lines above)
	IsOutdated bool // code has changed since comment was made
	IsResolved bool // thread has been resolved
	OrigLine   int  // original line number (for outdated threads)

	ReviewState ReviewState // set for review bodies in PR-STATE.txt
}

// formatNodeID converts a full node ID to the short format for headers.
// "PRRC_kwDOPgi5ks6ZBMOo" -> "prrc kwDOPgi5ks6ZBMOo"
func formatNodeID(id string) string {
	if id == "" {
		return ""
	}
	idx := strings.Index(id, "_")
	if idx == -1 {
		return strings.ToLower(id)
	}
	prefix := strings.ToLower(id[:idx])
	suffix := id[idx+1:]
	return prefix + " " + suffix
}

// parseNodeID converts the short format back to full node ID.
// "prrc kwDOPgi5ks6ZBMOo" -> "PRRC_kwDOPgi5ks6ZBMOo"
func parseNodeID(s string) string {
	if s == "" {
		return ""
	}
	parts := strings.SplitN(s, " ", 2)
	if len(parts) == 1 {
		return strings.ToUpper(s)
	}
	return strings.ToUpper(parts[0]) + "_" + parts[1]
}

// formatHeader creates a header line from a Header struct.
// Result looks like: ────── @author ─ at 2025-01-15 12:34 ─ prrc xxx
func formatHeader(h Header) string {
	var fields []string

	if h.IsNew {
		fields = append(fields, "new")
	} else {
		if h.Author != "" {
			fields = append(fields, "@"+h.Author)
		}
		if !h.Timestamp.IsZero() {
			fields = append(fields, "at "+h.Timestamp.Format("2006-01-02 15:04"))
		}
	}

	if h.ReviewState != "" {
		fields = append(fields, "review "+strings.ToLower(string(h.ReviewState)))
	}

	if h.IsFile {
		fields = append(fields, "file")
	}

	if h.Range != 0 {
		fields = append(fields, fmt.Sprintf("range %d", h.Range))
	}

	if h.IsOutdated {
		fields = append(fields, "outdated")
	}

	if h.IsResolved {
		fields = append(fields, "resolved")
	}

	if h.OrigLine != 0 {
		fields = append(fields, fmt.Sprintf("origline %d", h.OrigLine))
	}

	if h.NodeID != "" {
		fields = append(fields, formatNodeID(h.NodeID))
	}

	return headerStart + " " + strings.Join(fields, headerFieldSep)
}

// parseHeader parses a header line into a Header struct.
// Accepts headers starting with ───── (trailing dashes optional for backwards compat).
func parseHeader(line string) (Header, bool) {
	if !strings.HasPrefix(line, headerStart) {
		return Header{}, false
	}

	// Strip leading delimiter and optional trailing delimiter
	content := strings.TrimPrefix(line, headerStart)
	content = strings.TrimSuffix(content, headerStart) // optional, for backwards compat
	content = strings.TrimSpace(content)

	if content == "" {
		return Header{}, false
	}

	h := Header{}
	fields := strings.Split(content, headerFieldSep)

	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}

		switch {
		case field == "new":
			h.IsNew = true
		case field == "file":
			h.IsFile = true
		case field == "outdated":
			h.IsOutdated = true
		case field == "resolved":
			h.IsResolved = true
		case strings.HasPrefix(field, "@"):
			h.Author = strings.TrimPrefix(field, "@")
		case strings.HasPrefix(field, "by "):
			h.Author = strings.TrimPrefix(field, "by ") // backwards compat
		case strings.HasPrefix(field, "at "):
			ts := strings.TrimPrefix(field, "at ")
			if t, err := time.Parse("2006-01-02 15:04", ts); err == nil {
				h.Timestamp = t
			}
		case strings.HasPrefix(field, "range "):
			fmt.Sscanf(field, "range %d", &h.Range)
		case strings.HasPrefix(field, "origline "):
			fmt.Sscanf(field, "origline %d", &h.OrigLine)
		case strings.HasPrefix(field, "review "):
			h.ReviewState = ReviewState(strings.ToUpper(strings.TrimPrefix(field, "review ")))
		case strings.HasPrefix(field, "prrc ") || strings.HasPrefix(field, "ic ") ||
			strings.HasPrefix(field, "prrt ") || strings.HasPrefix(field, "prr ") ||
			strings.HasPrefix(field, "pr "):
			h.NodeID = parseNodeID(field)
		}
	}

	return h, true
}

// Serialize writes the PR data to files in the filesystem. A failure on one
// file doesn't stop the others from being written; all errors are returned
// joined together.
func Serialize(pr *PullRequest, opts SerializeOptions) error {
	// Group threads by file path
	threadsByFile := make(map[string][]ReviewThread)
	for _, thread := range pr.ReviewThreads {
		threadsByFile[thread.Path] = append(threadsByFile[thread.Path], thread)
	}

	// Process each file, in sorted order for deterministic behavior
	var errs []error
	for _, path := range slices.Sorted(maps.Keys(threadsByFile)) {
		if err := serializeFileComments(opts.FS, path, threadsByFile[path]); err != nil {
			errs = append(errs, fmt.Errorf("serializing %s: %w", path, err))
		}
	}

	// Write PR-STATE.txt
	if err := serializePRState(pr, opts.FS); err != nil {
		errs = append(errs, fmt.Errorf("serializing PR state: %w", err))
	}

	return errors.Join(errs...)
}

// serializeFileComments writes review threads as comments into a source file.
func serializeFileComments(fsys fs.FS, path string, threads []ReviewThread) error {
	// Read original file (may not exist for deleted files)
	content, err := fs.ReadFile(fsys, path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("reading file: %w", err)
	}

	// Strip existing craft comments to make serialization idempotent
	var lines []string
	if content != nil {
		lines, _ = stripCraftLines(strings.Split(string(content), "\n"))
	}

	style := getCommentStyle(path)

	// Group in-bounds threads by line. LEFT side comments are on old/deleted
	// code, so they go in the outdated section along with out-of-bounds ones.
	threadsByLine := make(map[int][]ReviewThread)
	var outdated []ReviewThread
	for _, t := range threads {
		if t.DiffSide != DiffSideLeft && t.Line >= 1 && t.Line <= len(lines) {
			threadsByLine[t.Line] = append(threadsByLine[t.Line], t)
		} else {
			outdated = append(outdated, t)
		}
	}

	// Insert from the bottom up so earlier line numbers don't shift
	lineNums := slices.Sorted(maps.Keys(threadsByLine))
	slices.Reverse(lineNums)
	for _, line := range lineNums {
		lineThreads := threadsByLine[line]
		slices.SortStableFunc(lineThreads, func(a, b ReviewThread) int {
			return firstCommentTime(a).Compare(firstCommentTime(b))
		})
		indent := getIndent(lines[line-1])
		var commentLines []string
		for _, t := range lineThreads {
			commentLines = append(commentLines, formatThread(t, style, indent, false)...)
		}
		lines = slices.Insert(lines, line, commentLines...)
	}

	if len(outdated) > 0 {
		slices.SortStableFunc(outdated, func(a, b ReviewThread) int {
			return cmp.Compare(a.OriginalLine, b.OriginalLine)
		})
		lines = append(lines, "", style.linePrefix+" "+outdatedCommentsHeader)
		for _, t := range outdated {
			lines = append(lines, formatThread(t, style, "", true)...)
		}
	}

	return fsWriteFile(fsys, path, []byte(strings.Join(lines, "\n")))
}

func firstCommentTime(t ReviewThread) time.Time {
	if len(t.Comments) == 0 {
		return time.Time{}
	}
	return t.Comments[0].CreatedAt
}

// formatThread renders a thread as craft comment lines. Outdated threads go at
// the end of the file and record their original line instead of a range.
func formatThread(t ReviewThread, style commentStyle, indent string, outdated bool) []string {
	// Width of the line prefix, e.g. "\t// ║ "
	prefixLen := len(indent) + len(style.linePrefix) + 3

	var lines []string
	for i, c := range t.Comments {
		boxChar := boxReply
		if i == 0 {
			boxChar = boxThread
		}
		h := Header{
			Author:     c.Author.Login,
			Timestamp:  c.CreatedAt,
			NodeID:     c.ID,
			IsNew:      c.IsNew,
			IsFile:     t.SubjectType == SubjectTypeFile,
			IsOutdated: t.IsOutdated || outdated,
			IsResolved: t.IsResolved,
		}
		if outdated {
			h.OrigLine = t.OriginalLine
		} else if t.StartLine != nil && *t.StartLine != t.Line {
			h.Range = *t.StartLine - t.Line // negative
		}
		lines = append(lines, indent+formatCraftLine(style.linePrefix, boxChar, formatHeader(h)))
		for _, bodyLine := range strings.Split(wrapCommentBody(c.Body, prefixLen), "\n") {
			lines = append(lines, indent+formatCraftLine(style.linePrefix, boxBody, bodyLine))
		}
	}
	return lines
}

// prStateEntry is a top-level comment or review body in PR-STATE.txt.
type prStateEntry struct {
	header Header
	body   string
}

// serializePRState writes PR-STATE.txt with metadata, issue comments, and review bodies.
func serializePRState(pr *PullRequest, fsys fs.FS) error {
	var buf strings.Builder

	// PR metadata header
	metaFields := []string{
		"pr",
		fmt.Sprintf("number %d", pr.Number),
	}
	if pr.Author.Login != "" {
		metaFields = append(metaFields, "@"+pr.Author.Login)
	}
	metaFields = append(metaFields,
		formatNodeID(pr.ID),
		"head "+pr.HeadRefOID,
	)
	if pr.BaseRefOID != "" {
		metaFields = append(metaFields, "base "+pr.BaseRefOID)
	}
	buf.WriteString(headerStart + " " + strings.Join(metaFields, headerFieldSep) + "\n")

	// PR description body (informational only, ignored on deserialize)
	if pr.Body != "" {
		buf.WriteString(wrapCommentBody(pr.Body, 0) + "\n")
	}
	buf.WriteString("\n")

	var entries []prStateEntry
	for _, c := range pr.IssueComments {
		entries = append(entries, prStateEntry{
			header: Header{Author: c.Author.Login, Timestamp: c.CreatedAt, NodeID: c.ID, IsNew: c.IsNew},
			body:   c.Body,
		})
	}
	for _, r := range pr.Reviews {
		// Reviews with no body are just containers for line comments, unless
		// their state is interesting on its own.
		if r.Body == "" && r.State != ReviewStateApproved && r.State != ReviewStateChangesRequested {
			continue
		}
		at := r.CreatedAt
		if r.SubmittedAt != nil {
			at = *r.SubmittedAt
		}
		entries = append(entries, prStateEntry{
			header: Header{Author: r.Author.Login, Timestamp: at, NodeID: r.ID, ReviewState: r.State},
			body:   r.Body,
		})
	}
	// New comments have no timestamp; keep them at the end
	slices.SortStableFunc(entries, func(a, b prStateEntry) int {
		if a.header.IsNew != b.header.IsNew {
			if a.header.IsNew {
				return 1
			}
			return -1
		}
		return a.header.Timestamp.Compare(b.header.Timestamp)
	})

	for _, e := range entries {
		buf.WriteString(formatHeader(e.header) + "\n")
		if e.body != "" {
			buf.WriteString(wrapCommentBody(e.body, 0) + "\n")
		}
		buf.WriteString("\n")
	}

	return fsWriteFile(fsys, prStateFile, []byte(buf.String()))
}

// Deserialize reads PR data from files in the filesystem.
func Deserialize(opts SerializeOptions) (*PullRequest, error) {
	pr := &PullRequest{}

	// Read PR-STATE.txt first to get metadata
	stateContent, err := fs.ReadFile(opts.FS, prStateFile)
	if err != nil {
		return nil, fmt.Errorf("reading PR state: %w", err)
	}

	if err := deserializePRState(pr, string(stateContent)); err != nil {
		return nil, fmt.Errorf("parsing PR state: %w", err)
	}

	// Get list of files
	files, err := fsListFiles(opts)
	if err != nil {
		return nil, fmt.Errorf("listing files: %w", err)
	}

	// Read comments from each file
	for _, path := range files {
		threads, err := deserializeFileComments(opts.FS, path)
		if err != nil {
			if errors.Is(err, syscall.EISDIR) {
				// harmless error caused by submodules
				continue
			}
			if errors.Is(err, fs.ErrNotExist) {
				// file listed but not present (e.g., submodule in jj workspace)
				continue
			}
			return nil, fmt.Errorf("deserializing %s: %w", path, err)
		}
		pr.ReviewThreads = append(pr.ReviewThreads, threads...)
	}

	return pr, nil
}

// parsePRHeader parses the PR metadata line at the top of PR-STATE.txt into pr.
// Returns false if line isn't a PR metadata line.
func parsePRHeader(line string, pr *PullRequest) bool {
	content, ok := strings.CutPrefix(line, headerStart+" ")
	if !ok {
		return false
	}
	fields := strings.Split(content, headerFieldSep)
	if !slices.Contains(fields, "pr") {
		return false
	}
	for _, field := range fields {
		key, val, _ := strings.Cut(field, " ")
		switch {
		case key == "number":
			pr.Number, _ = strconv.Atoi(val)
		case key == "head":
			pr.HeadRefOID = val
		case key == "base":
			pr.BaseRefOID = val
		case key == "pr" && val != "":
			pr.ID = parseNodeID(field)
		case strings.HasPrefix(field, "@"):
			pr.Author.Login = field[1:]
		}
	}
	return true
}

// deserializePRState parses PR-STATE.txt into the PullRequest.
func deserializePRState(pr *PullRequest, content string) error {
	var current *Header
	var bodyLines []string

	flush := func() {
		if current == nil {
			return
		}
		// Unwrap soft-wrapped lines to restore original markdown
		body := unwrapCommentBody(strings.TrimSpace(strings.Join(bodyLines, "\n")))
		if current.ReviewState != "" {
			pr.Reviews = append(pr.Reviews, Review{
				ID:        current.NodeID,
				Author:    Actor{Login: current.Author},
				State:     current.ReviewState,
				Body:      body,
				CreatedAt: current.Timestamp,
			})
		} else {
			pr.IssueComments = append(pr.IssueComments, IssueComment{
				ID:        current.NodeID,
				Author:    Actor{Login: current.Author},
				Body:      body,
				CreatedAt: current.Timestamp,
				UpdatedAt: current.Timestamp,
				IsNew:     current.IsNew,
			})
		}
		current = nil
		bodyLines = nil
	}

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if parsePRHeader(trimmed, pr) {
			flush()
			continue
		}
		header, isHeader := parseHeader(trimmed)
		if !isHeader {
			// Body line for current comment (the PR description has no header and is skipped)
			if current != nil {
				bodyLines = append(bodyLines, line)
			}
			continue
		}
		flush()
		current = &header
	}

	flush()
	return nil
}

// deserializeFileComments parses craft comments from a source file.
func deserializeFileComments(fsys fs.FS, path string) ([]ReviewThread, error) {
	content, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, err
	}

	// Skip binary files or files that don't contain any box characters
	if bytes.IndexByte(content, 0) >= 0 {
		return nil, nil
	}
	hasBox := bytes.Contains(content, []byte(boxThread)) ||
		bytes.Contains(content, []byte(boxReply)) ||
		bytes.Contains(content, []byte(boxBody))
	if !hasBox {
		return nil, nil
	}

	var threads []ReviewThread
	var currentThread *ReviewThread
	var currentComment *ReviewComment
	var bodyLines []string
	var lastCodeLine int // Line number of the last non-craft line
	inOutdated := false  // Inside the outdated comments section at the end of the file

	flushComment := func() {
		if currentComment != nil {
			body := strings.TrimSpace(strings.Join(bodyLines, "\n"))
			// Unwrap soft-wrapped lines to restore original markdown
			currentComment.Body = unwrapCommentBody(body)
			if currentThread != nil {
				currentThread.Comments = append(currentThread.Comments, *currentComment)
			}
			currentComment = nil
			bodyLines = nil
		}
	}

	flushThread := func() {
		flushComment()
		if currentThread != nil && len(currentThread.Comments) > 0 {
			threads = append(threads, *currentThread)
		}
		currentThread = nil
	}

	lines := strings.Split(string(content), "\n")
	sourceLineNum := 0 // line number excluding craft comments
	for _, line := range lines {
		if isOutdatedHeader(line) {
			flushThread()
			inOutdated = true
			continue
		}

		// Check if this is a craft line
		boxChar, craftContent, isCraft := parseCraftLine(line)
		if !isCraft {
			// Non-craft line - this ends any current thread
			flushThread()
			sourceLineNum++
			lastCodeLine = sourceLineNum
			continue
		}

		// Check for header (starts with ─────)
		header, isHeader := parseHeader(craftContent)
		if !isHeader {
			// Body line (║)
			if currentComment != nil {
				bodyLines = append(bodyLines, craftContent)
			}
			continue
		}

		// Header line - flush current comment
		flushComment()

		// ╓ = new thread, ╟ = reply within same thread
		if currentThread == nil || boxChar == boxThread {
			flushThread()
			currentThread = &ReviewThread{
				Path:        path,
				Line:        lastCodeLine,
				DiffSide:    DiffSideRight, // Default
				SubjectType: SubjectTypeLine,
				IsOutdated:  inOutdated,
			}
			if header.IsFile {
				currentThread.SubjectType = SubjectTypeFile
			}
			if header.Range != 0 {
				startLine := lastCodeLine + header.Range
				currentThread.StartLine = &startLine
			}
		}

		currentComment = &ReviewComment{
			ID:        header.NodeID,
			Author:    Actor{Login: header.Author},
			CreatedAt: header.Timestamp,
			UpdatedAt: header.Timestamp,
			IsNew:     header.IsNew,
		}
	}

	flushThread()

	return threads, nil
}
