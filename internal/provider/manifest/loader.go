package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

const (
	maxFileBytes          = 1 << 20
	defaultMaxEvidenceAge = 90 * 24 * time.Hour
)

// LoadDir loads every *.manifest.json file in directory. It reports each
// certification that it does not believe, and fails when a file is malformed.
func LoadDir(directory string, options LoadOptions) (*Catalog, []Diagnostic, error) {
	if strings.TrimSpace(directory) == "" {
		return nil, nil, fmt.Errorf("%w: manifest directory is required", ErrMalformed)
	}
	return LoadFS(os.DirFS(directory), options)
}

// LoadFS is LoadDir for a file system.
func LoadFS(fileSystem fs.FS, options LoadOptions) (*Catalog, []Diagnostic, error) {
	now := options.Now.UTC()
	if options.Now.IsZero() {
		now = time.Now().UTC()
	}
	maxEvidenceAge := options.MaxEvidenceAge
	if maxEvidenceAge == 0 {
		maxEvidenceAge = defaultMaxEvidenceAge
	}
	if maxEvidenceAge < time.Hour || maxEvidenceAge > 365*24*time.Hour {
		return nil, nil, fmt.Errorf("%w: max evidence age must be between one hour and one year", ErrMalformed)
	}
	names, err := fs.Glob(fileSystem, "*.manifest.json")
	if err != nil {
		return nil, nil, fmt.Errorf("read provider manifest directory: %w", err)
	}
	if len(names) == 0 {
		return nil, nil, ErrNoManifests
	}

	manifests := make([]protocolv1.ProviderManifest, 0, len(names))
	sources := make(map[string]string, len(names))
	var diagnostics []Diagnostic
	for _, name := range names {
		manifest, err := readManifest(fileSystem, name)
		if err != nil {
			return nil, nil, err
		}
		if previous, exists := sources[manifest.ProviderID]; exists {
			return nil, nil, fmt.Errorf("%w: provider %q appears in %s and %s", ErrDuplicate, manifest.ProviderID, previous, name)
		}
		sources[manifest.ProviderID] = name

		check := assessment{
			files: fileSystem, source: name, manifest: manifest,
			revision: options.AdapterRevisions[manifest.ProviderID],
			now:      now, maxEvidenceAge: maxEvidenceAge,
		}
		diagnostics = append(diagnostics, check.quarantineUnproven()...)
		// A certification that was not believed may also be incomplete in form. By
		// now its operation is quarantined, so only the rest of the file can fail.
		if err := manifest.ValidateAt(now); err != nil {
			return nil, nil, fmt.Errorf("%w: %s: %w", ErrMalformed, name, err)
		}
		manifests = append(manifests, manifest)
	}
	return newCatalog(manifests, maxEvidenceAge), diagnostics, nil
}

func readManifest(fileSystem fs.FS, name string) (protocolv1.ProviderManifest, error) {
	payload, err := readBoundedFile(fileSystem, name)
	if err != nil {
		return protocolv1.ProviderManifest{}, fmt.Errorf("read provider manifest %s: %w", name, err)
	}
	var document Document
	if err := jsonstrict.Unmarshal(payload, &document); err != nil {
		return protocolv1.ProviderManifest{}, fmt.Errorf("%w: %s: %v", ErrMalformed, name, err)
	}
	if document.FormatVersion != FormatVersion {
		return protocolv1.ProviderManifest{}, fmt.Errorf("%w: %s: format_version is %d, want %d", ErrMalformed, name, document.FormatVersion, FormatVersion)
	}
	return document.Manifest, nil
}

func readBoundedFile(fileSystem fs.FS, name string) ([]byte, error) {
	file, err := fileSystem.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	payload, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > maxFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxFileBytes)
	}
	return payload, nil
}

// assessment checks the certifications of one manifest.
type assessment struct {
	files          fs.FS
	source         string // the manifest's file name
	manifest       protocolv1.ProviderManifest
	revision       string // of the running adapter; empty when unknown
	now            time.Time
	maxEvidenceAge time.Duration
}

// quarantineUnproven withdraws every certification that is not fully proven.
func (a assessment) quarantineUnproven() []Diagnostic {
	var diagnostics []Diagnostic
	for _, surface := range a.manifest.Surfaces {
		for index := range surface.Operations {
			operation := &surface.Operations[index]
			if operation.Certification.Status != protocolv1.CertificationStatusCertified {
				continue
			}
			report := func(code, message string) {
				diagnostics = append(diagnostics, Diagnostic{
					Source: a.source, ProviderID: a.manifest.ProviderID, Surface: surface.Name,
					Operation: operation.Key, Code: code, Message: message,
				})
			}
			before := len(diagnostics)
			a.checkClaim(surface, *operation, report)
			a.checkEvidence(operation.Certification, report)
			if len(diagnostics) > before {
				operation.Certification.Status = protocolv1.CertificationStatusQuarantined
			}
		}
	}
	return diagnostics
}

