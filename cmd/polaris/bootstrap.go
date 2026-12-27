package main

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

const (
	bootstrapVersion = 2
	maxBootstrapFile = 16 << 10
)

// bootstrapNaming is what the operator chooses about a project and its administrator.
type bootstrapNaming struct {
	Environment      string `json:"environment"`
	OrganizationSlug string `json:"organization_slug"`
	OrganizationName string `json:"organization_name"`
	ProjectSlug      string `json:"project_slug"`
	ProjectName      string `json:"project_name"`
	PrincipalName    string `json:"principal_name"`
}

// bootstrapFile hands the API key of the administrator to the operator. It is written
// before anything is stored in the database: everything in it follows from BootstrapID,
// the naming and the pepper, so repeating the command with the same file after a crash
// creates the same administrator with the same key.
type bootstrapFile struct {
	Version     int    `json:"version"`
	BootstrapID string `json:"bootstrap_id"`
	PepperID    string `json:"pepper_id"`
	bootstrapNaming
	OrganizationID string `json:"organization_id"`
	ProjectID      string `json:"project_id"`
	PrincipalID    string `json:"principal_id"`
	APIKeyID       string `json:"api_key_id"`
	APIKey         string `json:"api_key"`
}

// planBootstrap returns the project and the administrator that the file at path describes.
// If there is no file, it writes one, and isNew is true.
func planBootstrap(path string, naming bootstrapNaming, peppers identity.PepperSet) (command controlplane.BootstrapCommand, isNew bool, err error) {
	fail := func(err error) (controlplane.BootstrapCommand, bool, error) {
		return controlplane.BootstrapCommand{}, false, err
	}
	if path == "" {
		return fail(errors.New("--bootstrap-project-admin needs --bootstrap-output, the file for the new API key"))
	}
	for _, text := range []*string{
		&naming.Environment, &naming.OrganizationSlug, &naming.OrganizationName,
		&naming.ProjectSlug, &naming.ProjectName, &naming.PrincipalName,
	} {
		*text = strings.TrimSpace(*text)
	}

	stored, err := readBootstrapFile(path)
	isNew = errors.Is(err, fs.ErrNotExist)
	switch {
	case isNew:
		stored = bootstrapFile{BootstrapID: uuid.New().String(), PepperID: peppers.ActiveID, bootstrapNaming: naming}
	case err != nil:
		return fail(err)
	case stored.bootstrapNaming != naming:
		return fail(fmt.Errorf("%s was written for other names (%+v): repeat the command with them, or choose another file", path, stored.bootstrapNaming))
	}
	complete, command, err := deriveBootstrap(stored.BootstrapID, stored.PepperID, naming, peppers)
	if err != nil {
		return fail(err)
	}
	if !isNew && complete != stored {
		return fail(fmt.Errorf("the contents of %s do not belong together", path))
	}
	if isNew {
		if err := writeBootstrapFile(path, complete); err != nil {
			return fail(err)
		}
	}
	return command, isNew, nil
}

