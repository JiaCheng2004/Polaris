// Command polaris runs the gateway. It also has the commands around it: migrating the
// database, creating projects, reporting on the configured models and asking a
// running gateway whether it is ready.
//
//	main.go         flags, and which command they select
//	commands.go     the commands besides serving
//	bootstrap.go    the file that lets --bootstrap-project-admin be repeated
//	serve.go        the gateway from start to shutdown
//	maintenance.go  recurring work in the background
//	stores.go       connections to the database and the cache
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

// The build sets these.
var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

func main() {
	if _, chosen := os.LookupEnv(gin.EnvGinMode); !chosen {
		gin.SetMode(gin.ReleaseMode)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // so that a second signal ends the process at once
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "polaris: %v\n", err)
		os.Exit(1)
	}
}

// options are the settings of the command line.
type options struct {
	config string
	load   config.LoadOptions

	console        bool
	consoleAddress string

	version         bool
	healthcheck     bool
	migrate         bool
	verify          bool
	verifyJSON      bool
	bootstrap       bool
	bootstrapFile   string
	bootstrapNaming bootstrapNaming
}

// serves reports whether no other command is selected.
func (o options) serves() bool {
	return !o.version && !o.healthcheck && !o.migrate && !o.verify && !o.verifyJSON && !o.bootstrap
}

// parseOptions reads the command line. It ends the process if a flag is unknown or has a
// malformed value.
func parseOptions(arguments []string) (options, error) {
	var o options
	flags := flag.NewFlagSet("polaris", flag.ExitOnError)
	flags.StringVar(&o.config, "config", config.DefaultConfigPath(), "configuration file")
	flags.IntVar(&o.load.Port, "port", 0, "port to listen on, instead of the configured one")
	flags.StringVar(&o.load.LogLevel, "log-level", "", "debug, info, warn or error, instead of the configured level")
	flags.BoolVar(&o.load.Lenient, "config-lenient", false, "only warn about unknown settings, for a file that was written for a newer version")
	flags.BoolVar(&o.console, "console", false, "also serve the administrative console, in a binary that contains it (make build-console)")
	flags.StringVar(&o.consoleAddress, "console-addr", ":8081", "address of the console")

	flags.BoolVar(&o.version, "version", false, "print the version and exit")
	flags.BoolVar(&o.healthcheck, "healthcheck", false, "ask the gateway that runs with this configuration whether it is ready, and exit")
	flags.BoolVar(&o.migrate, "migrate", false, "bring the database schema up to date and exit")
	flags.BoolVar(&o.verify, "verify-models", false, "report how well the configured models are verified, and exit")
	flags.BoolVar(&o.verifyJSON, "verify-models-json", false, "like --verify-models, as JSON")
	flags.BoolVar(&o.bootstrap, "bootstrap-project-admin", false, "create a project of a production database, with an administrator and its API key, and exit")
	flags.StringVar(&o.bootstrapFile, "bootstrap-output", "", "file for the new API key; with the same file --bootstrap-project-admin can be repeated")
	naming := &o.bootstrapNaming
	flags.StringVar(&naming.OrganizationSlug, "organization-slug", "default", "organization of the new project; it is created if necessary")
	flags.StringVar(&naming.OrganizationName, "organization-name", "Default organization", "display name of the organization")
	flags.StringVar(&naming.ProjectSlug, "project-slug", "default", "new project; one that exists already gets another administrator")
	flags.StringVar(&naming.ProjectName, "project-name", "Default project", "display name of the project")
	flags.StringVar(&naming.PrincipalName, "principal-name", "Project administrator", "display name of the administrator, a service account")
	if err := flags.Parse(arguments); err != nil {
		return options{}, err
	}

	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q: commands are flags, for example --migrate", flags.Arg(0))
	}
	selected := 0
	for _, command := range []bool{o.healthcheck, o.migrate, o.verify || o.verifyJSON, o.bootstrap} {
		if command {
			selected++
		}
	}
	if selected > 1 {
		return options{}, errors.New("--healthcheck, --migrate, --verify-models and --bootstrap-project-admin cannot be combined")
	}
	return o, nil
}

// run executes the command that the arguments select. Without one it serves until ctx ends.
func run(ctx context.Context, arguments []string, output io.Writer) error {
	o, err := parseOptions(arguments)
	if err != nil {
		return err
	}
	switch {
	case o.version:
		_, err := fmt.Fprintf(output, "polaris %s (%s, built %s)\n", version, commit, buildDate)
		return err
	case o.serves():
		return serve(ctx, o, output)
	}
	cfg, warnings, err := config.LoadWithOptions(o.config, o.load)
	if err != nil {
		return err
	}
	switch {
	case o.healthcheck:
		return checkHealth(ctx, cfg)
	case o.verify, o.verifyJSON:
		return reportModels(cfg, warnings, o.verifyJSON, output)
	}
	logger, _ := startLog(cfg.Observability.Logging, warnings, output)
	if o.migrate {
		return migrateDatabase(ctx, cfg, logger)
	}
	return bootstrapProject(ctx, cfg, o.bootstrapNaming, o.bootstrapFile, logger)
}

// startLog sets up the log of the process, whose first entries are the warnings about the
// configuration. It also returns the level, which a reload can change.
func startLog(cfg config.LoggingConfig, warnings []string, output io.Writer) (*slog.Logger, *slog.LevelVar) {
	level := new(slog.LevelVar)
	level.Set(gwruntime.LogLevel(cfg.Level))
	settings := &slog.HandlerOptions{Level: level}
	var handler slog.Handler = slog.NewJSONHandler(output, settings)
	if strings.EqualFold(cfg.Format, "text") {
		handler = slog.NewTextHandler(output, settings)
	}
	logger := slog.New(handler)
	slog.SetDefault(logger)
	for _, warning := range warnings {
		logger.Warn("config warning", "warning", warning)
	}
	return logger, level
}
