package contract_test

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	documentLink = regexp.MustCompile(`docs/([A-Za-z_]+\.md)#([\w-]+)`)
	heading      = regexp.MustCompile(`(?m)^#{1,6} +(.+)$`)
	fencedBlock  = regexp.MustCompile("(?ms)^```.*?^```")
	notInAnchor  = regexp.MustCompile(`[^\w\- ]`)
)

// The build of the documentation checks the links between its pages. This checks those that
// lead into them: from the console, scripts, workflows and the files of the root.
func TestLinksIntoTheDocumentation(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	anchors := map[string]map[string]bool{}
	pages, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("found no documents: %v", err)
	}
	for _, page := range pages {
		names := map[string]bool{}
		for _, match := range heading.FindAllStringSubmatch(fencedBlock.ReplaceAllString(read(t, page), ""), -1) {
			names[strings.ReplaceAll(notInAnchor.ReplaceAllString(strings.ToLower(match[1]), ""), " ", "-")] = true
		}
		anchors[filepath.Base(page)] = names
	}

	links := 0
	check := func(path string) {
		for _, match := range documentLink.FindAllStringSubmatch(read(t, path), -1) {
			links++
			if !anchors[match[1]][match[2]] {
				t.Errorf("%s links to %s, which does not exist", strings.TrimPrefix(path, root), match[0])
			}
		}
	}
	for _, pattern := range []string{"*.md", ".github/*.md"} {
		files, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			check(file)
		}
	}
	for _, directory := range []string{".github", "cmd", "config", "deployments", "examples", "internal", "pkg", "scripts", "sdk", "web/console/src"} {
		err := filepath.WalkDir(filepath.Join(root, directory), func(path string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case entry.IsDir() && (entry.Name() == "node_modules" || entry.Name() == "dist"):
				return fs.SkipDir
			case entry.Type().IsRegular():
				check(path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if links == 0 {
		t.Error("found no links, so this test checks nothing")
	}
}
