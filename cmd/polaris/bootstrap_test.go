package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/identity"
)

var acme = bootstrapNaming{
	Environment:      "live",
	OrganizationSlug: "acme", OrganizationName: "Acme",
	ProjectSlug: "production", ProjectName: "Production",
	PrincipalName: "Project administrator",
}

func peppers(t *testing.T, ids ...string) identity.PepperSet {
	t.Helper()
	values := make(map[string]string, len(ids))
	for _, id := range ids {
		values[id] = strings.Repeat(id, 32)
	}
	set, err := identity.NewPepperSet(ids[0], values)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestBootstrapCanBeRepeated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets", "bootstrap.json")
	first, isNew, err := planBootstrap(path, acme, peppers(t, "old"))
	if err != nil || !isNew {
		t.Fatal(isNew, err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0o600 {
		t.Fatalf("mode of the file = %v, %v", info.Mode(), err)
	}

	// Between the attempts the active pepper has been replaced, but the old one is still there.
	spaced := acme
	spaced.ProjectName = "  Production "
	again, isNew, err := planBootstrap(path, spaced, peppers(t, "new", "old"))
	if err != nil || isNew || !reflect.DeepEqual(again, first) {
		t.Fatalf("the second attempt creates %+v, %v\nthe first %+v", again, err, first)
	}

	var stored bootstrapFile
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &stored); err != nil {
		t.Fatal(err)
	}
	key, err := identity.ParseAPIKey(stored.APIKey)
	if err != nil || key.CredentialID != first.Credential.ID || stored.APIKeyID != first.Credential.ID ||
		stored.ProjectID != first.Project.ID || stored.ProjectName != "Production" {
		t.Errorf("file = %+v, %v", stored, err)
	}

	other, _, err := planBootstrap(filepath.Join(t.TempDir(), "bootstrap.json"), acme, peppers(t, "old"))
	if err != nil || other.Project.ID != first.Project.ID || other.Principal.ID == first.Principal.ID || other.Credential.ID == first.Credential.ID {
		t.Errorf("another file does not lead to another administrator of the project: %+v, %v", other, err)
	}
}

func TestBootstrapRefusesUnusableFiles(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "bootstrap.json")
	if _, _, err := planBootstrap(path, acme, peppers(t, "old")); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	replaced := func(old, replacement string) []byte {
		if !bytes.Contains(valid, []byte(old)) {
			t.Fatalf("the file does not contain %q", old)
		}
		return bytes.Replace(valid, []byte(old), []byte(replacement), 1)
	}
	renamed := acme
	renamed.ProjectName = "Another"
	moved := acme
	moved.Environment = "staging"

	for name, test := range map[string]struct {
		content []byte
		mode    os.FileMode
		naming  bootstrapNaming
		peppers identity.PepperSet
		want    string
	}{
		"other names":       {naming: renamed, want: "written for other names"},
		"other environment": {naming: moved, want: "written for other names"},
		"pepper gone":       {peppers: peppers(t, "new"), want: `the pepper "old" is not configured any more`},
		"other pepper":      {content: replaced(`"pepper_id": "old"`, `"pepper_id": "new"`), peppers: peppers(t, "old", "new"), want: "do not belong together"},
		"readable":          {mode: 0o640, want: "must be 0600 and not 0640"},
		"other key":         {content: replaced(`"api_key": "plr_live_`, `"api_key": "plr_live_x`), want: "do not belong together"},
		"missing key":       {content: replaced(`"api_key"`, `"api_kee"`), want: "api_kee"},
		"repeated member":   {content: replaced("{", `{"version": 2,`), want: "version"},
		"second document":   {content: append(bytes.Clone(valid), "{}"...), want: "bootstrap.json"},
		"older version":     {content: replaced(`"version": 2`, `"version": 1`), want: "version 1, expected 2"},
		"no identifier":     {content: replaced(`"bootstrap_id": "`, `"bootstrap_id": "x`), want: "not a UUID"},
		"too large":         {content: append(bytes.Clone(valid), bytes.Repeat([]byte(" "), maxBootstrapFile)...), want: "larger than"},
		"empty":             {content: []byte{}, want: "delete it and repeat the command"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bootstrap.json")
			if test.content == nil {
				test.content = valid
			}
			if test.mode == 0 {
				test.mode = 0o600
			}
			if test.naming == (bootstrapNaming{}) {
				test.naming = acme
			}
			if test.peppers.ActiveID == "" {
				test.peppers = peppers(t, "old")
			}
			if err := os.WriteFile(path, test.content, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, test.mode); err != nil {
				t.Fatal(err)
			}
			_, _, err := planBootstrap(path, test.naming, test.peppers)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %v, want %q", err, test.want)
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(after, test.content) {
				t.Error("the file was changed")
			}
		})
	}

	link := filepath.Join(directory, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, directory} {
		if _, _, err := planBootstrap(path, acme, peppers(t, "old")); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, _, err := planBootstrap("", acme, peppers(t, "old")); err == nil || !strings.Contains(err.Error(), "--bootstrap-output") {
		t.Errorf("without a file: %v", err)
	}
}

func TestBootstrapLeavesNoFileForNamesThatCannotBeUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bootstrap.json")
	naming := acme
	naming.ProjectSlug = "Not a slug"
	if _, _, err := planBootstrap(path, naming, peppers(t, "old")); err == nil {
		t.Error("the slug was accepted")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("the file exists: %v", err)
	}
}

func TestDerivedIDs(t *testing.T) {
	id := derivedID("organization", "acme")
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id || id[14] != '8' || !strings.ContainsRune("89ab", rune(id[19])) {
		t.Errorf("%s is no UUID of version 8: %v", id, err)
	}
	if again := derivedID("organization", "acme"); again != id {
		t.Errorf("the same names give %s and %s", id, again)
	}
	for _, other := range [][]string{{"organization", "acme2"}, {"project", "acme"}, {"organizationacme"}, {"organization", "acme", ""}} {
		if derivedID(other...) == id {
			t.Errorf("%q has the same ID", other)
		}
	}
}

func TestCheckPrivateNoticesAReplacedFile(t *testing.T) {
	directory := t.TempDir()
	var infos [2]os.FileInfo
	for i, name := range []string{"first", "second"} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var err error
		if infos[i], err = os.Lstat(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkPrivate(infos[0], infos[0]); err != nil {
		t.Error(err)
	}
	if err := checkPrivate(infos[0], infos[1]); err == nil {
		t.Error("another file was accepted")
	}
}
