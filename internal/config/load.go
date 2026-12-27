package config

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
)

const (
	configVersion              = 3
	maxConfigImportDepth       = 32
	maxConfigFiles             = 256
	maxConfigFileBytes   int64 = 4 << 20
	maxTotalConfigBytes        = 32 << 20
)

// LoadOptions are the settings of the command line.
type LoadOptions struct {
	// Lenient turns unknown settings into warnings. The default rejects them, so
	// that a misspelled key cannot be ignored without notice. --config-lenient
	// sets this for files written for a newer version.
	Lenient bool

	// Port and LogLevel win over files and environment variables unless they are
	// empty.
	Port     int
	LogLevel string
}

// Load reads the configuration at path and rejects unknown settings.
func Load(path string) (*Config, []string, error) {
	return LoadWithOptions(path, LoadOptions{})
}

// LoadWithOptions reads the configuration at path. The warnings describe things
// that work but are probably not intended; they are also set with an error.
func LoadWithOptions(path string, opts LoadOptions) (*Config, []string, error) {
	models, err := catalog.Default()
	if err != nil {
		return nil, nil, fmt.Errorf("load provider model catalog: %w", err)
	}
	report := newReport()
	reader := newReader(report)
	root, err := reader.readRoot(path)
	if err != nil {
		report.add("", position{}, "%v", err)
		return nil, lines(report.warnings), report.err()
	}

	decoder := &decoder{report: report, lenient: opts.Lenient}
	source := document{Config: Default()}
	decoder.decode("", root, reflect.ValueOf(&source).Elem())
	cfg := source.Config
	applyEnvironment(&cfg, report)
	if opts.Port != 0 {
		cfg.Server.Port = opts.Port
	}
	if opts.LogLevel != "" {
		cfg.Observability.Logging.Level = opts.LogLevel
	}

	completeTokenSigning(&cfg)

	resolver := &resolver{decoder: decoder, report: report, catalog: models, layers: reader.layers, now: time.Now()}
	cfg.Providers = resolver.providers(source.Sources)
	resolver.checkReferences(&cfg)
	validate(&cfg, report)

	if err := report.err(); err != nil {
		return nil, lines(report.warnings), err
	}
	return &cfg, lines(report.warnings), nil
}

// processKey signs the tokens of a gateway for evaluation that has no key for them. It
// stays the same when the configuration is read again, so that tokens survive a reload.
var processKey = sync.OnceValue(func() string { return rand.Text() + rand.Text() })

// completeTokenSigning makes files, realtime sessions, and videos work with a small
// configuration for evaluation. Production has to name a key.
func completeTokenSigning(cfg *Config) {
	signing := &cfg.Security.TokenSigning
	if cfg.Deployment.Profile == DeploymentEvaluation && signing.ActiveKeyID == "" && len(signing.Keys) == 0 {
		*signing = KeySetConfig{ActiveKeyID: "process", Keys: map[string]string{"process": processKey()}}
	}
}

// document is a configuration file as written. Version and Imports are read
// while the files are merged.
type document struct {
	Version int      `yaml:"version"`
	Imports []string `yaml:"imports"`
	Config
	Sources map[string]providerSource `yaml:"providers"`
}

// ConfigFiles returns the absolute path of a configuration file and of all files
// it imports, each once.
func ConfigFiles(path string) ([]string, error) {
	reader := newReader(newReport())
	if _, err := reader.readRoot(path); err != nil {
		return nil, err
	}
	return reader.files, nil
}

// reader reads a configuration file and its imports into one document.
type reader struct {
	report *report
	// files lists every file once, in the order in which it was first read.
	files []string
	// layers numbers the files in the order in which they are laid over each
	// other. For a file that is imported twice, the last time counts.
	layers map[string]int
	// open holds the files whose imports are being read, to detect cycles.
	open   map[string]bool
	visits int
	merges int
	bytes  int
}

func newReader(report *report) *reader {
	return &reader{report: report, layers: map[string]int{}, open: map[string]bool{}}
}

func (r *reader) readRoot(path string) (*node, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	r.report.place("", position{file: absolute})
	return r.read(absolute, position{}, 0)
}

// read returns the settings of a file laid over the settings of its imports. A
// later import wins over an earlier one. importedAt is the place of the import
// that leads to the file.
func (r *reader) read(path string, importedAt position, depth int) (*node, error) {
	identity := fileIdentity(path)
	switch r.visits++; {
	case depth > maxConfigImportDepth:
		return nil, importedAt.wrap(fmt.Errorf("config import depth exceeds %d at %s", maxConfigImportDepth, path))
	case r.open[identity]:
		return nil, importedAt.wrap(fmt.Errorf("config import cycle includes %s", path))
	case r.visits > maxConfigFiles:
		return nil, importedAt.wrap(fmt.Errorf("config imports exceed %d files", maxConfigFiles))
	}
	data, err := readFile(path)
	if err != nil {
		return nil, importedAt.wrap(err)
	}
	parser := parser{file: path, report: r.report}
	settings, err := parser.parse(data)
	if err != nil {
		return nil, err
	}
	if r.bytes += max(len(data), parser.bytes); r.bytes > maxTotalConfigBytes {
		return nil, importedAt.wrap(fmt.Errorf("config imports exceed %d total bytes", maxTotalConfigBytes))
	}
	if err := takeVersion(settings); err != nil {
		return nil, err
	}
	if !slices.Contains(r.files, path) {
		r.files = append(r.files, path)
	}

	r.open[identity] = true
	defer delete(r.open, identity)
	merged := &node{at: settings.at, kind: mapNode}
	for _, entry := range r.takeImports(settings) {
		imported := entry.text
		if !filepath.IsAbs(imported) {
			imported = filepath.Join(filepath.Dir(path), imported)
		}
		below, err := r.read(filepath.Clean(imported), entry.at, depth+1)
		if err != nil {
			return nil, err
		}
		merged = merge(r.report, "", merged, below)
	}
	r.merges++
	r.layers[path] = r.merges
	return merge(r.report, "", merged, settings), nil
}

func readFile(path string) ([]byte, error) {
	file, err := os.Open(path) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxConfigFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if int64(len(data)) > maxConfigFileBytes {
		return nil, fmt.Errorf("config %s exceeds %d bytes", path, maxConfigFileBytes)
	}
	return data, nil
}

// takeVersion checks and removes the version. The other settings of a file with
// a different version may have another meaning, so the file is not read further.
func takeVersion(settings *node) error {
	version := settings.fields["version"]
	delete(settings.fields, "version")
	if version == nil {
		return fmt.Errorf("%s: version is required and must be %d", settings.at.file, configVersion)
	}
	number, err := strconv.ParseFloat(version.text, 64)
	if err != nil || number != configVersion {
		return fmt.Errorf("%s: version must be %d", version.at, configVersion)
	}
	return nil
}

// takeImports removes the imports of a file and returns the usable ones.
func (r *reader) takeImports(settings *node) []*node {
	imports := settings.fields["imports"]
	delete(settings.fields, "imports")
	if imports == nil {
		return nil
	}
	if imports.kind != listNode {
		r.report.add("imports", imports.at, "must be a list, not a %s", imports.kind)
		return nil
	}
	var usable []*node
	for index, entry := range imports.items {
		switch path := item("imports", index); {
		case entry.text != "":
			usable = append(usable, entry)
		case !r.report.unusable[path]:
			r.report.add(path, entry.at, "must be the path of a file")
		}
	}
	return usable
}

// fileIdentity follows symbolic links, so that a cycle through a link is found.
func fileIdentity(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}