// checkClaim verifies what the certification says about itself.
func (a assessment) checkClaim(surface protocolv1.SurfaceProfile, operation protocolv1.OperationProfile, report func(code, message string)) {
	switch {
	case a.revision == "":
		report("adapter_revision_unverified", "runtime adapter revision was not supplied to the manifest loader")
	case a.manifest.AdapterRevision != a.revision:
		report("adapter_revision_mismatch", "manifest adapter revision does not match the running adapter")
	}
	if a.manifest.DistributionTier != protocolv1.DistributionTierCore {
		report("experimental_tier", "experimental providers cannot be certified")
	}
	if surface.Stability != protocolv1.UpstreamStabilityGA {
		report("upstream_not_ga", "only GA upstream surfaces can be certified")
	}
	if len(operation.Models.ExactModels) == 0 {
		report("models_not_exact", "certification requires exact_models, because evidence for one model does not cover others")
	}
	certification := operation.Certification
	switch {
	case certification.CertifiedAt == nil || certification.ExpiresAt == nil:
		report("certification_window_missing", "certified_at and expires_at are required")
	case !certification.ExpiresAt.After(a.now):
		report("certification_expired", "the certification window has expired")
	}
	if certification.UpstreamRevision != surface.UpstreamRevision {
		report("revision_mismatch", "certification does not match the surface revision")
	}
}

// requiredEvidence must all be present for a certification to count.
var requiredEvidence = [...]protocolv1.EvidenceType{
	protocolv1.EvidenceTypeDocumentation,
	protocolv1.EvidenceTypeFixture,
	protocolv1.EvidenceTypeLiveProbe,
	protocolv1.EvidenceTypeSecurity,
}

// checkEvidence verifies that the certification's evidence is complete, recent
// and unchanged.
func (a assessment) checkEvidence(certification protocolv1.Certification, report func(code, message string)) {
	present := make(map[protocolv1.EvidenceType]bool, len(requiredEvidence))
	usedAs := make(map[string]protocolv1.EvidenceType, len(certification.Evidence))
	fixtureVerified := false
	for _, evidence := range certification.Evidence {
		present[evidence.Type] = true
		if other, reused := usedAs[evidence.Locator]; reused && other != evidence.Type {
			report("evidence_not_independent", fmt.Sprintf("evidence %q is reused as both %s and %s", evidence.Locator, other, evidence.Type))
		}
		usedAs[evidence.Locator] = evidence.Type
		if evidence.ObservedAt.Before(a.now.Add(-a.maxEvidenceAge)) {
			report("stale_evidence", fmt.Sprintf("%s evidence %q is older than %s", evidence.Type, evidence.Locator, a.maxEvidenceAge))
		}
		if evidence.Type == protocolv1.EvidenceTypeDocumentation {
			continue // a web page; it has no checksum
		}
		if code, problem := a.checkArtifact(evidence); problem != "" {
			report(code, problem)
		} else if evidence.Type == protocolv1.EvidenceTypeFixture && evidence.SHA256 == certification.FixtureSHA256 {
			fixtureVerified = true
		}
	}
	for _, kind := range requiredEvidence {
		if !present[kind] {
			report("missing_evidence", "certification requires "+string(kind)+" evidence")
		}
	}
	if !fixtureVerified {
		report("fixture_checksum_mismatch", "fixture_sha256 must identify a verified fixture evidence artifact")
	}
}

// checkArtifact compares an evidence file with its checksum.
func (a assessment) checkArtifact(evidence protocolv1.EvidenceRef) (code, problem string) {
	if evidence.SHA256 == "" {
		return "evidence_checksum_missing", fmt.Sprintf("%s evidence %q has no SHA-256 checksum", evidence.Type, evidence.Locator)
	}
	if !filepath.IsLocal(evidence.Locator) || !fs.ValidPath(path.Clean(evidence.Locator)) {
		return "invalid_evidence_path", fmt.Sprintf("evidence locator %q is not a relative path below the manifest directory", evidence.Locator)
	}
	payload, err := readBoundedFile(a.files, path.Clean(evidence.Locator))
	if err != nil {
		return "evidence_unavailable", fmt.Sprintf("cannot read evidence %q: %v", evidence.Locator, err)
	}
	if digest := sha256.Sum256(payload); hex.EncodeToString(digest[:]) != evidence.SHA256 {
		return "evidence_checksum_mismatch", fmt.Sprintf("evidence %q does not match its SHA-256 checksum", evidence.Locator)
	}
	return "", ""
}
