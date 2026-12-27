package manifest

import (
	"time"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

// Catalog holds the operations that the loaded manifests declare. It does not
// change after loading, so requests may consult it concurrently.
type Catalog struct {
	profiles       map[profileKey][]profile
	maxEvidenceAge time.Duration
}

type profileKey struct {
	providerID string
	operation  protocolv1.OperationKey
}

// profile is one operation on one upstream surface of a provider.
type profile struct {
	surface   string
	stability protocolv1.UpstreamStability
	tier      protocolv1.DistributionTier
	operation protocolv1.OperationProfile
}

func newCatalog(manifests []protocolv1.ProviderManifest, maxEvidenceAge time.Duration) *Catalog {
	catalog := &Catalog{profiles: map[profileKey][]profile{}, maxEvidenceAge: maxEvidenceAge}
	for _, manifest := range manifests {
		for _, surface := range manifest.Surfaces {
			for _, operation := range surface.Operations {
				key := profileKey{manifest.ProviderID, operation.Key}
				catalog.profiles[key] = append(catalog.profiles[key], profile{
					surface:   surface.Name,
					stability: surface.Stability,
					tier:      manifest.DistributionTier,
					operation: operation,
				})
			}
		}
	}
	return catalog
}