// deriveBootstrap returns everything that follows from the random id and the names.
func deriveBootstrap(id, pepperID string, naming bootstrapNaming, peppers identity.PepperSet) (bootstrapFile, controlplane.BootstrapCommand, error) {
	fail := func(err error) (bootstrapFile, controlplane.BootstrapCommand, error) {
		return bootstrapFile{}, controlplane.BootstrapCommand{}, err
	}
	if _, err := uuid.Parse(id); err != nil {
		return fail(errors.New("the bootstrap_id is not a UUID"))
	}
	pepper, ok := peppers.Values[pepperID]
	if !ok {
		return fail(fmt.Errorf("the pepper %q is not configured any more: keep it until the bootstrap has succeeded", pepperID))
	}
	// Another file with the same names means the same project, and another administrator.
	organizationID := derivedID("organization", naming.OrganizationSlug)
	projectID := derivedID("project", naming.OrganizationSlug, naming.ProjectSlug)
	principalID := derivedID("principal", id)

	material, err := hkdf.Key(sha256.New, pepper, nil, "polaris/bootstrap\x00"+id+"\x00"+naming.Environment, 96)
	if err != nil {
		return fail(err)
	}
	defer clear(material)
	roles, actions := []string{"administrator"}, identity.AllActions()
	key, err := identity.GenerateAPIKey(bytes.NewReader(material), naming.Environment,
		identity.PepperSet{ActiveID: pepperID, Values: peppers.Values},
		identity.APIKeyCredential{
			Name:           "bootstrap administrator",
			OrganizationID: organizationID, ProjectID: projectID, PrincipalID: principalID,
			Roles: roles, Actions: actions,
		})
	if err != nil {
		return fail(err)
	}
	command := controlplane.BootstrapCommand{
		Organization: controlplane.Organization{ID: organizationID, Slug: naming.OrganizationSlug, Name: naming.OrganizationName},
		Project:      controlplane.Project{ID: projectID, OrganizationID: organizationID, Slug: naming.ProjectSlug, Name: naming.ProjectName},
		Principal: controlplane.PrincipalRecord{
			ID: principalID, OrganizationID: organizationID, Kind: identity.PrincipalServiceAccount, DisplayName: naming.PrincipalName,
		},
		Membership: controlplane.Membership{
			OrganizationID: organizationID, ProjectID: projectID, PrincipalID: principalID, Roles: roles, Actions: actions,
		},
		Credential: key.Credential,
	}
	if err := controlplane.ValidateBootstrapCommand(command); err != nil {
		return fail(fmt.Errorf("the names of the project: %w", err))
	}
	return bootstrapFile{
		Version: bootstrapVersion, BootstrapID: id, PepperID: pepperID, bootstrapNaming: naming,
		OrganizationID: organizationID, ProjectID: projectID, PrincipalID: principalID,
		APIKeyID: key.Credential.ID, APIKey: key.Plaintext,
	}, command, nil
}

// derivedID returns the UUID that always belongs to a resource with these names.
func derivedID(names ...string) string {
	sum := sha256.Sum256([]byte("polaris/bootstrap\x00" + strings.Join(names, "\x00")))
	id := uuid.UUID(sum[:16])
	id[6] = id[6]&0x0f | 0x80 // version 8, which leaves the content to the application
	id[8] = id[8]&0x3f | 0x80
	return id.String()
}

func readBootstrapFile(path string) (bootstrapFile, error) {
	var stored bootstrapFile
	named, err := os.Lstat(path)
	if err != nil {
		return stored, err
	}
	if !named.Mode().IsRegular() {
		return stored, fmt.Errorf("%s is not a regular file", path)
	}
	file, err := os.Open(path) //nolint:gosec // the operator names the file
	if err != nil {
		return stored, err
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return stored, err
	}
	if err := checkPrivate(named, opened); err != nil {
		return stored, fmt.Errorf("%s: %w", path, err)
	}
	content, err := io.ReadAll(io.LimitReader(file, maxBootstrapFile+1))
	if err != nil {
		return stored, err
	}
	defer clear(content)
	if len(content) > maxBootstrapFile {
		return stored, fmt.Errorf("%s is larger than %d bytes", path, maxBootstrapFile)
	}
	if len(content) == 0 { // the computer failed before the content was on the disk
		return stored, fmt.Errorf("%s is empty, so no project was created with it: delete it and repeat the command", path)
	}
	if err := jsonstrict.Unmarshal(content, &stored); err != nil {
		return stored, fmt.Errorf("%s: %w", path, err)
	}
	if stored.Version != bootstrapVersion {
		return stored, fmt.Errorf("%s has version %d, expected %d", path, stored.Version, bootstrapVersion)
	}
	return stored, nil
}

// checkPrivate refuses a file that others can read, or that took the place of the one
// that was looked at before.
func checkPrivate(named, opened fs.FileInfo) error {
	if !os.SameFile(named, opened) {
		return errors.New("the file was replaced while it was opened")
	}
	if mode := opened.Mode().Perm(); mode != 0o600 {
		return fmt.Errorf("the file contains an API key, so its mode must be 0600 and not %04o", mode)
	}
	return nil
}

// writeBootstrapFile returns when the file is safely on the disk.
func writeBootstrapFile(path string, complete bootstrapFile) error {
	content, err := json.MarshalIndent(complete, "", "  ") //nolint:gosec // the file exists to hold the key
	if err != nil {
		return err
	}
	defer clear(content)
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the operator names the file
	if err != nil {
		return err
	}
	_, err = file.Write(append(content, '\n'))
	if err := errors.Join(err, file.Sync(), file.Close(), syncDirectory(directory)); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// syncDirectory makes the name of a new file durable.
func syncDirectory(path string) error {
	directory, err := os.Open(path) //nolint:gosec // the operator names the directory
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
