// Package schema contains the migrations of the production database.
package schema

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/durable/migrate"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations returns every migration in order. The file name carries the
// version and the name, for example "001_durable_foundation.sql".
func Migrations() []migrate.Migration {
	names, err := fs.Glob(files, "migrations/*.sql")
	if err != nil {
		panic(err) //nolint:forbidigo // the pattern is a constant
	}
	migrations := make([]migrate.Migration, 0, len(names))
	for _, file := range names {
		number, name, _ := strings.Cut(strings.TrimSuffix(path.Base(file), ".sql"), "_")
		version, numberErr := strconv.ParseInt(number, 10, 64)
		statements, readErr := files.ReadFile(file)
		if err := errors.Join(numberErr, readErr); err != nil {
			panic(fmt.Sprintf("embedded migration %s: %v", file, err)) //nolint:forbidigo // the tests read the same files
		}
		migrations = append(migrations, migrate.Migration{Version: version, Name: name, Up: string(statements)})
	}
	return migrations
}
