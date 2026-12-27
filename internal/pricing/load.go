package pricing

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"
)

// Default returns the prices that are part of the program.
var Default = sync.OnceValue(func() *Catalog { return newCatalog(bundled()) })

// Load returns the prices of the program with those of the operator's file, if
// path names one. An entry in that file replaces the whole entry of the program
// for the same model.
func Load(path string) (*Catalog, error) {
	if path == "" {
		return Default(), nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, fmt.Errorf("price file: %w", err)
	}
	models, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("price file %s: %w", path, err)
	}
	entries := maps.Clone(bundled())
	maps.Copy(entries, models)
	return newCatalog(entries), nil
}

//go:embed data/*.yaml
var bundledFiles embed.FS

var bundled = sync.OnceValue(func() map[string]Entry {
	entries, err := readBundled()
	if err != nil {
		panic(err) //nolint:forbidigo // the tests read the same files
	}
	return entries
})

func readBundled() (map[string]Entry, error) {
	files, err := bundledFiles.ReadDir("data")
	if err != nil {
		return nil, err
	}
	entries := make(map[string]Entry)
	for _, file := range files {
		data, err := bundledFiles.ReadFile("data/" + file.Name())
		if err != nil {
			return nil, err
		}
		models, err := parse(data)
		if err != nil {
			return nil, fmt.Errorf("bundled price file %s: %w", file.Name(), err)
		}
		for key, entry := range models {
			if _, twice := entries[key]; twice {
				return nil, fmt.Errorf("bundled price file %s: %s is also in another file", file.Name(), key)
			}
			entries[key] = entry
		}
	}
	return entries, nil
}

// modelKey matches the name of a model, which can contain more slashes.
var modelKey = regexp.MustCompile(`^[^\s*/]+/([^\s*]+\*?|\*)$`)

func parse(data []byte) (map[string]Entry, error) {
	var file struct {
		Version int              `yaml:"version"`
		Models  map[string]Entry `yaml:"models"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("must contain a single YAML document")
	}
	if file.Version != 1 {
		return nil, errors.New("version must be 1")
	}
	if len(file.Models) == 0 {
		return nil, errors.New("models must not be empty")
	}
	for _, key := range slices.Sorted(maps.Keys(file.Models)) {
		if !modelKey.MatchString(key) {
			return nil, fmt.Errorf("models: %q must be provider/model, or provider/prefix* for all models that begin like it", key)
		}
		if err := file.Models[key].validate(); err != nil {
			return nil, fmt.Errorf("models.%s: %w", key, err)
		}
	}
	return file.Models, nil
}
