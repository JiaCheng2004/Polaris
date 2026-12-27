package contract_test

import (
	"path/filepath"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// Everything that is released together names the same version. The release workflow checks
// only that the tag agrees with the first of these files.
func TestPartsOfAReleaseHaveTheSameVersion(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	type document struct {
		Version  string
		Info     struct{ Version string }
		Packages map[string]struct{ Version string }
	}
	parse := func(file string) document {
		t.Helper()
		var parsed document
		if err := yaml.Unmarshal([]byte(read(t, filepath.Join(root, file))), &parsed); err != nil { // JSON is YAML, too
			t.Fatalf("%s: %v", file, err)
		}
		return parsed
	}

	want := parse("sdk/typescript/package.json").Version
	found := map[string]string{
		"spec/openapi/polaris.v1.yaml":  parse("spec/openapi/polaris.v1.yaml").Info.Version,
		"spec/asyncapi/polaris.v1.yaml": parse("spec/asyncapi/polaris.v1.yaml").Info.Version,
		"web/console/package.json":      parse("web/console/package.json").Version,
	}
	for _, project := range []string{"sdk/typescript", "web/console"} {
		lock := parse(project + "/package-lock.json")
		found[project+"/package-lock.json"] = lock.Version
		found[project+"/package-lock.json, root package"] = lock.Packages[""].Version
	}
	// The newest section of the changelog becomes the notes of the release.
	if newest := regexp.MustCompile(`(?m)^## \[(\d[^]]*)\]`).FindStringSubmatch(read(t, filepath.Join(root, "CHANGELOG.md"))); newest != nil {
		found["CHANGELOG.md"] = newest[1]
	}
	// The commands that install Polaris name it, too.
	installed := regexp.MustCompile(`(?:/polaris:|/polaris_|/download/v|/client@v)(\d+\.\d+\.\d+(?:-[\w.]+)?)`)
	for _, file := range []string{"README.md", "README.zh-CN.md"} {
		commands := installed.FindAllStringSubmatch(read(t, filepath.Join(root, file)), -1)
		if len(commands) != 4 {
			t.Errorf("%s names a version %d times, not 4 times", file, len(commands))
		}
		for _, command := range commands {
			if command[1] != want {
				t.Errorf("%s installs the version %q, sdk/typescript/package.json has %q", file, command[1], want)
			}
		}
	}
	for file, version := range found {
		if version == "" || version != want {
			t.Errorf("%s has the version %q, sdk/typescript/package.json %q", file, version, want)
		}
	}
	if len(found) != 8 {
		t.Errorf("found the versions %v", found)
	}
}
