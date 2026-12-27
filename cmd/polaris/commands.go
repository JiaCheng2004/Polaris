package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/provider/verification"
)

const (
	healthcheckTime = 5 * time.Second
	migrationTime   = 5 * time.Minute
	bootstrapTime   = 30 * time.Second
)

// checkHealth asks the gateway that runs with this configuration whether it is ready.
func checkHealth(ctx context.Context, cfg *config.Config) error {
	address := cfg.Address()
	if cfg.Deployment.Profile == config.DeploymentProduction {
		address = cfg.Observability.Metrics.ListenAddress
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("address of the gateway: %w", err)
	}
	if ip := net.ParseIP(host); host == "" || strings.EqualFold(host, "localhost") || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}

	ctx, cancel := context.WithTimeout(ctx, healthcheckTime)
	defer cancel()
	target := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/ready"}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("the gateway cannot be reached: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		// The report names the dependency that is missing.
		report, _ := io.ReadAll(io.LimitReader(response.Body, 4<<10))
		return fmt.Errorf("the gateway is not ready: HTTP %d %s", response.StatusCode, strings.TrimSpace(string(report)))
	}
	return nil
}

// reportModels prints how well the configured models are verified. It fails if a model
// or a route of the configuration cannot work.
func reportModels(cfg *config.Config, warnings []string, asJSON bool, output io.Writer) error {
	report, err := verification.BuildReport(cfg, warnings)
	if err != nil {
		return err
	}
	text := []byte(report.Text())
	if asJSON {
		if text, err = report.JSON(); err != nil {
			return err
		}
		text = append(text, '\n')
	}
	if _, err := output.Write(text); err != nil {
		return err
	}
	if !report.Valid() {
		return errors.New("the verification of the configured models failed")
	}
	return nil
}

// migrateDatabase brings the database schema up to date. In production only this command
// changes the schema, never a gateway that starts.
func migrateDatabase(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, migrationTime)
	defer cancel()
	db, err := openDatabase(ctx, cfg, true)
	if err != nil {
		return err
	}
	logger.Info("the database schema is up to date", "driver", cfg.Store.Driver)
	return db.close()
}

// bootstrapProject creates a project in a production database and leaves the API key of its
// administrator in a file. A project that exists already gets another administrator.
func bootstrapProject(ctx context.Context, cfg *config.Config, naming bootstrapNaming, path string, logger *slog.Logger) error {
	if cfg.Deployment.Profile != config.DeploymentProduction {
		return errors.New("--bootstrap-project-admin needs deployment.profile: production, because only production has projects")
	}
	ctx, cancel := context.WithTimeout(ctx, bootstrapTime)
	defer cancel()
	db, err := openDatabase(ctx, cfg, false)
	if err != nil {
		return err
	}
	defer func() { _ = db.close() }()

	peppers, err := identity.NewPepperSet(cfg.Auth.APIKeys.ActivePepperID, cfg.Auth.APIKeys.Peppers)
	if err != nil {
		return fmt.Errorf("auth.api_keys: %w", err)
	}
	naming.Environment = cfg.Deployment.Environment
	command, isNew, err := planBootstrap(path, naming, peppers)
	if err != nil {
		return err
	}
	if err := db.projects.directory.BootstrapProject(ctx, command); err != nil {
		if isNew && errors.Is(err, controlplane.ErrConflict) {
			_ = os.Remove(path) // its key will never work, and the names in it are wrong
		}
		return fmt.Errorf("create the project: %w", err)
	}
	logger.Info("the project is ready; move the API key from the file to a secret store and delete the file",
		"organization", command.Organization.Slug, "project", command.Project.Slug, "project_id", command.Project.ID, "file", path)
	return nil
}
