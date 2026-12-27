package config

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// position is the place a setting was written: a line of a file, or the name of
// an environment variable, which has no line.
type position struct {
	file string
	line int
}

func (p position) String() string {
	if p.line == 0 {
		return p.file
	}
	return p.file + ":" + strconv.Itoa(p.line)
}

// wrap adds the position to an error about something the operator wrote there.
func (p position) wrap(err error) error {
	if p == (position{}) {
		return err
	}
	return fmt.Errorf("%s: %w", p, err)
}

// problem is one finding about the setting at path.
type problem struct {
	at   position
	path string
	text string
}

func (p problem) String() string {
	text := strings.TrimSpace(p.path + " " + p.text)
	if p.at == (position{}) {
		return text
	}
	return p.at.String() + ": " + text
}

// report collects everything that is wrong with a configuration, so that an
// operator can fix all of it in one go.
type report struct {
	// placed holds the position of every setting that was written.
	placed map[string]position
	// unusable holds the settings whose value could not be read. Their fields
	// keep the defaults, so later findings about them would be misleading.
	unusable map[string]bool
	problems []problem
	warnings []problem
}

func newReport() *report {
	return &report{placed: map[string]position{}, unusable: map[string]bool{}}
}

// place records where the setting at path was written.
func (r *report) place(path string, at position) {
	if at != (position{}) {
		r.placed[path] = at
	}
}

// written reports whether a file or a variable provides the setting.
func (r *report) written(path string) bool {
	_, ok := r.placed[path]
	return ok
}

// locate returns the position of the setting, or of the closest section around
// it when the setting itself is missing.
func (r *report) locate(path string) position {
	for ; ; path = parent(path) {
		if at, ok := r.placed[path]; ok || path == "" {
			return at
		}
	}
}

// fail records a setting whose value cannot be used.
func (r *report) fail(path string, at position, format string, args ...any) {
	r.unusable[path] = true
	r.add(path, at, format, args...)
}

// reject records a rule that the setting breaks. It says nothing about a setting
// that could not be read in the first place.
func (r *report) reject(path, format string, args ...any) {
	if !r.isUnusable(path) {
		r.add(path, r.locate(path), format, args...)
	}
}

func (r *report) add(path string, at position, format string, args ...any) {
	r.problems = append(r.problems, problem{at, path, fmt.Sprintf(format, args...)})
}

// warn records something that works but is probably not intended.
func (r *report) warn(path, format string, args ...any) {
	r.warnings = append(r.warnings, problem{r.locate(path), path, fmt.Sprintf(format, args...)})
}

// missingVariable warns that the setting names a variable that is not set.
func (r *report) missingVariable(name, path string, at position) {
	r.warnings = append(r.warnings, problem{at, path, "names the environment variable " + name + ", which is not set"})
}

// forget drops the warnings about the settings below path.
func (r *report) forget(path string) {
	r.warnings = slices.DeleteFunc(r.warnings, func(warning problem) bool {
		return strings.HasPrefix(warning.path, path+".")
	})
}

// isUnusable reports whether the setting or a section around it was unreadable.
func (r *report) isUnusable(path string) bool {
	for ; ; path = parent(path) {
		if r.unusable[path] {
			return true
		}
		if path == "" {
			return false
		}
	}
}

// err returns all problems as one error, or nil.
func (r *report) err() error {
	lines := lines(r.problems)
	switch len(lines) {
	case 0:
		return nil
	case 1:
		return errors.New(lines[0])
	default:
		return fmt.Errorf("the configuration has %d problems:\n%s", len(lines), strings.Join(lines, "\n"))
	}
}

// lines renders findings sorted by file, line, and setting, without repeats.
func lines(findings []problem) []string {
	slices.SortFunc(findings, func(a, b problem) int {
		return cmp.Or(
			cmp.Compare(a.at.file, b.at.file),
			cmp.Compare(a.at.line, b.at.line),
			cmp.Compare(a.path, b.path),
			cmp.Compare(a.text, b.text),
		)
	})
	var out []string
	for _, finding := range slices.Compact(findings) {
		out = append(out, finding.String())
	}
	return out
}

// join appends a key to a path.
func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// item appends a list index to a path.
func item(path string, index int) string {
	return path + "[" + strconv.Itoa(index) + "]"
}

// parent removes the last key or index from a path. The parent of a top-level
// key is "", which stands for the whole document.
func parent(path string) string {
	return path[:max(strings.LastIndexAny(path, ".["), 0)]
}

// didYouMean suggests the candidate that is closest to a misspelled name. It
// returns "" when none is close.
func didYouMean(name string, candidates []string) string {
	best, limit := "", min((len(name)+1)/2, max(2, len(name)/3))
	for _, candidate := range slices.Sorted(slices.Values(candidates)) {
		if distance := editDistance(name, candidate); distance <= limit {
			best, limit = candidate, distance-1
		}
	}
	if best == "" {
		return ""
	}
	return "; did you mean " + best + "?"
}

// editDistance counts the bytes to insert, remove, or replace to turn a into b.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			substitute := diagonal
			if a[i] != b[j] {
				substitute++
			}
			diagonal = row[j+1]
			row[j+1] = min(substitute, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}
